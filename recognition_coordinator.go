package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"movielist-app/internal/ai"
	"movielist-app/internal/scanner"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

// recognition_coordinator.go — єдиний координатор автоматичного розпізнавання.
// RunScan володіє lifecycle скану, дисковим обходом, подіями UI, метриками та
// фінальною локалізацією; тут зібрано лише послідовність
// TMDB-воркери → класифікація → batch commit → AI-черга (NO_MATCH) →
// TMDB-верифікація AI-гіпотез → commit → черга локалізації.

// automaticRecognitionResult — підсумок автоматичного розпізнавання одного скану.
// Лічильники мають семантику scan_completed: позитивний AI-результат
// враховується лише після успішного commit відповідної пачки.
type automaticRecognitionResult struct {
	tmdbAccepted     int
	aiAccepted       int
	unresolved       int
	translationQueue []string
}

// recognizeAutomaticScan — єдина точка входу автоматичного розпізнавання файлів.
// Порядок етапів не змінюється: TMDB → processScanResults → commit TMDB-пачки →
// AI для NO_MATCH → верифікація та commit AI-пачок → черга локалізації.
func (a *App) recognizeAutomaticScan(ctx context.Context, paths []string) automaticRecognitionResult {
	var result automaticRecognitionResult
	ctx, recognition := startRecognitionLog(ctx)
	defer recognition.finish(ctx)

	tmdbStarted := time.Now()
	resultsChan := a.runTMDBScan(ctx, paths)

	// 🛡️ Єдиний Writer для SQLite: збирає батч і пише транзакцією
	moviesToSave, geminiQueue, translationQueue := a.processScanResults(ctx, resultsChan)
	if tmdb.ScanAuthorizationError(ctx) != nil {
		moviesToSave = slices.DeleteFunc(moviesToSave, func(movie storage.Movie) bool {
			return movie.TmdbID == 0
		})
	}
	// Зберігаємо всіх знайдених одним запитом
	if len(moviesToSave) > 0 {
		guards := make(map[string]bool)
		for _, movie := range moviesToSave {
			if movie.TmdbID > 0 {
				guards[movie.Filename] = true
			}
		}
		saved, err := a.commitRecognitionBatch(ctx, moviesToSave, "tmdb_scan", guards, nil)
		if err != nil {
			utils.LoggerWithTrace(ctx).Error("batch_save_failed", slog.Any("error", err))
			translationQueue = nil
		} else {
			confirmed := make(map[string]bool)
			for _, movie := range saved {
				if movie.TmdbID > 0 {
					result.tmdbAccepted++
					confirmed[movie.Filename] = true
				} else {
					result.unresolved++
				}
			}
			translationQueue = slices.DeleteFunc(translationQueue, func(filename string) bool { return !confirmed[filename] })
		}
	}

	// Спроба 2: Gemini для тих що TMDB не знайшов
	utils.LoggerWithTrace(ctx).Info("scan_stage_completed", "stage", "tmdb_recognition",
		"duration_ms", time.Since(tmdbStarted).Milliseconds())
	if len(geminiQueue) > 0 && tmdb.ScanAuthorizationError(ctx) != nil {
		for _, path := range geminiQueue {
			unit := recognitionUnitFor(ctx, a.getFileIdentifier(path))
			unit.outcome, unit.reason = "cancelled", "tmdb_authorization_stopped"
			tmdb.CountStoppedFallback(ctx)
		}
	} else if ctx.Err() == nil && len(geminiQueue) > 0 {
		aiStarted := time.Now()
		slices.Sort(geminiQueue)
		a.logFront(fmt.Sprintf("🤖 Черга Gemini: %d файлів", len(geminiQueue)))

		recognizedByGemini := a.processGeminiQueue(ctx, geminiQueue, a.aiClient)
		result.aiAccepted = len(recognizedByGemini)
		result.unresolved += len(geminiQueue) - result.aiAccepted
		translationQueue = append(translationQueue, recognizedByGemini...)
		utils.LoggerWithTrace(ctx).Info("scan_stage_completed", "stage", "ai_recognition",
			"duration_ms", time.Since(aiStarted).Milliseconds())
	}

	result.translationQueue = translationQueue
	return result
}

type scanResult struct {
	path         string
	fname        string
	info         *tmdb.MovieInfo
	tmdbFailed   bool
	unresolved   string
	needsReview  bool
	reviewReason string
}

