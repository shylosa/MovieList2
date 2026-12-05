package main

import (
	"context"
	"errors"

	"movielist-app/internal/ai"
	"movielist-app/internal/utils"
)

func localizationResponseIssue(err error, delivered, duplicate bool) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case err != nil:
		return "technical_error"
	case duplicate:
		return "duplicate_response"
	case !delivered:
		return "missing_response"
	default:
		return ""
	}
}

func logLocalizationResult(ctx context.Context, update localizationUpdate, item, result ai.BulkTranslateItem, sources localizationSources, request ai.LocalizationRequest, persistence string) {
	ctx = utils.LogScope(ctx, nil, "file_key", utils.FileKey(update.Before.Filename), "batch_id", request.BatchID)
	logger := utils.LoggerWithTrace(ctx)
	saved := persistence == "committed" || persistence == "unchanged"
	titleSource := sources.title
	if item.Title != "" && update.Before.TitleUA == "" {
		titleSource = "original"
	}
	reason := update.TitleOutcome
	if persistence == "stale_snapshot" || persistence == "write_error" {
		reason = persistence
	} else if item.Plot != "" && update.PlotOutcome != "applied" && (item.Title == "" || update.TitleOutcome == "applied" || update.TitleOutcome == "original_preserved") {
		reason = update.PlotOutcome
	}
	initialTitle := update.Before.TitleUA
	if item.Title != "" {
		initialTitle = item.Title
	}
	fields := []any{
		"tmdb_id", update.Before.TmdbID, "media_type", update.Before.MediaType,
		"provider", request.Provider, "model", request.Model,
		"title_source", titleSource, "plot_source", sources.plot,
		"initial_title", utils.DiagnosticText(initialTitle),
		"original_title", utils.DiagnosticText(item.OriginalTitle),
		"need_title", item.Title != "", "need_plot", item.Plot != "",
		"returned_title", utils.DiagnosticText(result.Title), "returned_title_language", utils.LocalizationLanguage(result.Title),
		"returned_plot_language", utils.LocalizationLanguage(result.Plot),
		"title_outcome", update.TitleOutcome, "plot_outcome", update.PlotOutcome, "reason_code", reason,
		"persistence", persistence, "localization_complete", saved && localizationCompleted(update),
	}
	if saved {
		fields = append(fields, "saved_title", utils.DiagnosticText(update.Movie.TitleUA),
			"saved_title_language", utils.LocalizationLanguage(update.Movie.TitleUA))
	}
	logger.Info("localization_result", fields...)
}
