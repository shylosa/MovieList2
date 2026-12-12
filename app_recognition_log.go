package main

import (
	"context"
	"log/slog"
	"time"

	"movielist-app/internal/storage"
	"movielist-app/internal/utils"
)

// saveRecognitionBatch logs committed catalog state rather than submitted values:
// the merge upsert may preserve an already verified identity over a placeholder.
func (a *App) saveRecognitionBatch(ctx context.Context, movies []storage.Movie, stage string) error {
	_, err := a.commitRecognitionBatch(ctx, movies, stage, nil, nil)
	return err
}

func (a *App) commitRecognitionBatch(ctx context.Context, movies []storage.Movie, stage string, unconfirmedOnly map[string]bool, candidates map[string]storage.ReviewCandidate) ([]storage.Movie, error) {
	if len(movies) == 0 {
		return nil, nil
	}
	if len(unconfirmedOnly) > 0 || len(candidates) > 0 {
		var err error
		submitted := movies
		movies, err = a.db.SaveUnconfirmedRecognition(ctx, movies, unconfirmedOnly, candidates)
		if err != nil {
			noteRecognitionPersistence(ctx, submitted, err)
			return nil, err
		}
		noteRecognitionPersistence(ctx, movies, nil)
		written := make(map[string]bool, len(movies))
		for _, movie := range movies {
			written[movie.Filename] = true
		}
		for _, movie := range submitted {
			if unit := recognitionUnitFor(ctx, movie.Filename); unit != nil && !written[movie.Filename] {
				unit.persistence = "guard_skipped"
				unit.saved = nil
				unit.finished = time.Now()
			}
		}
	} else {
		err := a.db.SaveMoviesBatch(ctx, movies)
		noteRecognitionPersistence(ctx, movies, err)
		if err != nil {
			return nil, err
		}
	}
	var zeroVoteRecognized []storage.Movie
	for _, movie := range movies {
		if movie.TmdbID > 0 && movie.VoteCount == 0 {
			zeroVoteRecognized = append(zeroVoteRecognized, movie)
		}
	}
	if len(zeroVoteRecognized) > 0 && ctx.Err() == nil {
		if err := a.db.MarkRatingsChecked(ctx, zeroVoteRecognized, time.Now().Unix()); err != nil && ctx.Err() == nil {
			utils.LoggerWithTrace(ctx).Warn("mark_ratings_checked_failed", slog.Any("error", err))
		}
	}
	logger := utils.LoggerWithTrace(ctx).With(slog.String("stage", stage))
	logger.Info("batch_save_success", slog.Int("count", len(movies)))
	a.logRecognitionSnapshot(ctx, movies, stage)
	return movies, nil
}

func (a *App) logRecognitionSnapshot(ctx context.Context, movies []storage.Movie, stage string) {
	logger := utils.LoggerWithTrace(ctx).With("stage", stage)
	filenames := make([]string, 0, len(movies))
	for _, movie := range movies {
		if ctx.Err() != nil {
			return // The commit succeeded; cancellation only skips diagnostics.
		}
		filenames = append(filenames, movie.Filename)
	}
	saved, err := a.db.GetMoviesByFilenames(ctx, filenames)
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("recognition_saved_snapshot_failed")
		}
		return
	}
	seen := make(map[string]bool, len(movies))
	for _, filename := range filenames {
		if ctx.Err() != nil {
			return
		}
		if seen[filename] {
			continue
		}
		seen[filename] = true
		movie, ok := saved[filename]
		if !ok {
			logger.Warn("recognition_saved_snapshot_missing", slog.String("file", filename))
			continue
		}
		if unit := recognitionUnitFor(ctx, filename); unit != nil {
			unit.saved = &movie
			unit.persistence = "committed"
		}
		utils.LoggerWithTrace(recognitionContext(ctx, filename)).With("stage", stage).Info("recognition_saved",
			slog.String("file", movie.Filename),
			slog.Int("tmdb_id", movie.TmdbID),
			slog.String("media_type", movie.MediaType),
			slog.String("recognition_source", movie.RecognitionSource),
			slog.Bool("resolved", movie.TmdbID > 0),
			slog.Bool("needs_review", movie.NeedsReview),
			slog.String("review_reason", movie.ReviewReason),
			slog.Float64("verification_score", movie.VerificationScore))
	}
}
