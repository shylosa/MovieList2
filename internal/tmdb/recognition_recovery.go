package tmdb

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"movielist-app/internal/utils"
)

const recoverySearchLimit = 4

var recoveryReleaseTag = regexp.MustCompile(`(?i)\b(?:mkv|mp4|avi|mov|HDTVRip|HDTV|WEB-DLRip|WEB-DL|WEBRip|HDRip|BDRip|BluRay|DVDRip|GeneralFilm|1080p|720p|2160p|x26[45]|h26[45]|HEVC)\b`)
var recoveryOCRYearTail = regexp.MustCompile(`(?i)\s+(?:[12]o\d{2}|[12]\d[o]\d|[12]\d\d[o])(?:\s+[a-z])?$`)

func CleanRecoveryTitle(title string) string {
	title = strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(title)
	title = recoveryReleaseTag.ReplaceAllString(title, " ")
	return strings.Join(strings.Fields(recoveryOCRYearTail.ReplaceAllString(title, "")), " ")
}

func (r *fileRecognition) recoverTitle(primary recognitionDecision) (decision recognitionDecision, err error) {
	filename := filepath.Base(r.filename)
	base := CleanRecoveryTitle(cleanReleaseTitle(r.parsed.CleanTitle, filename))
	forms := manualReverseSpellings(base)
	if len(forms) == 0 || r.parsed.IMDBID != "" || slices.ContainsFunc(r.order, func(p *recognitionCandidate) bool {
		// Alternate spelling cannot resolve a collision of compatible exact titles.
		return p.proof.class >= titleExact && r.movieYear(p) <= yearUnknown
	}) {
		return primary, nil
	}
	legacy, _, _ := transliterationVariantsForFile(r.parsed, r.filename)
	widen := r.kind == MediaTypeMovie && (r.targetYear > 0 && reYear.MatchString(cleanString(filename)) ||
		r.parsed.YearUncertain && recoveryOCRYearTail.MatchString(cleanString(r.parsed.CleanTitle)))
	if !widen && len(legacy) == 0 {
		return primary, nil
	}
	// Preserve the release-aware spelling when the filename has technical tails.
	if len(legacy) != 0 && !slices.Contains(forms, legacy[0]) && len(forms) == 1 {
		forms = append([]string{legacy[0]}, forms...)
	}
	// Try a bounded English spelling correction before converting an English title.
	if len(forms) == 2 && !utils.HasCyrillic(forms[1]) {
		forms[0], forms[1] = forms[1], forms[0]
	}
	logger := utils.LoggerWithTrace(r.ctx)
	reason := "clean_miss"
	if len(r.order) > 0 {
		reason = "insufficient_primary_evidence"
	}
	logger.Debug("recognition_recovery_started", "reason_code", reason, "media_type", r.kind, "search_limit", recoverySearchLimit)
	decision = primary
	used := 0
	stop := "insufficient_evidence"
	defer func() {
		if err != nil {
			stop = "search_or_details_error"
			if r.ctx.Err() != nil {
				stop = "cancelled"
			}
		}
		logger.Debug("recognition_recovery_completed", "reason_code", stop, "search_used", used)
	}()
	// Give each spelling its first locale before spending requests on fallbacks.
	for localeIndex := range 3 {
		for _, form := range forms {
			languages := manualSearchLanguages(form)
			if localeIndex >= len(languages) || used >= recoverySearchLimit {
				continue
			}
			source := "reverse_transliteration"
			if !utils.HasCyrillic(form) {
				source = "plural_normalization"
			}
			key := searchKey{kind: r.kind, query: form, locale: languages[localeIndex]}
			r.addQuery(titleQuery{form, source})
			_, reused := r.searched[key.index()]
			if !reused {
				used++
			}
			if err = r.readSearch(key); err != nil {
				return decision, err
			}
			logger.Debug("recognition_recovery_search", "query", utils.DiagnosticText(form),
				"source", source, "search_language", key.locale, "media_type", key.kind, "query_year", key.year,
				"search_reused", reused, "candidate_ids", candidateIDs(r.searched[key.index()]), "search_used", used)
			if err = r.verifyCandidates(titleTransliterated, recognitionCandidateLimit, false); err != nil {
				return decision, err
			}
			decision = r.choose()
			if decision.unresolved != "" || decision.winner != nil && decision.review == "" {
				stop = decision.unresolved
				if decision.winner != nil {
					stop = "accepted"
				}
				return decision, nil
			}
		}
	}
	if decision.winner != nil {
		stop = decision.review
	}
	return decision, nil
}

func candidateIDs(candidates []*recognitionCandidate) []string {
	ids := make([]string, 0, len(candidates))
	for _, p := range candidates {
		ids = append(ids, p.key.String())
	}
	return ids
}