var (
	groupedStrongEpisodeRE = regexp.MustCompile(`(?i)(?:^|[. _-])(?:s\d{1,2}e\d{1,3}|\d{1,3}x\d{1,4}|(?:season|episode|сезон|серія)\s*\d+)(?:$|[. _-])`)
	groupedWeakEpisodeRE   = regexp.MustCompile(`(?:^|[. _-])(\d{1,3})(?:[. _-]|$)`)
	groupedSpaceRE         = regexp.MustCompile(`\s+`)
)

const groupedTVReviewReason = "grouped_tv_type_conflict"

type groupedTVDecision struct {
	useParentTitle bool
	reason         string
	episodeCount   int
}

type scanFolderEvidenceKey struct{}

func (a *App) runTMDBScan(ctx context.Context, paths []string) <-chan scanResult {
	totalFiles := len(paths)
	resultsChan := make(chan scanResult, len(paths))
	sem := make(chan struct{}, 10) // Ліміт у 10 одночасних запитів до TMDB (rate-limit safe)
	var wg sync.WaitGroup
	var processedCount int32
	folders, _ := ctx.Value(scanFolderEvidenceKey{}).(map[string]scanner.FolderEvidence)
	var groupPaths []string
	for _, path := range paths {
		if folder, ok := folders[path]; ok {
			groupPaths = append(groupPaths, folder.MainVideos...)
		} else {
			groupPaths = append(groupPaths, path)
		}
	}
	groupTV := detectGroupedTV(ctx, groupPaths)

dispatch:
	for _, path := range paths {
		if ctx.Err() != nil {
			a.logFront("🛑 Процес сканування перервано.")
			break
		}
		if tmdb.ScanAuthorizationError(ctx) != nil {
			break
		}

		wg.Add(1)
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Done()
			break dispatch
		case <-tmdb.ScanAPIDone(ctx):
			wg.Done()
			break dispatch
		}

		go func() {
			defer wg.Done()
			defer func() { <-sem }() // Звільняємо слот
			defer func() {
				if r := recover(); r != nil {
					slog.Error("panic_in_goroutine",
						slog.Any("panic", r),
						slog.String("stack", string(debug.Stack())),
					)
				}
			}()

			if ctx.Err() != nil || tmdb.ScanAuthorizationError(ctx) != nil {
				return
			}

			fname := a.getFileIdentifier(path)

			// 🟢 СТВОРЮЄМО УНІКАЛЬНИЙ TRACE_ID ДЛЯ ЦЬОГО ФАЙЛУ
			fileTraceID := uuid.New().String()[:8]
			unit := startRecognitionUnit(utils.ContextWithTrace(ctx, fileTraceID), fname)
			fileCtx := unit.ctx
			utils.CountRequest(fileCtx, "recognition.started")
			logger := utils.LoggerWithTrace(fileCtx)

			// Атомарно збільшуємо лічильник для UI
			current := atomic.AddInt32(&processedCount, 1)
			a.emitProgress(int(current), totalFiles, "🔍 TMDB: "+utils.DisplayFileLabel(fname))

			logger.Info("start_processing",
				slog.String("file", fname),
				slog.String("stage", "init"),
			)

			parsed := tmdb.ParseFilename(path)
			folder, inReleaseFolder := folders[path]
			mainCount := len(folder.MainVideos)
			if !inReleaseFolder {
				mainCount = 1
			}
			logger.Info("recognition_folder_evidence", "primary_video_count", mainCount,
				"auxiliary_video_count", folder.AuxiliaryCount, "release_folder", inReleaseFolder)
			originalMediaType := parsed.MediaType
			groupDecision, grouped := groupTV[path]
			cfg := a.configSnapshot()
			if grouped && groupDecision.useParentTitle && groupDecision.episodeCount > 0 && cfg != nil &&
				strings.EqualFold(filepath.Clean(filepath.Dir(path)), filepath.Clean(cfg.RootForPath(path))) {
				grouped = false
			}
			if grouped {
				parsed.MediaType = tmdb.MediaTypeTV
				parsed.StrictTV = true
				parsed.UseParentTitle = groupDecision.episodeCount > 0 && groupDecision.useParentTitle &&
					isMeaningfulSeriesParent(parsed.ParentDir)
				logger.Info("grouped_tv_applied", "reason", groupDecision.reason, "reason_code", groupDecision.reason, "episode_count", groupDecision.episodeCount,
					"title", utils.DiagnosticText(parsed.CleanTitle))
			}
			parsed.SingleVideoFile = !parsed.StrictTV && mainCount == 1
			unit.parsed = parsed
			unit.lookup = a.tmdbClient.NewFileRecognition(fileCtx, parsed, path)
			info, unresolved, err := unit.lookup.Lookup()
			var auth *tmdb.AuthorizationError
			if errors.As(err, &auth) {
				unit.outcome, unit.reason = "api_error", auth.Reason()
				tmdb.CountStoppedFallback(fileCtx)
				return
			}
			if err != nil && tmdb.ScanAuthorizationError(ctx) != nil {
				unit.outcome, unit.reason = "cancelled", "tmdb_authorization_stopped"
				tmdb.CountStoppedFallback(fileCtx)
				return
			}
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				unit.outcome = "cancelled"
				return
			}
			if err != nil {
				logger.Warn("tmdb_search_error",
					slog.String("file", fname),
					slog.Any("error", err),
				)
				a.logFront(fmt.Sprintf("⚠️ TMDB помилка для '%s': %v", fname, err))
			}

			result := scanResult{path: path, fname: fname, info: info, tmdbFailed: err != nil, unresolved: unresolved}
			if grouped && originalMediaType == tmdb.MediaTypeMovie {
				result.needsReview = true
				result.reviewReason = groupedTVReviewReason
			}

			select {
			case resultsChan <- result:
			case <-ctx.Done():
			}
		}()
	}

	// Закриваємо канал у фоні, коли всі воркери відпрацюють
	go func() {
		wg.Wait()
		close(resultsChan)
	}()

	return resultsChan
}

