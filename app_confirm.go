package main

import (
	"fmt"
	"log/slog"
	"strings"

	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

// ConfirmMovieReview — швидке підтвердження поточної TMDB identity запису.
// На відміну від ConfirmTMDBCandidate, не звертається до TMDB і не запускає AI:
// лише знімає needs_review у SQLite, якщо identity (tmdb_id + media_type) у БД
// все ще збігається з тим, що побачив користувач. Метадані не перезаписуються.
func (a *App) ConfirmMovieReview(filename string, expectedTmdbID int, expectedMediaType string) (*storage.Movie, error) {
	ctx := utils.EnsureTrace(a.ctx)
	filename = strings.TrimSpace(filename)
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
	movie, err := a.db.ConfirmMovieReview(ctx, filename, expectedTmdbID, mediaType)
	if err != nil {
		return nil, err
	}
	utils.LoggerWithTrace(ctx).Info("movie_review_confirmed",
		slog.String("file", filename), slog.Int("tmdb_id", movie.TmdbID), slog.String("media_type", movie.MediaType))
	a.emitEvent(a.ctx, "movie-updated", map[string]any{"filename": filename, "tmdb_id": movie.TmdbID})
	return movie, nil
}
