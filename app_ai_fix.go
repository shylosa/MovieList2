package main

import (
	"context"
	"errors"
	"strings"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

type IndividualFixResult struct {
	Outcome     string              `json:"outcome"`
	ReasonCode  string              `json:"reason_code,omitempty"`
	Movie       *storage.Movie      `json:"movie,omitempty"`
	Candidate   *tmdb.TMDBCandidate `json:"candidate,omitempty"`
	usedAI      bool
	persistence string
}

type manualFixError struct {
	reason string
	cause  error
}

func (e *manualFixError) Error() string {
	switch e.reason {
	case "tmdb_error":
		return "не вдалося отримати або перевірити дані TMDB"
	case "not_found":
		return "точного збігу в TMDB не знайдено"
	case "ai_error":
		return "не вдалося отримати відповідь ШІ"
	default:
		return "не вдалося прочитати або зберегти запис каталогу"
	}
}

func (e *manualFixError) Unwrap() error { return e.cause }

var errManualTitleNotFound = errors.New("точного збігу в TMDB не знайдено")

func manualTitleRejection(err error) string {
	switch {
	case errors.Is(err, tmdb.ErrExactTitleAmbiguous):
		return "ambiguous_exact"
	case errors.Is(err, tmdb.ErrExactTitleYearConflict):
		return "year_conflict"
	case errors.Is(err, errManualTitleNotFound):
		return "not_found"
	default:
		return ""
	}
}

func individualFixFailure(err error) (outcome, reason string) {
	var failure *manualFixError
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled", ""
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", ""
	case errors.Is(err, storage.ErrMovieChanged):
		return "changed", ""
	case errors.As(err, &failure):
		if failure.reason == "not_found" {
			return "unresolved", failure.reason
		}
		return "error", failure.reason
	default:
		return "error", ""
	}
}

func (a *App) beginScanOperation(operation string) (context.Context, func()) {
	a.waitStartup()
	a.scanMutex.Lock()
	if a.isScanning || a.scanClosing {
		a.scanMutex.Unlock()
		return nil, nil
	}
	a.lifecycleMutex.Lock()
	if a.closing {
		a.lifecycleMutex.Unlock()
		a.scanMutex.Unlock()
		return nil, nil
	}
	opCtx, opCancel := a.operationContextLocked()
	if opCtx.Err() != nil {
		a.lifecycleMutex.Unlock()
		a.scanMutex.Unlock()
		opCancel()
		return nil, nil
	}
	a.wg.Add(1)
	a.lifecycleMutex.Unlock()
	a.isScanning, a.scanCancel = true, opCancel
	a.scanMutex.Unlock()
	ctx := withCatalogLocalization(a.modelContext(utils.WithOperation(opCtx, operation)))
	return ctx, func() {
		opCancel()
		a.scanMutex.Lock()
		a.isScanning, a.scanCancel = false, nil
		a.scanMutex.Unlock()
		a.wg.Done()
	}
}