func detectGroupedTV(ctx context.Context, paths []string) map[string]groupedTVDecision {
	type group struct {
		episodes map[int][]string
	}
	groups := make(map[string]*group)
	result := make(map[string]groupedTVDecision)
	for _, path := range paths {
		if ctx.Err() != nil {
			return map[string]groupedTVDecision{}
		}
		base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		if groupedStrongEpisodeRE.MatchString(base) {
			result[path] = groupedTVDecision{useParentTitle: true, reason: "strong_episode_marker"}
			continue
		}
		matches := groupedWeakEpisodeRE.FindAllStringSubmatchIndex(base, -1)
		for _, match := range matches {
			if len(match) < 4 || match[2] < 0 {
				continue
			}
			n, _ := strconv.Atoi(base[match[2]:match[3]])
			if !isPlausibleWeakEpisode(base, match[2], match[3], n) {
				continue
			}
			signature := weakEpisodeSignature(base, match[2], match[3])
			key := filepath.Clean(filepath.Dir(path)) + "\x00" + signature
			g := groups[key]
			if g == nil {
				g = &group{episodes: make(map[int][]string)}
				groups[key] = g
			}
			g.episodes[n] = append(g.episodes[n], path)
			break
		}
	}
	for _, g := range groups {
		if len(g.episodes) >= 5 {
			for _, episodePaths := range g.episodes {
				for _, path := range episodePaths {
					result[path] = groupedTVDecision{useParentTitle: true, reason: "five_matching_episode_numbers", episodeCount: len(g.episodes)}
				}
			}
			continue
		}
		for n, currentPaths := range g.episodes {
			nextPaths, adjacent := g.episodes[n+1]
			if !adjacent {
				continue
			}
			for _, path := range append(currentPaths, nextPaths...) {
				result[path] = groupedTVDecision{useParentTitle: true, reason: "adjacent_episode_numbers", episodeCount: len(g.episodes)}
			}
		}
	}
	return result
}

func isPlausibleWeakEpisode(base string, start, end, number int) bool {
	if number <= 0 || number >= 1000 || number == 264 || number == 265 || number == 720 {
		return false
	}
	lower := strings.ToLower(base)
	prefix := strings.TrimRight(lower[:start], ". _-")
	lastToken := prefix
	if i := strings.LastIndexAny(prefix, ". _-"); i >= 0 {
		lastToken = prefix[i+1:]
	}
	switch lastToken {
	case "part", "pt", "частина", "часть", "cd", "disc", "disk", "cut", "edition", "version", "x", "h":
		return false
	}
	// Decimal audio layouts such as 5.1 and 7.1 are technical metadata. Do not
	// reject an episode followed by a multi-digit year or resolution token.
	if number < 10 && start > 0 && end+1 < len(base) && base[start-1] == '.' && base[end] == '.' && base[end+1] >= '0' && base[end+1] <= '9' {
		nextEnd := end + 1
		for nextEnd < len(base) && base[nextEnd] >= '0' && base[nextEnd] <= '9' {
			nextEnd++
		}
		if nextEnd == end+2 {
			return false
		}
	}
	return true
}

