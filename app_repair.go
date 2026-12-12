package main

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

type MetadataRepairResult struct {
	Movie   storage.Movie `json:"movie"`
	Warning string        `json:"warning,omitempty"`
}

// RepairMetadata deliberately has no access to recognition, filename parsing or search.
func (a *App) RepairMetadata(filename string) (*MetadataRepairResult, error) {
	started := time.Now()
	a.waitStartup()
	a.repairMutex.Lock()
	if a.repairClosing {
		a.repairMutex.Unlock()
		return nil, fmt.Errorf("застосунок завершує роботу")
	}
	a.scanMutex.Lock()
	if a.isScanning {
		a.scanMutex.Unlock()
		a.repairMutex.Unlock()
		return nil, fmt.Errorf("дочекайтеся завершення поточної операції")
	}
	a.lifecycleMutex.Lock()
	if a.closing {
		a.lifecycleMutex.Unlock()
		a.scanMutex.Unlock()
		a.repairMutex.Unlock()
		return nil, fmt.Errorf("застосунок завершує роботу")
	}
	opCtx, cancel := a.operationContextLocked()
	if opCtx.Err() != nil {
		a.lifecycleMutex.Unlock()
		a.scanMutex.Unlock()
		a.repairMutex.Unlock()
		cancel()
		return nil, fmt.Errorf("застосунок завершує роботу")
	}
	a.wg.Add(1)
	a.lifecycleMutex.Unlock()
	a.isScanning = true // Serialize API work with scan/manual correction and other repairs.
	a.scanMutex.Unlock()
	a.repairCancel = cancel
	a.repairMutex.Unlock()
	defer func() {
		cancel()
		a.repairMutex.Lock()
		a.repairCancel = nil
		a.repairMutex.Unlock()
		a.scanMutex.Lock()
		a.isScanning = false
		a.scanMutex.Unlock()
		a.wg.Done()
	}()
	ctx := a.modelContext(utils.WithOperation(opCtx, "metadata_repair", "file_key", utils.FileKey(filename)))
	if a.aiClient != nil {
		a.aiClient.ResetQuotaLock()
	}
	before, err := a.db.GetMovieByFilename(ctx, filename)
	if err != nil {
		return nil, err
	}
	if before == nil || before.TmdbID <= 0 || (before.MediaType != "movie" && before.MediaType != "tv") {
		return nil, fmt.Errorf("для оновлення потрібні підтверджені TMDB ID і тип; спочатку визначте запис у редакторі")
	}
	fetch := a.repairDetailsFetcher
	if fetch == nil {
		if a.tmdbClient == nil {
			return nil, fmt.Errorf("TMDB недоступний")
		}
		fetch = a.tmdbClient.RefreshDetails
	}
	info, err := fetch(ctx, tmdb.MediaType(before.MediaType), before.TmdbID)
	if err != nil {
		return nil, fmt.Errorf("не вдалося оновити метадані TMDB: %w", err)
	}
	if info == nil || info.TMDBID != before.TmdbID || string(info.MediaType) != before.MediaType {
		return nil, fmt.Errorf("TMDB повернув інший запис; оновлення скасовано")
	}
	after, item, sources := prepareMetadataRepair(*before, info)
	var request ai.LocalizationRequest
	var results []ai.BulkTranslateItem
	var responseErr error
	warnings := []string{}
	if item.Title != "" || item.Plot != "" {
		translate := a.repairTranslator
		if translate == nil && a.aiClient != nil {
			translate = a.aiClient.TranslateMetadata
		}
		if translate == nil {
			responseErr = fmt.Errorf("translation unavailable")
			warnings = append(warnings, "Переклад недоступний.")
		} else {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			results, responseErr = translate(ai.ObserveLocalizationRequest(ctx, &request), []ai.BulkTranslateItem{item})
			if ctx.Err() != nil {
				responseErr = ctx.Err()
			}
			if responseErr != nil {
				utils.LoggerWithTrace(ctx).Warn("metadata_repair_translation_failed", "error", responseErr)
				warnings = append(warnings, "Не вдалося завершити українську локалізацію.")
			}
		}
	}
	update, returned := applyRepairTranslation(after, item, results, responseErr)
	after = update.Movie
	if responseErr == nil && !localizationCompleted(update) && (item.Title != "" || item.Plot != "") {
		warnings = append(warnings, "Переклад неповний або не пройшов перевірку.")
	}
	if update.TitleOutcome == "input_missing" {
		warnings = append(warnings, "TMDB не має назви для локалізації.")
	}
	if strings.TrimSpace(after.Plot) == "" {
		warnings = append(warnings, "TMDB не має опису для перекладу.")
	}
	if info.PosterURL != "" && a.tmdbClient != nil {
		if err := ctx.Err(); err != nil {
			logLocalizationResult(ctx, update, item, returned, sources, request, "not_written")
			return nil, err
		}
		// Poster URLs identify TMDB image versions. Include that version in the
		// cache key so a newly selected image never reuses the old local poster.
		version := sha256.Sum256([]byte(info.PosterURL))
		path, posterErr := a.tmdbClient.DownloadPoster(ctx, info.PosterURL, fmt.Sprintf("%d_%x_%s", before.TmdbID, version[:8], filename))
		if posterErr != nil {
			warnings = append(warnings, "Не вдалося оновити локальний постер.")
		} else if path != "" {
			after.LocalPosterPath = path
		}
	}
	if err := ctx.Err(); err != nil {
		logLocalizationResult(ctx, update, item, returned, sources, request, "not_written")
		return nil, err
	}
	if err := a.db.SaveRepairedMovie(ctx, *before, after); err != nil {
		logLocalizationResult(ctx, update, item, returned, sources, request, "write_error")
		return nil, err
	}
	if localizationCompleted(update) {
		if err := a.db.MarkLocalizationCompleted(ctx, after); err != nil {
			utils.LoggerWithTrace(ctx).Warn("localization_completion_save_failed", "error", err)
		}
	}
	logLocalizationResult(ctx, update, item, returned, sources, request, "committed")
	a.enrichMovieDisplayFields(&after)
	a.emitEvent(a.wailsContext(), "movie-updated", map[string]any{"filename": filename, "tmdb_id": before.TmdbID})
	utils.LoggerWithTrace(ctx).Info("metadata_repaired",
		slog.String("file", filename), slog.Int("tmdb_id", before.TmdbID),
		slog.Int("before_tmdb_id", before.TmdbID), slog.Int("after_tmdb_id", after.TmdbID),
		slog.String("before_media_type", before.MediaType), slog.String("after_media_type", after.MediaType),
		slog.Float64("before_verification_score", before.VerificationScore), slog.Float64("after_verification_score", after.VerificationScore),
		slog.Bool("before_needs_review", before.NeedsReview), slog.Bool("after_needs_review", after.NeedsReview),
		slog.String("before_review_reason", before.ReviewReason), slog.String("after_review_reason", after.ReviewReason),
		slog.Any("changed_fields", repairedFieldNames(*before, after)),
		slog.String("title_source", repairLocalizationSource(sources.title, update.TitleChanged)),
		slog.String("plot_source", repairLocalizationSource(sources.plot, update.PlotChanged)),
		slog.Int64("duration_ms", time.Since(started).Milliseconds()), slog.Int("warnings", len(warnings)))
	return &MetadataRepairResult{Movie: after, Warning: strings.Join(warnings, " ")}, nil
}

