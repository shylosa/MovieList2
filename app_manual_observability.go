package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"movielist-app/internal/storage"
	"movielist-app/internal/utils"
)

type manualCorrection struct {
	ctx              context.Context
	started          time.Time
	kind             string
	persistence      string
	before           *storage.Movie
	beforeCandidate  storage.ReviewCandidate
	selected         *storage.Movie
	after            *storage.Movie
	candidateConfirm bool
	guardExisting    bool
	confirmation     *storage.CandidateConfirmation
}

func (m *manualCorrection) save(db *storage.DB, movie storage.Movie) error {
	m.selected = &movie
	var err error
	if m.guardExisting {
		err = db.SaveManualMovie(m.ctx, *m.before, m.beforeCandidate, movie, storage.ReviewCandidate{})
	} else if movie.TmdbID == 0 {
		// Only a completed verification that writes an unresolved row reaches here.
		_, err = db.SaveUnconfirmedRecognition(m.ctx, []storage.Movie{movie}, nil,
			map[string]storage.ReviewCandidate{movie.Filename: {}})
	} else if m.candidateConfirm {
		m.confirmation, err = db.SaveCandidateConfirmation(m.ctx, movie)
	} else {
		err = db.SaveMoviesBatch(m.ctx, []storage.Movie{movie})
	}
	if err != nil {
		m.persistence = "failed"
		if errors.Is(err, storage.ErrMovieChanged) {
			m.persistence = "guard_skipped"
			return err
		}
		return err
	}
	m.persistence = "committed"
	// The merge upsert can preserve existing fields. Report the observed
	// catalog state separately from the identity submitted for the write.
	m.after, _ = db.GetMovieByFilename(m.ctx, movie.Filename)
	return nil
}

func (m *manualCorrection) finish(err error) {
	outcome, level := "success", slog.LevelInfo
	switch {
	case m.ctx.Err() != nil && m.persistence != "committed":
		outcome = "cancelled"
	case m.guardExisting && manualTitleRejection(err) != "":
		outcome = "no_write"
	case err != nil:
		outcome, level = "error", slog.LevelError
	case m.persistence == "":
		outcome = "no_write"
	}
	persistence := m.persistence
	if persistence == "" {
		persistence = "not_attempted"
	}
	if m.kind == "" {
		identity := m.selected
		if identity == nil {
			identity = m.after
		}
		switch {
		case identity == nil || m.before == nil:
			m.kind = "unknown"
		case sameMovieIdentity(m.before, *identity):
			m.kind = "confirm_identity"
		case m.before.TmdbID > 0 && identity.TmdbID > 0:
			m.kind = "replace_identity"
		case identity.TmdbID > 0:
			m.kind = "assign_identity"
		default:
			m.kind = "unresolved_update"
		}
	}
	fields := []any{"correction_kind", m.kind, "persistence", persistence, "outcome", outcome,
		"duration_ms", time.Since(m.started).Milliseconds()}
	if m.before != nil {
		fields = append(fields, "old_tmdb_id", m.before.TmdbID, "old_media_type", m.before.MediaType,
			"old_needs_review", m.before.NeedsReview)
	}
	if m.selected != nil {
		fields = append(fields, "submitted_tmdb_id", m.selected.TmdbID, "submitted_media_type", m.selected.MediaType)
	}
	if m.after != nil {
		fields = append(fields, "new_tmdb_id", m.after.TmdbID, "new_media_type", m.after.MediaType,
			"new_needs_review", m.after.NeedsReview)
	}
	utils.LoggerWithTrace(m.ctx).Log(m.ctx, level, "manual_correction_completed", fields...)
}