func weakEpisodeSignature(base string, start, end int) string {
	signature := strings.ToLower(base[:start] + " " + base[end:])
	signature = strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(signature)
	return strings.TrimSpace(groupedSpaceRE.ReplaceAllString(signature, " "))
}

func (a *App) applyManualGroupedTV(ctx context.Context, path string, parsed *tmdb.ParsedFile) {
	if ctx.Err() != nil || parsed == nil {
		return
	}
	cleanPath := filepath.Clean(path)
	dir := filepath.Clean(filepath.Dir(cleanPath))
	cfg := a.configSnapshot()
	inScanRoot := cfg != nil && cfg.RootForPath(cleanPath) != "" &&
		strings.EqualFold(dir, filepath.Clean(cfg.RootForPath(cleanPath)))

	singleVideoFile := inScanRoot
	groupPaths := []string{cleanPath}
	if !inScanRoot && dir != "" && dir != "." {
		if mainVideos, err := scanner.NewScanner(cfg).MainVideosInDir(ctx, dir); err == nil && len(mainVideos) > 0 {
			singleVideoFile = len(mainVideos) == 1
			seen := false
			groupPaths = make([]string, 0, len(mainVideos)+1)
			for _, v := range mainVideos {
				cv := filepath.Clean(v)
				if strings.EqualFold(cv, cleanPath) {
					cv = cleanPath
					seen = true
				}
				groupPaths = append(groupPaths, cv)
			}
			if !seen {
				groupPaths = append(groupPaths, cleanPath)
			}
		}
	}

	groupTV := detectGroupedTV(ctx, groupPaths)
	groupDecision, grouped := groupTV[cleanPath]
	if grouped && groupDecision.useParentTitle && groupDecision.episodeCount > 0 && inScanRoot {
		grouped = false
	}
	if !grouped {
		parsed.SingleVideoFile = !parsed.StrictTV && singleVideoFile
		return
	}
	parsed.MediaType = tmdb.MediaTypeTV
	parsed.StrictTV = true
	parsed.UseParentTitle = groupDecision.episodeCount > 0 && groupDecision.useParentTitle &&
		isMeaningfulSeriesParent(parsed.ParentDir)
	utils.LoggerWithTrace(ctx).Info("grouped_tv_applied",
		"reason", groupDecision.reason,
		"reason_code", groupDecision.reason,
		"episode_count", groupDecision.episodeCount,
		"title", utils.DiagnosticText(parsed.CleanTitle))
}

func isMeaningfulSeriesParent(parent string) bool {
	parent = strings.ToLower(strings.TrimSpace(parent))
	switch parent {
	case "", ".", "films", "film", "movies", "movie", "video", "videos", "media", "фільми", "фільм", "фильмы", "фильм", "відео", "видео":
		return false
	default:
		return true
	}
}

func (a *App) processScanResults(ctx context.Context, results <-chan scanResult) (toSave []storage.Movie, geminiQueue []string, translationQueue []string) {
	for res := range results {
		unit := recognitionUnitFor(ctx, res.fname)
		if ctx.Err() != nil {
			continue
		}
		if res.tmdbFailed {
			if unit != nil {
				unit.outcome, unit.reason = "api_error", "tmdb_lookup_failed"
			}
			// The merge upsert protects confirmed rows, including concurrent updates.
			toSave = append(toSave, buildUnresolvedMovie(res.fname, res.path))
			continue
		}
		if res.unresolved != "" {
			if unit != nil {
				unit.outcome, unit.reason = "unresolved", res.unresolved
			}
			toSave = append(toSave, buildUnresolvedMovie(res.fname, res.path))
			continue
		}
		if res.info != nil && res.info.TMDBID > 0 {
			movie := movieFromTMDB(res.fname, res.info)
			if res.needsReview {
				movie.NeedsReview = true
				movie.ReviewReason = res.reviewReason
			}
			if unit != nil {
				unit.selected, unit.outcome = movie, "tmdb_accepted"
			}
			toSave = append(toSave, movie)
			a.logFront(fmt.Sprintf("✅ TMDB: '%s' → '%s'", utils.DisplayFileLabel(res.fname), res.info.TitleUA))
			if a.movieInfoNeedsTranslation(res.info) {
				translationQueue = append(translationQueue, res.fname)
			}
		} else {
			// Чистий промах TMDB (NO_MATCH): файл іде до чинної AI-черги.
			// Історичний кеш ai_resolutions не читається — нова AI-гіпотеза
			// перевіряється через TMDB тим самим механізмом, що й будь-яка інша.
			if ctx.Err() == nil {
				if unit != nil {
					unit.aiReason = "tmdb_no_match"
				}
				geminiQueue = append(geminiQueue, res.path)
			}
		}
	}

	return toSave, geminiQueue, translationQueue
}

