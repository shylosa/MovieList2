package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"movielist-app/internal/utils"
)

// ManualSearch holds the best unconsumed second page for one Variants operation.
type ManualSearch struct {
	QueryYear      int
	next           searchKey
	strength       int
	reliable       bool
	seen           map[searchKey]bool
	executed, rows int
}

func (s *ManualSearch) EmptyReason() string {
	switch {
	case s.rows > 0:
		return "candidates_filtered"
	case s.executed > 0:
		return "tmdb_zero_results"
	case len(s.seen) > 0:
		return "query_not_executed"
	default:
		return "query_not_formed"
	}
}

func HasReliableManualCandidate(candidates []TMDBCandidate, year int) bool {
	for _, candidate := range candidates {
		if reliableManualCandidate(candidate, year) {
			return true
		}
	}
	return false
}

func reliableManualCandidate(candidate TMDBCandidate, year int) bool {
	return candidate.Exact && (year <= 0 || candidate.Year > 0 && abs(candidate.Year-year) <= 1)
}

// SearchCandidates returns at most five deterministic lightweight candidates.
func (c *Client) SearchCandidates(ctx context.Context, title string, year int, requestedType string) ([]TMDBCandidate, error) {
	candidates, err := c.SearchManualCandidates(ctx, title, year, requestedType, nil, false)
	if err != nil {
		return nil, err
	}
	return candidates, nil
}

func (c *Client) SearchManualCandidates(ctx context.Context, title string, year int, requestedType string, manual *ManualSearch, reverse bool) ([]TMDBCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return []TMDBCandidate{}, nil
	}
	types := []MediaType{MediaTypeMovie, MediaTypeTV}
	switch strings.ToLower(strings.TrimSpace(requestedType)) {
	case "movie":
		types = types[:1]
	case "tv":
		types = types[1:]
	case "", "auto":
	default:
		return nil, fmt.Errorf("invalid media_type %q", requestedType)
	}
	norm := normalizeForCompare(title)
	if norm == "" {
		return []TMDBCandidate{}, nil
	}
	queryNorms := map[string]bool{norm: true}
	out := make([]TMDBCandidate, 0, 10)
	logger := utils.LoggerWithTrace(ctx)
	queries := []string{title}
	if reverse {
		queries = manualReverseSpellings(title)
		score, markers := isLikelySlavicTransliteration(title)
		diagnostics := make([]string, 0, len(queries))
		for _, query := range queries {
			diagnostics = append(diagnostics, utils.DiagnosticText(query))
		}
		logger.Debug("candidate_search_reverse_forms", "query", utils.DiagnosticText(title), "score", score,
			"transformations", markers, "forms", diagnostics)
		if len(queries) == 0 {
			logger.Debug("candidate_search_fallback_skipped", "reason_code", "transliteration_gate")
		}
	} else if manual == nil {
		queries = append(queries, transliterationVariants(title)...)
		if len(queries) > 1 {
			if variant := softSignTransliteration(title); variant != "" {
				queries = append(queries, variant)
			}
			if folded := foldCyrillicYo(queries[1]); folded != queries[1] && !slices.Contains(queries, folded) {
				queries = append(queries, folded)
			}
			if len(queries) == 2 {
				if altSource := reverseCSpelling(title); altSource != "" {
					if alt := strings.TrimSpace(latinToCyrillic(altSource)); alt != "" && !slices.Contains(queries, alt) {
						queries = append(queries, alt)
					}
				}
			}
		}
	}
	queryYear := 0
	if manual != nil && manual.QueryYear > 0 {
		queryYear = manual.QueryYear
	}
	stopReason := "locales_exhausted"
	var searchErr error
searchQueries:
	for _, query := range queries {
		queryNorms[normalizeForCompare(query)] = true
		foundReliable := false
		for _, language := range manualSearchLanguages(query) {
			for _, kind := range types {
				if manual != nil {
					key := (searchKey{kind: kind, query: query, locale: language, year: queryYear}).index()
					if manual.seen == nil {
						manual.seen = make(map[searchKey]bool)
					}
					if manual.seen[key] {
						logger.Debug("candidate_search_query_skipped", "reason_code", "duplicate_query",
							"query", utils.DiagnosticText(query), "lang", language, "media_type", kind)
						continue
					}
					manual.seen[key] = true
				}
				if err := ctx.Err(); err != nil {
					return out, err
				}
				searchCtx := newTypedSearch(ctx, kind, query, language, queryYear, year)
				page, err := c.readTypedPage(searchCtx, kind, query, language, queryYear, false, 1)
				if manual != nil {
					manual.executed++
					manual.rows += len(page.Results)
				}
				logger.Info("candidate_search_locale", "query", utils.DiagnosticText(query), "lang", language,
					"media_type", kind, "count", len(page.Results), "success", err == nil)
				if err != nil {
					searchErr, stopReason = err, "search_error"
					break searchQueries
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				strength := 0
				for _, row := range page.Results {
					candidate, reason := manualCandidate(kind, row, queryNorms)
					logManualRow(searchCtx, kind, row.ID, candidate, queryNorms, reason)
					if reason != "" {
						continue
					}
					foundReliable = foundReliable || reliableManualCandidate(candidate, year)
					strength = max(strength, matchTitle(query, candidate.Title).class, matchTitle(query, candidate.OriginalTitle).class)
					out = append(out, candidate)
				}
				if manual != nil && page.TotalPages > 1 && (manual.next.query == "" || strength > manual.strength) {
					manual.next, manual.strength = searchKey{kind: kind, query: query, locale: language, year: queryYear}, strength
				}
			}
			if foundReliable {
				if manual != nil {
					manual.reliable = true
				}
				if shouldContinueManualRussianLocale(query, language, year, out) {
					continue
				}
				stopReason = "exact_match"
				break searchQueries
			}
		}
	}
	unique := RankManualCandidates(out, year)
	logger.Info("candidate_search_cascade_completed", "query", utils.DiagnosticText(title), "reason", stopReason, "count", len(unique))
	return unique, searchErr
}

