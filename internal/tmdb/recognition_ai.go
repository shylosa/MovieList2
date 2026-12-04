package tmdb

import (
	"cmp"
	"context"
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
	if len(options) == 0 || !r.plausibleHint(options[0]) ||
		(len(options) > 1 && max(options[0].proof.class, options[0].direct.class) ==
			max(options[1].proof.class, options[1].direct.class)) {
		return TMDBCandidate{}
	}
	p := options[0]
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
func (r *fileRecognition) VerifyHypothesis(ctx context.Context, selection, title string, kind MediaType, year int) (*MovieInfo, TMDBCandidate, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, TMDBCandidate{}, "", err
	}
	r.ctx = ctx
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
		if r.parsed.StrictTV && kind != MediaTypeTV {
			return nil, TMDBCandidate{}, "media_type_mismatch", nil
		}
		locale := "en-US"
		if utils.HasCyrillic(title) && !hasLatin(title) {
			locale = "uk-UA"
		}
		keys := []searchKey{{kind: kind, query: title, locale: locale}}
		if kind == MediaTypeMovie && year > 0 {
			keys = append([]searchKey{{kind: kind, query: title, locale: locale, year: year}}, keys...)
		}
		var results []*recognitionCandidate
		for _, key := range keys {
			if _, searched := r.searched[key]; !searched {
				utils.CountRequest(ctx, "tmdb.ai_search")
				utils.LoggerWithTrace(ctx).Info("ai_tmdb_search", "media_type", kind, "query_year", key.year)
				if err := r.readSearch(key); err != nil {
					return nil, TMDBCandidate{}, "", err
				}
			}
			for _, p := range r.searched[key] {
				if !slices.Contains(results, p) {
					results = append(results, p)
				}
			}
		}
		for _, p := range results {
			if slices.ContainsFunc(r.candidateTitles(p), func(t observedTitle) bool {
				return matchTitle(title, t.title).class >= titleStrong
			}) {
				proposed = append(proposed, p)
			}
		}
		// When a query matches an alias absent from Search, a small typed page
		// can still be checked against the actual aliases in Details.
		if len(proposed) == 0 && len(results) <= recognitionCandidateLimit {
			proposed = results
		}
	}
	if len(proposed) == 0 {
		return nil, r.ReviewHint(), "tmdb_no_match", nil
	}
	if len(proposed) > recognitionCandidateLimit {
		return nil, TMDBCandidate{}, "ambiguous_tmdb_hypothesis", nil
	}
	allowed := make(map[recognitionID]bool)
	for _, p := range proposed {
		if r.parsed.StrictTV && p.key.kind != MediaTypeTV {
			continue
		}
		p.ctx = utils.LogScope(ctx, nil, "tmdb_id", p.key.id, "media_type", p.key.kind)
		if !p.verified() {
			if err := r.verify(p, "alternative_titles,translations"); err != nil {
				return nil, TMDBCandidate{}, "", err
			}
		} else {
			utils.LoggerWithTrace(p.ctx).Info("ai_typed_details_reused")
		}
		titles := r.candidateTitles(p)[len(p.observed):]
		if title != "" && !slices.ContainsFunc(titles, func(t observedTitle) bool {
			return matchTitle(title, t.title).class >= titleStrong
		}) {
			continue
		}
		if p.country == countryBlocked || r.movieYear(p) == yearIncompatible ||
			(year > 0 && p.key.kind == MediaTypeMovie && p.year > 0 && abs(year-p.year) > 2) {
			continue
		}
		allowed[p.key] = true
	}
	if len(allowed) == 0 {
		return nil, TMDBCandidate{}, "ai_tmdb_verification_failed", nil
	}

	// Re-evaluate every observed competitor using only pre-AI file queries.
	for _, p := range r.order {
		if p.verified() {
			p.proof = r.prove(p, r.candidateTitles(p)[len(p.observed):], true)
		}
	}
	decision := r.choose()
	if p := decision.winner; p != nil && allowed[p.key] &&
		(p.proof.class >= titleTransliterated) && decision.review != "ambiguous_exact" {
		info, err := r.catalog(decision)
		return info, TMDBCandidate{}, "", err
	}
	if len(allowed) == 1 {
		for _, p := range proposed {
			if !allowed[p.key] {
				continue
			}
			competing := slices.ContainsFunc(r.reviewOptions(), func(other *recognitionCandidate) bool {
				return other != p && max(other.proof.class, other.direct.class) >= max(p.proof.class, p.direct.class)
			})
			if !competing && r.plausibleHint(p) {
				return nil, hintFor(p), "filename_title_unverified", nil
			}
		}
	}
	return nil, TMDBCandidate{}, "ambiguous_filename_evidence", nil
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
