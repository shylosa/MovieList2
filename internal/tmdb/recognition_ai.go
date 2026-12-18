package tmdb

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"movielist-app/internal/utils"
)

type RecognitionOption struct {
	Identity  string   `json:"identity"`
	Display   string   `json:"display_title"`
	Original  string   `json:"original_title,omitempty"`
	Year      int      `json:"year,omitempty"`
	Runtime   int      `json:"runtime,omitempty"`
	Titles    []string `json:"aliases_and_translations,omitempty"`
	Source    string   `json:"evidence_source"`
	Verified  bool     `json:"typed_details_verified"`
	Reason    string   `json:"reason"`
	VoteCount *int     `json:"vote_count,omitempty"`
}

type RecognitionEvidence struct {
	Reason             string              `json:"ai_reason,omitempty"`
	OriginalFile       string              `json:"original_file"`
	CleanTitle         string              `json:"parsed_title"`
	ParentDir          string              `json:"parent_folder,omitempty"`
	TransliteratedHint string              `json:"transliterated_hint,omitempty"`
	Year               int                 `json:"parsed_year,omitempty"`
	YearRole           string              `json:"year_role"`
	MediaType          string              `json:"media_type_hint"`
	StrictTV           bool                `json:"strict_tv"`
	IMDBID             string              `json:"imdb_id,omitempty"`
	Candidates         []RecognitionOption `json:"candidates"`
}

func (r *fileRecognition) Evidence() RecognitionEvidence {
	parent, _ := r.parentTitle()
	e := RecognitionEvidence{
		OriginalFile: filepath.Base(r.filename), CleanTitle: r.parsed.CleanTitle,
		ParentDir: parent, TransliteratedHint: TransliterationHintFromPath(r.filename),
		Year: r.parsed.Year, YearRole: r.yearRole, MediaType: string(r.kind), StrictTV: r.parsed.StrictTV,
		IMDBID: r.parsed.IMDBID, Candidates: make([]RecognitionOption, 0, recognitionCandidateLimit),
	}
	for _, p := range r.reviewOptions() {
		if len(e.Candidates) == recognitionCandidateLimit {
			break
		}
		option := RecognitionOption{
			Identity: p.key.String(), Display: p.display, Year: p.searchYear,
			Runtime: p.runtime, Verified: p.verified(), Source: p.direct.source, Reason: "insufficient_filename_evidence",
		}
		if p.verified() {
			option.Year, option.Source = p.year, p.proof.source
		}
		if p.proof.class >= titleTransliterated || p.direct.class >= titleStrong {
			option.Reason = "unsettled_typed_match"
		}
		var aliases []observedTitle
		for _, t := range r.candidateTitles(p) {
			switch t.source {
			case "details_display":
				option.Display = cmp.Or(t.title, option.Display)
			case "search_original", "details_original":
				option.Original = cmp.Or(t.title, option.Original)
			case "alias", "translation":
				aliases = append(aliases, t)
			}
		}
		slices.SortStableFunc(aliases, func(a, b observedTitle) int {
			return cmp.Compare(r.prove(p, []observedTitle{b}, true).class, r.prove(p, []observedTitle{a}, true).class)
		})
		for _, t := range aliases {
			if len(option.Titles) == 3 {
				break
			}
			if t.title != option.Display && t.title != option.Original && !slices.Contains(option.Titles, t.title) {
				option.Titles = append(option.Titles, t.title)
			}
		}
		if option.Source == "" {
			option.Source = "typed_search"
			if p.verified() {
				option.Source = "typed_details"
			}
		}
		if p.votes.state == "known" {
			votes := p.votes.n
			option.VoteCount = &votes
		}
		e.Candidates = append(e.Candidates, option)
	}
	return e
}

func (id recognitionID) String() string { return fmt.Sprintf("%s:%d", id.kind, id.id) }