func manualSearchLanguages(title string) []string {
	if utils.HasCyrillic(title) {
		return []string{"uk-UA", "ru-RU", "en-US"}
	}
	return []string{"en-US"}
}

func shouldContinueManualRussianLocale(query, language string, year int, out []TMDBCandidate) bool {
	if language != "uk-UA" || year > 0 {
		return false
	}
	switch utils.LocalizationLanguage(query) {
	case utils.LanguageRussian:
		return true
	case utils.LanguageAmbiguousCyrillic:
		for _, cand := range out {
			if reliableManualCandidate(cand, year) && cand.votes.state == "known" && cand.votes.n >= minDominantVoteCount {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func logManualRow(ctx context.Context, kind MediaType, id int, candidate TMDBCandidate, queries map[string]bool, reason string) {
	source := ""
	if candidate.Exact {
		source = "search_display"
		if queries[normalizeForCompare(candidate.OriginalTitle)] {
			source = "search_original"
		}
	}
	utils.LoggerWithTrace(ctx).Debug("candidate_search_row", "tmdb_id", id, "media_type", kind, "reason_code", reason,
		"candidate_year", candidate.Year, "title_evidence", source)
}

func manualCandidate(kind MediaType, result tmdbSearchResult, queries map[string]bool) (TMDBCandidate, string) {
	if result.ID <= 0 {
		return TMDBCandidate{}, "invalid_tmdb_id"
	}
	if result.MediaType != "" && result.MediaType != string(kind) {
		return TMDBCandidate{}, "typed_search_result_mismatch"
	}
	titles, date := result.titleFields(kind)
	if coalesce(titles[0], titles[1]) == "" {
		return TMDBCandidate{}, "missing_title"
	}
	return TMDBCandidate{
		TMDBID: result.ID, Title: coalesce(titles[0], titles[1]), OriginalTitle: titles[1],
		Year: mustAtoi(extractYearFromDate(date)), MediaType: kind, Popularity: result.Popularity,
		Exact: queries[normalizeForCompare(titles[0])] || queries[normalizeForCompare(titles[1])],
		votes: result.VoteCount,
	}, ""
}

func (c *Client) SearchManualNextPage(ctx context.Context, manual *ManualSearch, year int) ([]TMDBCandidate, error) {
	key := manual.next
	manual.next = searchKey{}
	if manual.reliable || key.query == "" || ctx.Err() != nil {
		reason := "no_second_page"
		if manual.reliable {
			reason = "reliable_candidate"
		}
		if ctx.Err() != nil {
			reason = "context_done"
		}
		utils.LoggerWithTrace(ctx).Debug("candidate_search_pagination_skipped", "reason_code", reason)
		return nil, ctx.Err()
	}
	ctx = newTypedSearch(ctx, key.kind, key.query, key.locale, key.year, year)
	utils.LoggerWithTrace(ctx).Info("candidate_search_pagination", "page", 2, "media_type", key.kind)
	page, err := c.readTypedPage(ctx, key.kind, key.query, key.locale, key.year, false, 2)
	manual.executed++
	manual.rows += len(page.Results)
	if err != nil {
		return nil, err
	}
	norms := map[string]bool{normalizeForCompare(key.query): true}
	var out []TMDBCandidate
	for _, row := range page.Results {
		candidate, reason := manualCandidate(key.kind, row, norms)
		logManualRow(ctx, key.kind, row.ID, candidate, norms, reason)
		if reason == "" {
			out = append(out, candidate)
		}
	}
	return out, ctx.Err()
}

func RankManualCandidates(out []TMDBCandidate, year int) []TMDBCandidate {
	type rank struct {
		exact    bool
		distance int
	}
	group := func(candidate TMDBCandidate) rank {
		distance := 0
		if year > 0 {
			distance = abs(candidate.Year - year)
		}
		return rank{candidate.Exact, distance}
	}
	unknown := make(map[rank]bool)
	for _, candidate := range out {
		if candidate.votes.state != "known" {
			unknown[group(candidate)] = true
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Exact != b.Exact {
			return a.Exact
		}
		ady, bdy := abs(a.Year-year), abs(b.Year-year)
		if year > 0 && ady != bdy {
			return ady < bdy
		}
		if !unknown[group(a)] && a.votes.n != b.votes.n {
			return a.votes.n > b.votes.n
		}
		if a.Popularity != b.Popularity {
			return a.Popularity > b.Popularity
		}
		if a.MediaType != b.MediaType {
			return a.MediaType == MediaTypeTV
		}
		return a.TMDBID < b.TMDBID
	})
	// Keep the highest-ranked representation when the same identity appears in multiple locales.
	type candidateIdentity struct {
		mediaType MediaType
		id        int
	}
	seen := make(map[candidateIdentity]bool, 5)
	unique := out[:0]
	for _, candidate := range out {
		key := candidateIdentity{mediaType: candidate.MediaType, id: candidate.TMDBID}
		if seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, candidate)

		if len(unique) == 5 {
			break
		}
	}
	return unique
}

// tmdbSearchResult — один результат типізованого пошуку.
type tmdbSearchResult struct {
	ID               int       `json:"id"`
	MediaType        string    `json:"media_type"`
	Title            string    `json:"title"` // для movie
	Name             string    `json:"name"`  // для tv
	OriginalTitle    string    `json:"original_title"`
	OriginalName     string    `json:"original_name"`
	ReleaseDate      string    `json:"release_date"`   // для movie
	FirstAirDate     string    `json:"first_air_date"` // для tv
	Popularity       float64   `json:"popularity"`
	OriginalLanguage string    `json:"original_language"`
	VoteCount        voteCount `json:"vote_count"`
}

// tmdbSearchResponse is shared by typed /search/movie and /search/tv responses.
type tmdbSearchResponse struct {
	Results        []tmdbSearchResult `json:"results"`
	TotalResults   *int               `json:"total_results"`
	TotalPages     int                `json:"total_pages"`
	skipInvalidIDs bool
}

func (r *tmdbSearchResponse) UnmarshalJSON(data []byte) error {
	type payload tmdbSearchResponse
	var fresh payload
	if err := json.Unmarshal(data, &fresh); err != nil {
		return err
	}
	if fresh.Results == nil {
		return errors.New("missing TMDB search result list")
	}
	for _, result := range fresh.Results {
		if result.ID <= 0 && !r.skipInvalidIDs {
			return errors.New("invalid TMDB search result ID")
		}
	}
	r.Results, r.TotalPages, r.TotalResults = fresh.Results, fresh.TotalPages, fresh.TotalResults
	return nil
}

func newTypedSearch(ctx context.Context, mediaType MediaType, query, language string, queryYear, targetYear int) context.Context {
	ctx = utils.LogScope(ctx, nil, "search_attempt_id", utils.NewLogID())
	utils.CountRequest(ctx, "tmdb.logical_search")
	utils.LoggerWithTrace(ctx).Info("tmdb_search_started", "query", utils.DiagnosticText(query), "search_language", language,
		"query_year", queryYear, "target_year", targetYear, "endpoint_type", mediaType)
	return ctx
}

func (c *Client) searchTyped(ctx context.Context, mediaType MediaType, query, language string, queryYear int) ([]tmdbSearchResult, error) {
	return c.searchTypedPage(ctx, mediaType, query, language, queryYear, false)
}

func (c *Client) searchTypedAutomatic(ctx context.Context, mediaType MediaType, query, language string, queryYear int) ([]tmdbSearchResult, error) {
	return c.searchTypedPage(ctx, mediaType, query, language, queryYear, true)
}

func (c *Client) searchTypedPage(ctx context.Context, mediaType MediaType, query, language string, queryYear int, skipInvalidIDs bool) ([]tmdbSearchResult, error) {
	response, err := c.readTypedPage(ctx, mediaType, query, language, queryYear, skipInvalidIDs, 1)
	return response.Results, err
}

func (c *Client) readTypedPage(ctx context.Context, mediaType MediaType, query, language string, queryYear int, skipInvalidIDs bool, page int) (tmdbSearchResponse, error) {
	searchURL := fmt.Sprintf("%s/search/%s?api_key=%s&query=%s&language=%s",
		baseURL, mediaType, c.apiKey, url.QueryEscape(query), language)
	if queryYear > 0 {
		yearParam := "year"
		if mediaType == MediaTypeTV {
			yearParam = "first_air_date_year"
		}
		searchURL += fmt.Sprintf("&%s=%d", yearParam, queryYear)
	}

	if page > 1 {
		searchURL += fmt.Sprintf("&page=%d", page)
	}
	resp := tmdbSearchResponse{skipInvalidIDs: skipInvalidIDs}
	var err error
	if page > 1 {
		err = c.doRequestAttempt(ctx, searchURL, &resp, 1)
	} else {
		err = c.doRequestWithRetry(ctx, searchURL, &resp)
	}
	if err != nil {
		return tmdbSearchResponse{}, err
	}
	if utils.LoggerWithTrace(ctx).Enabled(ctx, slog.LevelDebug) {
		var total any
		if resp.TotalResults != nil {
			total = *resp.TotalResults
		}
		utils.LoggerWithTrace(ctx).Debug("tmdb_search_page", "query", utils.DiagnosticText(query),
			"endpoint_type", mediaType, "search_language", language, "page", page,
			"count", len(resp.Results), "total_results", total, "total_pages", resp.TotalPages)
	}
	return resp, nil
}

// scoredResult — кандидат з підрахованим балом
type scoredResult struct {
	searchCtx     context.Context
	result        tmdbSearchResult
	score         int
	identityScore int
	year          int
	matchedAlias  string
	titleEvidence string
	alternatives  []string
	ambiguous     bool
}

var (
	ErrExactTitleAmbiguous    = errors.New("знайдено кілька точних збігів TMDB. Уточніть вибір через «Варіанти»")
	ErrExactTitleYearConflict = errors.New("знайдені точні збіги не відповідають року випуску")
)

// SearchExactTitle verifies a textual hint against typed TMDB results.
func (c *Client) SearchExactTitle(ctx context.Context, title string, year int, preferredType MediaType, strictType bool, originalFilename string) (*MovieInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, nil
	}
	norm := normalizeForCompare(title)
	if norm == "" {
		return nil, nil
	}
	var best *scoredResult
	var exactCandidates []*scoredResult
	norms := map[string]bool{norm: true}
	parsed := ParseFilename(originalFilename)
	reliableYear := year > 0 && year == parsed.Year && !parsed.YearUncertain && !parsed.StrictTV
	checkedTitles := make(map[recognitionID][]observedTitle)
	exactIDs := make(map[recognitionID]bool)
	var titleLookupErr error
	var exactYearConflict bool
	types := []MediaType{MediaTypeMovie, MediaTypeTV}
	if strictType {
		if preferredType == MediaTypeTV {
			types = types[1:]
		} else {
			types = types[:1]
		}
	}
	for _, language := range manualSearchLanguages(title) {
		for _, mediaType := range types {
			searchCtx := newTypedSearch(ctx, mediaType, title, language, 0, year)
			results, err := c.searchTyped(searchCtx, mediaType, title, language, 0)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, err
			}
			for index, result := range results {
				option, reason := manualCandidate(mediaType, result, norms)
				key := recognitionID{mediaType, result.ID}
				logger := utils.LoggerWithTrace(searchCtx).With("media_type", mediaType, "tmdb_id", result.ID,
					"candidate_year", option.Year, "target_year", year, "result_index", index, "search_language", language)
				if reason != "" {
					logger.Debug("manual_exact_candidate_evaluated", "reason_code", reason)
					continue
				}
				if reliableYear && mediaType == MediaTypeMovie && option.Year > 0 && abs(year-option.Year) > 2 {
					exactYearConflict = exactYearConflict || option.Exact
					logger.Info("manual_exact_candidate_evaluated", "reason_code", "filename_year_mismatch", "year_delta", abs(year-option.Year))
					continue
				}
				if exactIDs[key] {
					continue
				}
				result.MediaType = string(mediaType)
				scoreYear := year
				if originalFilename != "" && mediaType == MediaTypeTV {
					scoreYear = 0
				}
				exact, matchedAlias, source := option.Exact, "", "search_original"
				score, resultYear, _ := manualCandidateScore(result, norm, scoreYear, preferredType)
				if exact && normalizeForCompare(option.OriginalTitle) != norm {
					matchedAlias = coalesce(result.Title, result.Name)
					source = "search_display"
				}
				if !exact && index < 3 {
					extra, checked := checkedTitles[key]
					if !checked {
						aliases, err := c.getAlternativeTitles(searchCtx, result.ID, mediaType)
						if err != nil && !errors.Is(err, ErrNotFound) {
							titleLookupErr = err
						}
						for _, alias := range aliases {
							extra = append(extra, observedTitle{alias, "alias"})
						}
						if utils.HasCyrillic(title) && !slices.ContainsFunc(extra, func(t observedTitle) bool { return normalizeForCompare(t.title) == norm }) {
							translations, err := c.loadTitleSection(searchCtx, key, "translations")
							if err != nil {
								titleLookupErr = err
							}
							for _, translated := range translations.titles {
								extra = append(extra, observedTitle{translated, "translation"})
							}
						}
						checkedTitles[key] = extra
					}
					for _, t := range extra {
						if normalizeForCompare(t.title) == norm {
							exact, matchedAlias, source = true, t.title, t.source
							score, resultYear = manualAliasScore(result, scoreYear, preferredType)
							break
						}
					}
				}
				if !exact {
					logger.Debug("manual_exact_candidate_evaluated", "reason_code", "title_not_exact")
					continue
				}
				identityScore := exactFilenameContextScore(originalFilename, result)
				logger.Debug("manual_exact_candidate_evaluated", "reason_code", "exact_title", "title_evidence", source, "base_score", score,
					"filename_context_score", identityScore, "score", score+identityScore)
				score += identityScore
				candidate := &scoredResult{searchCtx: searchCtx, result: result, score: score, identityScore: identityScore,
					year: resultYear, matchedAlias: matchedAlias, titleEvidence: source}
				exactIDs[key] = true
				exactCandidates = append(exactCandidates, candidate)
				if best == nil || compareManualExact(candidate, best, year, reliableYear) < 0 {
					best = candidate
				}
			}
		}
		if best != nil && (MediaType(best.result.MediaType) == MediaTypeTV || !reliableYear || best.year > 0 && abs(best.year-year) <= 1) {
			break
		}
	}
	// A lookup tied to a catalog file reports an incomplete verification.
	// Standalone title probes have historically treated alias enrichment as optional.
	if originalFilename != "" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if best == nil {
		if originalFilename != "" && titleLookupErr != nil {
			return nil, titleLookupErr
		}
		if exactYearConflict {
			return nil, ErrExactTitleYearConflict
		}
		return nil, nil
	}
	detailType := MediaType(best.result.MediaType)
	sort.SliceStable(exactCandidates, func(i, j int) bool {
		return compareManualExact(exactCandidates[i], exactCandidates[j], year, reliableYear) < 0
	})
	ambiguous := len(exactCandidates) > 1 && best.score-exactCandidates[1].score <= 10
	if ambiguous && reliableYear {
		ambiguous = manualExactYearClass(best, year) == manualExactYearClass(exactCandidates[1], year)
	}
	if ambiguous && originalFilename != "" {
		competitor := exactCandidates[1]
		utils.LoggerWithTrace(best.searchCtx).Info("manual_exact_candidate_rejected", "reason_code", "ambiguous_exact",
			"tmdb_id", best.result.ID, "media_type", detailType, "candidate_count", len(exactCandidates),
			"target_year", year, "reliable_year", reliableYear, "preferred_media_type", preferredType, "strict_media_type", strictType,
			"candidate_year", best.year, "year_class", manualExactYearClass(best, year), "title_evidence", best.titleEvidence,
			"base_score", best.score-best.identityScore, "filename_context_score", best.identityScore, "score", best.score,
			"competitor_tmdb_id", competitor.result.ID, "competitor_media_type", competitor.result.MediaType,
			"competitor_year", competitor.year, "competitor_year_class", manualExactYearClass(competitor, year),
			"competitor_title_evidence", competitor.titleEvidence, "competitor_base_score", competitor.score-competitor.identityScore,
			"competitor_filename_context_score", competitor.identityScore, "competitor_score", competitor.score)
		return nil, ErrExactTitleAmbiguous
	}
	utils.LoggerWithTrace(best.searchCtx).Info("manual_exact_candidate_selected", "media_type", detailType, "reason_code", "best_exact_title_score",
		slog.String("query", title), slog.Int("candidate_count", len(exactCandidates)),
		slog.Int("tmdb_id", best.result.ID), slog.String("preferred_media_type", string(preferredType)),
		slog.String("selected_media_type", string(detailType)), slog.Int("identity_score", best.identityScore),
		slog.Int("score", best.score), slog.Int("year", best.year))
	info, err := c.GetDetails(best.searchCtx, detailType, best.result.ID, originalFilename)
	if err == nil && info != nil {
		detailYear := mustAtoi(info.Year)
		if reliableYear && detailType == MediaTypeMovie && detailYear > 0 && abs(year-detailYear) > 2 {
			utils.LoggerWithTrace(best.searchCtx).Info("manual_exact_candidate_rejected", "reason_code", "details_year_mismatch",
				"tmdb_id", info.TMDBID, "target_year", year, "candidate_year", detailYear, "year_delta", abs(year-detailYear))
			return nil, ErrExactTitleYearConflict
		}
		info.VerificationScore = deterministicVerificationScore(best.score)
		if detailType != preferredType {
			info.NeedsReview, info.ReviewReason = true, "media_type_conflict"
		} else if year > 0 && (detailType == MediaTypeMovie || originalFilename == "") && best.year > 0 && abs(best.year-year) > 1 {
			info.NeedsReview, info.ReviewReason = true, "year_conflict"
		} else if reliableYear && detailType == MediaTypeMovie && detailYear > 0 && abs(detailYear-year) == 2 {
			info.NeedsReview, info.ReviewReason = true, "year_conflict"
		}
		info.SearchTitle = title
		info.MatchedAlias = best.matchedAlias
		info.AmbiguousExact = ambiguous
		if detailType == MediaTypeMovie {
			for _, other := range exactCandidates {
				if other.result.MediaType == "movie" && other.result.ID != best.result.ID &&
					(year == 0 || other.year == 0 || abs(other.year-year) <= 1) {
					info.exactMovieCompetitor = true
					break
				}
			}
		}
	}
	return info, err
}

func compareManualExact(a, b *scoredResult, year int, reliableYear bool) int {
	if reliableYear {
		if diff := manualExactYearClass(a, year) - manualExactYearClass(b, year); diff != 0 {
			return diff
		}
	}
	if a.score != b.score {
		return b.score - a.score
	}
	return a.result.ID - b.result.ID
}

func manualExactYearClass(candidate *scoredResult, year int) int {
	if year <= 0 || candidate.year == 0 || candidate.result.MediaType != string(MediaTypeMovie) {
		return yearUnknown
	}
	switch abs(candidate.year - year) {
	case 0, 1:
		return yearExact
	case 2:
		return yearReview
	default:
		return yearIncompatible
	}
}

func manualAliasScore(result tmdbSearchResult, targetYear int, preferredType MediaType) (int, int) {
	// Every exact validated title has the same base authority.
	result.Title = ""
	result.Name = ""
	result.OriginalTitle = ""
	result.OriginalName = ""
	resultYear := 0
	date := coalesce(result.ReleaseDate, result.FirstAirDate)
	if len(date) >= 4 {
		resultYear, _ = strconv.Atoi(date[:4])
	}
	score := 1000 + popularityTieBreak(result.Popularity)
	if MediaType(result.MediaType) == preferredType {
		score += 30
	}
	if targetYear > 0 && resultYear > 0 {
		if diff := abs(targetYear - resultYear); diff == 0 {
			score += 100
		} else if diff == 1 {
			score += 50
		}
	}
	return score, resultYear
}

func manualCandidateScore(result tmdbSearchResult, normTitle string, targetYear int, preferredType MediaType) (int, int, bool) {
	display := normalizeForCompare(coalesce(result.Title, result.Name))
	original := normalizeForCompare(coalesce(result.OriginalTitle, result.OriginalName))
	if normTitle == "" || (display != normTitle && original != normTitle) {
		return 0, 0, false
	}
	resultYear := 0
	date := coalesce(result.ReleaseDate, result.FirstAirDate)
	if len(date) >= 4 {
		resultYear, _ = strconv.Atoi(date[:4])
	}
	score := 1000 + popularityTieBreak(result.Popularity)
	if MediaType(result.MediaType) == preferredType {
		score += 30
	}
	if targetYear > 0 && resultYear > 0 {
		switch diff := abs(targetYear - resultYear); diff {
		case 0:
			score += 100
		case 1:
			score += 50
		}
	}
	return score, resultYear, true
}

func popularityTieBreak(popularity float64) int {
	return min(int(popularity*10), 100)
}

// exactFilenameContextScore is only a tie-breaker between already exact title
// matches. A release-folder signature can therefore disambiguate homonyms but
// can never turn a fuzzy result into an accepted exact match.
func exactFilenameContextScore(originalFilename string, result tmdbSearchResult) int {
	if strings.TrimSpace(originalFilename) == "" {
		return 0
	}
	parsed := ParseFilename(originalFilename)
	contexts := generateTitleCandidates(parsed.CleanTitle, filepath.Base(originalFilename))
	contexts = append(contexts, cleanExactContextTitle(filepath.Base(originalFilename)))
	parent := filepath.Base(filepath.Dir(originalFilename))
	if parent != "." && !genericParentDirs[strings.ToLower(strings.TrimSpace(parent))] {
		parentParsed := ParseFilename(parent)
		contexts = append(contexts, generateTitleCandidates(parentParsed.CleanTitle, parent)...)
		contexts = append(contexts, cleanExactContextTitle(parent))
	}
	display := coalesce(result.Title, result.Name)
	original := coalesce(result.OriginalTitle, result.OriginalName)
	best := 0.0
	for _, contextTitle := range contexts {
		best = max(best,
			TitleSimilarity(contextTitle, display), TitleSimilarity(contextTitle, original),
			contextTokenSimilarity(contextTitle, display), contextTokenSimilarity(contextTitle, original))
	}
	if best < 0.72 {
		return 0
	}
	return int(best * 175)
}

func contextTokenSimilarity(contextTitle, candidateTitle string) float64 {
	contextTokens := strings.Fields(normalizeForCompare(contextTitle))
	candidateTokens := strings.Fields(normalizeForCompare(candidateTitle))
	if len(contextTokens) == 0 || len(candidateTokens) == 0 {
		return 0
	}
	total := 0.0
	for _, contextToken := range contextTokens {
		best := 0.0
		for _, candidateToken := range candidateTokens {
			best = max(best, TitleSimilarity(contextToken, candidateToken))
		}
		total += best
	}
	return total / float64(len(contextTokens))
}

func cleanExactContextTitle(value string) string {
	value = StripVideoExt(filepath.Base(value))
	value = strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(value)
	value = reExactContextNoise.ReplaceAllString(value, " ")
	return strings.TrimSpace(reSpaces.ReplaceAllString(value, " "))
}

var genericParentDirs = map[string]bool{
	"movies": true, "movie": true, "series": true, "films": true, "film": true,
	"video": true, "videos": true, "media": true,
	"downloads": true, "download": true, "temp": true, "tmp": true,
	"кино": true, "кіно": true, "фільми": true, "фільм": true,
	"серіали": true, "серіал": true, "відео": true,
}

func isScanRootParent(filename, mediaRoot string) bool {
	if strings.TrimSpace(filename) == "" || strings.TrimSpace(mediaRoot) == "" {
		return false
	}

	filePath := filepath.Clean(filename)
	rootPath := filepath.Clean(mediaRoot)
	if !filepath.IsAbs(filePath) {
		filePath = filepath.Join(rootPath, filePath)
	}

	parentPath := filepath.Clean(filepath.Dir(filePath))
	rel, err := filepath.Rel(rootPath, parentPath)
	if err != nil {
		return false
	}
	return rel == "."
}

func deterministicVerificationScore(score int) float64 {
	if score <= 0 {
		return 0
	}
	if score >= ScoreThreshold {
		return 1
	}
	return float64(score) / float64(ScoreThreshold)
}

// TitleSimilarity повертає Jaro-Winkler схожість нормалізованих назв (0.0–1.0).
func TitleSimilarity(a, b string) float64 {
	best := normalizedTitleSimilarity(a, b)
	if best == 1 {
		return 1
	}
	if first, second := bilingualTitleParts(a); first != "" {
		best = max(best, normalizedTitleSimilarity(first, b), normalizedTitleSimilarity(second, b))
	}
	if first, second := bilingualTitleParts(b); first != "" {
		best = max(best, normalizedTitleSimilarity(a, first), normalizedTitleSimilarity(a, second))
	}
	return best
}

func normalizedTitleSimilarity(a, b string) float64 {
	a = canonicalizeSequelNumerals(normalizeForCompare(a))
	b = canonicalizeSequelNumerals(normalizeForCompare(b))
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1
	}
	if significantRunes(a) < 4 || significantRunes(b) < 4 {
		return 0
	}
	if matchesWithoutFranchiseGlue(a, b) {
		return 0.99
	}
	if matchesIgnoringSubtitledSequelMarker(a, b) {
		return 0.98
	}
	return runeJaroWinkler(a, b)
}

