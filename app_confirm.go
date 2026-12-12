package main

import (
	"fmt"
	"log/slog"
	"strings"
	"time"

	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

// ConfirmMovieReview — швидке підтвердження поточної TMDB identity запису.
// На відміну від ConfirmTMDBCandidate, не звертається до TMDB і не запускає AI:
// лише знімає needs_review у SQLite, якщо identity (tmdb_id + media_type) у БД
// все ще збігається з тим, що побачив користувач. Метадані не перезаписуються.
func (a *App) ConfirmMovieReview(filename string, expectedTmdbID int, expectedMediaType string) (_ *storage.Movie, resultErr error) {
	opCtx, release, err := a.beginOperation()
	if err != nil {
		return nil, err
	}
	defer release()
	filename = strings.TrimSpace(filename)
	ctx := utils.WithOperation(opCtx, "confirm_review", "file_key", utils.FileKey(filename))
	change := manualCorrection{ctx: ctx, kind: "confirm_identity", started: time.Now()}
	defer func() { change.finish(resultErr) }()
	if filename == "" || expectedTmdbID <= 0 {
		return nil, fmt.Errorf("valid filename and tmdb_id required")
	}
	mediaType := strings.ToLower(strings.TrimSpace(expectedMediaType))
	if mediaType != string(tmdb.MediaTypeMovie) && mediaType != string(tmdb.MediaTypeTV) {
		return nil, fmt.Errorf("media_type must be movie or tv")
	}
	if a.db == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	movie, changed, err := a.db.ConfirmMovieReviewWithChange(ctx, filename, expectedTmdbID, mediaType)
	if changed {
		change.persistence = "committed"
		change.before = &storage.Movie{TmdbID: expectedTmdbID, MediaType: mediaType, NeedsReview: true}
	}
	if err == nil && movie != nil {
		if !changed {
			change.persistence = "unchanged"
			change.before = &storage.Movie{TmdbID: expectedTmdbID, MediaType: mediaType, NeedsReview: false}
		}
		change.after = movie
	}
	if err != nil {
		return nil, err
	}
	a.enrichMovieDisplayFields(movie)
	utils.LoggerWithTrace(ctx).Info("movie_review_confirmed",
		slog.String("file", filename), slog.Int("tmdb_id", movie.TmdbID), slog.String("media_type", movie.MediaType))
	a.emitEvent(a.wailsContext(), "movie-updated", map[string]any{"filename": filename, "tmdb_id": movie.TmdbID})
	return movie, nil
}