func (r *fileRecognition) reviewOptions() []*recognitionCandidate {
	var options []*recognitionCandidate
	for _, p := range r.order {
		year := p.searchYear
		if p.verified() {
			year = p.year
		}
		if !p.rootUnavailable && p.eligible && p.country != countryBlocked &&
			(!r.parsed.StrictTV || p.key.kind == MediaTypeTV) &&
			r.yearClass(p.key.kind, year) != yearIncompatible {
			options = append(options, p)
		}
	}
	slices.SortStableFunc(options, func(a, b *recognitionCandidate) int {
		return cmp.Or(cmp.Compare(max(b.proof.class, b.direct.class), max(a.proof.class, a.direct.class)),
			cmp.Compare(r.yearClass(a.key.kind, cmp.Or(a.year, a.searchYear)), r.yearClass(b.key.kind, cmp.Or(b.year, b.searchYear))),
			cmp.Compare(a.country, b.country),
			compareVotesDesc(a.votes, b.votes))
	})
	return options
}

func (r *fileRecognition) ReviewHint() TMDBCandidate {
	options := r.reviewOptions()
	if len(options) == 0 {
		utils.LoggerWithTrace(r.ctx).Debug("recognition_b1_decision", "reason_code", "no_eligible_candidate")
		return TMDBCandidate{}
	}
	if !r.plausibleHint(options[0]) {
		utils.LoggerWithTrace(r.ctx).Debug("recognition_b1_decision", "reason_code", "insufficient_candidate_evidence",
			"candidate", options[0].key.String())
		return TMDBCandidate{}
	}
	if len(options) > 1 && max(options[0].proof.class, options[0].direct.class) ==
		max(options[1].proof.class, options[1].direct.class) {
		utils.LoggerWithTrace(r.ctx).Debug("recognition_b1_decision", "reason_code", "equivalent_candidates",
			"candidate", options[0].key.String(), "competitor", options[1].key.String())
		return TMDBCandidate{}
	}
	p := options[0]
	utils.LoggerWithTrace(r.ctx).Debug("recognition_b1_decision", "reason_code", "formed", "candidate", p.key.String())
	return hintFor(p)
}

func (r *fileRecognition) plausibleHint(p *recognitionCandidate) bool {
	return p.verified() && (max(p.proof.class, p.direct.class) >= titlePartial ||
		p.key.kind == r.kind && r.movieYear(p) <= yearAdjacent)
}

func hintFor(p *recognitionCandidate) TMDBCandidate {
	if !p.verified() {
		return TMDBCandidate{}
	}
	title := p.display
	if p.movie != nil {
		title = coalesce(detailsTitle(p.movie.Title), detailsTitle(p.movie.OriginalTitle), title)
	} else if p.tv != nil {
		title = coalesce(detailsTitle(p.tv.Name), detailsTitle(p.tv.OriginalName), title)
	}
	return TMDBCandidate{TMDBID: p.key.id, MediaType: p.key.kind, Title: title, Year: p.year}
}

