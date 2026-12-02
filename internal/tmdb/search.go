package tmdb

import (
	"cmp"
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
	"unicode"

	"movielist-app/internal/utils"

	"github.com/xrash/smetrics"
)

// SearchCandidates returns at most five deterministic lightweight candidates.
func (c *Client) SearchCandidates(ctx context.Context, title string, year int, requestedType string) ([]TMDBCandidate, error) {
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
	queryNorms := map[string]bool{norm: true}
	out := make([]TMDBCandidate, 0, 10)
	logger := utils.LoggerWithTrace(ctx)
	search := func(query, language string) error {
		for _, mediaType := range types {
			if err := ctx.Err(); err != nil {
				return err
			}
			searchCtx := newTypedSearch(ctx, mediaType, query, language, 0, year)
			results, err := c.searchTyped(searchCtx, mediaType, query, language, 0)
			logger.Info("candidate_search_locale", slog.String("query", query), slog.String("lang", language),
				slog.String("media_type", string(mediaType)), slog.Int("count", len(results)), slog.Bool("success", err == nil))
			if err != nil {
				return err
			}
			for _, result := range results {
				if err := ctx.Err(); err != nil {
					return err
				}
				display, original := coalesce(result.Title, result.Name), coalesce(result.OriginalTitle, result.OriginalName)
				resultYear := 0
				date := coalesce(result.ReleaseDate, result.FirstAirDate)
				if len(date) >= 4 {
					resultYear, _ = strconv.Atoi(date[:4])
				}
				candidate := TMDBCandidate{TMDBID: result.ID, Title: display, OriginalTitle: original, Year: resultYear, MediaType: mediaType, Popularity: result.Popularity, Exact: queryNorms[normalizeForCompare(display)] || queryNorms[normalizeForCompare(original)]}
				out = append(out, candidate)
				utils.LoggerWithTrace(searchCtx).Debug("preview_candidate_evaluated", "tmdb_id", candidate.TMDBID,
					"media_type", candidate.MediaType, "candidate_year", candidate.Year, "exact", candidate.Exact,
					"popularity", candidate.Popularity)
			}
		}
		return nil
	}
	hasReliableMatch := func() bool {
		for _, candidate := range out {
			if candidate.Exact && (year <= 0 || (candidate.Year > 0 && abs(candidate.Year-year) <= 1)) {
				return true
			}
		}
		return false
	}
	transliterated := transliterationVariants(title)
	queries := append([]string{title}, transliterated...)
	if len(transliterated) > 0 {
		if variant := softSignTransliteration(title); variant != "" {
			queries = append(queries, variant)
		}
	}
	stopReason := "locales_exhausted"
searchQueries:
	for _, query := range queries {
		queryNorms[normalizeForCompare(query)] = true
		languages := []string{"en-US"}
		if utils.HasCyrillic(query) {
			languages = []string{"uk-UA", "ru-RU", "en-US"}
		}
		for _, language := range languages {
			if err := search(query, language); err != nil {
				logger.Info("candidate_search_cascade_completed", slog.String("query", title), slog.String("reason", "search_error"), slog.Int("count", 0))
				return nil, err
			}
			if hasReliableMatch() {
				stopReason = "exact_match"
				break searchQueries
			}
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
		logger.Debug("preview_candidate_selected", "tmdb_id", candidate.TMDBID, "media_type", candidate.MediaType,
			"position", len(unique), "reason_code", "preview_order")
		if len(unique) == 5 {
			break
		}
	}
	logger.Info("candidate_search_cascade_completed", slog.String("query", title), slog.String("reason", stopReason), slog.Int("count", len(unique)))
	return unique, nil
}

// tmdbSearchResult — один результат типізованого пошуку.
type tmdbSearchResult struct {
	ID               int     `json:"id"`
	MediaType        string  `json:"media_type"`
	Title            string  `json:"title"` // для movie
	Name             string  `json:"name"`  // для tv
	OriginalTitle    string  `json:"original_title"`
	OriginalName     string  `json:"original_name"`
	ReleaseDate      string  `json:"release_date"`   // для movie
	FirstAirDate     string  `json:"first_air_date"` // для tv
	Popularity       float64 `json:"popularity"`
	OriginalLanguage string  `json:"original_language"`
}

// tmdbSearchResponse is shared by typed /search/movie and /search/tv responses.
type tmdbSearchResponse struct {
	Results []tmdbSearchResult `json:"results"`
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
		if result.ID <= 0 {
			return errors.New("invalid TMDB search result ID")
		}
	}
	*r = tmdbSearchResponse(fresh)
	return nil
}

func newTypedSearch(ctx context.Context, mediaType MediaType, query, language string, queryYear, targetYear int) context.Context {
	ctx = utils.LogScope(ctx, nil, "search_attempt_id", utils.NewLogID())
	utils.CountRequest(ctx, "tmdb.logical_search")
	utils.LoggerWithTrace(ctx).Info("tmdb_search_started", "query", query, "search_language", language,
		"query_year", queryYear, "target_year", targetYear, "endpoint_type", mediaType)
	return ctx
}

