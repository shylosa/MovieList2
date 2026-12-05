package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
)

// The identity and source text define one completed localization attempt.
// Other metadata changes do not invalidate it. No catalog fields are overwritten.
func localizationFingerprint(movie Movie) string {
	// Reopen snapshots marked complete by the old original-title rule.
	data, _ := json.Marshal([]any{2, movie.TmdbID, movie.MediaType, movie.TitleUA, movie.TitleEN, movie.Plot})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

type LocalizationWrite struct {
	Before, After Movie
	Completed     bool
}

// SaveLocalizationBatch changes only the two translated fields and completion
// marker. The same transaction checks the typed identity and exact input text.
func (db *DB) SaveLocalizationBatch(ctx context.Context, writes []LocalizationWrite) ([]bool, error) {
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	saved := make([]bool, len(writes))
	for i, write := range writes {
		before, after := write.Before, write.After
		var fingerprint sql.NullString
		if write.Completed {
			fingerprint = sql.NullString{String: localizationFingerprint(after), Valid: true}
		}
		result, err := tx.ExecContext(ctx, `UPDATE movies
			SET title_ua = ?, plot = ?, localization_fingerprint = COALESCE(?, localization_fingerprint)
			WHERE filename = ? AND tmdb_id > 0 AND tmdb_id = ? AND COALESCE(media_type, '') = ?
			AND title_ua = ? AND title_en = ? AND plot = ?`,
			after.TitleUA, after.Plot, fingerprint, before.Filename, before.TmdbID, before.MediaType,
			before.TitleUA, before.TitleEN, before.Plot)
		if err != nil {
			return nil, err
		}
		matched, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		saved[i] = matched == 1
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return saved, nil
}

// MarkLocalizationCompleted records only a still-current, verified snapshot.
// A concurrent edit must remain eligible for a fresh attempt.
func (db *DB) MarkLocalizationCompleted(ctx context.Context, movie Movie) error {
	if movie.TmdbID <= 0 {
		return nil
	}
	_, err := db.db.ExecContext(ctx, `UPDATE movies SET localization_fingerprint = ?
		WHERE filename = ? AND tmdb_id = ? AND media_type = ?
		AND title_ua = ? AND title_en = ? AND plot = ?`,
		localizationFingerprint(movie), movie.Filename, movie.TmdbID, movie.MediaType,
		movie.TitleUA, movie.TitleEN, movie.Plot)
	return err
}