// VerifyHypothesis uses typed Details as the independent title source. Search
// rows retrieved using the AI title can discover IDs but cannot prove the file.
func (r *fileRecognition) VerifyHypothesis(ctx context.Context, selection, title string, year int) (*MovieInfo, TMDBCandidate, string, error) {
	if err := ctx.Err(); err != nil {
		logRecoverySkipped(ctx, "ai_hypothesis", "cancelled")
		return nil, TMDBCandidate{}, "verification_cancelled", err
	}
	r.ctx = ctx
	logger := utils.LoggerWithTrace(ctx)
	priorSearch := make(map[*recognitionCandidate]int, len(r.order))
	for _, p := range r.order {
		priorSearch[p] = len(p.observed)
	}

	base := cleanReleaseTitle(r.parsed.CleanTitle, filepath.Base(r.filename))
	if normalizeForCompare(base) != "" && !r.parsed.UseParentTitle {
		r.addQuery(titleQuery{base, "basename"})
		r.addCleanedBaseQuery(base, CleanRecoveryTitle(base))
		if a, b := bilingualReleaseTitles(base, filepath.Base(r.filename)); a != "" {
			r.addQuery(titleQuery{a, "basename"})
			r.addQuery(titleQuery{b, "basename"})
		}
	}
	if parent, _ := r.parentTitle(); parent != "" && (len(r.queries) == 0 || r.parsed.UseParentTitle) {
		r.addQuery(titleQuery{parent, "folder"})
	}
	attempted := make(map[recognitionID]bool)
	if selection != "" {
		logRecoverySkipped(ctx, "ai_hypothesis", "ai_select")
		for _, candidate := range r.order {
			if candidate.key.String() == selection {
				return r.verifyProposals(ctx, []*recognitionCandidate{candidate}, nil, attempted, selection, title, year, nil)
			}
		}
		return nil, TMDBCandidate{}, "candidate_not_found", nil
	}

	kinds := []MediaType{r.kind}
	if !r.parsed.StrictTV && r.parsed.ExplicitType == "" && !(r.kind == MediaTypeMovie && r.parsed.SingleVideoFile) {
		other := MediaTypeTV
		if r.kind == MediaTypeTV {
			other = MediaTypeMovie
		}
		kinds = append(kinds, other)
	}
	var hint TMDBCandidate
	reason := "tmdb_no_match"
	ordinaryKeys := make(map[searchKey]bool)
	recoveryBlocked := ""
	metadataFailed := false
	for _, kind := range kinds {
		if kind != r.kind {
			logger.Info("ai_tmdb_typed_fallback", "media_type", kind, "reason_code", "primary_no_plausible_candidate")
		}
		keys, yearSource := r.hypothesisKeys(title, kind, year)
		hadCandidates := false
		var unresolvedPage []*recognitionCandidate
		for _, key := range keys {
			ordinaryKeys[key.index()] = true
			page, err := r.searchHypothesis(key, yearSource)
			if err != nil {
				logRecoverySkipped(ctx, "ai_hypothesis", aiRecoveryFailure(ctx))
				return nil, TMDBCandidate{}, "ai_search_failed", err
			}
			for _, p := range r.order {
				p.direct = r.prove(p, p.observed[:priorSearch[p]], false)
			}
			combined := slices.Concat(unresolvedPage, page)
			proposed, outside, overflow, compatibleCount := r.rankHypothesis(key, combined, title, attempted)
			hadCandidates = hadCandidates || len(proposed) > 0 || overflow || len(outside) > 0
			var info *MovieInfo
			var candidateHint TMDBCandidate
			result := "tmdb_no_match"
			switch {
			case overflow || len(proposed) == 0 && len(outside) > 0:
				result = "ambiguous_tmdb_hypothesis"
				recoveryBlocked = result
				// Keep competitors from the filtered page when the fallback
				// ranks an overlapping or narrower page.
				unresolvedPage = combined
			case len(proposed) > 0:
				if len(outside) > 0 {
					unresolvedPage = combined
				}
				info, candidateHint, result, err = r.verifyProposalsWithCompatibility(ctx, proposed, outside, attempted, "", title, year, &metadataFailed, compatibleCount)
				if err != nil {
					logRecoverySkipped(ctx, "ai_hypothesis", aiRecoveryFailure(ctx))
					return info, candidateHint, result, err
				}
			}
			if result == "candidate_not_found" || result == "multiple_verified_hypotheses" {
				recoveryBlocked = result
			}
			if key.year > 0 {
				fallback := "search_without_year"
				if info != nil {
					fallback = "verified_with_year"
				}
				logger.Debug("ai_tmdb_year_decision", "media_type", kind, "query_year", key.year,
					"reason_code", fallback, "verification_result", result)
			}
			if info != nil || result == AutomaticCountryRejection {
				logRecoverySkipped(ctx, "ai_hypothesis", cmp.Or(result, "ai_propose_accepted"))
				return info, candidateHint, result, nil
			}
			if result != "tmdb_no_match" && result != "verification_budget_exhausted" || reason == "tmdb_no_match" {
				reason = result
			}
			if candidateHint.TMDBID > 0 {
				if hint.TMDBID > 0 && (hint.TMDBID != candidateHint.TMDBID || hint.MediaType != candidateHint.MediaType) {
					logRecoverySkipped(ctx, "ai_hypothesis", "multiple_verified_hypotheses")
					return nil, TMDBCandidate{}, "multiple_verified_hypotheses", nil
				}
				hint = candidateHint
			}
		}
		if hadCandidates {
			break
		}
	}
	if reason != "filename_title_unverified" {
		hint = TMDBCandidate{}
	}
	if len(attempted) >= recognitionCandidateLimit {
		recoveryBlocked = "details_budget_exhausted"
	}
	if metadataFailed {
		recoveryBlocked = "title_metadata_failed"
	}
	if recoveryBlocked != "" {
		logRecoverySkipped(ctx, "ai_hypothesis", recoveryBlocked)
		return nil, hint, reason, nil
	}
	return r.recoverHypothesis(title, year, attempted, ordinaryKeys, priorSearch, hint, reason)
}