func (c *Client) searchTyped(ctx context.Context, mediaType MediaType, query, language string, queryYear int) ([]tmdbSearchResult, error) {
	searchURL := fmt.Sprintf("%s/search/%s?api_key=%s&query=%s&language=%s",
		baseURL, mediaType, c.apiKey, url.QueryEscape(query), language)
	if queryYear > 0 {
		yearParam := "year"
		if mediaType == MediaTypeTV {
			yearParam = "first_air_date_year"
		}
		searchURL += fmt.Sprintf("&%s=%d", yearParam, queryYear)
	}

	var resp tmdbSearchResponse
	if err := c.doRequestWithRetry(ctx, searchURL, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// scoredResult — кандидат з підрахованим балом
type scoredResult struct {
	searchCtx     context.Context
	result        tmdbSearchResult
	score         int
	identityScore int
	year          int
	matchedAlias  string
	alternatives  []string
	ambiguous     bool
}

// SearchExactTitle resolves an authoritative title supplied by the user.
// Filename-derived year/type are tie-breakers only and can never reject an exact title.
func (c *Client) SearchExactTitle(ctx context.Context, title string, year int, preferredType MediaType, strictType bool, originalFilename string) (*MovieInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, nil
	}
	norm := normalizeForCompare(title)
	var best *scoredResult
	var exactCandidates []*scoredResult
	types := []MediaType{MediaTypeMovie, MediaTypeTV}
	if strictType {
		if preferredType == MediaTypeTV {
			types = types[1:]
		} else {
			types = types[:1]
		}
	}
	for _, mediaType := range types {
		searchCtx := newTypedSearch(ctx, mediaType, title, "en-US", 0, year)
		results, err := c.searchTyped(searchCtx, mediaType, title, "en-US", 0)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		for index, result := range results {
			result.MediaType = string(mediaType)
			score, resultYear, exact := manualCandidateScore(result, norm, year, preferredType)
			matchedAlias := ""
			if exact && normalizeForCompare(coalesce(result.OriginalTitle, result.OriginalName)) != norm {
				matchedAlias = coalesce(result.Title, result.Name)
			}
			if !exact && index < 3 {
				aliases, aliasErr := c.getAlternativeTitles(searchCtx, result.ID, mediaType)
				if aliasErr == nil {
					for _, alias := range aliases {
						if normalizeForCompare(alias) == norm {
							exact = true
							matchedAlias = alias
							score, resultYear = manualAliasScore(result, year, preferredType)
							break
						}
					}
				}
			}
			logger := utils.LoggerWithTrace(searchCtx).With("media_type", mediaType, "tmdb_id", result.ID,
				"candidate_year", resultYear, "result_index", index)
			if !exact {
				logger.Debug("manual_exact_candidate_evaluated", "reason_code", "title_not_exact")
				continue
			}
			identityScore := exactFilenameContextScore(originalFilename, result)
			logger.Debug("manual_exact_candidate_evaluated", "reason_code", "exact_title", "base_score", score,
				"filename_context_score", identityScore, "score", score+identityScore)
			score += identityScore
			candidate := &scoredResult{searchCtx: searchCtx, result: result, score: score, identityScore: identityScore, year: resultYear, matchedAlias: matchedAlias}
			exactCandidates = append(exactCandidates, candidate)
			if best == nil || candidate.score > best.score || (candidate.score == best.score && candidate.result.ID < best.result.ID) {
				best = candidate
			}
		}
	}
	if best == nil {
		return nil, nil
	}
	detailType := MediaType(best.result.MediaType)
	utils.LoggerWithTrace(best.searchCtx).Info("manual_exact_candidate_selected", "media_type", detailType, "reason_code", "best_exact_title_score",
		slog.String("query", title), slog.Int("candidate_count", len(exactCandidates)),
		slog.Int("tmdb_id", best.result.ID), slog.String("preferred_media_type", string(preferredType)),
		slog.String("selected_media_type", string(detailType)), slog.Int("identity_score", best.identityScore),
		slog.Int("score", best.score), slog.Int("year", best.year))
	info, err := c.GetDetails(best.searchCtx, detailType, best.result.ID, originalFilename)
	if err == nil && info != nil {
		info.VerificationScore = deterministicVerificationScore(best.score)
		if detailType != preferredType {
			info.NeedsReview, info.ReviewReason = true, "media_type_conflict"
		} else if year > 0 && best.year > 0 && abs(best.year-year) > 1 {
			info.NeedsReview, info.ReviewReason = true, "year_conflict"
		} else if info.VerificationScore < ReviewVerificationThreshold {
			info.NeedsReview, info.ReviewReason = true, "low_verification_score"
		}
		info.SearchTitle = title
		info.MatchedAlias = best.matchedAlias
		sort.Slice(exactCandidates, func(i, j int) bool {
			if exactCandidates[i].score != exactCandidates[j].score {
				return exactCandidates[i].score > exactCandidates[j].score
			}
			return exactCandidates[i].result.ID < exactCandidates[j].result.ID
		})
		info.AmbiguousExact = len(exactCandidates) > 1 && exactCandidates[0].result.ID != exactCandidates[1].result.ID && exactCandidates[0].score-exactCandidates[1].score <= 10
	}
	return info, err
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
	if display != normTitle && original != normTitle {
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
	value = strings.TrimSuffix(filepath.Base(value), filepath.Ext(value))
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

// SearchWithFallbacks — каскадний пошук з fallback-стратегіями.
// Послідовність спроб залежить від ParsedFile (мова, рік, тип).
// Gemini-fallback сюди НЕ входить — він на рівні вище (client.go).
func (c *Client) SearchWithFallbacks(
	ctx context.Context,
	parsed ParsedFile,
	originalFilename string,
) (*MovieInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = withSearchAttempts(ctx)
	attempts := buildAttempts(parsed, originalFilename, c.mediaRootForFile(originalFilename))
	var firstErr error

	for _, a := range attempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !claimSearchAttempt(ctx, a.query, a.queryYear, a.targetYear, a.mediaType) {
			continue
		}
		logger := utils.LoggerWithTrace(ctx).With(slog.String("component", "tmdb_search"))
		logger.Info("search_attempt",
			slog.String("label", a.label),
			slog.String("query", a.query),
			slog.Int("query_year", a.queryYear),
			slog.Int("target_year", a.targetYear),
		)

		info, err := c.searchAndFetch(ctx, a.query, a.queryYear, a.targetYear, a.mediaType, originalFilename, parsed)
		if canceled := searchCancellation(ctx, err); canceled != nil {
			return nil, canceled
		}
		var rejected *searchYearRejection
		if errors.As(err, &rejected) {
			return nil, cmp.Or(firstErr, rejected.priorFailure)
		}
		if err != nil {
			logger.Warn("search_failed", slog.String("label", a.label), slog.Any("error", err))
			firstErr = cmp.Or(firstErr, err)
		}
		if info != nil {
			logger.Info("search_success", slog.String("label", a.label), slog.String("title", info.TitleEN))
			return info, nil
		}

		// Після провалу CYR-пошуку для варіанта "Папка" — EN cascade через латинську транслітерацію.
		if a.label == "Папка" && utils.HasCyrillic(a.query) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			latinQuery := cyrillicToLatin(a.query)
			if latinQuery != a.query && claimSearchAttempt(ctx, latinQuery, a.queryYear, a.targetYear, a.mediaType) {
				logger.Info("folder_en_fallback",
					slog.String("cyrillic", a.query),
					slog.String("latin", latinQuery),
				)
				info, err = c.searchAndFetch(ctx, latinQuery, a.queryYear, a.targetYear, a.mediaType, originalFilename, parsed)
				if canceled := searchCancellation(ctx, err); canceled != nil {
					return nil, canceled
				}
				if errors.As(err, &rejected) {
					return nil, cmp.Or(firstErr, rejected.priorFailure)
				}
				if err != nil {
					logger.Warn("folder_en_fallback_failed", slog.Any("error", err))
					firstErr = cmp.Or(firstErr, err)
				}
				if info != nil {
					logger.Info("search_success", slog.String("label", a.label+" EN"), slog.String("title", info.TitleEN))
					return info, nil
				}
			}
		}
	}

	return nil, cmp.Or(ctx.Err(), firstErr)
}

// searchAttempt — одна спроба пошуку
type searchAttempt struct {
	query      string
	queryYear  int
	targetYear int
	mediaType  MediaType
	label      string
}

// buildAttempts формує розумний список спроб пошуку, використовуючи кандидатів
func buildAttempts(parsed ParsedFile, originalFilename, mediaRoot string) []searchAttempt {
	year := parsed.Year
	mt := parsed.MediaType

	if mt == MediaTypeMovie && isCyrillicSeries(originalFilename) {
		mt = MediaTypeTV
		slog.Info("media_type_changed_to_tv", slog.String("filename", originalFilename))
	}

	candidates := generateTitleCandidates(parsed.CleanTitle, filepath.Base(originalFilename))
	var attempts []searchAttempt

	for i, title := range candidates {
		labelPrefix := "Кандидат"
		if i == 0 {
			labelPrefix = "Базовий"
		}

		if year > 0 {
			attempts = append(attempts, searchAttempt{title, year, year, mt, labelPrefix + "+рік"})
		}
		attempts = append(attempts, searchAttempt{title, 0, year, mt, labelPrefix + " без року"})
	}

	if len(candidates) > 0 {
		bestTitle := candidates[0]
		opposite := MediaTypeMovie
		if mt == MediaTypeMovie {
			opposite = MediaTypeTV
		}
		attempts = append(attempts, searchAttempt{bestTitle, 0, year, opposite, "Протилежний тип"})
	}

	// 🟢 Додаємо фоллбек на батьківську папку з низьким пріоритетом.
	// Пропускаємо якщо ParentDir є коренем медіатеки або не несе інформації.
	if parsed.ParentDir != "" && parsed.ParentDir != "." && parsed.ParentDir != "/" &&
		!isScanRootParent(originalFilename, mediaRoot) &&
		!genericParentDirs[strings.ToLower(parsed.ParentDir)] {
		// Парсимо ім'я папки, щоб дістати рік і чисту назву
		dirParsed := ParseFilename(parsed.ParentDir)
		if dirParsed.CleanTitle != parsed.CleanTitle && len(dirParsed.CleanTitle) > 2 {
			attempts = append(attempts, searchAttempt{
				query:      dirParsed.CleanTitle,
				queryYear:  dirParsed.Year,
				targetYear: dirParsed.Year,
				mediaType:  dirParsed.MediaType,
				label:      "Папка",
			})
		}
	}

	return attempts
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

// A fully loaded winner with the wrong file year ends this title cascade, as
// before. Keep any earlier failed lookup when the winner cannot be accepted.
type searchYearRejection struct {
	priorFailure error
}

func (*searchYearRejection) Error() string { return "TMDB candidate did not pass the file year check" }

type fileMovieMatchesKey struct{}

// One filename cascade can see the same movie in several responses.
type fileMovieMatches struct {
	title     string
	year      int
	firstID   int
	ambiguous bool
}

func (m *fileMovieMatches) observe(results []tmdbSearchResult) {
	for _, result := range results {
		if result.MediaType != string(MediaTypeMovie) || result.ID == m.firstID || len(result.ReleaseDate) < 4 ||
			!compatibleExactSearchYear(mustAtoi(result.ReleaseDate[:4]), m.year) {
			continue
		}
		if normalizeForCompare(result.Title) != m.title && normalizeForCompare(result.OriginalTitle) != m.title {
			continue
		}
		if m.firstID != 0 {
			m.ambiguous = true
			return
		}
		m.firstID = result.ID
	}
}

// searchAndFetch виконує каскад пошукових запитів до TMDB, ранжує результати,
// і якщо знайшов переможця — витягує повні деталі.
// 🔴 КАСКАД ПОШУКУ: Шукаємо в обох індексах (UA + RU) для кириличних запитів
func (c *Client) searchAndFetch(
	ctx context.Context,
	query string,
	queryYear int,
	targetYear int,
	preferredType MediaType,
	originalFilename string,
	parsed ParsedFile,
) (*MovieInfo, error) {
	langs := []string{"en-US"}
	if utils.HasCyrillic(query) {
		langs = []string{"uk-UA", "ru-RU"}
	}
	attempt := searchAttempt{query: query, queryYear: queryYear, targetYear: targetYear, mediaType: preferredType}
	return c.searchAndFetchInLocales(ctx, attempt, originalFilename, parsed, langs, false)
}

func (c *Client) searchAndFetchInLocales(
	ctx context.Context,
	attempt searchAttempt,
	originalFilename string,
	parsed ParsedFile,
	langs []string,
	requireExact bool,
) (*MovieInfo, error) {
	query, queryYear, targetYear, preferredType := attempt.query, attempt.queryYear, attempt.targetYear, attempt.mediaType
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}

	types := []MediaType{MediaTypeMovie, MediaTypeTV}
	switch preferredType {
	case MediaTypeMovie:
		types = types[:1]
	case MediaTypeTV:
		types = types[1:]
	}

	var firstErr error
	var winners []*scoredResult
	fileMatches, _ := ctx.Value(fileMovieMatchesKey{}).(*fileMovieMatches)
	triedDetails := make(map[struct {
		mediaType string
		id        int
	}]bool)
	logger := utils.LoggerWithTrace(ctx).With(slog.String("component", "tmdb_search_cascade"))

	fetchWinners := func() (*MovieInfo, error) {
		sort.SliceStable(winners, func(i, j int) bool { return winners[i].score > winners[j].score })
		for _, best := range winners {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			key := struct {
				mediaType string
				id        int
			}{best.result.MediaType, best.result.ID}
			if triedDetails[key] {
				continue
			}
			triedDetails[key] = true
			info, err := c.fetchRankedDetails(best.searchCtx, best, query, targetYear, preferredType, originalFilename)
			if canceled := searchCancellation(ctx, err); canceled != nil {
				return nil, canceled
			}
			if err != nil {
				utils.LoggerWithTrace(best.searchCtx).Warn("search_candidate_details_failed", "tmdb_id", key.id, "media_type", key.mediaType, "reason_code", "details_failed", slog.Any("error", err))
				firstErr = cmp.Or(firstErr, err)
				continue
			}
			if requireExact && !compatibleExactSearchYear(mustAtoi(info.Year), targetYear) {
				utils.LoggerWithTrace(best.searchCtx).Debug("exact_fallback_details_year_rejected", "media_type", info.MediaType, "target_year", targetYear, "reason_code", "details_year_conflict", slog.Int("tmdb_id", info.TMDBID), slog.String("year", info.Year))
				continue
			}
			if !verifySearchYear(best.searchCtx, info, parsed) {
				return nil, &searchYearRejection{priorFailure: firstErr}
			}
			if info.MediaType == MediaTypeMovie && fileMatches != nil && fileMatches.ambiguous && !info.NeedsReview {
				info.NeedsReview, info.ReviewReason = true, "ambiguous_exact"
			}
			utils.LoggerWithTrace(best.searchCtx).Debug("candidate_selected", "tmdb_id", info.TMDBID, "media_type", info.MediaType,
				"score", best.score, "needs_review", info.NeedsReview, "review_reason", info.ReviewReason, "reason_code", "verified_ranked_candidate")
			return info, nil
		}
		return nil, nil
	}

	for _, langParam := range langs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, mediaType := range types {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			searchCtx := newTypedSearch(ctx, mediaType, query, langParam, queryYear, targetYear)
			results, err := c.searchTyped(searchCtx, mediaType, query, langParam, queryYear)
			if canceled := searchCancellation(ctx, err); canceled != nil {
				return nil, canceled
			}
			if err != nil {
				err = fmt.Errorf("TMDB /search/%s (%s): %w", mediaType, langParam, err)
				logger.Warn("search_failed_for_lang", slog.Any("error", err))
				firstErr = cmp.Or(firstErr, err)
				continue
			}

			if requireExact {
				results = slices.DeleteFunc(results, func(result tmdbSearchResult) bool {
					mismatch := result.MediaType != "" && result.MediaType != string(mediaType)
					if mismatch {
						utils.LoggerWithTrace(searchCtx).Debug("candidate_type_rejected", "tmdb_id", result.ID,
							"media_type", mediaType, "reported_media_type", result.MediaType, "reason_code", "endpoint_type_conflict")
					}
					return mismatch
				})
			}
			for i := range results {
				if results[i].MediaType == "" {
					if preferredType != "" {
						results[i].MediaType = string(preferredType)
					} else {
						results[i].MediaType = string(mediaType)
					}
				}
			}

			if len(results) == 0 {
				logger.Debug("no_results_for_lang", slog.String("lang", langParam), slog.String("endpoint", string(mediaType)))
				continue
			}
			if mediaType == MediaTypeMovie && fileMatches != nil && !fileMatches.ambiguous {
				fileMatches.observe(results)
			}

			bestForLang, err := c.rankResults(searchCtx, results, query, targetYear, preferredType, requireExact)
			if canceled := searchCancellation(ctx, err); canceled != nil {
				return nil, canceled
			}
			firstErr = cmp.Or(firstErr, err)
			if bestForLang != nil {
				bestForLang.searchCtx = searchCtx
				utils.LoggerWithTrace(searchCtx).Debug("best_for_lang", "tmdb_id", bestForLang.result.ID, "media_type", bestForLang.result.MediaType,
					"reason_code", "best_locale_candidate",
					slog.String("lang", langParam),
					slog.String("endpoint", string(mediaType)),
					slog.String("title", coalesce(bestForLang.result.Title, bestForLang.result.Name)),
					slog.Int("score", bestForLang.score),
				)

				winners = append(winners, bestForLang)
				// Зупиняємо мовний каскад після підтвердження сильного українського збігу.
				if langParam == "uk-UA" && bestForLang.score >= 140 {
					utils.LoggerWithTrace(searchCtx).Info("uk_win_threshold_reached", "tmdb_id", bestForLang.result.ID,
						"media_type", bestForLang.result.MediaType, "threshold", 140, "reason_code", "strong_uk_match",
						slog.String("lang", langParam),
						slog.Int("score", bestForLang.score),
					)
					if info, err := fetchWinners(); info != nil || err != nil {
						return info, err
					}
				}
			}
		}
	}

	if len(winners) == 0 {
		logger.Debug("no_best_candidate_found")
	}
	if info, err := fetchWinners(); info != nil || err != nil {
		return info, err
	}
	return nil, cmp.Or(ctx.Err(), firstErr)
}