// buildUnresolvedMovie creates a placeholder record for files Gemini/TMDB could not verify.
func buildUnresolvedMovie(fname, path string) storage.Movie {
	parsed := tmdb.ParseFilename(path)
	yearStr := ""
	if parsed.Year > 0 {
		yearStr = strconv.Itoa(parsed.Year)
	}
	return storage.Movie{
		Filename:     fname,
		TitleEN:      "Unresolved: " + fname,
		TitleUA:      fname,
		Year:         yearStr,
		TmdbID:       0,
		NeedsReview:  true,
		ReviewReason: "unresolved",
	}
}

const recognitionBatchSize = 10

func (a *App) processGeminiQueue(ctx context.Context, paths []string, client *ai.Client) []string {
	if _, ok := ctx.Value(recognitionLogKey{}).(*recognitionLog); !ok {
		var log *recognitionLog
		ctx, log = startRecognitionLog(ctx)
		defer log.finish(ctx)
	}
	stage, cancel := ai.WithStageBudget(ctx, ai.RecognitionTimeout)
	defer cancel()
	return a.processAIQueue(ctx, stage, paths, client)
}

func (a *App) processAIQueue(ctx, stage context.Context, paths []string, client *ai.Client) []string {
	var accepted []string
	for i := 0; i < len(paths) && stage.Err() == nil; i += recognitionBatchSize {
		if tmdb.ScanAuthorizationError(stage) != nil {
			for _, path := range paths[i:] {
				unit := recognitionUnitFor(ctx, a.getFileIdentifier(path))
				unit.outcome, unit.reason = "cancelled", "tmdb_authorization_stopped"
				tmdb.CountStoppedFallback(ctx)
			}
			break
		}
		batch := paths[i:min(i+recognitionBatchSize, len(paths))]
		a.logFront(fmt.Sprintf("AI: %d/%d (%d)", i/recognitionBatchSize+1, (len(paths)+recognitionBatchSize-1)/recognitionBatchSize, len(batch)))
		utils.LoggerWithTrace(stage).Info("recognition_queue_batch", "size", len(batch), "index", i/recognitionBatchSize+1)
		if stage.Err() != nil {
			break
		}
		accepted = append(accepted, a.recognizeAIBatch(ctx, stage, batch, client)...)
	}
	if ctx.Err() == nil && stage.Err() != nil {
		utils.LoggerWithTrace(ctx).Warn("ai_stage_deadline", "reason_code", ai.BudgetReason(stage))
	}
	return accepted
}

