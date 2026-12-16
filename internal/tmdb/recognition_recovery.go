package tmdb

import (
	"context"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"movielist-app/internal/utils"
)

const recoverySearchLimit = 4

var recoveryReleaseTag = regexp.MustCompile(`(?i)\b(?:mkv|mp4|avi|mov|HDTVRip|HDTV|WEB[ ._-]DL(?:Rip)?|WEBRip|HDRip|BDRip|BluRay|DVDRip|GeneralFilm|1080p|720p|2160p|[xh][ ._-]?26[45]|HEVC|L1|L2|\d{3,4}Mb)\b`)
var recoveryOCRYearTail = regexp.MustCompile(`(?i)\s+(?:[12][oо]\d{2}|[12]\d[oо]\d|[12]\d\d[oо])(?:\s+[a-z])?$`)

func CleanRecoveryTitle(title string) string {
	title = recoveryReleaseTag.ReplaceAllString(title, " ")
	title = strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(title)
	title = strings.TrimSpace(title)
	cleaned := strings.Join(strings.Fields(recoveryOCRYearTail.ReplaceAllString(title, "")), " ")
	cleaned, _ = stripTrailingProviderMetadata(cleaned, false)
	return cleaned
}

func recoveryForms(title string, allowUnmarked bool) []string {
	forms := manualReverseSpellings(title)
	score, markers := isLikelySlavicTransliteration(title)
	if allowUnmarked || score >= transliterationMinScore || slices.Contains(markers, "ts") ||
		manualCEnding.MatchString(title) || manualSoftTM.MatchString(title) {
		return forms
	}
	return slices.DeleteFunc(forms, utils.HasCyrillic)
}

func logRecoverySkipped(ctx context.Context, origin, reason string) {
	utils.LoggerWithTrace(ctx).Debug("recognition_recovery_skipped", "source", origin, "reason_code", reason)
}

func logRecoveryForms(ctx context.Context, origin, base string, forms []string) {
	diagnostic := make([]string, 0, len(forms))
	for _, form := range forms {
		diagnostic = append(diagnostic, utils.DiagnosticText(form))
	}
	utils.LoggerWithTrace(ctx).Debug("recognition_recovery_forms", "source", origin,
		"query", utils.DiagnosticText(base), "forms", diagnostic)
}