func (c *Client) fetchRankedDetails(ctx context.Context, bestGlobal *scoredResult, query string, targetYear int, preferredType MediaType, originalFilename string) (*MovieInfo, error) {
	logger := utils.LoggerWithTrace(ctx).With(slog.String("component", "tmdb_search_cascade"))
	logger.Info("candidate_ranking_summary", "tmdb_id", bestGlobal.result.ID, "media_type", bestGlobal.result.MediaType, "reason_code", "details_verification",
		slog.String("title", coalesce(bestGlobal.result.Title, bestGlobal.result.Name)),
		slog.Int("score", bestGlobal.score),
		slog.Any("alternatives", bestGlobal.alternatives),
	)

	// Визначаємо фінальний MediaType для запиту деталей
	detailType := MediaTypeMovie
	if bestGlobal.result.MediaType == "tv" {
		detailType = MediaTypeTV
	}

	info, err := c.GetDetails(ctx, detailType, bestGlobal.result.ID, originalFilename)
	if err != nil {
		return nil, fmt.Errorf("TMDB details %s:%d: %w", detailType, bestGlobal.result.ID, err)
	}
	if info == nil {
		return nil, fmt.Errorf("missing TMDB details %s:%d", detailType, bestGlobal.result.ID)
	}

	info.VerificationScore = deterministicVerificationScore(bestGlobal.score)
	if detailType != preferredType {
		info.NeedsReview, info.ReviewReason = true, "media_type_conflict"
	} else if targetYear > 0 && bestGlobal.year > 0 && abs(bestGlobal.year-targetYear) > 1 {
		info.NeedsReview, info.ReviewReason = true, "year_conflict"
	} else if info.VerificationScore < ReviewVerificationThreshold {
		info.NeedsReview, info.ReviewReason = true, "low_verification_score"
	}
	// Keep the returned title, never the query. Cyrillic titles are trusted
	// as verification aliases only after an exact TMDB response match.
	if !utils.HasCyrillic(query) || normalizeForCompare(query) == normalizeForCompare(coalesce(bestGlobal.result.Title, bestGlobal.result.Name)) {
		info.SearchTitle = coalesce(bestGlobal.result.Title, bestGlobal.result.Name)
	}
	info.AmbiguousExact = bestGlobal.ambiguous
	if bestGlobal.matchedAlias != "" {
		info.MatchedAlias = bestGlobal.matchedAlias
	}
	return info, nil
}