func (r *fileRecognition) verifyProposals(ctx context.Context, proposed, outside []*recognitionCandidate, attempted map[recognitionID]bool, selection, title string, year int, metadataFailed *bool) (*MovieInfo, TMDBCandidate, string, error) {
	return r.verifyProposalsWithCompatibility(ctx, proposed, outside, attempted, selection, title, year, metadataFailed, 0)
}

func (r *fileRecognition) verifyProposalsWithCompatibility(ctx context.Context, proposed, outside []*recognitionCandidate, attempted map[recognitionID]bool, selection, title string, year int, metadataFailed *bool, compatibleCount int) (*MovieInfo, TMDBCandidate, string, error) {
	logger := utils.LoggerWithTrace(ctx)
	allowed := make(map[recognitionID]bool)
	lastRejection := ""
	for _, p := range proposed {
		p.ctx = utils.LogScope(ctx, nil, "details_identity", p.key.String())
		reused := p.verified()
		if !reused {
			attempted[p.key] = true
			utils.LoggerWithTrace(p.ctx).Debug("ai_verification_details_started", "candidate", p.key.String(),
				"details_order", len(attempted))
			if err := r.verify(p, "alternative_titles,translations"); err != nil {
				if errors.Is(err, ErrNotFound) {
					lastRejection = "candidate_not_found"
					utils.LoggerWithTrace(p.ctx).Info("ai_verification_candidate", "reason_codes", []string{lastRejection})
					continue
				}
				return nil, TMDBCandidate{}, "typed_details_failed", err
			}
		} else {
			utils.LoggerWithTrace(p.ctx).Info("ai_typed_details_reused")
		}
		hypothesisMatches := func() bool {
			return title == "" || slices.ContainsFunc(r.candidateTitles(p)[len(p.observed):], func(t observedTitle) bool {
				return matchTitle(title, t.title).class >= titleStrong
			})
		}
		var reasons []string
		if r.parsed.StrictTV && p.key.kind != MediaTypeTV || r.parsed.ExplicitType != "" && p.key.kind != r.parsed.ExplicitType {
			reasons = append(reasons, "strict_media_type_mismatch")
		}
		if p.country == countryBlocked {
			reasons = append(reasons, AutomaticCountryRejection)
		}
		if r.movieYear(p) == yearIncompatible {
			reasons = append(reasons, "filename_year_mismatch")
		}
		if year > 0 && p.key.kind == MediaTypeMovie && p.year > 0 && abs(year-p.year) > 2 {
			utils.LoggerWithTrace(p.ctx).Info("ai_tmdb_year_conflict", "ai_year", year, "candidate_year", p.year,
				"reason_code", "ai_year_hint_conflicts_with_details")
		}
		if len(reasons) == 0 {
			p.proof = r.independentAIProof(p)
			if p.proof.class < titleTransliterated || !hypothesisMatches() {
				if err := r.ensureTitleEvidence(p, r.independentAIProof); err != nil {
					if fatal := searchCancellation(ctx, err); fatal != nil {
						return nil, TMDBCandidate{}, "title_metadata_failed", fatal
					}
					if metadataFailed != nil {
						*metadataFailed = true
					}
					utils.LoggerWithTrace(p.ctx).Debug("ai_title_metadata_unavailable", "reason_code", "title_metadata_failed")
				}
			}
			if !hypothesisMatches() {
				// The AI title is only a discovery hypothesis. When the typed
				// candidate carries sufficient independent filename evidence,
				// a partial AI title must not reject it; the AI title alone
				// never confirms identity either.
				if p.proof.class >= titleTransliterated || r.strongIndependentMovieProof(p) {
					utils.LoggerWithTrace(p.ctx).Debug("ai_hypothesis_title_mismatch", "candidate", p.key.String(),
						"reason_code", "hypothesis_title_partial_independent_evidence",
						"hypothesis_title", utils.DiagnosticText(title), "title_evidence", p.proof.source,
						"title_class", titleClasses[p.proof.class])
				} else {
					reasons = append(reasons, "hypothesis_title_unverified")
				}
			}
		}
		utils.LoggerWithTrace(p.ctx).Debug("ai_verification_candidate", "candidate", p.key.String(),
			"reason_codes", reasons, "year", r.parsed.Year, "year_role", r.yearRole, "candidate_year", p.year,
			"movie_year_class", r.movieYear(p), "runtime", p.runtime, "country_priority", p.country,
			"alias_state", p.aliases.state, "translation_state", p.translations.state,
			"vote_count_state", cmp.Or(p.votes.state, "missing"), "vote_source", cmp.Or(p.voteSource, "none"),
			"prior_search_title_evidence", p.direct.source, "prior_search_title_class", titleClasses[p.direct.class])
		if len(reasons) > 0 {
			lastRejection = reasons[0]
			continue
		}
		allowed[p.key] = true
	}
	if len(allowed) == 0 {
		if len(proposed) > 1 {
			lastRejection = "all_hypothesis_candidates_rejected"
		}
		return nil, TMDBCandidate{}, lastRejection, nil
	}

	// Re-evaluate every observed competitor using only pre-AI file queries.
	for _, p := range r.order {
		if p.rootUnavailable {
			continue
		}
		if p.verified() {
			p.proof = r.independentAIProof(p)
		}
	}
	decision := r.choose(outside...)
	if p := decision.winner; decision.statistical && selection != "" && p.key.String() != selection {
		logger.Debug("ai_verification_competitor", "candidate", selection, "competitor", p.key.String(),
			"reason_code", "vote_count_disagrees_with_ai_select")
		p.ctx = utils.LogScope(ctx, nil, "details_identity", p.key.String())
		info, err := r.catalog(decision)
		return info, TMDBCandidate{}, "", err
	}
	if p := decision.winner; p != nil && allowed[p.key] &&
		(p.proof.class >= titleTransliterated || r.strongIndependentMovieProof(p)) && decision.review != "ambiguous_exact" {
		info, err := r.catalog(decision)
		return info, TMDBCandidate{}, "", err
	}
	if decision.unresolved != "" {
		return nil, TMDBCandidate{}, decision.unresolved, nil
	}
	if len(allowed) == 1 {
		for _, p := range proposed {
			if !allowed[p.key] {
				continue
			}
			if selection != "" && r.plausibleAISelection(p) {
				info, err := r.catalog(recognitionDecision{winner: p, review: "ai_selected_ambiguous"})
				return info, TMDBCandidate{}, "ai_selected_ambiguous", err
			}
			for _, other := range r.reviewOptions() {
				if other != p && max(other.proof.class, other.direct.class) >= max(p.proof.class, p.direct.class) {
					logger.Debug("ai_verification_competitor", "candidate", p.key.String(), "competitor", other.key.String(),
						"reason_code", "b1_competitor_equal_or_stronger")
					return nil, TMDBCandidate{}, "b1_competitor_equal_or_stronger", nil
				}
			}
			if r.canAcceptUnverifiedProposal(p, selection, title, compatibleCount) {
				info, err := r.catalog(recognitionDecision{winner: p, review: "filename_title_unverified"})
				return info, TMDBCandidate{}, "filename_title_unverified", err
			}
			if r.plausibleHint(p) {
				return nil, hintFor(p), "filename_title_unverified", nil
			}
			return nil, TMDBCandidate{}, "insufficient_independent_evidence", nil
		}
	}
	for _, p := range proposed {
		if allowed[p.key] {
			logger.Debug("ai_verification_competitor", "competitor", p.key.String(), "reason_code", "multiple_verified_hypotheses")
		}
	}
	return nil, TMDBCandidate{}, "multiple_verified_hypotheses", nil
}

