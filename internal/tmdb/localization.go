package tmdb

import (
	"context"
	"encoding/json"
	"strings"

	"movielist-app/internal/utils"
)

const (
	SourceUKLocale      = "tmdb_uk-UA"
	SourceUKTranslation = "tmdb_uk_translation"
	SourceRULocale      = "tmdb_ru-RU"
	SourceENLocale      = "tmdb_en-US"
	SourceOriginal      = "original"
	SourceUKFallback    = "tmdb_uk-UA_fallback"
)

type catalogLocalizationObserverKey struct{}

// ObserveCatalogLocalization forwards the provenance of metadata already retrieved
// for the catalog. It never changes the lookup path or supplies a cached response.
func ObserveCatalogLocalization(ctx context.Context, observe func(*MovieInfo)) context.Context {
	return context.WithValue(ctx, catalogLocalizationObserverKey{}, observe)
}

func noteCatalogLocalization(ctx context.Context, info *MovieInfo) {
	if observe, ok := ctx.Value(catalogLocalizationObserverKey{}).(func(*MovieInfo)); ok {
		observe(info)
	}
}

func ukrainianDetailTranslation(raw json.RawMessage, kind MediaType, id int) (title, plot string) {
	var section struct {
		ID           json.RawMessage `json:"id"`
		Translations []struct {
			Language string `json:"iso_639_1"`
			Data     struct {
				Title    string `json:"title"`
				Name     string `json:"name"`
				Overview string `json:"overview"`
			} `json:"data"`
		} `json:"translations"`
	}
	if json.Unmarshal(raw, &section) != nil {
		return "", ""
	}
	if len(section.ID) > 0 {
		var supplied int
		if json.Unmarshal(section.ID, &supplied) != nil || supplied != id {
			return "", ""
		}
	}
	for _, item := range section.Translations {
		if item.Language != "uk" {
			continue
		}
		candidate := strings.TrimSpace(item.Data.Title)
		if kind == MediaTypeTV {
			candidate = strings.TrimSpace(item.Data.Name)
		}
		if title == "" && utils.AcceptLocalizationText(candidate, true) {
			title = candidate
		}
		candidate = strings.TrimSpace(item.Data.Overview)
		if plot == "" && utils.AcceptLocalizationText(candidate, true) {
			plot = candidate
		}
	}
	return title, plot
}

func unambiguousUKText(text, originalLanguage string) bool {
	if !utils.AcceptLocalizationText(text, true) {
		return false
	}
	return utils.LocalizationLanguage(text) == utils.LanguageUkrainian || originalLanguage == "uk"
}

func shouldStopCatalogLocalization(lang, explicitTitle, explicitPlot, originalTitle, originalLanguage string, titles, plots map[string]string) bool {
	if lang == "uk-UA" {
		if explicitPlot == "" && !unambiguousUKText(plots["uk-UA"], originalLanguage) {
			return false
		}
		if explicitTitle != "" || unambiguousUKText(titles["uk-UA"], originalLanguage) {
			return true
		}
		// A single-word Cyrillic title is acceptable alongside an unambiguously
		// Ukrainian plot without fetching ru-RU.
		ukTitle := titles["uk-UA"]
		return utils.AcceptLocalizationText(ukTitle, true) &&
			!strings.EqualFold(ukTitle, originalTitle) &&
			len(strings.Fields(ukTitle)) == 1
	}
	return (explicitTitle != "" || trustedUKDetails(titles["uk-UA"], originalTitle, originalLanguage, titles["ru-RU"])) &&
		(explicitPlot != "" || trustedUKDetails(plots["uk-UA"], "", originalLanguage, plots["ru-RU"]))
}

func trustedUKDetails(text, original, originalLanguage, russian string) bool {
	if !utils.AcceptLocalizationText(text, true) {
		return false
	}
	if utils.LocalizationLanguage(text) == utils.LanguageUkrainian || originalLanguage == "uk" {
		return true
	}
	// The uk-UA root can contain the original, or repeat a Russian fallback.
	// A shared single word such as «Аватар» still works as a Ukrainian label.
	return !strings.EqualFold(text, original) &&
		(!strings.EqualFold(text, russian) || (original != "" && len(strings.Fields(text)) == 1))
}

func selectCatalogLocalization(info *MovieInfo, titles, plots map[string]string, explicitTitle, explicitPlot, originalLanguage string, useRootFallback bool) {
	switch {
	case explicitTitle != "":
		info.TitleUA, info.TitleSource = explicitTitle, SourceUKTranslation
	case trustedUKDetails(titles["uk-UA"], info.TitleEN, originalLanguage, titles["ru-RU"]):
		info.TitleUA, info.TitleSource = titles["uk-UA"], SourceUKLocale
	case titles["en-US"] != "":
		info.TitleUA, info.TitleSource = titles["en-US"], SourceENLocale
	case titles["ru-RU"] != "":
		info.TitleUA, info.TitleSource = titles["ru-RU"], SourceRULocale
	case titles["uk-UA"] != "":
		info.TitleUA, info.TitleSource = titles["uk-UA"], SourceUKFallback
	case info.TitleEN != "":
		info.TitleUA, info.TitleSource = info.TitleEN, SourceOriginal
	default:
		info.TitleUA = ""
	}
	switch {
	case explicitPlot != "":
		info.Plot, info.PlotSource = explicitPlot, SourceUKTranslation
	case trustedUKDetails(plots["uk-UA"], "", originalLanguage, plots["ru-RU"]):
		info.Plot, info.PlotSource = plots["uk-UA"], SourceUKLocale
	case plots["ru-RU"] != "":
		info.Plot, info.PlotSource = plots["ru-RU"], SourceRULocale
	case plots["en-US"] != "":
		info.Plot, info.PlotSource = plots["en-US"], SourceENLocale
	case useRootFallback && plots["uk-UA"] != "":
		info.Plot, info.PlotSource = plots["uk-UA"], SourceUKFallback
	default:
		info.Plot = ""
	}
}