// rankResults ранжує результати пошуку і повертає найкращого кандидата.
// Повертає nil якщо жоден кандидат не набрав достатньо балів.
func (c *Client) rankResults(
	ctx context.Context,
	results []tmdbSearchResult,
	query string,
	targetYear int,
	preferredType MediaType,
	requireExact bool,
) (*scoredResult, error) {
	normQuery := normalizeForCompare(query)

	var best *scoredResult
	var ranked []scoredResult
	var firstErr error

	for i, res := range results {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Людей ігноруємо завжди
		if res.MediaType == "person" {
			continue
		}

		scored, err := c.scoreResult(ctx, res, i, normQuery, targetYear, preferredType, requireExact)
		if canceled := searchCancellation(ctx, err); canceled != nil {
			return nil, canceled
		}
		firstErr = cmp.Or(firstErr, err)
		if scored.score > -1000 {
			ranked = append(ranked, scored)
		}

		utils.LoggerWithTrace(ctx).Debug("candidate_evaluated", "tmdb_id", res.ID, "media_type", res.MediaType, "result_index", i, "identity_score", scored.identityScore,
			slog.String("title", coalesce(res.Title, res.Name)),
			slog.String("orig_title", coalesce(res.OriginalTitle, res.OriginalName)),
			slog.Int("year", scored.year),
			slog.String("lang", res.OriginalLanguage),
			slog.Int("score", scored.score),
		)

		// Мова та популярність є лише tie-breaker: вони не можуть перекрити
		// суттєво кращий збіг назви, року й типу.
		if best == nil || scored.identityScore > best.identityScore+IdentityTieWindow ||
			(abs(scored.identityScore-best.identityScore) <= IdentityTieWindow && scored.score > best.score) {
			best = &scored
		}
	}

	if best == nil {
		return nil, firstErr
	}

	// Динамічний поріг: пом'якшуємо вимоги, особливо для транслітерації
	threshold := SearchThresholdDefault

	if targetYear > 0 {
		if best.year == targetYear {
			// Якщо рік ідеально збігається, ми можемо довіряти fuzzy-збігу назви
			threshold = SearchThresholdExactYear
		} else if abs(best.year-targetYear) == 1 {
			// Рік відрізняється на 1 (норма для релізів) - толерантний поріг
			threshold = SearchThresholdAdjacentYear
		} else {
			// Рік не збігається серйозно, але був у запиті — будьмо обережніші
			threshold = SearchThresholdConflictYear
		}
	}

	if best.score < threshold {
		utils.LoggerWithTrace(ctx).Debug("best_candidate_rejected", "tmdb_id", best.result.ID, "media_type", best.result.MediaType, "reason_code", "below_threshold",
			slog.String("title", coalesce(best.result.Title, best.result.Name)),
			slog.Int("score", best.score),
			slog.Int("threshold", threshold),
		)
		return nil, firstErr
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].result.ID < ranked[j].result.ID
	})
	if requireExact {
		for _, candidate := range ranked {
			if candidate.result.ID != best.result.ID && (targetYear <= 0 || abs(candidate.year-targetYear) == abs(best.year-targetYear)) {
				utils.LoggerWithTrace(ctx).Debug("best_candidate_rejected", "tmdb_id", best.result.ID,
					"media_type", best.result.MediaType, "score", best.score, "threshold", threshold, "reason_code", "ambiguous_exact_year")
				return nil, firstErr
			}
		}
	}
	for _, candidate := range ranked {
		if candidate.result.ID == best.result.ID {
			continue
		}
		if abs(candidate.identityScore-best.identityScore) <= IdentityTieWindow && abs(candidate.score-best.score) <= 10 {
			best.ambiguous = true
		}
		best.alternatives = append(best.alternatives, coalesce(candidate.result.Title, candidate.result.Name))
		if len(best.alternatives) == 2 {
			break
		}
	}

	utils.LoggerWithTrace(ctx).Debug("locale_candidate_selected", "tmdb_id", best.result.ID, "media_type", best.result.MediaType,
		"score", best.score, "threshold", threshold, "identity_tie_window", IdentityTieWindow,
		"ambiguous", best.ambiguous, "reason_code", "best_identity_score_and_tiebreakers")
	return best, firstErr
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

