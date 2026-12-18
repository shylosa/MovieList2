package tmdb

// bilingualReleaseTitles extracts the individual Cyrillic and Latin title
// halves from a bilingual release title.
func bilingualReleaseTitles(title, _ string) (string, string) {
	return bilingualTitleParts(title)
}

func (r *fileRecognition) recognizeDualTitle(first, second string) (recognitionDecision, error) {
	r.dualTitle = true
	parts := []titleQuery{{first, "basename_localized_part"}, {second, "basename_original_part"}}
	for _, query := range parts {
		if err := r.search(r.kind, query, r.targetYear); err != nil {
			return recognitionDecision{}, err
		}
	}
	filtered := r.kind == MediaTypeMovie && r.targetYear > 0
	if err := r.verifyCandidates(titleExact, recognitionCandidateLimit, filtered); err != nil {
		return recognitionDecision{}, err
	}
	if conflict := r.dualTitleConflict(first, second); conflict.unresolved != "" {
		return conflict, nil
	}
	decision := r.choose()
	if filtered && (decision.winner == nil || decision.review != "" || decision.winner.year != r.targetYear) {
		for _, query := range parts {
			if err := r.search(r.kind, query, 0); err != nil {
				return decision, err
			}
		}
		if err := r.verifyCandidates(titleExact, recognitionCandidateLimit, false); err != nil {
			return decision, err
		}
		if conflict := r.dualTitleConflict(first, second); conflict.unresolved != "" {
			return conflict, nil
		}
		decision = r.choose()
	}
	if decision.unresolved != "" || (decision.winner != nil && decision.review == "") {
		return decision, nil
	}
	if !r.parsed.StrictTV && r.parsed.ExplicitType == "" && !r.hasVerifiedExact(r.kind) {
		other := MediaTypeTV
		if r.kind == MediaTypeTV {
			other = MediaTypeMovie
		}
		for _, query := range parts {
			if err := r.search(other, query, 0); err != nil {
				return decision, err
			}
		}
		if err := r.verifyCandidates(titleExact, recognitionCandidateLimit, false); err != nil {
			return decision, err
		}
		if conflict := r.dualTitleConflict(first, second); conflict.unresolved != "" {
			return conflict, nil
		}
		decision = r.choose()
		if decision.unresolved != "" || (decision.winner != nil && decision.winner.proof.class >= titleExact) {
			return decision, nil
		}
	}
	if key, ok := r.localeFallback(); ok && (decision.winner == nil || decision.winner.proof.class < titleExact) {
		key.locale = "ru-RU"
		key.year = 0
		if err := r.readSearch(key); err != nil {
			return decision, err
		}
	}
	if err := r.verifyCandidates(titleNone, recognitionCandidateLimit, false); err != nil {
		return decision, err
	}
	if conflict := r.dualTitleConflict(first, second); conflict.unresolved != "" {
		return conflict, nil
	}
	return r.choose(), nil
}

// Exact matches for opposite title parts on different plausible IDs
// require an explicit decision before identity can be written.
func (r *fileRecognition) dualTitleConflict(first, second string) recognitionDecision {
	var matchesFirst, matchesSecond []*recognitionCandidate
	for _, p := range r.order {
		if !p.verified() || r.movieYear(p) == yearIncompatible {
			continue
		}
		if r.exactCandidateTitle(p, first) {
			matchesFirst = append(matchesFirst, p)
		}
		if r.exactCandidateTitle(p, second) {
			matchesSecond = append(matchesSecond, p)
		}
	}
	for _, a := range matchesFirst {
		for _, b := range matchesSecond {
			if a != b {
				return recognitionDecision{unresolved: "conflicting_release_titles"}
			}
		}
	}
	return recognitionDecision{}
}

func (r *fileRecognition) exactCandidateTitle(p *recognitionCandidate, query string) bool {
	for _, name := range r.candidateTitles(p) {
		if matchTitle(query, name.title).class == titleExact {
			return true
		}
	}
	return false
}
