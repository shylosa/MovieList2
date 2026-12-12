package storage

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"movielist-app/internal/config"
)

// CandidateConfirmation identifies one committed selection while its background
// work is active. A new confirmation or a change of poster origin retires it.
type CandidateConfirmation struct {
	filename, mediaType, posterURL, localPath string
	tmdbID                                    int
}

func (db *DB) SaveCandidateConfirmation(ctx context.Context, movie Movie) (*CandidateConfirmation, error) {
	confirmation := &CandidateConfirmation{filename: movie.Filename}
	_, err := db.saveMoviesBatch(ctx, []Movie{movie}, confirmation, nil, nil, nil)
	return confirmation, err
}

func (db *DB) CandidateConfirmationCurrent(confirmation *CandidateConfirmation) bool {
	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	return db.confirmations[confirmation.filename] == confirmation
}

func (db *DB) FinishCandidateConfirmation(confirmation *CandidateConfirmation) {
	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	db.activeConfirmations--
	filename := confirmation.filename
	if db.confirmations[filename] == confirmation {
		delete(db.confirmations, filename)
	}
}

func candidatePosterOrigin(movie Movie) CandidateConfirmation {
	return CandidateConfirmation{
		filename: movie.Filename, tmdbID: movie.TmdbID, mediaType: movie.MediaType,
		posterURL: movie.PosterURL, localPath: movie.LocalPosterPath,
	}
}

// PublishCandidatePoster uses a file unique to this download, so rollback cannot
// remove another record's poster. The caller owns cleanup of the staged file.
func (db *DB) PublishCandidatePoster(ctx context.Context, cfg *config.Config, confirmation *CandidateConfirmation, staged string) (bool, error) {
	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if db.confirmations[confirmation.filename] != confirmation {
		return false, nil
	}
	name := strings.TrimSuffix(filepath.Base(staged), ".tmp") + ".jpg"
	path := filepath.Join(cfg.PostersDir, name)
	// Never replace an existing final file, even if the random suffix is reused.
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		if err == nil {
			err = os.ErrExist
		}
		return false, err
	}
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := os.Rename(staged, path); err != nil {
		return false, err
	}
	ref := cfg.PosterReference(path)
	result, err := tx.ExecContext(ctx,
		"UPDATE movies SET local_poster_path = ? WHERE filename = ? AND tmdb_id = ? AND media_type = ? AND poster_url = ? AND local_poster_path = ?",
		ref, confirmation.filename, confirmation.tmdbID, confirmation.mediaType, confirmation.posterURL, confirmation.localPath)
	if err == nil {
		var count int64
		count, err = result.RowsAffected()
		if count == 1 && err == nil {
			if err := tx.Commit(); err != nil {
				// If the outcome of Commit is uncertain, cleanup reconciles
				// the file against SQLite during the next successful scan.
				return false, err
			}
			confirmation.localPath = ref
			return true, nil
		}
	}
	_ = os.Remove(path)
	return false, err
}

func (db *DB) SaveCandidateLocalization(ctx context.Context, confirmation *CandidateConfirmation, writes []LocalizationWrite) ([]bool, error) {
	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	if db.confirmations[confirmation.filename] != confirmation {
		return make([]bool, len(writes)), nil
	}
	return db.SaveLocalizationBatch(ctx, writes)
}

// DeleteMovieWithPoster orders the explicit deletion against poster publication.
func (db *DB) DeleteMovieWithPoster(ctx context.Context, cfg *config.Config, filename string) (*Movie, error) {
	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	movie, _ := db.GetMovieByFilename(ctx, filename)
	if err := db.deleteMovieByFilename(ctx, filename); err != nil {
		return nil, err
	}
	if movie != nil {
		if path := cfg.ResolvePosterPath(movie.LocalPosterPath); path != "" {
			if protected, err := db.protectedPosterPaths(ctx, cfg); err == nil && !protected[cleanPosterKey(path)] {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					slog.Warn("movie_poster_remove_failed", slog.Any("error", err))
				}
			}
		}
	}
	return movie, nil
}