// scoreResult підраховує бал для одного результату пошуку
func (c *Client) scoreResult(
	ctx context.Context,
	res tmdbSearchResult,
	index int,
	normQuery string,
	targetYear int,
	preferredType MediaType,
	requireExact bool,
) (scoredResult, error) {
	score := 0
	yearScore := 0
	langScore := 0
	typeScore := 0
	diamondBonus := 0
	logger := utils.LoggerWithTrace(ctx).With("tmdb_id", res.ID, "media_type", res.MediaType, "result_index", index)

	// --- Рік результату ---
	dateStr := coalesce(res.ReleaseDate, res.FirstAirDate)
	resYear := 0
	if len(dateStr) >= 4 {
		resYear, _ = strconv.Atoi(dateStr[:4])
	}
	if requireExact && !compatibleExactSearchYear(resYear, targetYear) {
		logger.Debug("candidate_hard_rejected", "candidate_year", resYear, "reason_code", "candidate_year_conflict")
		return scoredResult{result: res, score: -1000, year: resYear}, nil
	}

	// --- Нормалізовані назви ---
	resTitle := normalizeForCompare(coalesce(res.Title, res.Name))
	resOrig := normalizeForCompare(coalesce(res.OriginalTitle, res.OriginalName))

	// 💎 ДІАМАНТОВИЙ БОНУС (Оригінальна назва + Точний рік)
	if targetYear > 0 && resYear == targetYear && resOrig == normQuery {
		diamondBonus = 300
		score += diamondBonus
		logger.Info("diamond_match",
			slog.String("title", resOrig),
			slog.Int("year", resYear),
		)
	}

	// --- Збіг назви: точний → contains → fuzzy ---
	titleScore := matchScore(normQuery, resTitle, resOrig)
	if requireExact && titleScore != ScoreExactMatch {
		titleScore = 0
	}

	// --- ПЕРЕВІРКА АЛІАСІВ (ПУНКТ 1) ---
	// Якщо базовий збіг низький, але це топовий результат TMDB — перевіряємо аліаси
	directTitleScore := titleScore
	var matchedAlias string
	var aliasErr error
	if titleScore < 100 && index < 3 {
		mediaType := MediaTypeMovie
		if res.MediaType == "tv" {
			mediaType = MediaTypeTV
		}

		alts, err := c.getAlternativeTitles(ctx, res.ID, mediaType)
		if err != nil {
			aliasErr = fmt.Errorf("TMDB alternative titles %s:%d: %w", mediaType, res.ID, err)
			logger.Warn("search_candidate_aliases_failed", slog.Any("error", aliasErr))
		}
		if err == nil {
			for _, alt := range alts {
				altNorm := normalizeForCompare(alt)
				altScore := fuzzyMatchScoreJW(normQuery, altNorm)
				if requireExact {
					if altNorm != normQuery {
						continue
					}
					altScore = ScoreExactMatch
				}
				if altScore > titleScore {
					titleScore = altScore
					matchedAlias = alt
					if altScore >= 150 { // Ідеальний збіг в аліасах
						break
					}
				}
			}
			if requireExact && titleScore == 0 {
				matchedAlias, err = c.findExactTranslatedTitle(ctx, mediaType, res.ID, normQuery)
				aliasErr = cmp.Or(aliasErr, err)
				if matchedAlias != "" {
					titleScore = ScoreExactMatch
				}
			}
		}
	}

	// 🔴 ХІРУРГІЧНЕ ВТРУЧАННЯ: Якщо назва (або її аліаси) взагалі ніяк не метчиться із запитом — це сміття. Жорстко відхиляємо.
	if titleScore == 0 {
		logger.Debug("candidate_hard_rejected", "reason_code", "no_title_match",
			slog.String("query", normQuery),
			slog.String("title", coalesce(res.Title, res.Name)),
			slog.String("orig_title", coalesce(res.OriginalTitle, res.OriginalName)),
			slog.Int("year", resYear),
			slog.String("reason", "titleScore==0"),
		)
		return scoredResult{result: res, score: -1000, year: resYear}, aliasErr
	}

	score += titleScore

	// --- Збіг року ---
	if targetYear > 0 && resYear > 0 {
		switch diff := abs(targetYear - resYear); {
		case diff == 0:
			yearScore = ScoreYearExact
		case diff == 1:
			yearScore = ScoreYearDiffOne
		default:
			yearScore = ScoreYearDiffTooFar // від'ємне
		}
	} else if targetYear == 0 && resYear > 0 {
		// ⚖️ БАЛАНСУВАННЯ: Якщо рік файлу невідомий, віддаємо перевагу сучасним релізам.
		if resYear >= 2000 {
			yearScore = 15 // Бонус за сучасність
		} else if resYear < 1980 {
			yearScore = -30 // Штраф для дуже старих
		}
	}
	score += yearScore

	// --- Відповідність типу медіа ---
	if (preferredType == MediaTypeMovie && res.MediaType == "movie") ||
		(preferredType == MediaTypeTV && res.MediaType == "tv") {
		typeScore = ScoreMediaTypeMatch
		score += typeScore
	}
	identityScore := score

	// --- Мова оригіналу ---
	queryIsCyrillic := utils.HasCyrillic(normQuery)
	switch res.OriginalLanguage {
	case "uk":
		langScore = ScoreLangUA
	case "en":
		langScore = ScoreLangEN
	case "ru":
		if queryIsCyrillic {
			langScore = 10
		} else {
			if resYear > 0 && resYear < 2010 {
				langScore = ScoreLangRUOld // -300
			} else {
				langScore = ScoreLangRURecent // -50
			}
		}
	}
	score += langScore

	// --- Popularity ---
	popBonus := int(res.Popularity / 5)
	if popBonus > ScorePopularityLimit {
		popBonus = ScorePopularityLimit
	}
	score += popBonus

	logger.Debug("candidate_score_breakdown", "candidate_year", resYear, "diamond_bonus", diamondBonus, "type_score", typeScore, "direct_title_score", directTitleScore,
		slog.String("query", normQuery),
		slog.String("title", coalesce(res.Title, res.Name)),
		slog.Int("titleScore", titleScore),
		slog.Int("yearScore", yearScore),
		slog.Int("langScore", langScore),
		slog.Int("popBonus", popBonus),
		slog.Int("identityScore", identityScore),
		slog.Int("finalScore", score),
	)

	return scoredResult{result: res, score: score, identityScore: identityScore, year: resYear, matchedAlias: matchedAlias}, aliasErr
}