func (a *App) recognizeAIBatch(ctx, stage context.Context, paths []string, client *ai.Client) []string {
	input := make([]ai.FileRecognitionContext, 0, len(paths))
	pending := make([]*recognitionUnit, 0, len(paths))
	members := make(map[string]ai.RecognitionLogMember, len(paths))
	filenames := make([]string, 0, len(paths))
	var movies []storage.Movie
	guards := make(map[string]bool, len(paths))
	hints := make(map[string]storage.ReviewCandidate)
	for _, path := range paths {
		if stage.Err() != nil {
			return nil
		}
		name := a.getFileIdentifier(path)
		unit := recognitionUnitFor(ctx, name)
		if unit == nil {
			unit = startRecognitionUnit(stage, name)
			unit.parsed = tmdb.ParseFilename(path)
			a.applyManualGroupedTV(unit.ctx, path, &unit.parsed)
			unit.aiReason = "manual_ai_queue"
			utils.CountRequest(unit.ctx, "recognition.started")
			unit.lookup = a.tmdbClient.NewFileRecognition(unit.ctx, unit.parsed, path)
			info, reason, err := unit.lookup.Lookup()
			if info != nil || err != nil || reason != "" {
				movie := buildUnresolvedMovie(name, path)
				if info != nil {
					movie = movieFromTMDB(name, info)
				}
				noteAIRecognition(ctx, name, movie, reason, err)
				movies, guards[name] = append(movies, movie), true
				continue
			}
		}
		requestID := fmt.Sprintf("recognition-%d", len(input))
		evidence := unit.lookup.Evidence()
		evidence.Reason = unit.aiReason
		input = append(input, ai.FileRecognitionContext{RequestID: requestID, RecognitionEvidence: evidence})
		pending, filenames = append(pending, unit), append(filenames, name)
		members[requestID] = ai.RecognitionLogMember{Filename: name, RecognitionID: unit.id}

		// A clean TMDB miss can be stored before inference, within the stage
		// deadline. A later timeout leaves this placeholder and any prior hint.
		placeholder := buildUnresolvedMovie(name, path)
		movies, guards[name] = append(movies, placeholder), true
		if hint := reviewHint(unit.lookup.ReviewHint()); hint.Valid() {
			utils.LoggerWithTrace(unit.ctx).Info("review_candidate_formed", "tmdb_id", hint.TMDBID, "media_type", hint.MediaType)
			_, prior, err := a.db.GetMovieAndReviewCandidate(stage, name)
			if err == nil && !prior.Valid() {
				hints[name] = hint
			}
		}
	}
	written, err := a.commitRecognitionBatch(stage, movies, "recognition_pending", guards, hints)
	if err != nil {
		utils.LoggerWithTrace(ctx).Warn("recognition_pending_save_failed", "error", err)
		return nil
	}
	var accepted []string
	for _, movie := range written {
		if movie.TmdbID > 0 {
			accepted = append(accepted, movie.Filename)
		}
	}
	if len(input) == 0 || client == nil || stage.Err() != nil {
		return accepted
	}
	for _, unit := range pending {
		unit.aiStarted = true
	}
	batchCtx, cancel := ai.WithBatchBudget(ai.WithRecognitionMembers(stage, members))
	defer cancel()
	results, batchErr := client.RecognizeBulk(batchCtx, input)
	for i, unit := range pending {
		name := filenames[i]
		if tmdb.ScanAuthorizationError(stage) != nil {
			unit.outcome, unit.reason = "cancelled", "tmdb_authorization_stopped"
			tmdb.CountStoppedFallback(stage)
			continue
		}
		if stage.Err() != nil || i >= len(results) || results[i] == nil {
			unit.outcome, unit.reason = "incomplete", incompleteRecognitionReason(stage, batchCtx, batchErr)
			if unit.reason == "ai_batch_failed" {
				unit.outcome = "api_error"
			}
			continue
		}
		verifyCtx := budgetedRecognitionContext(stage, name, "ai_verification")
		movie, candidate, reason, err := verifyRecognitionAction(verifyCtx, unit.lookup, name, results[i])
		if auth := tmdb.ScanAuthorizationError(stage); auth != nil {
			unit.outcome, unit.reason = "api_error", auth.Reason()
			tmdb.CountStoppedFallback(stage)
			continue
		}
		if stage.Err() != nil {
			unit.outcome, unit.reason = "incomplete", ai.BudgetReason(stage)
			continue
		}
		noteAIRecognition(ctx, name, movie, reason, err)
		if err != nil || (movie.TmdbID == 0 && !candidate.Valid()) {
			continue
		}
		var candidateUpdate map[string]storage.ReviewCandidate
		if candidate.Valid() {
			_, prior, err := a.db.GetMovieAndReviewCandidate(stage, name)
			if err != nil {
				utils.LoggerWithTrace(unit.ctx).Warn("review_candidate_read_failed", "error", err)
				continue
			}
			if prior.Valid() {
				utils.LoggerWithTrace(unit.ctx).Info("review_candidate_preserved", "tmdb_id", prior.TMDBID,
					"media_type", prior.MediaType, "reason_code", "prior_hint_available")
				continue
			}
			candidateUpdate = map[string]storage.ReviewCandidate{name: candidate}
		}
		saved, err := a.commitRecognitionBatch(stage, []storage.Movie{movie}, "gemini_queue", guards, candidateUpdate)
		if err != nil {
			utils.LoggerWithTrace(ctx).Warn("ai_recognition_save_failed", "error", err)
			continue
		}
		if len(saved) > 0 && saved[0].TmdbID > 0 {
			accepted = append(accepted, name)
		}
	}
	return accepted
}

