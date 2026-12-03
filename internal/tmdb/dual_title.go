package tmdb

import (
	"path/filepath"
	"strings"
	"unicode"

	"movielist-app/internal/utils"
)

// A technical release can have two full titles separated by punctuation
// normalized away by go-ptn. Require a single script boundary between them.
func bilingualReleaseTitles(title, filename string) (string, string) {
	if !hasReleaseEvidence(filepath.Base(filename)) {
		return "", ""
	}
	var split int
	var fromLatin, toLatin bool
	words := strings.Fields(title)
	for i, word := range words {
		latin, cyrillic := hasLatin(word), utils.HasCyrillic(word)
		if latin == cyrillic {
			if strings.ContainsFunc(word, unicode.IsLetter) {
				return "", ""
			}
			continue
		}
		if i == 0 {
			fromLatin, toLatin = latin, latin
		}
		if latin != toLatin {
			if split != 0 || i == 0 {
				return "", ""
			}
			split, toLatin = i, latin
		}
	}
	if split < 2 || len(words)-split < 2 || fromLatin == toLatin {
		return "", ""
	}
	return strings.Trim(strings.Join(words[:split], " "), "-_ ."), strings.Trim(strings.Join(words[split:], " "), "-_ .")
}

func (r *fileRecognition) recognizeDualTitle(first, second string) (recognitionDecision, error) {
	r.dualTitle = true
	for _, query := range []titleQuery{{first, "basename_localized_part"}, {second, "basename_original_part"}} {
		if err := r.search(r.kind, query, r.targetYear); err != nil {
			return recognitionDecision{}, err
		}
	}
	if err := r.verifyCandidates(titleExact, recognitionCandidateLimit, false); err != nil {
		return recognitionDecision{}, err
	}
	// Exact matches for opposite title parts on different plausible IDs
	// require an explicit decision before identity can be written.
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
				return recognitionDecision{unresolved: "conflicting_release_titles"}, nil
			}
		}
	}
	decision := r.choose()
	p := decision.winner
	if p == nil {
		return decision, nil
	}
	for _, query := range []string{first, second} {
		if !r.exactCandidateTitle(p, query) {
			return recognitionDecision{}, nil
		}
	}
	return decision, nil
}

func (r *fileRecognition) exactCandidateTitle(p *recognitionCandidate, query string) bool {
	for _, name := range r.candidateTitles(p) {
		if matchTitle(query, name.title).class == titleExact {
			return true
		}
	}
	return false
}