func compatibleExactSearchYear(found, target int) bool {
	return target <= 0 || (found > 0 && abs(found-target) <= 1)
}

// matchScore повертає бал за збіг запиту з назвами результату.
// Ієрархія: точний збіг > contains > fuzzy > 0
func matchScore(normQuery, resTitle, resOrig string) int {
	// Точний збіг
	if resTitle == normQuery || resOrig == normQuery {
		return ScoreExactMatch
	}

	// ШТРАФ ЗА КОРОТКІ НАЗВИ: якщо запит < 4 символів, працює тільки Exact Match
	if len([]rune(normQuery)) < 4 {
		return 0
	}

	// Contains (запит є підрядком назви або навпаки)
	if strings.Contains(resTitle, normQuery) || strings.Contains(resOrig, normQuery) {
		return ScoreContainsMatch
	}
	if strings.Contains(normQuery, resTitle) && len([]rune(resTitle)) > 3 {
		return ScoreContainsMatch / 2
	}

	// Fuzzy: Jaro-Winkler
	fuzzyTitle := fuzzyMatchScoreJW(normQuery, resTitle)
	fuzzyOrig := fuzzyMatchScoreJW(normQuery, resOrig)
	return max(fuzzyTitle, fuzzyOrig)
}

// TitleSimilarity повертає Jaro-Winkler схожість нормалізованих назв (0.0–1.0).
func TitleSimilarity(a, b string) float64 {
	a = normalizeForCompare(a)
	b = normalizeForCompare(b)
	if a == "" || b == "" {
		return 0
	}
	return smetrics.JaroWinkler(a, b, 0.7, 4)
}