var (
	reQuality             = regexp.MustCompile(`(?i)\b(1080p|720p|2160p|4k|8k|HDRip|BDRip|WEB[ ._-]DL(?:Rip)?|WEBRip|HDTV|HDTVRip|CAMRip|TS|DVDScr|DVDRip|BluRay|HDRezka|LINE[ ._-]+Audio|\d{3,4}Mb)\b`)
	reCodec               = regexp.MustCompile(`(?i)\b(x264|x265|h264|h265|HEVC|AV1|AVC|XviD)\b`)
	reAudio               = regexp.MustCompile(`(?i)\b(AAC|DTS|AC3|DDP5\.1|Atmos|Dub|UkrDub|RusDub|MVO|DUB|AVO|L1|L2)\b`)
	reRelease             = regexp.MustCompile(`(?i)(-?seleZen|-?ivanes|-?RG[[:alnum:]]*|-?NNMClub|\bUkr\b|\bRus\b|\bEng\b|\[TC\])`)
	reReleaseByMarker     = regexp.MustCompile(`(?i)(?:^|[ ._-])by[ ._-]+`)
	reReleaseGroupTail    = regexp.MustCompile(`(?i)[._\s]+-[[:alnum:]][[:alnum:]_-]*$`)
	reTerminalPartOne     = regexp.MustCompile(`(?:^|\s)1$`)
	reExt                 = regexp.MustCompile(`(?i)\.(mkv|mp4|avi|mov)$`)
	reBrackets            = regexp.MustCompile(`\[.*?\]|\(.*?\)`)
	rePunct               = regexp.MustCompile(`[\._]`)
	reSpaces              = regexp.MustCompile(`\s{2,}`)
	reSeries              = regexp.MustCompile(`(?i)(\d{1,2}\s*сезон|сезон\s*\d{1,2}|серия\s*\d{1,3}|серии\s*\d{1,3}-\d{1,3}|Часть\s*\d)`)
	reExactContextNoise   = regexp.MustCompile(`(?i)\b(?:mkv|mp4|avi|mov|HDTVRip|HDTV|WEB-DLRip|WEB-DL|WEBRip|HDRip|BDRip|BluRay|DVDRip|GeneralFilm|1080p|720p|2160p|x26[45]|h26[45]|HEVC|\d{1,3})\b`)
	reEmptyBrackets       = regexp.MustCompile(`\(\s*\)|\[\s*\]`)
	reObservedReleaseTail = regexp.MustCompile(`(?i)(?:[ ._-]+)(?:andre90|TRIPLE)\s*$`)
	reMetadataReleaseTag  = regexp.MustCompile(`(?i)\b(?:19|20)\d{2}[\s()_-]+(?:TRIPLE|andre90)\b`)
	reProviderMetadata    = regexp.MustCompile(`(?i)\b(?:AMZN|PCOK|PMTP|MA)\b`)
)

