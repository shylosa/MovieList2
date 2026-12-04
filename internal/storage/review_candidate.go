package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"movielist-app/internal/utils"
)

// ReviewCandidate is an editor suggestion for an unresolved catalog row.
type ReviewCandidate struct {
	TMDBID    int    `json:"tmdb_id"`
	MediaType string `json:"media_type"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
}

func (c ReviewCandidate) Valid() bool {
	return c.TMDBID > 0 && (c.MediaType == "movie" || c.MediaType == "tv") &&
		strings.TrimSpace(c.Title) != "" && c.Year >= 0 && c.Year <= 9999
}

func parseReviewCandidate(raw sql.NullString) ReviewCandidate {
	var c ReviewCandidate
	if raw.Valid && json.Unmarshal([]byte(raw.String), &c) == nil && c.Valid() {
		return c
	}
	return ReviewCandidate{}
}

func (c ReviewCandidate) Log(ctx context.Context, filename, action string) {
	ctx = utils.LogScope(ctx, nil, "file_key", utils.FileKey(filename))
	utils.LoggerWithTrace(ctx).Info("review_candidate_"+action,
		"tmdb_id", c.TMDBID, "media_type", c.MediaType)
}

type reviewCandidateEvent struct {
	filename  string
	action    string
	candidate ReviewCandidate
}

// A zero candidate clears the hint after a completed recognition attempt.
// The SQL condition prevents publishing a hint over a concurrent confirmation.
func updateReviewCandidate(ctx context.Context, tx *sql.Tx, filename string, prior sql.NullString, candidate ReviewCandidate) (reviewCandidateEvent, error) {
	var raw any
	if candidate != (ReviewCandidate{}) {
		if !candidate.Valid() {
			return reviewCandidateEvent{}, fmt.Errorf("invalid review candidate")
		}
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return reviewCandidateEvent{}, err
		}
		raw = string(encoded)
	} else if !prior.Valid {
		return reviewCandidateEvent{}, nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE movies SET review_candidate = ? WHERE filename = ? AND COALESCE(tmdb_id, 0) = 0`, raw, filename)
	if err != nil {
		return reviewCandidateEvent{}, fmt.Errorf("write review candidate: %w", err)
	}
	count, err := res.RowsAffected()
	if err != nil {
		return reviewCandidateEvent{}, err
	}
	switch {
	case count == 0 && raw != nil:
		return reviewCandidateEvent{filename, "guard_skipped", candidate}, nil
	case count == 0:
		return reviewCandidateEvent{}, nil
	case raw == nil:
		return reviewCandidateEvent{filename, "cleared", parseReviewCandidate(prior)}, nil
	case prior.Valid && prior.String != raw:
		return reviewCandidateEvent{filename, "replaced", candidate}, nil
	default:
		return reviewCandidateEvent{filename, "saved", candidate}, nil
	}
}