// fuzzyMatchScoreJW використовує Jaro-Winkler для порівняння рядків.
func fuzzyMatchScoreJW(a, b string) int {
	if a == "" || b == "" {
		return 0
	}

	score := smetrics.JaroWinkler(a, b, 0.7, 4)

	if score > 0.95 {
		return 150
	} else if score > 0.90 {
		return 120
	} else if score > 0.85 {
		return 80
	}

	return 0
}

// --- helpers ---

// --- РОЗУМНИЙ ПАРСИНГ ТА ГЕНЕРАЦІЯ КАНДИДАТІВ ---

var (
	reQuality             = regexp.MustCompile(`(?i)\b(1080p|720p|2160p|4k|8k|HDRip|BDRip|WEB-DLRip|WEB-DL|WEBRip|HDTV|HDTVRip|CAMRip|TS|DVDScr|DVDRip|BluRay|HDRezka|Line|\d{3,4}Mb)\b`)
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
	reProviderMetadata    = regexp.MustCompile(`(?i)(?:^|\s)AMZN(?:\s|$)`)
)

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
	s := cleanString(filename)
	year := reYear.FindStringIndex(s)
	if year == nil {
		return filename
	}
	if marker := reQuality.FindStringIndex(s[year[1]:]); marker != nil {
		if reSeason.MatchString(s[year[1]+marker[0]:]) {
			return filename
		}
		// Provider tags between the release year and quality marker are metadata.
		// Keep the same words intact in the title before the year.
		metadata := reProviderMetadata.ReplaceAllString(s[year[1]:year[1]+marker[0]], " ")
		prefix := strings.TrimSpace(s[:year[1]] + metadata)
		return strings.TrimSpace(reObservedReleaseTail.ReplaceAllString(prefix, ""))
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

// isCyrillicSeries перевіряє наявність специфічних маркерів серіалу
func isCyrillicSeries(filename string) bool {
	return reSeries.MatchString(filename)
}

// generateTitleCandidates формує кілька варіантів чистої назви для пошуку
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

// normalizeForCompare приводить рядок до нижнього регістру,
// замінює пунктуацію/пробіли на один пробіл
func normalizeForCompare(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		isAlphaNum := (r >= 'a' && r <= 'z') ||
			(r >= '0' && r <= '9') ||
			unicode.Is(unicode.Cyrillic, r)

		if isAlphaNum {
			b.WriteRune(r)
			prevSpace = false
		} else if !prevSpace {
			b.WriteRune(' ')
			prevSpace = true
		}
	}
	return strings.TrimSpace(b.String())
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