func incompleteRecognitionReason(stage, batch context.Context, err error) string {
	if reason := cmp.Or(ai.BudgetReason(stage), ai.BudgetReason(batch)); reason != "" {
		return reason
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "provider_timeout"
	}
	if err != nil {
		return "ai_batch_failed"
	}
	return "ai_slot_undelivered"
}

func reviewHint(hint tmdb.TMDBCandidate) storage.ReviewCandidate {
	return storage.ReviewCandidate{TMDBID: hint.TMDBID, MediaType: string(hint.MediaType), Title: hint.Title, Year: hint.Year}
}

func verifyRecognitionAction(ctx context.Context, lookup *tmdb.FileRecognition, name string, action *ai.RecognizedTitle) (storage.Movie, storage.ReviewCandidate, string, error) {
	movie := storage.Movie{Filename: name}
	logger := utils.LoggerWithTrace(ctx)
	logger.Info("ai_verification_started", "request_id", action.RequestID, "action", action.Action,
		"candidate", action.Candidate, "search_title", utils.DiagnosticText(action.SearchTitle),
		"media_type_hint", action.MediaType, "whitelist_validated", action.Action == "select")
	if action.Action == "reject_all" || action.Action == "abstain" {
		logger.Debug("recognition_recovery_skipped", "source", "ai_hypothesis", "reason_code", action.Action)
		logger.Info("ai_verification_result", "action", action.Action, "outcome", "unresolved", "reason_code", action.Action)
		return movie, storage.ReviewCandidate{}, action.Action, nil
	}
	year := 0
	if action.Year != nil {
		year = *action.Year
	}
	info, hint, reason, err := lookup.VerifyHypothesis(ctx, action.Candidate, strings.TrimSpace(action.SearchTitle), year)
	if err != nil {
		reason = cmp.Or(ai.BudgetReason(ctx), reason, "tmdb_verification_failed")
		logger.Info("ai_verification_result", "action", action.Action, "outcome", "api_error", "reason_code", reason)
		return movie, storage.ReviewCandidate{}, reason, err
	}
	if info != nil {
		movie = movieFromTMDB(name, info)
		movie.RecognitionSource = action.Provider
	}
	candidate := reviewHint(hint)
	if candidate.Valid() {
		movie = buildUnresolvedMovie(name, name)
		logger.Info("review_candidate_formed", "tmdb_id", candidate.TMDBID, "media_type", candidate.MediaType)
	}
	state := "unresolved"
	if candidate.Valid() {
		state = "b1"
	} else if movie.NeedsReview {
		state = "accepted_with_review"
	} else if movie.TmdbID > 0 {
		state = "accepted"
	}
	logger.Info("ai_verification_result", "action", action.Action, "outcome", state, "reason_code", reason,
		"tmdb_id", movie.TmdbID, "media_type", movie.MediaType, "b1_available", candidate.Valid())
	return movie, candidate, reason, nil
}

func movieFromTMDB(fname string, info *tmdb.MovieInfo) storage.Movie {
	movie := storage.Movie{
		Filename:              fname,
		TmdbID:                info.TMDBID,
		TitleUA:               info.TitleUA,
		TitleEN:               info.TitleEN,
		Year:                  info.Year,
		Plot:                  info.Plot,
		Genres:                info.Genres,
		Cast:                  info.Cast,
		PosterURL:             info.PosterURL,
		LocalPosterPath:       info.LocalPosterPath,
		MediaType:             string(info.MediaType),
		RecognitionSource:     "tmdb",
		RecognitionConfidence: 1,
		VerificationScore:     info.VerificationScore,
		VoteAverage:           info.VoteAverage,
		VoteCount:             info.VoteCount,
	}
	if movie.VerificationScore == 0 {
		movie.VerificationScore = 1
	}
	if info.NeedsReview {
		movie.NeedsReview = true
		movie.ReviewReason = info.ReviewReason
	}
	if info.AmbiguousExact {
		movie.NeedsReview = true
		movie.ReviewReason = "ambiguous_exact"
	}
	return movie
}

func (a *App) movieInfoNeedsTranslation(info *tmdb.MovieInfo) bool {
	if info == nil {
		return false
	}
	needTitle := !trustedLocalizationText(info.TitleUA, info.TitleSource)
	needPlot := info.Plot != "" && !trustedLocalizationText(info.Plot, info.PlotSource)
	return needTitle || needPlot
}