func (r *fileRecognition) hypothesisKeys(title string, kind MediaType, aiYear int) ([]searchKey, string) {
	locale := primarySearchLanguage(title)
	logger := utils.LoggerWithTrace(r.ctx)
	keys := []searchKey{{kind: kind, query: title, locale: locale}}
	year, source := 0, "none"
	if kind == MediaTypeMovie {
		switch {
		case r.targetYear > 0:
			year, source = r.targetYear, "parsed_release"
			if r.parsed.Year == 0 {
				source = "folder_release"
			}
			if aiYear > 0 && aiYear != year {
				logger.Info("ai_tmdb_year_conflict", "year", year, "ai_year", aiYear, "reason_code", "prefer_file_release_year")
			}
		case aiYear > 0:
			year, source = aiYear, "ai_hint"
		}
		if year > 0 {
			keys = append([]searchKey{{kind: kind, query: title, locale: locale, year: year}}, keys...)
		}
	}
	return keys, source
}

func (r *fileRecognition) searchHypothesis(key searchKey, yearSource string) ([]*recognitionCandidate, error) {
	logger := utils.LoggerWithTrace(r.ctx)
	page, searched := r.searched[key.index()]
	if key.year == 0 {
		yearSource = "none"
	}
	logger.Info("ai_tmdb_propose_route", "query", utils.DiagnosticText(key.query), "search_language", key.locale,
		"detected_media_type", r.kind, "media_type", key.kind, "query_year", key.year, "year_source", yearSource, "search_reused", searched)
	if !searched {
		utils.CountRequest(r.ctx, "tmdb.ai_search")
		logger.Info("ai_tmdb_search", "media_type", key.kind, "query_year", key.year)
		if err := r.readSearch(key); err != nil {
			return nil, err
		}
		page = r.searched[key.index()]
	}
	logger.Debug("ai_tmdb_search_results", "query", utils.DiagnosticText(key.query), "search_language", key.locale,
		"query_year", key.year, "media_type", key.kind, "candidate_ids", candidateIDs(page))
	return page, r.ctx.Err()
}

