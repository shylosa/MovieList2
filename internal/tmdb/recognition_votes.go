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
		return
	}
	if source == "details" {
		if p.voteSource == "search" && p.votes.state == "known" && materialVoteConflict(p.votes.n, v.n) {
			logVoteConflict(ctx, p.key, "search", p.votes.n, "details", v.n)
		}
		p.votes, p.voteSource = v, "details"
		return
	}
	if p.voteSource == "details" {
		if p.votes.state == "known" && materialVoteConflict(p.votes.n, v.n) {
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
	return hi >= 2*lo || hi-lo > 100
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

// unverifiedExactCompetitors lists compatible unverified candidates whose
// Search titles already give an exact filename match. Their vote_count, when
// the Search response supplied one, participates in the statistical decision
// without spending a Details request.
func (r *fileRecognition) unverifiedExactCompetitors(kind MediaType) []*recognitionCandidate {
	var out []*recognitionCandidate
	for _, p := range r.order {
		if p.verified() || !p.eligible || p.key.kind != kind {
			continue
		}
		if r.yearClass(p.key.kind, p.searchYear) <= yearUnknown && r.prove(p, p.observed, false).class == titleExact {
			out = append(out, p)
		}
	}
	return out
}

// dominatesUnverified reports whether a typed-verified leader statistically
// dominates an unverified exact competitor from Search data alone, so the
// competitor's Details are not required to settle the decision. The leader
// itself must already carry independent typed verification.
func (r *fileRecognition) dominatesUnverified(leader, other *recognitionCandidate) bool {
	if leader.key.kind != MediaTypeMovie || other.key.kind != leader.key.kind || !leader.verified() {
		return false
	}
	if !r.hasIndependentMovieEvidence(leader) {
		return false
	}
	if other.direct.class > max(leader.proof.class, leader.direct.class) {
		return false // stronger independent evidence stays a real competitor
	}
	if r.yearClass(other.key.kind, other.searchYear) > yearUnknown {
		return false
	}
	return voteDominates(leader.votes, other.votes)
}

func (r *fileRecognition) voteTiebreaker(finalists []*recognitionCandidate, reviewCompetitor bool) *recognitionCandidate {
	first := finalists[0]
	var leader *recognitionCandidate
	reason := "dominant_vote_count"
	unverified := r.unverifiedExactCompetitors(first.key.kind)
	for _, p := range finalists {
		proof := r.independentAIProof(p)
		switch {
		case reviewCompetitor:
			reason = "unverified_competitor_weaker"
		case p.movie == nil || p.year == 0 || p.year != first.year || r.movieYear(p) > yearUnknown:
			reason = "insufficient_equivalent_movie_details"
		case p.runtime > 0 && p.runtime < 60:
			// A confirmed short runtime is an FLPR conflict. An unknown
			// runtime (0) is not evidence of a short film and does not by
			// itself destroy the statistical choice.
			reason = "flpr_short_competitor"
		case proof.class != titleExact:
			// The semantic strength of the independent exact evidence decides;
			// how the exact string was obtained (original title, confirmed
			// alias or translation) does not make candidates incompatible.
			reason = "insufficient_equivalent_independent_title"
		case p.votes.state != "known":
			reason = "unknown_vote_count"
		default:
			if leader == nil || p.votes.n > leader.votes.n {
				leader = p
			}
			continue
		}
		break
	}
	if reason == "dominant_vote_count" {
		switch {
		case leader == nil || leader.runtime < 60:
			// The statistical leader itself needs a confirmed feature runtime.
			reason = "insufficient_leader_verification"
		case leader.votes.n < minDominantVoteCount:
			reason = "insufficient_vote_count"
		default:
			for _, p := range finalists {
				if p != leader && !voteDominates(leader.votes, p.votes) {
					reason = "insufficient_vote_ratio"
					break
				}
			}
			if reason == "dominant_vote_count" {
				leaderProof := r.independentAIProof(leader)
				for _, u := range unverified {
					direct := r.prove(u, u.observed, false)
					switch {
					case direct.class > leaderProof.class:
						reason = "stronger_independent_competitor"
					case u.votes.state != "known":
						reason = "unknown_competitor_votes"
					case !voteDominates(leader.votes, u.votes):
						reason = "unresolved_equivalent_competitor"
					default:
						// Known Search votes show the unverified competitor is
						// statistically negligible; its Details are not needed.
						r.logVotePriority(u, leader, "vote_count_priority")
					}
					if reason != "dominant_vote_count" {
						break
					}
				}
			}
		}
	}
	if reason != "dominant_vote_count" {
		leader = nil
	}
	r.logVoteDecision(finalists, recognitionDecision{winner: leader, statistical: leader != nil}, unverified, reason)
	return leader
}

func (r *fileRecognition) logVotePriority(competitor, leader *recognitionCandidate, reason string) {
	utils.LoggerWithTrace(r.ctx).Debug("recognition_candidate_unverified", "reason_code", reason,
		"tmdb_id", competitor.key.id, "media_type", competitor.key.kind, "verified", false,
		"vote_count", competitor.votes.n, "vote_count_state", competitor.votes.state, "vote_source", competitor.voteSource,
		"leader_tmdb_id", leader.key.id, "leader_vote_count", leader.votes.n)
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
		Votes      *int   `json:"vote_count"`
		VoteState  string `json:"vote_count_state"`
		VoteSource string `json:"vote_source"`
	}
	outsideRows := make([]outside, 0, len(unverified))
	for _, p := range unverified {
		row := outside{Identity: p.key.String(), VoteState: cmp.Or(p.votes.state, "missing"), VoteSource: cmp.Or(p.voteSource, "none")}
		if p.votes.state == "known" {
			row.Votes = &p.votes.n
		}
		outsideRows = append(outsideRows, row)
	}
	dominant, selected, outcome, review := "", "", "unresolved", "ambiguous_exact"
	if decision.winner != nil {
		selected, outcome, review = decision.winner.key.String(), "selected", decision.review
		if decision.statistical {
			dominant = selected
		}
	}
	blocking := ""
	if reason != "dominant_vote_count" && len(outsideRows) > 0 {
		blocking = outsideRows[0].Identity
	}
	logger.Debug("recognition_statistical_tiebreaker", "criterion", "vote_count", "candidates", rows,
		"unverified_candidates", outsideRows,
		"minimum_votes", minDominantVoteCount, "minimum_ratio", minVoteCountRatio, "reason_code", reason,
		"dominant_candidate", dominant, "candidate", selected, "unverified_competitor", blocking, "outcome", outcome,
		"needs_review", review != "", "review_reason", review)
}
