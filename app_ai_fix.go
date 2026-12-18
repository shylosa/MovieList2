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

func (a *App) fixManualRecognition(ctx context.Context, filename, mediaType string) error {
	before, storedHint, err := a.db.GetMovieAndReviewCandidate(ctx, filename)
	if err != nil {
		return &manualFixError{reason: "storage_error", cause: err}
	}
	if before == nil {
		return storage.ErrMovieChanged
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
	unit.parsed = parsed
	utils.CountRequest(unit.ctx, "recognition.started")
	lookup := a.tmdbClient.NewFileRecognition(unit.ctx, parsed, path)
	info, reason, err := lookup.Lookup()
	if err != nil {
		return &manualFixError{reason: "tmdb_error", cause: err}
	}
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
				return &manualFixError{reason: "tmdb_error", cause: err}
			}
			reason = rejection
			if verified.TmdbID > 0 {
				movie = verified
			}
			if proposed.Valid() && !storedHint.Valid() {
				candidate = proposed
			}
		case err != nil:
			return &manualFixError{reason: "ai_error", cause: err}
		default:
			reason = "ai_slot_undelivered"
		}
	}
	if err := stage.Err(); err != nil {
		return err
	}
	if before.TmdbID > 0 {
		return nil
	}
	if movie.TmdbID > 0 || candidate.Valid() && candidate != storedHint {
		err := a.db.SaveManualMovie(stage, *before, storedHint, movie, candidate)
		if errors.Is(err, storage.ErrMovieChanged) {
			unit.persistence = "guard_skipped"
			return nil
		}
		noteRecognitionPersistence(stage, []storage.Movie{movie}, err)
		if err != nil {
			return &manualFixError{reason: "storage_error", cause: err}
		}
		a.logRecognitionSnapshot(stage, []storage.Movie{movie}, "manual_ai")
	}
	noteAIRecognition(stage, filename, movie, reason, nil)
	return nil
}