func (r *fileRecognition) rankHypothesis(key searchKey, page []*recognitionCandidate, title string, attempted map[recognitionID]bool) (proposed, outside []*recognitionCandidate, overflow bool, compatibleCount int) {
	type ranked struct {
		candidate   *recognitionCandidate
		file, title int
		year        int
	}
	var compatible []ranked
	seen := make(map[recognitionID]bool, len(page))
	logger := utils.LoggerWithTrace(r.ctx)
	for _, p := range page {
		if seen[p.key] || p.rootUnavailable {
			continue
		}
		seen[p.key] = true
		year := p.searchYear
		fileClass := p.direct.class
		if p.verified() {
			year = p.year
			fileClass = r.independentAIProof(p).class
		}
		yearRank := r.yearClass(key.kind, year)
		reason := ""
		switch {
		case p.country == countryBlocked:
			reason = AutomaticCountryRejection
		case yearRank == yearIncompatible:
			reason = "filename_year_mismatch"
		case key.kind == MediaTypeMovie && key.year > 0 && year > 0 && abs(year-key.year) > 2:
			reason = "search_year_mismatch"
		case attempted[p.key] && !p.verified():
			reason = "typed_details_already_attempted"
		}
		if reason != "" {
			logger.Debug("ai_verification_competitor", "competitor", p.key.String(), "reason_code", reason)
			continue
		}
		titleClass := titleNone
		for _, t := range r.candidateTitles(p) {
			titleClass = max(titleClass, matchTitle(title, t.title).class)
		}
		compatible = append(compatible, ranked{p, fileClass, titleClass, yearRank})
	}
	compareEvidence := func(a, b ranked) int {
		return cmp.Or(cmp.Compare(b.file, a.file), cmp.Compare(a.year, b.year), cmp.Compare(b.title, a.title))
	}
	slices.SortStableFunc(compatible, func(a, b ranked) int {
		if order := cmp.Or(compareEvidence(a, b), compareVotesDesc(a.candidate.votes, b.candidate.votes)); order != 0 {
			return order
		}
		if key.kind == MediaTypeMovie {
			return cmp.Compare(a.candidate.key.id, b.candidate.key.id)
		}
		return 0
	})
	if logger.Enabled(r.ctx, slog.LevelDebug) {
		rows := make([]candidatePriority, 0, len(compatible))
		for i, p := range compatible {
			row := newCandidatePriority(p.candidate, i, p.file, p.year)
			row.Hypothesis = titleClasses[p.title]
			if i > 0 {
				prev := compatible[i-1]
				switch {
				case prev.file != p.file:
					row.Priority = "title_class_priority"
				case prev.year != p.year:
					row.Priority = "year_class_priority"
				case prev.title != p.title:
					row.Priority = "hypothesis_title_priority"
				case compareVotesDesc(prev.candidate.votes, p.candidate.votes) != 0:
					row.Priority = "vote_count_priority"
				default:
					row.Priority = "equal_evidence"
				}
			}
			rows = append(rows, row)
		}
		logger.Debug("recognition_candidate_priority", "source", "ai_hypothesis",
			"pool_size", len(compatible), "details_limit", recognitionCandidateLimit-len(attempted), "candidates", rows)
	}
	hasRelevantTitle := slices.ContainsFunc(compatible, func(p ranked) bool {
		return p.title >= titleStrong || p.file >= titleStrong
	})
	remaining := recognitionCandidateLimit - len(attempted)
	for _, p := range compatible {
		reason := ""
		switch {
		case p.title < titleStrong && p.file < titleStrong && (hasRelevantTitle || len(compatible) > recognitionCandidateLimit):
			reason = "insufficient_search_title_evidence"
		case !p.candidate.verified() && remaining == 0:
			reason = "hypothesis_candidate_limit"
			if key.kind == MediaTypeMovie {
				outside = append(outside, p.candidate)
				first := compatible[0]
				// An equally plausible candidate with unknown votes cannot be
				// dismissed. Preserve the early exit when even the first
				// candidate lacks both typed verification and known votes.
				if !first.candidate.verified() && first.candidate.votes.state != "known" &&
					p.candidate.votes.state != "known" && compareEvidence(p, first) == 0 {
					overflow = true
					reason = "equivalent_candidate_outside_details_budget"
				}
			} else if len(proposed) == 0 || compareEvidence(p, compatible[0]) == 0 &&
				compareVotesDesc(p.candidate.votes, compatible[0].candidate.votes) == 0 {
				overflow = true
				reason = "equivalent_candidate_outside_details_budget"
			}
		default:
			proposed = append(proposed, p.candidate)
			if !p.candidate.verified() {
				remaining--
			}
		}
		if reason != "" {
			var votes any
			if p.candidate.votes.state == "known" {
				votes = p.candidate.votes.n
			}
			logger.Debug("ai_verification_competitor", "competitor", p.candidate.key.String(), "reason_code", reason,
				"file_title_class", titleClasses[p.file], "hypothesis_title_class", titleClasses[p.title], "year_class", p.year,
				"vote_count", votes, "vote_count_state", cmp.Or(p.candidate.votes.state, "missing"), "vote_source", cmp.Or(p.candidate.voteSource, "none"))
		}
	}
	competing := len(proposed) + len(outside)
	logger.Debug("ai_hypothesis_ranked", "media_type", key.kind, "query_year", key.year,
		"unique_candidates", len(seen), "compatible_candidates", competing, "verification_candidates", candidateIDs(proposed),
		"details_budget_remaining", remaining, "equivalent_outside_budget", overflow, "outside_budget_candidates", candidateIDs(outside))
	return proposed, outside, overflow, competing
}

