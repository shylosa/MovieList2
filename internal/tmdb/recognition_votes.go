package tmdb

import (
	"cmp"
	"context"
	"log/slog"

	"movielist-app/internal/utils"
)

const minDominantVoteCount = 100
const minVoteCountRatio = 10.0

// mergeVote folds a newly observed vote_count into the per-operation candidate
// pool. Details are the priority source once they arrive; a missing, null or
// invalid Search value never erases a known value, and a known Search value
// refreshes an earlier known Search value for the same typed ID.
func (p *recognitionCandidate) mergeVote(v voteCount, source string, ctx context.Context) {
	if v.state != "known" {
		if p.voteSource == "" {
			p.votes, p.voteSource = v, source
		}
		return
	}
	if source == "details" {
		if p.voteSource == "search" && p.votes.state == "known" && materialVoteConflict(p.votes.n, v.n) {
			logVoteConflict(ctx, p.key, "search", p.votes.n, "details", v.n)
		}
		p.votes, p.voteSource = v, "details"
		return
	}
	if p.voteSource == "details" && p.votes.state == "known" {
		if materialVoteConflict(p.votes.n, v.n) {
			logVoteConflict(ctx, p.key, "details", p.votes.n, "search", v.n)
		}
		return
	}
	p.votes, p.voteSource = v, "search"
}

// materialVoteConflict reports whether two known vote counts disagree enough
// to be worth a diagnostic line (a doubling or a large absolute gap).
func materialVoteConflict(a, b int) bool {
	if a == b {
		return false
	}
	lo, hi := min(a, b), max(a, b)
	return hi-lo >= lo || hi-lo > 100
}

func (v voteCount) knownValue() *int {
	if v.state == "known" {
		return &v.n
	}
	return nil
}

func logVoteConflict(ctx context.Context, key recognitionID, firstSource string, first int, secondSource string, second int) {
	utils.LoggerWithTrace(ctx).Debug("recognition_vote_count_conflict", "tmdb_id", key.id, "media_type", key.kind,
		"first_source", firstSource, "first_vote_count", first, "second_source", secondSource, "second_vote_count", second)
}

// compareVotesDesc orders known vote counts before unknown ones and higher
// counts first inside a comparable group. Missing, null and invalid states
// never outrank a known value, including a known zero.
func compareVotesDesc(a, b voteCount) int {
	switch {
	case a.state == "known" && b.state == "known":
		return cmp.Compare(b.n, a.n)
	case a.state == "known":
		return -1
	case b.state == "known":
		return 1
	default:
		return 0
	}
}

// voteDominates reports whether a known leader vote count statistically
// dominates a competitor whose vote count is known. Integer comparison also
// covers a factual zero competitor.
func voteDominates(leader, competitor voteCount) bool {
	return leader.state == "known" && competitor.state == "known" &&
		leader.n >= minDominantVoteCount && leader.n/int(minVoteCountRatio) >= competitor.n
}

// unverifiedVoteDecision applies the acceptance criteria to Search evidence
// relative to the independently verified leader.
func (r *fileRecognition) unverifiedVoteDecision(leader, other *recognitionCandidate) string {
	year := r.yearClass(other.key.kind, other.searchYear)
	switch {
	case leader.key.kind != MediaTypeMovie || other.key.kind != leader.key.kind || !r.hasIndependentMovieEvidence(leader):
		return "unverified_competitor"
	case other.direct.class > r.independentAIProof(leader).class || year < r.movieYear(leader):
		return "stronger_independent_competitor"
	case year > yearUnknown:
		return "unverified_competitor"
	case other.votes.state != "known":
		return "unknown_competitor_votes"
	case !voteDominates(leader.votes, other.votes):
		return "unresolved_equivalent_competitor"
	default:
		return "unverified_competitor_dominated"
	}
}

func (r *fileRecognition) voteTiebreaker(finalists []*recognitionCandidate) (*recognitionCandidate, string) {
	var leader *recognitionCandidate
	for _, p := range finalists {
		switch {
		case p.movie == nil || p.year == 0 || p.year != finalists[0].year || r.movieYear(p) > yearUnknown:
			return nil, "insufficient_equivalent_movie_details"
		case p.runtime > 0 && p.runtime < 60:
			return nil, "flpr_short_competitor"
		case r.independentAIProof(p).class != titleExact:
			return nil, "insufficient_equivalent_independent_title"
		case p.votes.state != "known":
			return nil, "unknown_vote_count"
		}
		if leader == nil || p.votes.n > leader.votes.n {
			leader = p
		}
	}
	if leader.runtime < 60 {
		return nil, "insufficient_leader_verification"
	}
	if leader.votes.n < minDominantVoteCount {
		return nil, "insufficient_vote_count"
	}
	for _, p := range finalists {
		if p != leader && !voteDominates(leader.votes, p.votes) {
			return nil, "insufficient_vote_ratio"
		}
	}
	return leader, "dominant_vote_count"
}

