package tmdb

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"movielist-app/internal/utils"
)

type RecognitionOption struct {
	Identity string   `json:"identity"`
	Display  string   `json:"display_title"`
	Original string   `json:"original_title,omitempty"`
	Year     int      `json:"year,omitempty"`
	Runtime  int      `json:"runtime,omitempty"`
	Titles   []string `json:"aliases_and_translations,omitempty"`
	Source   string   `json:"evidence_source"`
	Verified bool     `json:"typed_details_verified"`
	Reason   string   `json:"reason"`
}

type RecognitionEvidence struct {
	Reason             string              `json:"-"`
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
		if p.eligible && p.country != countryBlocked &&
			(!r.parsed.StrictTV || p.key.kind == MediaTypeTV) &&
			r.yearClass(p.key.kind, year) != yearIncompatible {
			options = append(options, p)
		}
	}
	slices.SortStableFunc(options, func(a, b *recognitionCandidate) int {
		return cmp.Or(cmp.Compare(max(b.proof.class, b.direct.class), max(a.proof.class, a.direct.class)),
			cmp.Compare(r.yearClass(a.key.kind, cmp.Or(a.year, a.searchYear)), r.yearClass(b.key.kind, cmp.Or(b.year, b.searchYear))))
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
		if a, b := bilingualReleaseTitles(base, filepath.Base(r.filename)); a != "" {
			r.addQuery(titleQuery{a, "basename"})
			r.addQuery(titleQuery{b, "basename"})
		}
	}
	if parent, _ := r.parentTitle(); parent != "" && (len(r.queries) == 0 || r.parsed.UseParentTitle) {
		r.addQuery(titleQuery{parent, "folder"})
	}
	var proposed []*recognitionCandidate
	if selection != "" {
		for _, candidate := range r.order {
			if candidate.key.String() == selection {
				proposed = append(proposed, candidate)
				break
			}
		}
	} else {
		var err error
		if proposed, err = r.searchHypothesis(title, r.kind, year); err != nil {
			return nil, TMDBCandidate{}, "ai_search_failed", err
		}
		if len(proposed) == 0 && !r.parsed.StrictTV && r.parsed.ExplicitType == "" {
			other := MediaTypeTV
			if r.kind == MediaTypeTV {
				other = MediaTypeMovie
			}
			logger.Info("ai_tmdb_typed_fallback", "media_type", other, "reason_code", "primary_no_plausible_candidate")
			if proposed, err = r.searchHypothesis(title, other, year); err != nil {
				return nil, TMDBCandidate{}, "ai_search_failed", err
			}
		}
	}
	for _, p := range r.order {
		p.direct = r.prove(p, p.observed[:priorSearch[p]], false)
	}
	if len(proposed) == 0 {
		if selection != "" {
			return nil, TMDBCandidate{}, "candidate_not_found", nil
		}
		return nil, TMDBCandidate{}, "tmdb_no_match", nil
	}
	if len(proposed) > recognitionCandidateLimit {
		for _, p := range proposed {
			logger.Debug("ai_verification_competitor", "competitor", p.key.String(), "reason_code", "hypothesis_candidate_limit")
		}
		return nil, TMDBCandidate{}, "ambiguous_tmdb_hypothesis", nil
	}
	allowed := make(map[recognitionID]bool)
	lastRejection := ""
	for _, p := range proposed {
		p.ctx = utils.LogScope(ctx, nil, "details_identity", p.key.String())
		reused := p.verified()
		if !reused {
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
			if reused && (p.proof.class < titleTransliterated || !hypothesisMatches()) {
				if err := r.ensureTitleEvidence(p, r.independentAIProof); err != nil {
					if ctx.Err() != nil {
						return nil, TMDBCandidate{}, "title_metadata_failed", ctx.Err()
					}
					utils.LoggerWithTrace(p.ctx).Debug("ai_title_metadata_unavailable", "reason_code", "title_metadata_failed")
				}
			}
			if !hypothesisMatches() {
				reasons = append(reasons, "hypothesis_title_unverified")
			}
		}
		utils.LoggerWithTrace(p.ctx).Debug("ai_verification_candidate", "candidate", p.key.String(),
			"reason_codes", reasons, "year", r.parsed.Year, "year_role", r.yearRole, "candidate_year", p.year,
			"movie_year_class", r.movieYear(p), "runtime", p.runtime, "country_priority", p.country,
			"alias_state", p.aliases.state, "translation_state", p.translations.state,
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
		if p.verified() {
			p.proof = r.independentAIProof(p)
		}
	}
	decision := r.choose()
	if p := decision.winner; p != nil && allowed[p.key] &&
		(p.proof.class >= titleTransliterated) && decision.review != "ambiguous_exact" {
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

func (r *fileRecognition) searchHypothesis(title string, kind MediaType, aiYear int) ([]*recognitionCandidate, error) {
	locale := "en-US"
	if utils.HasCyrillic(title) && !hasLatin(title) {
		locale = "uk-UA"
	}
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
	var results, proposed []*recognitionCandidate
	for _, key := range keys {
		_, searched := r.searched[key]
		yearSource := source
		if key.year == 0 {
			yearSource = "none"
		}
		logger.Info("ai_tmdb_propose_route", "query", utils.DiagnosticText(title), "search_language", locale,
			"detected_media_type", r.kind, "media_type", kind, "query_year", key.year, "year_source", yearSource, "search_reused", searched)
		if !searched {
			utils.CountRequest(r.ctx, "tmdb.ai_search")
			logger.Info("ai_tmdb_search", "media_type", kind, "query_year", key.year)
			if err := r.readSearch(key); err != nil {
				return nil, err
			}
		}
		ids := make([]string, 0, len(r.searched[key]))
		for _, p := range r.searched[key] {
			ids = append(ids, p.key.String())
			if !slices.Contains(results, p) {
				results = append(results, p)
			}
		}
		logger.Debug("ai_tmdb_search_results", "query", utils.DiagnosticText(title), "search_language", locale,
			"query_year", key.year, "media_type", kind, "candidate_ids", ids)
	}
	for _, p := range results {
		if slices.ContainsFunc(r.candidateTitles(p), func(t observedTitle) bool {
			return matchTitle(title, t.title).class >= titleStrong
		}) {
			proposed = append(proposed, p)
		}
	}
	// A small page can have a matching alias that Search did not show.
	if len(proposed) == 0 && len(results) <= recognitionCandidateLimit {
		return results, nil
	}
	return proposed, nil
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
		if other == p || r.parsed.StrictTV && other.key.kind != MediaTypeTV {
			continue
		}
		reason := ""
		if other.verified() && other.proof.class >= titleTransliterated && r.movieYear(other) != yearIncompatible {
			switch {
			case r.featureOutranksShort(other, p) || r.compare(other, p, true) > 0 ||
				other.country == countryBlocked && r.compare(other, p, false) >= 0:
				contradicted, reason = true, "stronger_verified_competitor"
			case r.compare(other, p, true) == 0:
				equivalent, reason = true, "equivalent_verified_competitor"
			}
		} else if !other.verified() && other.eligible && other.direct.class >= p.proof.class &&
			r.yearClass(other.key.kind, other.searchYear) != yearIncompatible {
			if other.direct.class > p.proof.class {
				contradicted, reason = true, "stronger_unverified_competitor"
			} else {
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