func (a *App) FixIndividual(request FixRequest) (result IndividualFixResult) {
	ctx, end := a.beginScanOperation("fix_individual")
	if end == nil {
		return IndividualFixResult{Outcome: "busy"}
	}
	defer end()
	a.emitEvent(a.wailsContext(), "scan-started")
	if a.aiClient != nil {
		a.aiClient.ResetQuotaLock()
	}
	manualHint := strings.TrimSpace(request.Hint) != ""
	var rejection string
	defer func() {
		label := "Розпізнавання файла"
		if manualHint {
			label = "Пошук у TMDB"
		} else if result.usedAI {
			label = "Виправлення ШІ"
		}
		persistence := result.persistence
		if persistence == "" {
			persistence = "not_attempted"
		}
		reason := result.ReasonCode
		if reason == "" {
			reason = rejection
		}
		utils.LoggerWithTrace(ctx).Info("fix_individual_completed", "file_key", utils.FileKey(request.Filename),
			"outcome", result.Outcome, "reason_code", reason, "persistence", persistence, "ai_inference_attempted", result.usedAI)
		a.emitEvent(a.wailsContext(), "scan-finished", label, "individual_fix", result.Outcome, result.ReasonCode)
	}()
	var err error
	if strings.TrimSpace(request.Filename) == "" {
		return IndividualFixResult{Outcome: "error"}
	}
	if manualHint {
		change := manualCorrection{guardExisting: true}
		err = a.updateMovieHint(ctx, request.Filename, request.Hint, request.MediaType, &change)
		result.Outcome = "accepted"
		result.persistence = change.persistence
	} else {
		result, err = a.fixManualRecognition(ctx, request.Filename, request.MediaType)
	}
	if rejection = manualTitleRejection(err); rejection != "" {
		result.Outcome = "unresolved"
	} else if err != nil {
		result.Outcome, result.ReasonCode = individualFixFailure(err)
	}
	lifecycleCtx := a.lifecycleContext()
	movie, hint, err := a.db.GetMovieAndReviewCandidate(lifecycleCtx, request.Filename)
	if result.Outcome == "accepted" || result.Outcome == "candidate" || rejection != "" {
		switch {
		case err != nil:
			result.Outcome, result.ReasonCode = individualFixFailure(&manualFixError{reason: "storage_error", cause: err})
		case movie == nil:
			result.Outcome = "changed"
		}
	}
	if err == nil && movie != nil {
		if result.Outcome == "unresolved" && movie.TmdbID > 0 && (!manualHint || rejection != "") {
			result.Outcome = "unchanged"
		}
		if result.Outcome == "accepted" && movie.TmdbID <= 0 {
			result.Outcome = "unresolved"
		}
		if result.Outcome == "accepted" {
			if a.aiClient != nil {
				a.processTranslationQueue(ctx, []string{request.Filename}, a.aiClient, map[string]localizationIdentity{request.Filename: {movie.TmdbID, movie.MediaType}})
			}
			if updated, err := a.db.GetMovieByFilename(lifecycleCtx, request.Filename); err == nil && updated != nil {
				movie = updated
			}
		}
		if result.Outcome == "accepted" {
			result.Outcome = "confirmed"
			if movie.NeedsReview {
				result.Outcome = "accepted_with_review"
			}
		}
		if result.Outcome == "candidate" {
			result.Outcome = "unresolved"
			if movie.TmdbID == 0 && hint.Valid() {
				result.Outcome = "candidate_available"
			}
		}
		if movie.TmdbID == 0 && hint.Valid() && rejection == "" {
			result.Candidate = &tmdb.TMDBCandidate{TMDBID: hint.TMDBID, MediaType: tmdb.MediaType(hint.MediaType),
				Title: hint.Title, Year: hint.Year}
		}
		a.enrichMovieDisplayFields(movie)
		result.Movie = movie
	}
	return result
}

