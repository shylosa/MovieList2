package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
	var authorization *AuthorizationError
	if errors.As(err, &authorization) {
		return authorization
	}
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
			if attempt > 0 && errors.Is(err, errScanAPIStopped) ||
				attempt < maxRetries-1 && !errors.Is(err, errScanAPIStopped) {
				countStoppedRetry(ctx)
			}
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
		case <-ScanAPIDone(ctx):
			timer.Stop()
			countStoppedRetry(ctx)
			return context.Canceled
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
	info, _, err := c.RecognizeFromParsed(ctx, parsed, filename)
	return info, err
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

func (c *Client) tryFindByIMDB(ctx context.Context, imdbID, originalFilename string, preferredType MediaType) (*MovieInfo, error) {
	// 🟡 ХІРУРГІЧНЕ ВТРУЧАННЯ: Додаємо language=uk-UA для отримання офіційної української назви
	url := fmt.Sprintf("%s/find/%s?api_key=%s&external_source=imdb_id&language=uk-UA", baseURL, imdbID, c.apiKey)

	var resp imdbFindResponse
	if err := c.doRequestWithRetry(ctx, url, &resp); err != nil {
		return nil, err
	}

	if preferredType == MediaTypeTV && len(resp.TvResults) > 0 {
		return c.getTVDetails(ctx, resp.TvResults[0].ID, originalFilename)
	}
	if preferredType == MediaTypeMovie && len(resp.MovieResults) > 0 {
		return c.getMovieDetails(ctx, resp.MovieResults[0].ID, originalFilename)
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
	return c.FetchByIMDBWithType(ctx, imdbID, originalFilename, "")
}

// FetchByIMDBWithType resolves an IMDb identifier through TMDB /find,
// preferring preferredType ("movie" or "tv") when both result lists are present.
func (c *Client) FetchByIMDBWithType(ctx context.Context, imdbID, originalFilename string, preferredType MediaType) (*MovieInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	imdbID = strings.ToLower(strings.TrimSpace(imdbID))
	if !reIMDBIDExact.MatchString(imdbID) {
		return nil, fmt.Errorf("invalid IMDb ID %q", imdbID)
	}
	return c.tryFindByIMDB(ctx, imdbID, originalFilename, preferredType)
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
				// Mid-word "yi" in Slavic transliteration represents "ы" (e.g. "Ryitsari" -> "Рыцари"),
				// while word-final "yi" stays the adjective suffix "-ий" (e.g. "Tretyi" -> "Третий").
				if sequence != "yi" {
					continue
				}
				cyr = "ы"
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
		for _, suffix := range []string{"nyi", "aya", "ogo", "enie", "yi", "yj", "iy", "ij", "yy", "oe", "oj", "jtes"} {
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

var manualReverseSource = regexp.MustCompile("(?i)^[a-z][a-z0-9'` -]+$")
var manualAdjective = regexp.MustCompile(`(?i)n(?:yiy|yi)\b`)
var manualCEnding = regexp.MustCompile(`(?i)ec\b`)
var manualInfinitive = regexp.MustCompile(`(?i)([aeiy]t)\b`)
var manualReflexiveTSYA = regexp.MustCompile(`(?i)ts(?:ya|ja)\b`)
var manualReflexiveVerb = regexp.MustCompile(`(?i)([a-z][aeiouy]las|[a-z]*(?:[aeiouy]j|[a-z][aeiouy])tes)\b`)
var manualSoftTM = regexp.MustCompile(`(?i)\b(t)(m[auy])\b`)
var manualCHJE = regexp.MustCompile(`(?i)chje`)
var manualTechnicalTitle = regexp.MustCompile(`(?i)^(?:tt\d{7,10}|(?:mkv|mp4|avi|mov|1080p|720p|2160p|4k|x26[45]|h26[45]|hevc|av1|web[ -]?dl|webrip|bdrip|hdtv|hdrip|sample|trailer|extras?)(?:[ -]+(?:mkv|mp4|avi|mov|1080p|720p|2160p|4k|x26[45]|h26[45]|hevc|av1|web[ -]?dl|webrip|bdrip|hdtv|hdrip|sample|trailer|extras?))*)$`)
var cyrillicYoReplacer = strings.NewReplacer("\u0451", "\u0435", "\u0401", "\u0415")

func foldCyrillicYo(s string) string {
	return cyrillicYoReplacer.Replace(s)
}

func manualReverseSpellings(title string) []string {
	source := strings.TrimSpace(title)
	if !manualReverseSource.MatchString(source) || manualTechnicalTitle.MatchString(source) {
		return nil
	}
	source = strings.ReplaceAll(source, "`", "'")
	lower := strings.ToLower(source)
	score, _ := isLikelySlavicTransliteration(source)
	source = manualAdjective.ReplaceAllString(source, "nyj")
	source = manualCEnding.ReplaceAllString(source, "ets")
	source = strings.ReplaceAll(source, "iyst", "ijst")
	primary := latinToCyrillic(manualCHJE.ReplaceAllStringFunc(source, func(match string) string {
		return match[:1] + "he"
	}))
	activeSource := source
	alternate := softSignTransliteration(source)
	if withSoftSign := manualSoftTM.ReplaceAllString(source, "${1}'${2}"); withSoftSign != source {
		alternate, primary = primary, latinToCyrillic(withSoftSign)
		activeSource = withSoftSign
	} else if withSoftVerb := manualReflexiveVerb.ReplaceAllString(source, "${1}'"); withSoftVerb != source {
		alternate, primary = primary, latinToCyrillic(manualCHJE.ReplaceAllStringFunc(withSoftVerb, func(match string) string {
			return match[:1] + "he"
		}))
		activeSource = withSoftVerb
	}
	if alternate == "" {
		if withSoftSign := applyManualInfinitive(source); withSoftSign != "" {
			alternate = latinToCyrillic(withSoftSign)
		}
	}
	if alternate == "" && manualReflexiveTSYA.MatchString(source) {
		withSoftReflexive := manualReflexiveTSYA.ReplaceAllStringFunc(source, func(match string) string {
			return match[:1] + "'" + match[1:]
		})
		alternate = latinToCyrillic(withSoftReflexive)
	}
	switch {
	case strings.Contains(lower, "chje"):
		alternate = strings.NewReplacer("\u0447\u0435", "\u0447\u044d", "\u0427\u0435", "\u0427\u044d").Replace(primary)
	case strings.HasPrefix(source, "e"):
		alternate = "\u044d" + strings.TrimPrefix(primary, "\u0435")
	case strings.HasPrefix(source, "E"):
		alternate = "\u042d" + strings.TrimPrefix(primary, "\u0415")
	case strings.Contains(lower, "ivka"):
		alternate = strings.ReplaceAll(primary, "\u0438\u0432\u043a\u0430", "\u0456\u0432\u043a\u0430")
	}
	if alternate == "" {
		if folded := foldCyrillicYo(primary); folded != primary {
			alternate = folded
		}
	}
	if (alternate == "" || activeSource != source) && score > 0 {
		if altSource := reverseCSpelling(activeSource); altSource != "" {
			alternate = latinToCyrillic(manualCHJE.ReplaceAllStringFunc(altSource, func(match string) string {
				return match[:1] + "he"
			}))
		}
	}
	if score == 0 {
		// Only consider the singular of a long final word in an English
		// title with a leading article. Keep the original query first.
		words := strings.Fields(lower)
		last := words[len(words)-1]
		if len(words) >= 3 && words[0] == "the" && len(last) >= 5 && strings.HasSuffix(last, "s") &&
			!strings.HasSuffix(last, "ss") && !strings.HasSuffix(last, "us") && !strings.HasSuffix(last, "is") {
			alternate = source[:len(source)-1]
		}
	}
	if alternate == "" || alternate == primary {
		return []string{primary}
	}
	return []string{primary, alternate}
}

func isASCIILetter(r rune) bool { return r >= 'a' && r <= 'z' }

// applyManualInfinitive appends a soft sign to words ending in -[aeiy]t unless
// the matched word itself contains bare 'c', so loanwords like "secret" fall
// through to reverseCSpelling instead of producing bogus "-ть" endings.
func applyManualInfinitive(source string) string {
	for _, word := range strings.Fields(source) {
		if manualInfinitive.MatchString(word) {
			if _, hasBareC := replaceBareCInWord(word); hasBareC {
				return ""
			}
		}
	}
	withSoftSign := manualInfinitive.ReplaceAllString(source, "${1}'")
	if withSoftSign == source {
		return ""
	}
	return withSoftSign
}

// reverseCSpelling generates a fallback Latin spelling where bare 'c' (outside
// polygraphs/digraphs such as shch, sch, ch, ck) is converted to 's' before
// front vowels (e, i, y) and 'k' elsewhere. When a title mixes Slavic-marked
// words with unmarked loanwords containing bare 'c', only the unmarked words
// are rewritten so Slavic 'c' -> 'ц' stays intact.
func reverseCSpelling(source string) string {
	type wordEdit struct {
		start, end int
		alt        string
		score      int
	}
	var edits []wordEdit
	var hasMarked, hasUnmarked bool

	for i := 0; i < len(source); {
		if !isASCIIAlphaByte(source[i]) {
			i++
			continue
		}
		start := i
		for i < len(source) && isASCIIAlphaByte(source[i]) {
			i++
		}
		word := source[start:i]
		alt, changed := replaceBareCInWord(word)
		if !changed {
			continue
		}
		score, _ := isLikelySlavicTransliteration(word)
		if score > 0 {
			hasMarked = true
		} else {
			hasUnmarked = true
		}
		edits = append(edits, wordEdit{start: start, end: i, alt: alt, score: score})
	}
	if len(edits) == 0 {
		return ""
	}

	var out strings.Builder
	pos := 0
	applied := false
	for _, edit := range edits {
		if hasMarked && hasUnmarked && edit.score > 0 {
			continue
		}
		out.WriteString(source[pos:edit.start])
		out.WriteString(edit.alt)
		pos = edit.end
		applied = true
	}
	if !applied {
		return ""
	}
	out.WriteString(source[pos:])
	return out.String()
}

func isASCIIAlphaByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func replaceBareCInWord(word string) (string, bool) {
	origRunes := []rune(word)
	lowerRunes := []rune(strings.ToLower(word))
	var out strings.Builder
	changed := false
	for i := 0; i < len(lowerRunes); {
		matched := false
		for width := min(4, len(lowerRunes)-i); width >= 2; width-- {
			seq := string(lowerRunes[i : i+width])
			_, ok := transliterationMap[seq]
			if ok && transliterationSuffixOnly[seq] && i+width < len(lowerRunes) && isASCIILetter(lowerRunes[i+width]) {
				continue
			}
			if ok {
				for _, r := range origRunes[i : i+width] {
					out.WriteRune(r)
				}
				i += width
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		if lowerRunes[i] == 'c' {
			rep := 'k'
			if i+1 < len(lowerRunes) && (lowerRunes[i+1] == 'e' || lowerRunes[i+1] == 'i' || lowerRunes[i+1] == 'y') {
				rep = 's'
			}
			if isUpper(origRunes[i]) {
				rep -= 'a' - 'A'
			}
			out.WriteRune(rep)
			changed = true
			i++
			continue
		}
		out.WriteRune(origRunes[i])
		i++
	}
	if !changed {
		return word, false
	}
	return out.String(), true
}

// digraphMap — двосимвольні комбінації (порядок важливий: обробляються першими)
var transliterationMap = map[string]string{
	"shch": "щ", "sch": "щ",
	"tsya": "тся", "tsja": "тся",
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
	"je": "е",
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
	"ck": "цк", // Dyrackaya → Дырацкая
}

var transliterationSuffixOnly = map[string]bool{"yi": true, "yj": true, "ij": true, "iy": true, "yy": true, "tsya": true, "tsja": true}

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
	"`": "ь",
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

func (c *Client) doRequestAttempt(ctx context.Context, rawURL string, target any, attempt int) (requestErr error) {
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		var parseErr *url.Error
		if errors.As(err, &parseErr) {
			// Malformed credentials may contain query delimiters. Drop the
			// complete URL while retaining the parse classification and cause.
			err = &url.Error{Op: parseErr.Op, Err: parseErr.Err}
		}
		return fmt.Errorf("doRequest: %w", redactAPIKeyError(err))
	}
	path := req.URL.Path
	api := req.URL.Hostname() == "api.themoviedb.org"
	var scope *ScanAuthorization
	requestCtx := ctx
	if api {
		scope = scanAuthorization(ctx)
	}
	if scope != nil {
		scope.startLogical(attempt)
		if scope.ctx.Err() != nil {
			return scope.reject(attempt)
		}
		child, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(scope.ctx, cancel)
		defer cancel()
		defer stop()
		requestCtx = child
		req = req.WithContext(requestCtx)
	}
	if err := c.waitForRateLimit(requestCtx); err != nil {
		if scope != nil && ScanAuthorizationError(ctx) != nil {
			return scope.reject(attempt)
		}
		return err
	}
	if err := requestCtx.Err(); err != nil {
		if scope != nil && ScanAuthorizationError(ctx) != nil {
			return scope.reject(attempt)
		}
		return err
	}
	if scope != nil {
		if err := scope.admit(ctx, attempt); err != nil {
			return err
		}
		defer scope.complete()
	}
	if strings.HasSuffix(path, "/search/movie") || strings.HasSuffix(path, "/search/tv") {
		c.searchCalls.Add(1)
	} else if isDetailsRequestPath(path) {
		c.detailsCalls.Add(1)
	}

	started := time.Now()
	status := 0
	defer func() {
		attrs := []any{"attempt", attempt, "retry", attempt > 1}
		if appendResources := req.URL.Query().Get("append_to_response"); appendResources != "" {
			attrs = append(attrs, "append_to_response", appendResources)
		}
		utils.LogRequest(ctx, "tmdb", tmdbRequestCategory(path), started, status, requestErr, attrs...)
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
		redirectedAway := resp.Request != nil && resp.Request.Response != nil &&
			resp.Request.URL.Hostname() != req.URL.Hostname()
		if api && !redirectedAway &&
			(resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			authorization := &AuthorizationError{Status: resp.StatusCode, Endpoint: path}
			// Close admission as soon as the status is known, before response cleanup.
			if scope != nil {
				scope.fail(ctx, authorization)
			}
			return authorization
		}
		if resp.StatusCode == http.StatusNotFound && !redirectedAway {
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
	case strings.HasSuffix(path, "/credits"):
		return "credits"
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

func (c *Client) DownloadPoster(ctx context.Context, posterURL, filename string) (string, error) {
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

	tempPath, err := c.StagePoster(ctx, posterURL)
	if err != nil {
		return "", err
	}
	defer os.Remove(tempPath)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.Rename(tempPath, path); err != nil {
		// Another concurrent download may have completed first.
		if _, statErr := os.Stat(path); statErr == nil {
			return reference, nil
		}
		return "", err
	}
	return reference, nil
}

// StagePoster downloads a complete poster without publishing it. The caller
// owns the returned file and removes it if publication is skipped.
func (c *Client) StagePoster(ctx context.Context, posterURL string) (_ string, requestErr error) {
	if err := ctx.Err(); err != nil {
		return "", err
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
	keepTemp := false
	defer func() {
		_ = f.Close()
		if !keepTemp {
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
	if err := ctx.Err(); err != nil {
		return "", err
	}
	keepTemp = true
	return tempPath, nil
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

type tmdbAliasResponse struct {
	mediaType MediaType
	id        int
	titles    []string
}

func (r *tmdbAliasResponse) UnmarshalJSON(data []byte) error {
	type alias struct {
		Title string `json:"title"`
	}
	var payload struct {
		ID      *int    `json:"id"`
		Titles  []alias `json:"titles"`
		Results []alias `json:"results"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}
	if payload.ID != nil && *payload.ID != r.id {
		return errors.New("TMDB alternative titles identity mismatch")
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
	resp := tmdbAliasResponse{mediaType: mediaType, id: id}
	if err := c.doRequestWithRetry(ctx, url, &resp); err != nil {
		return nil, err
	}
	return resp.titles, nil
}
