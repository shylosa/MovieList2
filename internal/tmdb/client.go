package tmdb

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"movielist-app/internal/config"
	"movielist-app/internal/utils"

	"golang.org/x/time/rate"
)

const (
	baseURL      = "https://api.themoviedb.org/3"
	imageBaseURL = "https://image.tmdb.org/t/p/w500"
)

var (
	ErrNotFound            = errors.New("TMDB HTTP 404: resource not found")
	reLatinOnly            = regexp.MustCompile(`^[a-zA-Z0-9\s\-\:\.,!?']+$`)
	reInvalidFilenameChars = regexp.MustCompile(`[^\w\-]`)
	reIMDBIDExact          = regexp.MustCompile(`(?i)^tt\d{7,10}$`)
	reTranslitWords        = regexp.MustCompile(`[a-z]+`)
	homoglyphToLatin       = strings.NewReplacer(
		"а", "a", "о", "o", "е", "e", "с", "c", "р", "p", "х", "x", "у", "y", "і", "i",
		"А", "A", "О", "O", "Е", "E", "С", "C", "Р", "P", "Х", "X", "У", "Y", "І", "I",
	)
	homoglyphToCyrillic = strings.NewReplacer(
		"a", "а", "o", "о", "e", "е", "c", "с", "p", "р", "x", "х", "y", "у", "i", "і",
		"A", "А", "O", "О", "E", "Е", "C", "С", "P", "Р", "X", "Х", "Y", "У", "I", "І",
	)
)

type redactedError struct{ err error }

func (e redactedError) Error() string { return maskAPIKey(e.err.Error()) }
func (e redactedError) Unwrap() error { return e.err }

func redactAPIKeyError(err error) error {
	if err == nil {
		return nil
	}
	return redactedError{err: err}
}

func maskAPIKey(rawURL string) string {
	// 🟢 ОПТИМІЗАЦІЯ: Простий Replace працює швидше ніж повний парсинг URL
	// Знаходимо api_key=... та замінюємо на маску
	if idx := strings.Index(rawURL, "api_key="); idx != -1 {
		endIdx := strings.Index(rawURL[idx:], "&")
		if endIdx == -1 {
			return rawURL[:idx+8] + "***MASKED***"
		}
		return rawURL[:idx+8] + "***MASKED***" + rawURL[idx+endIdx:]
	}
	return rawURL
}

// Client — HTTP-клієнт для TMDB API
type Client struct {
	client       *http.Client
	transport    *http.Transport
	apiKey       string
	postersDir   string
	posterRefDir string
	mediaRoot    string
	mediaRoots   []string
	mediaRootMu  sync.RWMutex
	rateLimiter  *rate.Limiter

	searchCalls  atomic.Int64
	detailsCalls atomic.Int64
}

func NewClient(cfg *config.Config) *Client {
	// 🟢 ХІРУРГІЧНЕ ВТРУЧАННЯ: Логуємо критичну помилку, якщо директорію не створено
	if err := os.MkdirAll(cfg.PostersDir, 0755); err != nil {
		slog.Error("failed_to_create_posters_dir", slog.String("dir", cfg.PostersDir), slog.Any("error", err))
	}

	transport := &http.Transport{
		MaxIdleConns:       10,
		IdleConnTimeout:    90 * time.Second,
		DisableCompression: false,
	}

	return &Client{
		client: &http.Client{
			Timeout:   15 * time.Second,
			Transport: transport,
		},
		transport:    transport,
		apiKey:       cfg.TMDBAPIKey,
		postersDir:   cfg.PostersDir,
		posterRefDir: cfg.PosterReference(cfg.PostersDir),
		mediaRoot:    cfg.MediaFolderPath,
		mediaRoots:   append(append([]string(nil), cfg.ScanRoots()...), cfg.MediaSources...),
		// 🟡 ХІРУРГІЧНЕ ВТРУЧАННЯ: 20 req/s (1 запит кожні 50мс), burst 5.
		// Ідеальний баланс між швидкістю і безпекою від 429 помилок.
		rateLimiter: rate.NewLimiter(rate.Every(50*time.Millisecond), 5),
	}
}

