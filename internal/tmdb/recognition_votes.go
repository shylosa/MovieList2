package tmdb

import (
	"cmp"
	"log/slog"

	"movielist-app/internal/utils"
)

const minDominantVoteCount = 100
const minVoteCountRatio = 10.0

func (r *fileRecognition) voteTiebreaker(finalists []*recognitionCandidate, reviewCompetitor bool) *recognitionCandidate {
	first := finalists[0]
	firstProof := r.independentAIProof(first)
	var leader *recognitionCandidate
	reason := "dominant_vote_count"
	var unverified *recognitionCandidate
	for _, p := range r.order {
		if !p.verified() && p.eligible && p.key.kind == first.key.kind &&
			r.yearClass(p.key.kind, p.searchYear) <= yearUnknown && r.prove(p, p.observed, false).class == titleExact {
			unverified = p
			break
		}
	}
	for _, p := range finalists {
		proof := r.independentAIProof(p)
		switch {
		case unverified != nil:
			reason = "unverified_competitor"
		case reviewCompetitor:
			reason = "unverified_competitor_weaker"
		case p.movie == nil || p.year == 0 || p.year != first.year || r.movieYear(p) > yearUnknown || p.runtime < 60:
			reason = "insufficient_equivalent_movie_details"
		case proof.class != titleExact || proof.transformed != firstProof.transformed:
			reason = "insufficient_equivalent_independent_title"
		case p.movie.VoteCount.state != "known":
			reason = "unknown_vote_count"
		default:
			if leader == nil || p.movie.VoteCount.n > leader.movie.VoteCount.n {
				leader = p
			}
			continue
		}
		break
	}
	if reason == "dominant_vote_count" {
		switch {
		case leader.movie.VoteCount.n < minDominantVoteCount:
			reason = "insufficient_vote_count"
		default:
			for _, p := range finalists {
				if p != leader && leader.movie.VoteCount.n/int(minVoteCountRatio) < p.movie.VoteCount.n {
					reason = "insufficient_vote_ratio"
					break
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

func (r *fileRecognition) logVoteDecision(finalists []*recognitionCandidate, decision recognitionDecision, unverified *recognitionCandidate, reason string) {
	logger := utils.LoggerWithTrace(r.ctx)
	if !logger.Enabled(r.ctx, slog.LevelDebug) {
		return
	}
	type evidence struct {
		Identity   string   `json:"identity"`
		Title      string   `json:"title_evidence"`
		TitleClass string   `json:"title_class"`
		Year       int      `json:"year"`
		YearClass  int      `json:"year_class"`
		Runtime    int      `json:"runtime"`
		Votes      *int     `json:"vote_count"`
		VoteState  string   `json:"vote_count_state"`
		Ratio      *float64 `json:"leading_vote_count_ratio"`
	}
	value := func(p *recognitionCandidate) voteCount {
		if p.movie != nil {
			return p.movie.VoteCount
		}
		if p.tv != nil {
			return p.tv.VoteCount
		}
		return voteCount{}
	}
	largest := 0
	for _, p := range finalists {
		largest = max(largest, value(p).n)
	}
	rows := make([]evidence, 0, len(finalists))
	for _, p := range finalists {
		proof, votes := r.independentAIProof(p), value(p)
		row := evidence{Identity: p.key.String(), Title: proof.source, TitleClass: titleClasses[proof.class],
			Year: p.year, YearClass: r.movieYear(p), Runtime: p.runtime, VoteState: cmp.Or(votes.state, "missing")}
		if votes.state == "known" {
			row.Votes = &votes.n
			if votes.n > 0 {
				ratio := float64(largest) / float64(votes.n)
				row.Ratio = &ratio
			}
		}
		rows = append(rows, row)
	}
	dominant, selected, outsideBudget, outcome, review := "", "", "", "unresolved", "ambiguous_exact"
	if decision.winner != nil {
		selected, outcome, review = decision.winner.key.String(), "selected", decision.review
		if decision.statistical {
			dominant = selected
		}
	}
	if unverified != nil {
		outsideBudget, review = unverified.key.String(), "unverified_competitor"
	}
	logger.Debug("recognition_statistical_tiebreaker", "criterion", "vote_count", "candidates", rows,
		"minimum_votes", minDominantVoteCount, "minimum_ratio", minVoteCountRatio, "reason_code", reason,
		"dominant_candidate", dominant, "candidate", selected, "unverified_competitor", outsideBudget, "outcome", outcome,
		"needs_review", review != "", "review_reason", review)
}
