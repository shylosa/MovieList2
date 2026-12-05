package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"unicode"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

type localizationSources struct {
	title, plot string
}

type catalogLocalizationKey struct{}
type localizationIdentity struct {
	id   int
	kind string
}

type catalogLocalizationEvidence struct {
	title, original, plot string
	sources               localizationSources
}

func withCatalogLocalization(ctx context.Context) context.Context {
	var snapshots sync.Map
	ctx = context.WithValue(ctx, catalogLocalizationKey{}, &snapshots)
	return tmdb.ObserveCatalogLocalization(ctx, func(info *tmdb.MovieInfo) {
		snapshots.Store(localizationIdentity{info.TMDBID, string(info.MediaType)}, catalogLocalizationEvidence{
			title: info.TitleUA, original: info.TitleEN, plot: info.Plot,
			sources: localizationSources{title: info.TitleSource, plot: info.PlotSource},
		})
	})
}

func catalogLocalizationSources(ctx context.Context, movie storage.Movie) localizationSources {
	sources := localizationSources{title: "catalog", plot: "catalog"}
	if snapshots, ok := ctx.Value(catalogLocalizationKey{}).(*sync.Map); ok {
		value, ok := snapshots.Load(localizationIdentity{movie.TmdbID, movie.MediaType})
		if ok {
			evidence := value.(catalogLocalizationEvidence)
			if movie.TitleUA == evidence.title && movie.TitleEN == evidence.original && evidence.sources.title != "" {
				sources.title = evidence.sources.title
			}
			if movie.Plot == evidence.plot && evidence.sources.plot != "" {
				sources.plot = evidence.sources.plot
			}
		}
	}
	return sources
}

func trustedLocalizationText(text, source string) bool {
	switch source {
	case "catalog", "tmdb", "", tmdb.SourceUKLocale, tmdb.SourceUKTranslation:
		return utils.AcceptLocalizationText(text, true)
	default:
		return utils.AcceptLocalizationText(text, false)
	}
}

func localizationInput(movie storage.Movie, sources localizationSources) ai.BulkTranslateItem {
	item := ai.BulkTranslateItem{Filename: movie.Filename, OriginalTitle: movie.TitleEN}
	if !trustedLocalizationText(movie.TitleUA, sources.title) {
		item.Title = strings.TrimSpace(movie.TitleUA)
		if item.Title == "" {
			item.Title = strings.TrimSpace(movie.TitleEN)
		}
	}
	if !trustedLocalizationText(movie.Plot, sources.plot) {
		item.Plot = strings.TrimSpace(movie.Plot)
	}
	return item
}

func movieNeedsLocalization(ctx context.Context, movie storage.Movie) bool {
	item := localizationInput(movie, catalogLocalizationSources(ctx, movie))
	return item.Title != "" || item.Plot != ""
}

// A single acronym, numeric title, or short internal-capital stylization can
// keep its exact original spelling. Ordinary title case and phrases cannot.
func preservableOriginal(title string) bool {
	if title == "" || len([]rune(title)) > 16 {
		return false
	}
	letters, upper, digits, internalUpper := 0, 0, 0, false
	for _, r := range title {
		switch {
		case unicode.Is(unicode.Latin, r) && unicode.IsLetter(r):
			if unicode.IsUpper(r) {
				upper++
				internalUpper = internalUpper || letters > 0
			}
			letters++
		case unicode.IsDigit(r):
			digits++
		default:
			return false
		}
	}
	return (letters == 0 && digits > 0) ||
		(upper == letters && letters >= 2 && (letters <= 3 || digits > 0)) ||
		(upper < letters && internalUpper)
}

type localizationUpdate struct {
	Before, Movie             storage.Movie
	TitleChanged, PlotChanged bool
	TitleOutcome, PlotOutcome string
}

func sameLocalizationText(left, right string) bool {
	words := func(text string) string {
		return strings.Join(strings.FieldsFunc(text, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
		}), " ")
	}
	return strings.EqualFold(words(left), words(right))
}