func isProviderMetadataToken(token string, allowShort bool) bool {
	switch strings.ToUpper(token) {
	case "AMZN", "PCOK", "PMTP":
		return true
	case "MA":
		return allowShort
	default:
		return false
	}
}

func stripTrailingProviderMetadata(s string, allowShort bool) (string, bool) {
	words := strings.Fields(s)
	stripped := false
	for len(words) > 1 && isProviderMetadataToken(words[len(words)-1], allowShort) {
		words = words[:len(words)-1]
		stripped = true
	}
	if !stripped {
		return s, false
	}
	return strings.Join(words, " "), true
}

func firstTechnicalMarker(s string) []int {
	q := reQuality.FindStringIndex(s)
	c := reCodec.FindStringIndex(s)
	switch {
	case q == nil:
		return c
	case c == nil:
		return q
	case q[0] <= c[0]:
		return q
	default:
		return c
	}
}

func hasTechnicalReleaseMarker(s string) bool {
	cleaned := cleanString(s)
	return reQuality.MatchString(cleaned) || reCodec.MatchString(cleaned) || reAudio.MatchString(cleaned) || reRelease.MatchString(cleaned)
}

// Only strip a release tail when the filename contains both a year and
// technical release markers. Title words such as "Triple" remain intact.
func cleanReleaseTitle(title, filename string) string {
	stem := reExt.ReplaceAllString(filename, "")
	// A title at the beginning of the original filename is not a release
	// tag, even if its final word happens to be "Triple".
	titlePrefix := strings.HasPrefix(normalizeForCompare(stem)+" ", normalizeForCompare(title)+" ")
	if hasReleaseEvidence(filename) && (reObservedReleaseTail.MatchString(stem) || reMetadataReleaseTag.MatchString(cleanString(stem))) && !titlePrefix {
		title = reObservedReleaseTail.ReplaceAllString(title, "")
	}
	return cleanString(reEmptyBrackets.ReplaceAllString(title, ""))
}