func repairedFieldNames(before, after storage.Movie) []string {
	fields := []string{}
	a, b := reflect.ValueOf(before), reflect.ValueOf(after)
	for i := 0; i < a.NumField(); i++ {
		name := strings.Split(a.Type().Field(i).Tag.Get("json"), ",")[0]
		if name != "file_label" && name != "file_path" && !reflect.DeepEqual(a.Field(i).Interface(), b.Field(i).Interface()) {
			fields = append(fields, name)
		}
	}
	return fields
}

func repairLocalizationSource(source string, translated bool) string {
	if translated {
		return "ai"
	}
	switch source {
	case tmdb.SourceUKLocale, tmdb.SourceUKTranslation:
		return "tmdb"
	case tmdb.SourceRULocale, tmdb.SourceENLocale, tmdb.SourceUKFallback:
		return "tmdb_fallback"
	case "catalog":
		return "stored"
	}
	return source
}
func prepareMetadataRepair(before storage.Movie, info *tmdb.MovieInfo) (storage.Movie, ai.BulkTranslateItem, localizationSources) {
	after := before
	// Merge only owned metadata. Empty remote fields never erase usable values.
	for _, pair := range []struct {
		target *string
		source string
	}{
		{&after.TitleEN, info.TitleEN}, {&after.Year, info.Year},
		{&after.Cast, info.Cast}, {&after.PosterURL, info.PosterURL},
	} {
		if strings.TrimSpace(pair.source) != "" {
			*pair.target = pair.source
		}
	}
	if tmdb.HasLocalizedGenres(info.Genres) || (after.Genres == "" && info.Genres != "") {
		after.Genres = info.Genres
	}
	if info.VoteCount > 0 {
		after.VoteAverage, after.VoteCount = info.VoteAverage, info.VoteCount
	}
	sources := localizationSources{title: "catalog", plot: "catalog"}
	remoteTitle, remotePlot := strings.TrimSpace(info.TitleUA), strings.TrimSpace(info.Plot)
	if remoteTitle != "" && info.TitleSource != "" && remoteTitle == before.TitleUA {
		sources.title = info.TitleSource
	}
	if remotePlot != "" && info.PlotSource != "" && remotePlot == before.Plot {
		sources.plot = info.PlotSource
	}
	// A trusted Ukrainian TMDB value wins. Otherwise protect a trusted
	// catalog value and use the fresher fallback only as input for AI.
	input := after
	if trustedLocalizationText(remoteTitle, info.TitleSource) {
		after.TitleUA, sources.title = remoteTitle, cmp.Or(info.TitleSource, "tmdb")
		input.TitleUA = remoteTitle
	} else if !trustedLocalizationText(before.TitleUA, sources.title) && remoteTitle != "" {
		input.TitleUA, sources.title = remoteTitle, info.TitleSource
	}
	if trustedLocalizationText(remotePlot, info.PlotSource) {
		after.Plot, sources.plot = remotePlot, cmp.Or(info.PlotSource, "tmdb")
		input.Plot = remotePlot
	} else if !trustedLocalizationText(before.Plot, sources.plot) && remotePlot != "" {
		input.Plot, sources.plot = remotePlot, info.PlotSource
	}
	item := localizationInput(input, sources)
	if after.TitleUA == "" {
		after.TitleUA = item.Title
	}
	if after.Plot == "" {
		after.Plot = item.Plot
	}
	return after, item, sources
}

func applyRepairTranslation(movie storage.Movie, requested ai.BulkTranslateItem, results []ai.BulkTranslateItem, err error) (localizationUpdate, ai.BulkTranslateItem) {
	var result ai.BulkTranslateItem
	delivered := len(results) == 1 && results[0].Filename == requested.Filename
	if delivered {
		result = results[0]
	}
	issue := localizationResponseIssue(err, delivered, len(results) > 1)
	return prepareLocalizationUpdate(movie, requested, result, issue), result
}