func (r *fileRecognition) recoverTitle(primary recognitionDecision) (decision recognitionDecision, err error) {
	r.preRecoveryObserved = true
	filename := filepath.Base(r.filename)
	raw := cleanReleaseTitle(r.parsed.CleanTitle, filename)
	base := CleanRecoveryTitle(raw)
	r.addCleanedBaseQuery(raw, base)
	legacy, _, _ := transliterationVariantsForFile(r.parsed, r.filename)
	widen := r.kind == MediaTypeMovie && (r.targetYear > 0 && reYear.MatchString(cleanString(filename)) ||
		r.parsed.YearUncertain && recoveryOCRYearTail.MatchString(cleanString(r.parsed.CleanTitle)))
	forms := recoveryForms(base, widen || len(legacy) != 0)
	reason := "clean_miss"
	switch {
	case r.ctx.Err() != nil:
		logRecoverySkipped(r.ctx, "filename", "cancelled")
		return primary, r.ctx.Err()
	case r.parsed.IMDBID != "":
		reason = "explicit_imdb"
	case slices.ContainsFunc(r.order, func(p *recognitionCandidate) bool {
		return p.proof.class >= titleExact && r.movieYear(p) <= yearUnknown
	}):
		reason = "compatible_exact_title"
	case len(forms) == 0:
		reason = "no_justified_form"
	default:
		reason = ""
	}
	if reason != "" {
		logRecoveryForms(r.ctx, "filename", base, forms)
		logRecoverySkipped(r.ctx, "filename", reason)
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
	logRecoveryForms(r.ctx, "filename", base, forms)
	reason = "clean_miss"
	if len(r.order) > 0 {
		reason = "insufficient_primary_evidence"
	}
	logger.Debug("recognition_recovery_started", "source", "filename", "reason_code", reason, "media_type", r.kind, "search_limit", recoverySearchLimit)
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
		logger.Debug("recognition_recovery_completed", "source", "filename", "reason_code", stop,
			"search_used", used, "search_remaining", recoverySearchLimit-used)
	}()
	// Give each spelling its first locale before spending requests on fallbacks.
	for localeIndex := range 3 {
		for _, form := range forms {
			languages := manualSearchLanguages(form)
			if localeIndex >= len(languages) {
				continue
			}
			source := "reverse_transliteration"
			if !utils.HasCyrillic(form) {
				source = "plural_normalization"
			}
			key := searchKey{kind: r.kind, query: form, locale: languages[localeIndex]}
			_, reused := r.searched[key.index()]
			if !reused && used >= recoverySearchLimit {
				r.logRecoveryKey(key, "filename", false, used, "search_budget_exhausted")
				continue
			}
			r.addQuery(titleQuery{form, source})
			if !reused {
				used++
			}
			err = r.readSearch(key)
			r.logRecoveryKey(key, "filename", reused, used, recoverySearchOutcome(err))
			if err != nil {
				return decision, err
			}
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
	} else if used == recoverySearchLimit {
		stop = "search_budget_exhausted"
	}
	return decision, nil
}

func recoverySearchOutcome(err error) string {
	if err != nil {
		return "search_failed"
	}
	return ""
}

func (r *fileRecognition) logRecoveryKey(key searchKey, origin string, reused bool, used int, reason string) {
	utils.LoggerWithTrace(r.ctx).Debug("recognition_recovery_search", "query", utils.DiagnosticText(key.query),
		"source", origin, "search_language", key.locale, "media_type", key.kind, "query_year", key.year,
		"reason_code", reason, "search_reused", reused, "candidate_ids", candidateIDs(r.searched[key.index()]),
		"search_used", used, "search_remaining", recoverySearchLimit-used)
}

func aiRecoveryFailure(ctx context.Context) string {
	if ctx.Err() != nil {
		return "cancelled"
	}
	return "search_or_details_error"
}

func (r *fileRecognition) recoverHypothesis(title string, year int, attempted map[recognitionID]bool,
	ordinaryKeys map[searchKey]bool, priorSearch map[*recognitionCandidate]int, priorHint TMDBCandidate,
	priorReason string) (info *MovieInfo, hint TMDBCandidate, reason string, err error) {
	const origin = "ai_hypothesis"
	base := CleanRecoveryTitle(title)
	forms := recoveryForms(base, false)
	if utils.HasCyrillic(base) && normalizeForCompare(base) != "" {
		forms = []string{base}
		if folded := foldCyrillicYo(base); folded != base {
			forms = append(forms, folded)
		}
	}
	logRecoveryForms(r.ctx, origin, base, forms)
	if r.ctx.Err() != nil {
		logRecoverySkipped(r.ctx, origin, "cancelled")
		return nil, TMDBCandidate{}, "verification_cancelled", r.ctx.Err()
	}
	if len(forms) == 0 {
		logRecoverySkipped(r.ctx, origin, "no_justified_form")
		return nil, priorHint, priorReason, nil
	}
	logger := utils.LoggerWithTrace(r.ctx)
	logger.Debug("recognition_recovery_started", "source", origin, "reason_code", priorReason,
		"media_type", r.kind, "search_limit", recoverySearchLimit)
	used := 0
	stop := "insufficient_evidence"
	defer func() {
		if err != nil {
			stop = aiRecoveryFailure(r.ctx)
		}
		logger.Debug("recognition_recovery_completed", "source", origin, "reason_code", stop,
			"search_used", used, "search_remaining", recoverySearchLimit-used,
			"details_remaining", recognitionCandidateLimit-len(attempted), "verification_result", reason)
	}()

	keys, yearSource := r.hypothesisKeys(base, r.kind, year)
	hint, reason = priorHint, priorReason
	for localeIndex := range 3 {
		for _, form := range forms {
			languages := manualSearchLanguages(form)
			if localeIndex >= len(languages) {
				continue
			}
			for _, key := range keys {
				key.query, key.locale = form, languages[localeIndex]
				_, reused := r.searched[key.index()]
				if ordinaryKeys[key.index()] {
					r.logRecoveryKey(key, origin, reused, used, "already_verified_in_propose")
					continue
				}
				if !reused && used == recoverySearchLimit {
					stop = "search_budget_exhausted"
					r.logRecoveryKey(key, origin, false, used, stop)
					continue
				}
				if !reused {
					used++
				}
				page, searchErr := r.searchHypothesis(key, yearSource)
				r.logRecoveryKey(key, origin, reused, used, recoverySearchOutcome(searchErr))
				if searchErr != nil {
					return nil, TMDBCandidate{}, "ai_search_failed", searchErr
				}
				for _, p := range r.order {
					p.direct = r.prove(p, p.observed[:priorSearch[p]], false)
				}
				proposed, outside, overflow, _ := r.rankHypothesis(key, page, form, attempted)
				if overflow || len(proposed) == 0 && len(outside) > 0 {
					stop = "ambiguous_tmdb_hypothesis"
					return nil, TMDBCandidate{}, stop, nil
				}
				if len(proposed) == 0 {
					continue
				}
				metadataFailed := false
				result, candidateHint, verification, verifyErr := r.verifyProposals(r.ctx, proposed, outside, attempted, "", form, year, &metadataFailed)
				if verifyErr != nil || verification == AutomaticCountryRejection || verification == "candidate_not_found" {
					stop = verification
					return result, candidateHint, verification, verifyErr
				}
				if result != nil {
					stop = "accepted"
					if result.NeedsReview {
						stop = result.ReviewReason
					}
					return result, candidateHint, verification, nil
				}
				if verification == "multiple_verified_hypotheses" ||
					candidateHint.TMDBID > 0 && hint.TMDBID > 0 &&
						(hint.TMDBID != candidateHint.TMDBID || hint.MediaType != candidateHint.MediaType) {
					stop = "multiple_verified_hypotheses"
					return nil, TMDBCandidate{}, stop, nil
				}
				if candidateHint.TMDBID > 0 {
					hint, reason = candidateHint, verification
				}
				if metadataFailed {
					stop = "title_metadata_failed"
					return nil, hint, reason, nil
				}
				if len(attempted) == recognitionCandidateLimit {
					stop = "details_budget_exhausted"
					return nil, hint, reason, nil
				}
			}
		}
	}
	return nil, hint, reason, nil
}

func candidateIDs(candidates []*recognitionCandidate) []string {
	ids := make([]string, 0, len(candidates))
	for _, p := range candidates {
		ids = append(ids, p.key.String())
	}
	return ids
}