func (a *App) fixManualRecognition(ctx context.Context, filename, mediaType string) (result IndividualFixResult, resultErr error) {
	before, storedHint, err := a.db.GetMovieAndReviewCandidate(ctx, filename)
	if err != nil {
		return IndividualFixResult{}, &manualFixError{reason: "storage_error", cause: err}
	}
	if before == nil {
		return IndividualFixResult{}, storage.ErrMovieChanged
	}
	stage, cancel := ai.WithStageBudget(ctx, ai.RecognitionTimeout)
	defer cancel()
	path := a.resolveMediaPath(filename)
	parsed := tmdb.ParseFilename(path)
	a.applyManualGroupedTV(stage, path, &parsed)
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "movie":
		if !parsed.StrictTV {
			parsed.MediaType, parsed.ExplicitType = tmdb.MediaTypeMovie, tmdb.MediaTypeMovie
		}
	case "tv":
		parsed.MediaType, parsed.ExplicitType, parsed.StrictTV = tmdb.MediaTypeTV, tmdb.MediaTypeTV, true
	}
	stage, log := startRecognitionLog(stage)
	defer log.finish(stage)
	unit := startRecognitionUnit(stage, filename)
	defer func() {
		calls := unit.counts.Snapshot()
		result.usedAI = calls["gemini.generation"]+calls["groq.generation"]+calls["mistral.generation"] > 0
		result.persistence = unit.persistence
	}()
	unit.parsed = parsed
	utils.CountRequest(unit.ctx, "recognition.started")
	lookup := a.tmdbClient.NewFileRecognition(unit.ctx, parsed, path)
	info, reason, err := lookup.Lookup()
	if err != nil {
		return IndividualFixResult{}, &manualFixError{reason: "tmdb_error", cause: err}
	}
	outcome := "unresolved"
	movie := buildUnresolvedMovie(filename, path)
	candidate := reviewHint(lookup.ReviewHint())
	if storedHint.Valid() {
		candidate = storedHint
	} else if candidate.Valid() {
		utils.LoggerWithTrace(unit.ctx).Info("review_candidate_formed", "tmdb_id", candidate.TMDBID, "media_type", candidate.MediaType)
	}
	if info != nil {
		movie = movieFromTMDB(filename, info)
	} else if reason == "" && a.aiClient != nil {
		const requestID = "recognition-0"
		callCtx := ai.WithRecognitionMembers(unit.ctx, map[string]ai.RecognitionLogMember{requestID: {Filename: filename, RecognitionID: unit.id}})
		unit.aiStarted = true
		evidence := lookup.Evidence()
		evidence.Reason = "manual_ai_queue"
		responses, err := a.aiClient.RecognizeBulk(callCtx, []ai.FileRecognitionContext{{RequestID: requestID, RecognitionEvidence: evidence}})
		switch {
		case len(responses) > 0 && responses[0] != nil:
			verified, proposed, rejection, err := verifyRecognitionAction(unit.ctx, lookup, filename, responses[0])
			if err != nil {
				return IndividualFixResult{}, &manualFixError{reason: "tmdb_error", cause: err}
			}
			reason = rejection
			if verified.TmdbID > 0 {
				movie = verified
			}
			if proposed.Valid() && !storedHint.Valid() {
				candidate = proposed
			}
		case err != nil:
			return IndividualFixResult{}, &manualFixError{reason: "ai_error", cause: err}
		default:
			reason = "ai_slot_undelivered"
		}
	}
	if err := stage.Err(); err != nil {
		return IndividualFixResult{}, err
	}
	if before.TmdbID > 0 {
		if identityReplacementConflicts(before, movie) {
			return IndividualFixResult{Outcome: "confirmation_required", Candidate: &tmdb.TMDBCandidate{
				TMDBID: movie.TmdbID, MediaType: tmdb.MediaType(movie.MediaType), Title: movie.TitleUA, OriginalTitle: movie.TitleEN,
			}}, nil
		}
		if movie.TmdbID > 0 {
			return IndividualFixResult{Outcome: "unchanged"}, nil
		}
		return IndividualFixResult{Outcome: outcome}, nil
	}
	if movie.TmdbID > 0 {
		outcome = "accepted"
	} else if candidate.Valid() || storedHint.Valid() {
		outcome = "candidate"
	}
	if movie.TmdbID > 0 || candidate.Valid() && candidate != storedHint {
		err := a.db.SaveManualMovie(stage, *before, storedHint, movie, candidate)
		if errors.Is(err, storage.ErrMovieChanged) {
			unit.persistence = "guard_skipped"
			return IndividualFixResult{Outcome: "changed"}, nil
		}
		noteRecognitionPersistence(stage, []storage.Movie{movie}, err)
		if err != nil {
			return IndividualFixResult{}, &manualFixError{reason: "storage_error", cause: err}
		}
		a.logRecognitionSnapshot(stage, []storage.Movie{movie}, "manual_ai")
	}
	noteAIRecognition(stage, filename, movie, reason, nil)
	return IndividualFixResult{Outcome: outcome}, nil
}
