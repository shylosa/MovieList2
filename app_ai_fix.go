package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

type IndividualFixResult struct {
	Outcome   string              `json:"outcome"`
	Movie     *storage.Movie      `json:"movie,omitempty"`
	Candidate *tmdb.TMDBCandidate `json:"candidate,omitempty"`
}

func (a *App) beginScanOperation(operation string) (context.Context, func()) {
	a.scanMutex.Lock()
	defer a.scanMutex.Unlock()
	if a.isScanning || a.scanClosing || a.ctx.Err() != nil {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(a.modelContext(utils.WithOperation(a.ctx, operation)))
	a.isScanning, a.scanCancel = true, cancel
	a.wg.Add(1)
	return withCatalogLocalization(ctx), func() {
		cancel()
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
	a.emitEvent(a.ctx, "scan-started")
	defer func() {
		utils.LoggerWithTrace(ctx).Info("fix_individual_completed", "file_key", utils.FileKey(request.Filename), "outcome", result.Outcome)
		a.emitEvent(a.ctx, "scan-finished", "Виправлення ШІ · "+result.Outcome, "individual_fix")
	}()
	var err error
	if strings.TrimSpace(request.Filename) == "" {
		return IndividualFixResult{Outcome: "error"}
	}
	if strings.TrimSpace(request.Hint) != "" {
		err = a.updateMovieWithMediaType(ctx, request.Filename, request.Hint, request.MediaType)
		result.Outcome = "accepted"
	} else {
		result, err = a.fixManualRecognition(ctx, request.Filename, request.MediaType)
	}
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			result.Outcome = "cancelled"
		case errors.Is(err, context.DeadlineExceeded):
			result.Outcome = "timeout"
		default:
			result.Outcome = "error"
		}
	}
	movie, hint, err := a.db.GetMovieAndReviewCandidate(a.ctx, request.Filename)
	if err != nil && (result.Outcome == "accepted" || result.Outcome == "candidate") {
		result.Outcome = "error"
	}
	if err == nil && movie != nil {
		if result.Outcome == "accepted" && movie.TmdbID <= 0 {
			result.Outcome = "unresolved"
		}
		if result.Outcome == "accepted" {
			if a.aiClient != nil {
				a.processTranslationQueue(ctx, []string{request.Filename}, a.aiClient, map[string]localizationIdentity{request.Filename: {movie.TmdbID, movie.MediaType}})
			}
			if updated, err := a.db.GetMovieByFilename(a.ctx, request.Filename); err == nil && updated != nil {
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
		if movie.TmdbID == 0 && hint.Valid() {
			result.Candidate = &tmdb.TMDBCandidate{TMDBID: hint.TMDBID, MediaType: tmdb.MediaType(hint.MediaType),
				Title: hint.Title, Year: hint.Year}
		}
		movie.FileLabel = utils.DisplayFileLabel(movie.Filename)
		movie.FilePath = a.cfg.ResolveMediaPath(movie.Filename)
		result.Movie = movie
	}
	return result
}

func (a *App) fixManualRecognition(ctx context.Context, filename, mediaType string) (IndividualFixResult, error) {
	before, storedHint, err := a.db.GetMovieAndReviewCandidate(ctx, filename)
	if err != nil {
		return IndividualFixResult{}, err
	}
	if before == nil {
		return IndividualFixResult{}, fmt.Errorf("catalog entry missing")
	}
	stage, cancel := ai.WithStageBudget(ctx, ai.RecognitionTimeout)
	defer cancel()
	path := a.cfg.ResolveMediaPath(filename)
	parsed := tmdb.ParseFilename(path)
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
		return IndividualFixResult{}, err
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
				return IndividualFixResult{}, err
			}
			reason = rejection
			if verified.TmdbID > 0 {
				movie = verified
			}
			if proposed.Valid() && !storedHint.Valid() {
				candidate = proposed
			}
		case err != nil:
			return IndividualFixResult{}, err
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
		hints := make(map[string]storage.ReviewCandidate)
		if movie.TmdbID == 0 {
			hints[filename] = candidate
		}
		saved, err := a.commitRecognitionBatch(stage, []storage.Movie{movie}, "manual_ai", map[string]bool{filename: true}, hints)
		if err != nil {
			return IndividualFixResult{}, err
		}
		if len(saved) == 0 {
			return IndividualFixResult{Outcome: "changed"}, nil
		}
	}
	noteAIRecognition(stage, filename, movie, reason, nil)
	return IndividualFixResult{Outcome: outcome}, nil
}