// dominantVotesForReview picks a statistically dominant finalist among
// competing exact candidates of different years (when newest() would otherwise
// pick a low-vote recent namesake). Callers keep NeedsReview=true.
func (r *fileRecognition) dominantVotesForReview(finalists []*recognitionCandidate) *recognitionCandidate {
	if len(finalists) < 2 {
		return nil
	}
	kind := finalists[0].key.kind
	var leader *recognitionCandidate
	for _, p := range finalists {
		if p.key.kind != kind || p.votes.state != "known" {
			return nil
		}
		if leader == nil || p.votes.n > leader.votes.n {
			leader = p
		}
	}
	if leader == nil || (kind == MediaTypeMovie && leader.runtime > 0 && leader.runtime < 60) {
		return nil
	}
	for _, p := range finalists {
		if p != leader && !voteDominates(leader.votes, p.votes) {
			return nil
		}
	}
	return leader
}

func (r *fileRecognition) logUnverifiedCompetitor(leader, other *recognitionCandidate, reason string, outsideHypothesisBudget bool) {
	utils.LoggerWithTrace(other.ctx).Debug("recognition_candidate_unverified",
		"reason_code", reason, "tmdb_id", other.key.id, "media_type", other.key.kind,
		"candidate", other.key.String(), "competitor", leader.key.String(),
		"verified", false, "outside_hypothesis_budget", outsideHypothesisBudget,
		"used", r.slots, "search_year", other.searchYear, "year_class", r.yearClass(other.key.kind, other.searchYear),
		"title_evidence", other.direct.source, "title_class", titleClasses[other.direct.class],
		"vote_count", other.votes.knownValue(), "vote_count_state", cmp.Or(other.votes.state, "missing"),
		"vote_source", cmp.Or(other.voteSource, "none"), "winner_tmdb_id", leader.key.id,
		"winner_vote_count", leader.votes.knownValue())
}

func (r *fileRecognition) logVoteDecision(finalists []*recognitionCandidate, decision recognitionDecision, unverified []*recognitionCandidate, reason string) {
	logger := utils.LoggerWithTrace(r.ctx)
	if !logger.Enabled(r.ctx, slog.LevelDebug) {
		return
	}
	type evidence struct {
		Identity   string   `json:"identity"`
		Verified   bool     `json:"verified"`
		Title      string   `json:"title_evidence"`
		TitleClass string   `json:"title_class"`
		Year       int      `json:"year"`
		YearClass  int      `json:"year_class"`
		Runtime    int      `json:"runtime"`
		Votes      *int     `json:"vote_count"`
		VoteState  string   `json:"vote_count_state"`
		VoteSource string   `json:"vote_source"`
		Ratio      *float64 `json:"leading_vote_count_ratio"`
	}
	largest := 0
	for _, p := range finalists {
		largest = max(largest, p.votes.n)
	}
	rows := make([]evidence, 0, len(finalists))
	for _, p := range finalists {
		proof, votes := r.independentAIProof(p), p.votes
		row := evidence{Identity: p.key.String(), Verified: p.verified(), Title: proof.source, TitleClass: titleClasses[proof.class],
			Year: p.year, YearClass: r.movieYear(p), Runtime: p.runtime,
			VoteState: cmp.Or(votes.state, "missing"), VoteSource: cmp.Or(p.voteSource, "none")}
		if votes.state == "known" {
			row.Votes = &votes.n
			if votes.n > 0 {
				ratio := float64(largest) / float64(votes.n)
				row.Ratio = &ratio
			}
		}
		rows = append(rows, row)
	}
	type outside struct {
		Identity   string `json:"identity"`
		Verified   bool   `json:"verified"`
		Title      string `json:"title_evidence"`
		TitleClass string `json:"title_class"`
		Year       int    `json:"search_year"`
		YearClass  int    `json:"year_class"`
		Votes      *int   `json:"vote_count"`
		VoteState  string `json:"vote_count_state"`
		VoteSource string `json:"vote_source"`
	}
	outsideRows := make([]outside, 0, len(unverified))
	for _, p := range unverified {
		outsideRows = append(outsideRows, outside{Identity: p.key.String(), Title: p.direct.source,
			TitleClass: titleClasses[p.direct.class], Year: p.searchYear, YearClass: r.yearClass(p.key.kind, p.searchYear),
			Votes: p.votes.knownValue(), VoteState: cmp.Or(p.votes.state, "missing"), VoteSource: cmp.Or(p.voteSource, "none")})
	}
	dominant, selected, outcome, review := "", "", "unresolved", "ambiguous_exact"
	if decision.winner != nil {
		selected, outcome, review = decision.winner.key.String(), "selected", decision.review
		if decision.statistical {
			dominant = selected
		}
	}
	logger.Debug("recognition_statistical_tiebreaker", "criterion", "vote_count", "candidates", rows,
		"unverified_candidates", outsideRows,
		"minimum_votes", minDominantVoteCount, "minimum_ratio", minVoteCountRatio, "reason_code", reason,
		"dominant_candidate", dominant, "candidate", selected, "outcome", outcome,
		"needs_review", review != "", "review_reason", review)
}