func localizationTitleOutcome(movie storage.Movie, item ai.BulkTranslateItem, title string) string {
	switch {
	case item.Title == "" && strings.TrimSpace(movie.TitleUA) == "":
		return "input_missing"
	case item.Title == "":
		return "trusted_title_preserved"
	case title == "":
		return "empty"
	case utils.IsLocalizationReasoning(title):
		return "reasoning_rejected"
	case title == item.OriginalTitle && preservableOriginal(title):
		return "original_preserved"
	case sameLocalizationText(title, item.Title) || (item.OriginalTitle != "" && sameLocalizationText(title, item.OriginalTitle)):
		return "untranslated"
	case !utils.AcceptLocalizationText(title, true):
		return "non_ukrainian_rejected"
	}
	// A translated prefix does not make an ordinary foreign subtitle localized.
	if _, subtitle, ok := strings.Cut(title, ":"); ok {
		subtitle = strings.TrimSpace(subtitle)
		if subtitle != "" && !utils.HasCyrillic(subtitle) && !preservableOriginal(subtitle) {
			return "subtitle_untranslated"
		}
	}
	return "applied"
}

func prepareLocalizationUpdate(movie storage.Movie, item ai.BulkTranslateItem, result ai.BulkTranslateItem, responseIssue string) localizationUpdate {
	update := localizationUpdate{Before: movie, Movie: movie}
	title, plot := strings.TrimSpace(result.Title), strings.TrimSpace(result.Plot)
	update.TitleOutcome = localizationTitleOutcome(movie, item, title)
	if responseIssue != "" && item.Title != "" {
		update.TitleOutcome = responseIssue
	}
	if update.TitleOutcome == "applied" || update.TitleOutcome == "original_preserved" {
		update.Movie.TitleUA = title
		update.TitleChanged = title != movie.TitleUA
	}
	switch {
	case item.Plot == "":
		update.PlotOutcome = "not_requested"
	case responseIssue != "":
		update.PlotOutcome = responseIssue
	case plot == "":
		update.PlotOutcome = "empty"
	case utils.IsLocalizationReasoning(plot):
		update.PlotOutcome = "reasoning_rejected"
	case sameLocalizationText(plot, item.Plot):
		update.PlotOutcome = "untranslated"
	case !utils.AcceptLocalizationText(plot, true):
		update.PlotOutcome = "non_ukrainian_rejected"
	default:
		update.PlotOutcome = "applied"
		update.Movie.Plot = plot
		update.PlotChanged = plot != movie.Plot
	}
	return update
}

func localizationCompleted(update localizationUpdate) bool {
	switch update.TitleOutcome {
	case "applied", "trusted_title_preserved", "original_preserved":
		return update.PlotOutcome == "applied" || update.PlotOutcome == "not_requested"
	default:
		return false
	}
}

func localizationSavedMessage(update localizationUpdate) string {
	title := update.Movie.TitleUA
	if update.TitleChanged && update.TitleOutcome == "applied" {
		switch update.PlotOutcome {
		case "applied":
			return fmt.Sprintf("✅ Назву й опис локалізовано: '%s'", title)
		case "not_requested":
			return fmt.Sprintf("✅ Назву локалізовано: '%s'", title)
		default:
			return fmt.Sprintf("⚠️ Назву локалізовано, опис потребує перекладу: '%s'", title)
		}
	}
	if update.PlotChanged {
		switch update.TitleOutcome {
		case "original_preserved":
			return fmt.Sprintf("✅ Опис перекладено, оригінальну назву збережено: '%s'", title)
		case "trusted_title_preserved":
			return fmt.Sprintf("✅ Опис перекладено, українську назву збережено: '%s'", title)
		default:
			return fmt.Sprintf("⚠️ Опис перекладено, назва потребує локалізації: '%s'", title)
		}
	}
	return localizationUnchangedMessage(update)
}

func localizationUnchangedMessage(update localizationUpdate) string {
	if localizationCompleted(update) {
		if update.TitleOutcome == "original_preserved" {
			return fmt.Sprintf("ℹ️ Оригінальну назву збережено: '%s'", update.Movie.TitleUA)
		}
		return fmt.Sprintf("ℹ️ Українську назву збережено: '%s'", update.Movie.TitleUA)
	}
	return fmt.Sprintf("⚠️ Локалізація неповна: '%s'", update.Movie.TitleUA)
}

func (a *App) saveLocalizationUpdates(ctx context.Context, updates []localizationUpdate, confirmation *storage.CandidateConfirmation) ([]bool, error) {
	writes := make([]storage.LocalizationWrite, 0, len(updates))
	for _, update := range updates {
		writes = append(writes, storage.LocalizationWrite{
			Before: update.Before, After: update.Movie, Completed: localizationCompleted(update),
		})
	}
	if confirmation != nil {
		return a.db.SaveCandidateLocalization(ctx, confirmation, writes)
	}
	return a.db.SaveLocalizationBatch(ctx, writes)
}