// canAcceptUnverifiedProposal permits guarded NeedsReview acceptance when AI
// bridges a non-matching title gap (filename_title_unverified) without
// weakening independentAIProof for clean auto-accept.
func (r *fileRecognition) canAcceptUnverifiedProposal(p *recognitionCandidate, selection, title string, compatibleCount int) bool {
	if selection != "" || strings.TrimSpace(title) == "" || compatibleCount != 1 {
		return false
	}
	if p.country == countryBlocked || p.rootUnavailable {
		return false
	}
	if r.parsed.StrictTV && p.key.kind != MediaTypeTV || r.parsed.ExplicitType != "" && p.key.kind != r.parsed.ExplicitType {
		return false
	}
	hypothesisExact := slices.ContainsFunc(r.candidateTitles(p)[len(p.observed):], func(t observedTitle) bool {
		return matchTitle(title, t.title).class == titleExact
	})
	if !hypothesisExact {
		return false
	}
	switch p.key.kind {
	case MediaTypeMovie:
		return r.parsed.Year > 0 && !r.parsed.YearUncertain && r.targetYear > 0 &&
			r.movieYear(p) == yearExact && p.runtime >= 60
	case MediaTypeTV:
		return r.parsed.StrictTV || r.parsed.ExplicitType == MediaTypeTV
	default:
		return false
	}
}