// Metadata after the first technical marker following a release year is
// unnecessary for title/episode parsing and may look like an episode (andre90).
func trimTechnicalReleaseTail(filename string) string {
	s := normalizeYearLikeTokens(cleanString(filename))
	if year := reYear.FindStringIndex(s); year != nil {
		if marker := firstTechnicalMarker(s[year[1]:]); marker != nil {
			if len(metadataTokenIndices(s[year[1]+marker[0]:], reSeason)) > 0 {
				return filename
			}
			// Provider tags between the release year and quality/codec marker are metadata.
			// Keep genuine title words such as "AMZN" or "The AMZN Story" intact.
			beforeYear, _ := stripTrailingProviderMetadata(strings.TrimSpace(s[:year[0]]), false)
			metadata := reProviderMetadata.ReplaceAllString(s[year[1]:year[1]+marker[0]], " ")
			prefix := strings.TrimSpace(beforeYear + " " + s[year[0]:year[1]] + metadata)
			return strings.TrimSpace(reObservedReleaseTail.ReplaceAllString(prefix, ""))
		}
		return filename
	}
	if marker := firstTechnicalMarker(s); marker != nil {
		if len(metadataTokenIndices(s[marker[0]:], reSeason)) > 0 {
			return filename
		}
		if trimmed, stripped := stripTrailingProviderMetadata(strings.TrimSpace(s[:marker[0]]), true); stripped {
			return strings.TrimSpace(reObservedReleaseTail.ReplaceAllString(trimmed, ""))
		}
	}
	return filename
}