func (c *Client) Close() {
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

func (c *Client) SetTransport(tr http.RoundTripper) {
	c.client.Transport = tr
}

func (c *Client) SetMediaRoot(root string) {
	c.mediaRootMu.Lock()
	c.mediaRoot = root
	c.mediaRoots = []string{root}
	c.mediaRootMu.Unlock()
}

func (c *Client) SetMediaRoots(anchor string, roots []string) {
	c.mediaRootMu.Lock()
	defer c.mediaRootMu.Unlock()
	c.mediaRoot = anchor
	c.mediaRoots = append([]string(nil), roots...)
}

func (c *Client) mediaRootForFile(path string) string {
	c.mediaRootMu.RLock()
	defer c.mediaRootMu.RUnlock()
	for _, root := range c.mediaRoots {
		if config.PathWithin(root, path) {
			return root
		}
	}
	return c.mediaRoot
}

func (c *Client) mediaRootPath() string {
	c.mediaRootMu.RLock()
	defer c.mediaRootMu.RUnlock()
	return c.mediaRoot
}

// ResetRequestMetrics — скидає лічильники HTTP-запитів між операціями.
// Результатів TMDB клієнт не кешує, тому очищати нема чого.
func (c *Client) ResetRequestMetrics() {
	c.searchCalls.Store(0)
	c.detailsCalls.Store(0)
	slog.Info("tmdb_metrics_reset")
}

type RequestMetrics struct{ SearchCalls, DetailsCalls int64 }

func (c *Client) RequestMetrics() RequestMetrics {
	return RequestMetrics{c.searchCalls.Load(), c.detailsCalls.Load()}
}

func (c *Client) waitForRateLimit(ctx context.Context) error {
	return c.rateLimiter.Wait(ctx)
}

func searchCancellation(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return nil
}

func (c *Client) doRequestWithRetry(ctx context.Context, url string, target any) error {
	const maxRetries = 3
	backoff := 1 * time.Second

	for attempt := 0; attempt < maxRetries; attempt++ {
		err := c.doRequestAttempt(ctx, url, target, attempt+1)
		if canceled := searchCancellation(ctx, err); canceled != nil {
			return canceled
		}
		if err == nil {
			return nil
		}

		// 🔴 ХІРУРГІЧНЕ ВТРУЧАННЯ: Якщо ресурс не знайдено (404), не робимо ретраї
		if errors.Is(err, ErrNotFound) {
			return err
		}

		// Якщо це остання спроба або контекст скасований, повертаємо помилку
		if attempt == maxRetries-1 {
			return err
		}

		utils.LoggerWithTrace(ctx).Warn("tmdb_request_attempt_failed",
			slog.Int("attempt", attempt+1),

			slog.Any("error", err),
			slog.Duration("backoff", backoff),
		)
		timer := time.NewTimer(backoff)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
		backoff *= 2 // експоненціальний backoff
	}
	// This line is unreachable: the last iteration always returns at the if-block above.
	// Keeping an explicit error return to prevent silent success if logic changes.
	return errors.New("doRequestWithRetry: exhausted all retries")
}

// FetchFromFilename — точка входу для сирого імені файлу.
// Парсить ім'я, визначає стратегію і запускає каскадний пошук.
func (c *Client) FetchFromFilename(ctx context.Context, filename string) (*MovieInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parsed := ParseFilename(filename)
	return c.FetchFromParsed(ctx, parsed, filename)
}

func (c *Client) FetchFromParsed(ctx context.Context, parsed ParsedFile, filename string) (*MovieInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 🟢 ДОДАНО: Очищуємо омогліфи одразу після парсингу
	parsed.CleanTitle = resolveHomoglyphs(parsed.CleanTitle)

	utils.LoggerWithTrace(ctx).Info("filename_parsed",
		slog.String("filename", filename),
		slog.String("clean_title", parsed.CleanTitle),
		slog.Int("year", parsed.Year),
		slog.String("media_type", string(parsed.MediaType)),
		slog.String("imdb_id", parsed.IMDBID),
	)

	// IMDb ID має пріоритет над пошуком за назвою. Два однойменні твори
	// можуть мати однаковий title/year/type, але різні IMDb identities.
	var imdbErr error
	if parsed.IMDBID != "" {
		info, err := c.tryFindByIMDB(ctx, parsed.IMDBID, filename)
		if canceled := searchCancellation(ctx, err); canceled != nil {
			return nil, canceled
		}
		if err == nil && info != nil {
			utils.LoggerWithTrace(ctx).Info("imdb_match_found", slog.String("imdb_id", parsed.IMDBID), slog.String("title", info.TitleUA))
			return info, nil
		}
		if err != nil {
			imdbErr = fmt.Errorf("TMDB /find: %w", err)
			utils.LoggerWithTrace(ctx).Warn("imdb_lookup_failed", slog.Any("error", imdbErr))
		}
	}

	if parsed.CleanTitle == "" {
		utils.LoggerWithTrace(ctx).Warn("empty_title_after_parsing", slog.String("filename", filename))
		return nil, imdbErr
	}

	if parsed.Year > 0 {
		fileTitle := parsed.CleanTitle
		if parsed.MediaType == MediaTypeTV {
			// Grouped TV searches can substitute a folder title for the filename title.
			fileTitle = ParseFilename(filename).CleanTitle
		}
		if title := normalizeForCompare(fileTitle); title != "" {
			ctx = context.WithValue(ctx, fileMovieMatchesKey{}, &fileMovieMatches{title: title, year: parsed.Year})
		}
	}

	info, err := c.runPipeline(ctx, parsed, filename)
	if canceled := searchCancellation(ctx, err); canceled != nil {
		return nil, canceled
	}
	if info != nil {
		return info, nil
	}
	if err := cmp.Or(imdbErr, err); err != nil {
		return nil, err
	}
	return c.searchExactAfterMiss(ctx, parsed, filename)
}

// searchExactAfterMiss retries localized titles only after ordinary recognition
// has exhausted its fallbacks. It uses the parsed type and keeps the target year
// for verification even though the supplemental requests omit the year filter.
func (c *Client) searchExactAfterMiss(ctx context.Context, parsed ParsedFile, filename string) (*MovieInfo, error) {
	if parsed.MediaType == MediaTypeMovie && isCyrillicSeries(filename) {
		parsed.MediaType = MediaTypeTV
	}
	if parsed.MediaType != MediaTypeMovie && parsed.MediaType != MediaTypeTV {
		return nil, ctx.Err()
	}
	logger := utils.LoggerWithTrace(ctx)
	search := func(query string, locales []string) (*MovieInfo, error) {
		if !utils.HasCyrillic(query) {
			return nil, ctx.Err()
		}
		attempt := searchAttempt{query: query, targetYear: parsed.Year, mediaType: parsed.MediaType}
		logger.Debug("exact_fallback_query", slog.String("query", query), slog.Any("locales", locales), slog.String("media_type", string(parsed.MediaType)))
		info, err := c.searchAndFetchInLocales(ctx, attempt, filename, parsed, locales, true)
		if canceled := searchCancellation(ctx, err); canceled != nil {
			return nil, canceled
		}
		if err != nil {
			// Failure of an optional lookup preserves the ordinary clean miss.
			logger.Warn("exact_fallback_failed", slog.Any("error", err))
		}
		if info != nil {
			logger.Info("exact_fallback_resolved", slog.Int("tmdb_id", info.TMDBID), slog.String("media_type", string(info.MediaType)))
		}
		return info, nil
	}

	title := cleanReleaseTitle(parsed.CleanTitle, filepath.Base(filename))
	en := []string{"en-US"}
	if utils.HasCyrillic(title) {
		return search(title, en)
	}
	variants, _, _ := transliterationVariantsForFile(parsed, filename)
	for _, variant := range variants {
		if info, err := search(variant, en); info != nil || err != nil {
			return info, err
		}
	}
	// Use the same conservative spelling variant as the manual candidate search.
	if len(variants) > 0 {
		return search(softSignTransliteration(title), []string{"uk-UA", "ru-RU", "en-US"})
	}
	return nil, ctx.Err()
}

type imdbFindResponse struct {
	MovieResults []tmdbSearchResult `json:"movie_results"`
	TvResults    []tmdbSearchResult `json:"tv_results"`
}

func (r *imdbFindResponse) UnmarshalJSON(data []byte) error {
	type payload imdbFindResponse
	var fresh payload
	if err := json.Unmarshal(data, &fresh); err != nil {
		return err
	}
	if fresh.MovieResults == nil && fresh.TvResults == nil {
		return errors.New("missing IMDb result lists")
	}
	*r = imdbFindResponse(fresh)
	return nil
}

func (c *Client) tryFindByIMDB(ctx context.Context, imdbID, originalFilename string) (*MovieInfo, error) {
	// 🟡 ХІРУРГІЧНЕ ВТРУЧАННЯ: Додаємо language=uk-UA для отримання офіційної української назви
	url := fmt.Sprintf("%s/find/%s?api_key=%s&external_source=imdb_id&language=uk-UA", baseURL, imdbID, c.apiKey)

	var resp imdbFindResponse
	if err := c.doRequestWithRetry(ctx, url, &resp); err != nil {
		return nil, err
	}

	if len(resp.MovieResults) > 0 {
		return c.getMovieDetails(ctx, resp.MovieResults[0].ID, originalFilename)
	}
	if len(resp.TvResults) > 0 {
		return c.getTVDetails(ctx, resp.TvResults[0].ID, originalFilename)
	}
	return nil, nil
}

// FetchByIMDB resolves an authoritative IMDb identifier through TMDB /find.
// It deliberately bypasses title scoring and filename-year verification.
func (c *Client) FetchByIMDB(ctx context.Context, imdbID, originalFilename string) (*MovieInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	imdbID = strings.ToLower(strings.TrimSpace(imdbID))
	if !reIMDBIDExact.MatchString(imdbID) {
		return nil, fmt.Errorf("invalid IMDb ID %q", imdbID)
	}
	return c.tryFindByIMDB(ctx, imdbID, originalFilename)
}

// FetchByCleanTitle — точка входу після Gemini.
// Назва вже чиста (EN), парсинг не потрібен.
func (c *Client) FetchByCleanTitle(ctx context.Context, title, year string, mediaType MediaType) (*MovieInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(title) == "" {
		return nil, nil
	}

	parsed := ParsedFile{
		OriginalName: title,
		CleanTitle:   title,
		MediaType:    mediaType,
		// 🟠 ВИПРАВЛЕННЯ: Динамічне визначення мови замість хардкоду TitleLangLatin
		TitleLang: detectLanguage(title),
	}

	if year != "" {
		parsed.Year = mustAtoi(year)
	}

	utils.LoggerWithTrace(ctx).Info("gemini_resolve_search",
		slog.String("title", title),
		slog.Int("year", parsed.Year),
		slog.String("type", string(mediaType)),
	)

	// 🟠 ВИПРАВЛЕННЯ: Замість searchDirectly використовуємо runPipeline,
	// щоб відпрацювала транслітерація, якщо Gemini повернув трансліт
	return c.runPipeline(ctx, parsed, title)
}

// runPipeline — повний каскад для сирого файлу
func (c *Client) runPipeline(ctx context.Context, parsed ParsedFile, originalFilename string) (*MovieInfo, error) {
	ctx = withSearchAttempts(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch parsed.TitleLang {
	case TitleLangCyrillic:
		return c.pipelineCyrillic(ctx, parsed, originalFilename)
	default:
		return c.pipelineLatin(ctx, parsed, originalFilename)
	}
}

// pipelineLatin — стратегія для латинських назв:
// 1. TMDB напряму (з роком якщо є)
// 2. TMDB без року
// 3. Транслітерація → кирилиця → TMDB (для рос транслітів типу "Vrag", "Ella Makkej")
// 4. Сигнал "потрібен Gemini" (nil, nil)
func (c *Client) pipelineLatin(ctx context.Context, parsed ParsedFile, originalFilename string) (*MovieInfo, error) {
	// Спроби 1-2: пряма EN назва
	info, firstErr := c.SearchWithFallbacks(ctx, parsed, originalFilename)
	if canceled := searchCancellation(ctx, firstErr); canceled != nil {
		return nil, canceled
	}
	if info != nil {
		return info, nil
	}

	// Спроба 3: lat→cyr лише за достатніх фонетичних ознак слов'янського
	// трансліту. Звичайні англійські назви не витрачають додаткові запити.
	variants, score, markers := transliterationVariantsForFile(parsed, originalFilename)
	if score < transliterationMinScore {
		return nil, cmp.Or(ctx.Err(), firstErr)
	}
	utils.LoggerWithTrace(ctx).Info("transliteration_detected", slog.Int("score", score), slog.Any("markers", markers))
	for variantIndex, cyrillicTitle := range variants {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cyrParsed := parsed
		cyrParsed.CleanTitle = cyrillicTitle
		cyrParsed.TitleLang = TitleLangCyrillic
		info, err := c.SearchWithFallbacks(ctx, cyrParsed, originalFilename)
		if canceled := searchCancellation(ctx, err); canceled != nil {
			return nil, canceled
		}
		if info != nil {
			utils.LoggerWithTrace(ctx).Info("transliteration_resolved", slog.String("original_query", parsed.CleanTitle), slog.String("variant", cyrillicTitle), slog.Int("variant_attempts", variantIndex+1), slog.Int("score", score), slog.Int("tmdb_id", info.TMDBID), slog.String("media_type", string(info.MediaType)), slog.String("year", info.Year))
			return info, nil
		}
		firstErr = cmp.Or(firstErr, err)
	}

	// Спроби вичерпано — Gemini на рівні вище
	return nil, cmp.Or(ctx.Err(), firstErr)
}

// pipelineCyrillic — стратегія для кириличних назв:
// 1. TMDB напряму (з роком якщо є)
// 2. TMDB без року
// 3. Транслітерація кирилиця → латиниця → TMDB (en-US індекс)
// 4. Сигнал "потрібен Gemini" (nil, nil)
func (c *Client) pipelineCyrillic(ctx context.Context, parsed ParsedFile, originalFilename string) (*MovieInfo, error) {
	info, firstErr := c.SearchWithFallbacks(ctx, parsed, originalFilename)
	if canceled := searchCancellation(ctx, firstErr); canceled != nil {
		return nil, canceled
	}
	if info != nil {
		return info, nil
	}

	latinTitle := cyrillicToLatin(parsed.CleanTitle)
	if latinTitle != parsed.CleanTitle {
		utils.LoggerWithTrace(ctx).Info("cyrillic_to_latin_translit",
			slog.String("original", parsed.CleanTitle),
			slog.String("converted", latinTitle),
		)

		latinParsed := parsed
		latinParsed.CleanTitle = latinTitle
		latinParsed.TitleLang = TitleLangLatin

		info, err := c.SearchWithFallbacks(ctx, latinParsed, originalFilename)
		if canceled := searchCancellation(ctx, err); canceled != nil {
			return nil, canceled
		}
		if info != nil {
			return info, nil
		}
		firstErr = cmp.Or(firstErr, err)
	}

	return nil, cmp.Or(ctx.Err(), firstErr)
}

// searchDirectly was removed — runPipeline is used to ensure transliteration paths are exercised.

func verifySearchYear(ctx context.Context, info *MovieInfo, parsed ParsedFile) bool {
	if parsed.Year <= 0 {
		return true
	}
	if info.Year == "" {
		info.Year = strconv.Itoa(parsed.Year)
	}
	foundYear := mustAtoi(info.Year)
	// Для серіалу рік у файлі може належати сезону, випущеному після старту шоу.
	if foundYear <= 0 || (parsed.MediaType == MediaTypeTV && foundYear <= parsed.Year) || abs(foundYear-parsed.Year) <= 2 {
		return true
	}
	utils.LoggerWithTrace(ctx).Warn("year_mismatch_blocking", "tmdb_id", info.TMDBID, "media_type", info.MediaType, "reason_code", "year_mismatch",
		slog.String("title", info.TitleEN),
		slog.Int("found_year", foundYear),
		slog.Int("expected_year", parsed.Year),
	)
	return false
}

// --- Транслітерація латиниця → кирилиця (рос) ---

// latinToCyrillic конвертує рядок з латинського транслітерату у кирилицю.
// Обробляє діграфи першими, потім одиночні символи.
// "Vrag" → "Враг", "Ella Makkej" → "Элла Маккей", "Banshi" → "Банши"
func latinToCyrillic(s string) string {
	// Якщо рядок вже містить кирилицю — не чіпаємо
	for _, r := range s {
		if isCyrillic(r) {
			return s
		}
	}

	lower := strings.ToLower(s)
	var result strings.Builder
	runes := []rune(lower)
	origRunes := []rune(s) // 👈 Виносимо за межі циклу — виключаємо heap-алокацію на кожній ітерації
	i := 0

	for i < len(runes) {
		matched := false
		for width := min(4, len(runes)-i); width >= 2; width-- {
			sequence := string(runes[i : i+width])
			cyr, ok := transliterationMap[sequence]
			if ok && transliterationSuffixOnly[sequence] && i+width < len(runes) && isASCIILetter(runes[i+width]) {
				continue
			}
			if ok {
				// Зберігаємо регістр першого символу оригіналу
				if i < len(origRunes) && isUpper(origRunes[i]) {
					result.WriteString(strings.ToUpper(cyr))
				} else {
					result.WriteString(cyr)
				}
				i += width
				matched = true
				break
			}
		}
		if matched {
			continue
		}

		// Одиночний символ
		ch := string(runes[i])
		if cyr, ok := monographMap[ch]; ok {
			if i < len(origRunes) && isUpper(origRunes[i]) {
				result.WriteString(strings.ToUpper(cyr))
			} else {
				result.WriteString(cyr)
			}
		} else {
			// Невідомий символ (пробіл, цифра, пунктуація) — залишаємо як є
			result.WriteRune(runes[i])
		}
		i++
	}

	converted := result.String()

	// 🟢 Використовуємо глобальний скомпільований Replacer (O(n) складність, нуль зайвих аллокацій)
	converted = cyrillicReplacer.Replace(converted)

	// Якщо конвертація не дала кирилиці — повертаємо оригінал
	hasCyr := false
	for _, r := range converted {
		if isCyrillic(r) {
			hasCyr = true
			break
		}
	}
	if !hasCyr {
		return s
	}
	return converted
}

const transliterationMinScore = 4

func isLikelySlavicTransliteration(title string) (int, []string) {
	lowerTitle := strings.ToLower(strings.TrimSpace(title))
	if lowerTitle == "" || utils.HasCyrillic(title) || len([]rune(title)) < 4 || strings.Contains(lowerTitle, "://") || (strings.HasPrefix(lowerTitle, "tt") && len(lowerTitle) > 2 && strings.IndexFunc(lowerTitle[2:], func(r rune) bool { return r < '0' || r > '9' }) == -1) {
		return 0, nil
	}
	words := reTranslitWords.FindAllString(lowerTitle, -1)
	seen := make(map[string]bool)
	markers := make([]string, 0, 6)
	score := 0
	add := func(marker string, weight int) {
		if !seen[marker] {
			seen[marker] = true
			markers = append(markers, marker)
			score += weight
		}
	}
	for _, word := range words {
		for _, marker := range []string{"shch", "sch"} {
			if strings.Contains(word, marker) {
				add(marker, 4)
			}
		}
		for _, marker := range []string{"zh", "kh", "ts", "lja", "lju", "lje", "njo", "nja", "nju", "nje", "lj", "nj", "ja", "ju", "je", "jo", "ej"} {
			if strings.Contains(word, marker) {
				add(marker, 3)
			}
		}
		if strings.Contains(word, "j") {
			add("j", 2)
		}
		for _, marker := range []string{"ya", "yu", "yo", "ye"} {
			if strings.Contains(word, marker) {
				add(marker, 2)
			}
		}
		for _, suffix := range []string{"nyi", "aya", "ogo", "enie", "yi", "yj", "iy", "ij", "yy", "oe", "oj"} {
			if strings.HasSuffix(word, suffix) {
				add("-"+suffix, 2)
			}
		}
	}
	sort.Strings(markers)
	return score, markers
}

func transliterationVariants(title string) []string {
	if score, _ := isLikelySlavicTransliteration(title); score < transliterationMinScore {
		return nil
	}
	converted := strings.TrimSpace(latinToCyrillic(title))
	if converted == "" || strings.EqualFold(converted, title) {
		return nil
	}
	return []string{converted}
}

var missingSoftSignSuffix = regexp.MustCompile(`(?i)(al)(nyj)\b`)

// Some release names omit the apostrophe in the Slavic suffix -al'nyj.
// Callers only use this additional variant after detecting transliteration.
func softSignTransliteration(title string) string {
	withSoftSign := missingSoftSignSuffix.ReplaceAllString(title, `${1}'${2}`)
	if withSoftSign == title {
		return ""
	}
	return latinToCyrillic(withSoftSign)
}

// transliterationVariantsForFile applies release-name cleanup before conversion.
// Shorter candidates are tried first so contextual suffixes such as a part marker
// do not contaminate the localized title, while the original parsed title remains
// available as a bounded fallback.
func transliterationVariantsForFile(parsed ParsedFile, originalFilename string) ([]string, int, []string) {
	sources := generateTitleCandidates(parsed.CleanTitle, filepath.Base(originalFilename))
	sort.SliceStable(sources, func(i, j int) bool {
		return len([]rune(sources[i])) < len([]rune(sources[j]))
	})

	variants := make([]string, 0, 2)
	seen := make(map[string]bool)
	bestScore := 0
	var bestMarkers []string
	for _, source := range sources {
		score, markers := isLikelySlavicTransliteration(source)
		if score < transliterationMinScore {
			continue
		}
		if score > bestScore {
			bestScore = score
			bestMarkers = markers
		}
		converted := strings.TrimSpace(latinToCyrillic(source))
		key := strings.ToLower(converted)
		if converted == "" || strings.EqualFold(converted, source) || seen[key] {
			continue
		}
		seen[key] = true
		variants = append(variants, converted)
		if len(variants) == 2 {
			break
		}
	}
	return variants, bestScore, bestMarkers
}

// TransliterationHint returns a deterministic localized-title hint for AI.
func TransliterationHint(title string) string {
	variants := transliterationVariants(title)
	if len(variants) == 0 {
		return ""
	}
	return variants[0]
}

// TransliterationHintFromPath returns the cleanest bounded hint available from
// both the parsed title and release filename context.
func TransliterationHintFromPath(path string) string {
	parsed := ParseFilename(path)
	variants, _, _ := transliterationVariantsForFile(parsed, path)
	if len(variants) == 0 {
		return ""
	}
	return variants[0]
}

func isASCIILetter(r rune) bool { return r >= 'a' && r <= 'z' }

// cyrillicToLatin конвертує кириличну назву в латиницю для пошуку TMDB.
// "Слово Пацана" → "Slovo Patsana", "Скарпетта" → "Skarpetta"
func cyrillicToLatin(s string) string {
	converted := utils.CyrillicToLatin(s)
	return strings.TrimSpace(reSpaceFallback.ReplaceAllString(converted, " "))
}

// digraphMap — двосимвольні комбінації (порядок важливий: обробляються першими)
var transliterationMap = map[string]string{
	"shch": "щ", "sch": "щ",
	"lja": "ля", "lju": "лю", "lje": "ле", "ljo": "лё",
	"nja": "ня", "nju": "ню", "nje": "не", "njo": "нё",
	"sh": "ш",
	"ch": "ч",
	"zh": "ж",
	"kh": "х",
	"ts": "ц",
	"ya": "я",
	"ju": "ю",
	"ja": "я",
	"jo": "ё",
	"yu": "ю",
	"yo": "ё",
	"ye": "е",
	"lj": "ль",
	"nj": "нь",
	"yi": "ий",
	"yj": "ый",
	"ij": "ий",
	"iy": "ий",
	"yy": "ый",
	"ej": "ей", // Makkej → Маккей
	"ck": "кк", // Makkej → Маккей
}

var transliterationSuffixOnly = map[string]bool{"yi": true, "yj": true, "ij": true, "iy": true, "yy": true}

// monographMap — одиночні символи
var monographMap = map[string]string{
	"a": "а",
	"b": "б",
	"v": "в",
	"g": "г",
	"d": "д",
	"e": "е",
	"z": "з",
	"i": "и",
	"j": "й",
	"k": "к",
	"l": "л",
	"m": "м",
	"n": "н",
	"o": "о",
	"p": "п",
	"r": "р",
	"s": "с",
	"t": "т",
	"u": "у",
	"f": "ф",
	"y": "ы",
	"x": "кс",
	"q": "к",
	"w": "в",
	"h": "х",
	// 🟡 ХІРУРГІЧНЕ ВТРУЧАННЯ: 'c' у трансліті це майже завжди 'ц'. Для 'к' у нас і так спрацюють 'k' та 'q'.
	"c": "ц",
	"'": "ь",
}

// cyrillicCorrections — пост-корекція популярних "піратських" транслітів
// (повернення втрачених м'яких знаків тощо)
var cyrillicCorrections = map[string]string{
	"маленк": "маленьк",
	"болш":   "больш",
	"силн":   "сильн",
	"филм":   "фильм",
	"ден ":   "день ",
	"тма":    "тьма",
	"цар ":   "царь ",
	"телств": "тельств",
	"телст":  "тельст",
	"телск":  "тельск",
}

var cyrillicReplacer *strings.Replacer

func init() {
	// Ініціалізуємо Replacer один раз на старті програми
	args := make([]string, 0, len(cyrillicCorrections)*4)
	for k, v := range cyrillicCorrections {
		args = append(args, k, v)
		if len(k) > 0 {
			// Title Case (для слів з великої літери)
			titleK := strings.ToUpper(string([]rune(k)[0])) + string([]rune(k)[1:])
			titleV := strings.ToUpper(string([]rune(v)[0])) + string([]rune(v)[1:])
			args = append(args, titleK, titleV)
		}
	}
	cyrillicReplacer = strings.NewReplacer(args...)
}

func isUpper(r rune) bool {
	return r >= 'A' && r <= 'Z'
}

// --- HTTP helpers ---

func (c *Client) doRequest(ctx context.Context, url string, target any) error {
	return c.doRequestAttempt(ctx, url, target, 1)
}

func (c *Client) doRequestAttempt(ctx context.Context, url string, target any, attempt int) (requestErr error) {
	if err := c.waitForRateLimit(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fmt.Errorf("doRequest: %w", err)
	}
	path := req.URL.Path
	if strings.HasSuffix(path, "/search/movie") || strings.HasSuffix(path, "/search/tv") {
		c.searchCalls.Add(1)
	} else if isDetailsRequestPath(path) {
		c.detailsCalls.Add(1)
	}

	started := time.Now()
	status := 0
	defer func() {
		utils.LogRequest(ctx, "tmdb", tmdbRequestCategory(path), started, status, requestErr,
			"attempt", attempt, "retry", attempt > 1)
	}()
	resp, err := c.client.Do(req)
	if resp != nil {
		status = resp.StatusCode
	}
	if err != nil {
		return fmt.Errorf("doRequest: %w", redactAPIKeyError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return ErrNotFound
		}
		return fmt.Errorf("TMDB HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read TMDB response: %w", err)
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("invalid TMDB response: %w", err)
	}
	return nil
}

func tmdbRequestCategory(path string) string {
	switch {
	case strings.HasPrefix(path, "/3/search/"):
		return "search"
	case isDetailsRequestPath(path):
		return "details"
	case strings.HasSuffix(path, "/alternative_titles"), strings.HasSuffix(path, "/alternative_names"):
		return "alternative_titles"
	case strings.HasSuffix(path, "/translations"):
		return "translations"
	case strings.HasPrefix(path, "/3/find/"):
		return "find"
	case strings.HasSuffix(path, "/images"):
		return "images"
	default:
		return "other"
	}
}

func isDetailsRequestPath(path string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 3 || parts[0] != "3" || (parts[1] != "movie" && parts[1] != "tv") {
		return false
	}
	_, err := strconv.Atoi(parts[2])
	return err == nil
}

func (c *Client) DownloadPoster(ctx context.Context, posterURL, filename string) (_ string, requestErr error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	flatName := strings.NewReplacer("\\", "_", "/", "_").Replace(filename)
	// Безпечне ім'я файлу — прибираємо все крім букв, цифр і дефісу
	safeName := reInvalidFilenameChars.ReplaceAllString(filepath.Base(flatName), "_")
	name := safeName + ".jpg"
	path := filepath.Join(c.postersDir, name)
	refDir := c.posterRefDir
	if refDir == "" {
		refDir = c.postersDir
	}
	reference := filepath.Join(refDir, name)

	// Вже є на диску — не качаємо повторно
	if _, err := os.Stat(path); err == nil {
		return reference, nil
	}

	req, err := http.NewRequestWithContext(ctx, "GET", posterURL, nil)
	if err != nil {
		return "", err
	}

	started := time.Now()
	status := 0
	defer func() {
		utils.LogRequest(ctx, "tmdb", "posters", started, status, requestErr, "attempt", 1, "retry", false)
	}()
	resp, err := c.client.Do(req)
	if resp != nil {
		status = resp.StatusCode
	}
	if err != nil {
		return "", fmt.Errorf("download poster error: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download poster: HTTP %d", resp.StatusCode)
	}
	f, err := os.CreateTemp(c.postersDir, ".poster-*.tmp")
	if err != nil {
		return "", err
	}
	tempPath := f.Name()
	keepTemp := true
	defer func() {
		_ = f.Close()
		if keepTemp {
			_ = os.Remove(tempPath)
		}
	}()

	written, err := io.Copy(f, resp.Body)
	if err != nil {
		return "", err
	}
	if written == 0 {
		return "", errors.New("download poster: empty response body")
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tempPath, path); err != nil {
		// Another concurrent download may have completed first.
		if _, statErr := os.Stat(path); statErr == nil {
			return reference, nil
		}
		return "", err
	}
	keepTemp = false
	return reference, nil
}

// mustAtoi — strconv.Atoi без помилки (повертає 0 при невалідному вводі)
func mustAtoi(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// resolveHomoglyphs нормалізує суміш кирилиці та латиниці (омогліфи).
// Зводить рядок до домінуючої абетки.
func resolveHomoglyphs(s string) string {
	lat, cyr := 0, 0
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			lat++
		} else if unicode.Is(unicode.Cyrillic, r) {
			cyr++
		}
	}

	// Якщо є суміш, застосовуємо заміну
	if lat > 0 && cyr > 0 {
		if lat >= cyr {
			return homoglyphToLatin.Replace(s)
		}
		return homoglyphToCyrillic.Replace(s)
	}
	return s
}

type tmdbAliasResponse struct {
	mediaType MediaType
	titles    []string
}

func (r *tmdbAliasResponse) UnmarshalJSON(data []byte) error {
	type alias struct {
		Title string `json:"title"`
	}
	var payload struct {
		Titles  []alias `json:"titles"`
		Results []alias `json:"results"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}
	items := payload.Titles
	if r.mediaType == MediaTypeTV {
		items = payload.Results
	}
	if items == nil {
		return errors.New("missing TMDB alternative title list")
	}
	r.titles = make([]string, 0, len(items))
	for _, item := range items {
		r.titles = append(r.titles, item.Title)
	}
	return nil
}

// getAlternativeTitles робить швидкий запит для отримання всіх аліасів
func (c *Client) getAlternativeTitles(ctx context.Context, id int, mediaType MediaType) ([]string, error) {
	url := fmt.Sprintf("%s/%s/%d/alternative_titles?api_key=%s", baseURL, mediaType, id, c.apiKey)
	resp := tmdbAliasResponse{mediaType: mediaType}
	if err := c.doRequestWithRetry(ctx, url, &resp); err != nil {
		return nil, err
	}
	return resp.titles, nil
}

// TMDB text search can match a translation absent from alternative_titles.
func (c *Client) findExactTranslatedTitle(ctx context.Context, mediaType MediaType, id int, normalizedTitle string) (string, error) {
	url := fmt.Sprintf("%s/%s/%d/translations?api_key=%s", baseURL, mediaType, id, c.apiKey)
	var resp struct {
		ID           int `json:"id"`
		Translations []struct {
			Data struct {
				Title string `json:"title"`
				Name  string `json:"name"`
			} `json:"data"`
		} `json:"translations"`
	}
	if err := c.doRequestWithRetry(ctx, url, &resp); err != nil {
		return "", fmt.Errorf("TMDB translations %s:%d: %w", mediaType, id, err)
	}
	if resp.ID != id || resp.Translations == nil {
		return "", fmt.Errorf("invalid TMDB translations for %s:%d", mediaType, id)
	}
	for _, translation := range resp.Translations {
		title := coalesce(translation.Data.Title, translation.Data.Name)
		if title != "" && normalizeForCompare(title) == normalizedTitle {
			return title, nil
		}
	}
	return "", nil
}
