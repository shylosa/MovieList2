package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

type recognitionLogKey struct{}

type recognitionLog struct {
	mu    sync.Mutex
	units map[string]*recognitionUnit
}

type recognitionUnit struct {
	ctx         context.Context
	id          string
	started     time.Time
	finished    time.Time
	counts      utils.RequestCounts
	parsed      tmdb.ParsedFile
	lookup      *tmdb.FileRecognition
	selected    storage.Movie
	saved       *storage.Movie
	outcome     string
	persistence string
	aiReason    string
	aiStarted   bool
	reason      string
}

func startRecognitionLog(ctx context.Context) (context.Context, *recognitionLog) {
	log := &recognitionLog{units: make(map[string]*recognitionUnit)}
	return context.WithValue(ctx, recognitionLogKey{}, log), log
}

func startRecognitionUnit(ctx context.Context, filename string) *recognitionUnit {
	u := &recognitionUnit{id: utils.NewLogID(), started: time.Now(), persistence: "not_attempted"}
	u.ctx = utils.LogScope(ctx, &u.counts, "recognition_id", u.id, "file_key", utils.FileKey(filename))
	if log, ok := ctx.Value(recognitionLogKey{}).(*recognitionLog); ok {
		log.mu.Lock()
		log.units[filename] = u
		log.mu.Unlock()
	}
	return u
}

func recognitionUnitFor(ctx context.Context, filename string) *recognitionUnit {
	if log, ok := ctx.Value(recognitionLogKey{}).(*recognitionLog); ok {
		log.mu.Lock()
		defer log.mu.Unlock()
		return log.units[filename]
	}
	return nil
}

func recognitionContext(ctx context.Context, filename string) context.Context {
	if unit := recognitionUnitFor(ctx, filename); unit != nil {
		return unit.ctx
	}
	return ctx
}

func budgetedRecognitionContext(ctx context.Context, filename, phase string) context.Context {
	unit := recognitionUnitFor(ctx, filename)
	return utils.LogScope(ctx, &unit.counts, "recognition_id", unit.id, "file_key", utils.FileKey(filename), "recognition_phase", phase)
}

func (log *recognitionLog) finish(ctx context.Context) {
	for _, u := range log.units {
		u.finish(ctx)
	}
}

func (u *recognitionUnit) finish(ctx context.Context) {
	outcome := u.outcome
	switch {
	case u.persistence == "failed":
		outcome = "storage_error"
	case u.persistence == "cancelled" || (u.persistence != "committed" && ctx.Err() != nil):
		outcome = "cancelled"
	case u.persistence == "guard_skipped" && (outcome == "tmdb_accepted" || outcome == "ai_accepted"):
		outcome, u.reason = "incomplete", "catalog_changed"
	case outcome == "":
		outcome = "incomplete"
	}
	level := slog.LevelInfo
	if outcome == "storage_error" {
		level = slog.LevelError
	} else if outcome == "api_error" || outcome == "incomplete" {
		level = slog.LevelWarn
	}
	finished := u.finished
	if finished.IsZero() {
		finished = time.Now()
	}
	fields := []any{
		"duration_ms", finished.Sub(u.started).Milliseconds(), "outcome", outcome, "recognition_outcome", u.outcome,
		"parsed_title", u.parsed.CleanTitle, "parsed_year", u.parsed.Year,
		"parsed_media_type", u.parsed.MediaType, "parsed_imdb_id", u.parsed.IMDBID,
		"tmdb_id", u.selected.TmdbID, "media_type", u.selected.MediaType,
		"recognition_source", u.selected.RecognitionSource,
		"needs_review", u.selected.NeedsReview, "review_reason", u.selected.ReviewReason,
		"reason_code", u.reason, "ai_queued", u.aiReason != "", "ai_attempted", u.aiStarted,
		"ai_reason", u.aiReason, "persistence", u.persistence, "requests", u.counts.Snapshot(),
	}
	if u.saved != nil {
		fields = append(fields, "saved_tmdb_id", u.saved.TmdbID, "saved_media_type", u.saved.MediaType,
			"saved_needs_review", u.saved.NeedsReview, "saved_review_reason", u.saved.ReviewReason)
	}
	if outcome == "incomplete" {
		switch u.reason {
		case "provider_timeout", "batch_deadline", "stage_deadline", "deadline_exceeded":
			utils.CountRequest(u.ctx, "recognition.ai_deadline")
		}
	}
	utils.CountRequest(u.ctx, "recognition.completed")
	utils.CountRequest(u.ctx, "recognition."+outcome)
	utils.CountRequest(u.ctx, "persistence."+u.persistence)
	if u.aiReason != "" {
		utils.CountRequest(u.ctx, "recognition.ai_queued")
	}
	if u.saved != nil && u.saved.NeedsReview {
		utils.CountRequest(u.ctx, "recognition.saved_needs_review")
	}
	utils.LoggerWithTrace(u.ctx).Log(u.ctx, level, "recognition_completed", fields...)
}

func noteRecognitionPersistence(ctx context.Context, movies []storage.Movie, err error) {
	for _, movie := range movies {
		if unit := recognitionUnitFor(ctx, movie.Filename); unit != nil {
			unit.finished = time.Now()
			switch {
			case err == nil:
				unit.persistence = "committed"
			case ctx.Err() != nil || errors.Is(err, context.Canceled):
				unit.persistence = "cancelled"
			default:
				unit.persistence = "failed"
			}
		}
	}
}

func noteAIRecognition(ctx context.Context, filename string, movie storage.Movie, reason string, err error) {
	if unit := recognitionUnitFor(ctx, filename); unit != nil {
		unit.reason = reason
		switch {
		case err != nil:
			unit.outcome = "api_error"
		case movie.TmdbID > 0:
			unit.selected, unit.outcome = movie, "ai_accepted"
		default:
			unit.outcome = "unresolved"
		}
	}
}