// cleanString замінює крапки/підкреслення на пробіли і прибирає зайві пробіли
func cleanString(s string) string {
	s = rePunct.ReplaceAllString(s, " ")
	s = reSpaces.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func hasReleaseEvidence(s string) bool {
	cleaned := cleanString(s)
	return reYear.MatchString(cleaned) && (reQuality.MatchString(cleaned) || reCodec.MatchString(cleaned) || reAudio.MatchString(cleaned) || reRelease.MatchString(cleaned))
}

func trimReleaseByTail(s string) string {
	matches := reReleaseByMarker.FindAllStringIndex(s, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		prefix := s[:matches[i][0]]
		if hasReleaseEvidence(prefix) {
			return prefix
		}
	}
	return s
}

func generateTitleCandidates(ptnTitle, filename string) []string {
	var candidates []string
	seen := make(map[string]bool)

	add := func(c string) {
		if c != "" && !seen[c] && len([]rune(c)) > 2 {
			candidates = append(candidates, c)
			seen[c] = true
		}
	}

	add(cleanReleaseTitle(ptnTitle, filename))

	s := reExt.ReplaceAllString(filename, "")
	s = trimTechnicalReleaseTail(s)
	s = trimReleaseByTail(s)
	if hasReleaseEvidence(s) {
		s = reReleaseGroupTail.ReplaceAllString(s, "")
	}
	// Normalize dot/underscore separators before word-boundary tag regexps.
	// In regexp, '_' is a word character and would otherwise keep tags such
	// as _BDRip_AVO_ from matching their bounded forms.
	s = cleanString(s)
	s = reQuality.ReplaceAllString(s, "")
	s = reCodec.ReplaceAllString(s, "")
	s = reAudio.ReplaceAllString(s, "")
	s = reRelease.ReplaceAllString(s, "")

	noBrackets := reBrackets.ReplaceAllString(s, "")
	noBrackets = reYear.ReplaceAllString(noBrackets, "")
	noBrackets = cleanString(noBrackets)
	if hasTechnicalReleaseMarker(filename) {
		noBrackets, _ = stripTrailingProviderMetadata(noBrackets, false)
	}
	add(noBrackets)
	if reYear.MatchString(filename) && (reQuality.MatchString(filename) || reCodec.MatchString(filename) || reAudio.MatchString(filename) || reRelease.MatchString(filename)) {
		add(strings.TrimSpace(reTerminalPartOne.ReplaceAllString(noBrackets, "")))
	}

	if idx := strings.Index(noBrackets, " - "); idx > 0 {
		add(strings.TrimSpace(noBrackets[:idx]))
	}

	soft := reYear.ReplaceAllString(s, "")
	soft = cleanReleaseTitle(soft, filename)
	add(soft)

	return candidates
}

// coalesce повертає перший непорожній рядок
func coalesce(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// abs — абсолютне значення int
func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