func (r *fileRecognition) independentAIProof(p *recognitionCandidate) titleEvidence {
	return r.prove(p, r.candidateTitles(p)[len(p.observed):], true)
}

func (r *fileRecognition) plausibleAISelection(p *recognitionCandidate) bool {
	if p.proof.class < titleTransliterated || r.dualTitle ||
		p.key.kind == MediaTypeMovie && (r.movieYear(p) > yearUnknown ||
			p.proof.class == titleTransliterated && (r.movieYear(p) > yearAdjacent || p.runtime < 60)) {
		return false
	}
	equivalent, contradicted := false, false
	for _, other := range r.order {
		if other == p || other.rootUnavailable || r.parsed.StrictTV && other.key.kind != MediaTypeTV {
			continue
		}
		reason := ""
		if other.verified() && other.proof.class >= titleTransliterated && r.movieYear(other) != yearIncompatible {
			blockedVeto := other.country == countryBlocked && r.targetYear > 0 && r.authoritativeCountryBlock(other) &&
				!(r.movieYear(p) == yearExact && other.year != r.targetYear) && r.compare(other, p, false) >= 0
			switch {
			case r.featureOutranksShort(other, p) || r.compare(other, p, true) > 0 || blockedVeto:
				contradicted, reason = true, "stronger_verified_competitor"
			case other.country != countryBlocked && r.compare(other, p, true) == 0 && voteDominates(other.votes, p.votes):
				contradicted, reason = true, "dominant_verified_competitor"
			case r.compare(other, p, true) == 0 ||
				(other.country == countryBlocked && r.targetYear == 0 && !r.featureOutranksShort(p, other) && r.compare(other, p, false) >= 0):
				equivalent, reason = true, "equivalent_verified_competitor"
			}
		} else if !other.verified() && other.eligible && other.direct.class >= p.proof.class &&
			r.yearClass(other.key.kind, other.searchYear) != yearIncompatible {
			switch {
			case other.direct.class > p.proof.class:
				contradicted, reason = true, "stronger_unverified_competitor"
			case r.yearClass(other.key.kind, other.searchYear) <= r.movieYear(p) && voteDominates(other.votes, p.votes):
				contradicted, reason = true, "dominant_unverified_competitor"
			default:
				equivalent, reason = true, "equivalent_unverified_competitor"
			}
		}
		if reason != "" {
			utils.LoggerWithTrace(r.ctx).Debug("ai_verification_competitor", "candidate", p.key.String(),
				"competitor", other.key.String(), "reason_code", reason)
		}
	}
	return equivalent && !contradicted
}

// LookupManualCandidate resolves an explicit hint without catalog enrichment.
func (c *Client) LookupManualCandidate(ctx context.Context, imdb string, kind MediaType, id int) (TMDBCandidate, error) {
	r := &fileRecognition{client: c, ctx: ctx, parsed: ParsedFile{IMDBID: imdb}}
	p := &recognitionCandidate{key: recognitionID{kind, id}, ctx: ctx}
	if imdb != "" {
		var err error
		p, err = r.findIMDb()
		if err != nil || p == nil {
			return TMDBCandidate{}, err
		}
	}
	if err := r.verify(p, ""); err != nil {
		return TMDBCandidate{}, err
	}
	return hintFor(p), nil
}
