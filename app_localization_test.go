package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"movielist-app/internal/ai"
	"movielist-app/internal/config"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

func TestStoredLocalizationSkipsCompletedFallbackAndRetriesFailure(t *testing.T) {
	for _, response := range []string{"stylized", "original", "missing", "invalid", "http_failure"} {
		t.Run(response, func(t *testing.T) {
			movie := storage.Movie{Filename: "original.mkv", TmdbID: 1, MediaType: "movie", TitleUA: "Original", TitleEN: "Original"}
			if response == "stylized" {
				movie.TitleUA, movie.TitleEN = "xXx", "xXx"
			}
			a, dir := newTestAppDB(t, []storage.Movie{movie})
			calls := 0
			previous := http.DefaultTransport
			http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				text := `[]`
				if response == "stylized" {
					text = `[{"filename":"original.mkv","title":"xXx","plot":""}]`
				}
				if response == "original" {
					text = `[{"filename":"original.mkv","title":"Original","plot":""}]`
				}
				if response == "invalid" {
					text = `[{"filename":"original.mkv","title":"Unrelated title","plot":""}]`
				}
				body, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]string{"text": text}}}}}})
				status := http.StatusOK
				if response == "http_failure" {
					status = http.StatusBadRequest
					body = []byte(`{"error":{"code":400,"message":"test failure","status":"INVALID_ARGUMENT"}}`)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
			})
			t.Cleanup(func() { http.DefaultTransport = previous })
			cfg := &config.Config{GeminiAPIKey: "test-key", GeminiModels: []string{"gemini-2.5-flash"}}
			a.aiClient = ai.NewClient(cfg)
			a.localizeStoredMovies(context.Background(), nil)
			if calls != 1 {
				t.Fatalf("first attempt made %d requests", calls)
			}
			if err := a.db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := storage.New(filepath.Join(dir, "movies.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			a.db = db
			a.aiClient = ai.NewClient(cfg)
			a.localizeStoredMovies(context.Background(), nil)
			want := 2
			if response == "stylized" {
				want = 1
			}
			if calls != want {
				t.Fatalf("requests after restart = %d; want %d", calls, want)
			}
			if response == "stylized" {
				// Explicit localization bypasses the automatic-scan completion filter.
				a.aiClient = ai.NewClient(cfg)
				a.processTranslationQueue(context.Background(), []string{movie.Filename}, a.aiClient, nil)
				if calls != 2 {
					t.Fatal("explicit localization did not retry")
				}
			}
		})
	}
}

func TestLocalizationCompletionRequiresUsableResult(t *testing.T) {
	for _, tc := range []struct {
		name, title, plot, returnedTitle, returnedPlot string
		want                                           bool
	}{
		{"original", "Original", "", "Original", "", false},
		{"stylized", "xXx", "", "xXx", "", true},
		{"translated", "Original", "English plot", "Офіційна назва", "Український опис.", true},
		{"missing_title", "Original", "", "", "", false},
		{"rejected_title", "Original", "", "Unrelated", "", false},
		{"missing_plot", "Original", "English plot", "Original", "", false},
		{"foreign_plot", "Original", "English plot", "Original", "English plot", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			movie := storage.Movie{TmdbID: 1, TitleUA: tc.title, TitleEN: tc.title, Plot: tc.plot}
			result := ai.BulkTranslateItem{Title: tc.returnedTitle, Plot: tc.returnedPlot}
			update := prepareLocalizationUpdate(movie, localizationInput(movie, localizationSources{}), result, "")
			if got := localizationCompleted(update); got != tc.want {
				t.Fatalf("completed = %v; want %v", got, tc.want)
			}
		})
	}
}

func TestLocalizationRejectsForeignTitlesButKeepsVerifiedIdentity(t *testing.T) {
	base := storage.Movie{Plot: "English source plot", Filename: "fish.mkv", TmdbID: 1757519, MediaType: "movie", TitleUA: "Healthy as a Fish", TitleEN: "Sano come un pesce"}
	for _, title := range []string{"Здоровый как рыба", "Unrelated English Title", base.TitleEN, "Здоровий: Untranslated Subtitle", "<think>reasoning</think>Здоровий як риба", ""} {
		update := prepareLocalizationUpdate(base, localizationInput(base, localizationSources{}), ai.BulkTranslateItem{Title: title, Plot: "Український опис фільму."}, "")
		if update.TitleChanged || update.Movie.TitleUA != base.TitleUA || !update.PlotChanged || update.Movie.TmdbID != base.TmdbID || update.Movie.MediaType != base.MediaType {
			t.Fatalf("unsafe localization accepted or valid plot lost for %q: %+v", title, update)
		}
	}
	for _, title := range []string{"Здоровий, як риба", "Здорова риба"} {
		update := prepareLocalizationUpdate(base, localizationInput(base, localizationSources{}), ai.BulkTranslateItem{Title: title}, "")
		if !update.TitleChanged || update.Movie.TitleUA != title || update.Movie.TmdbID != base.TmdbID {
			t.Fatalf("valid Ukrainian/original title rejected: %+v", update)
		}
	}
	base.TitleUA = "Здоровий, як риба"
	update := prepareLocalizationUpdate(base, localizationInput(base, localizationSources{}), ai.BulkTranslateItem{Title: base.TitleEN}, "")
	if update.TitleChanged || update.Movie.TitleUA != base.TitleUA {
		t.Fatal("trusted Ukrainian title downgraded to original")
	}
}

func TestLocalizationSuccessReportedOnlyAfterCommit(t *testing.T) {
	for _, scenario := range []string{"commit", "write_failure", "stale_identity", "stale_text", "unrelated_change"} {
		t.Run(scenario, func(t *testing.T) {
			before := storage.Movie{Filename: "fish.mkv", TmdbID: 1757519, MediaType: "movie", TitleUA: "Healthy as a Fish", TitleEN: "Sano come un pesce", Year: "2002", VoteCount: 77, NeedsReview: true, ReviewReason: "manual", RecognitionSource: "manual_id"}
			a, _ := newTestAppDB(t, []storage.Movie{before})
			ctx := context.Background()
			networkCalls, success := 0, 0
			previous := http.DefaultTransport
			http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				networkCalls++
				current := before
				switch scenario {
				case "write_failure":
					if err := a.db.Close(); err != nil {
						t.Fatal(err)
					}
				case "stale_identity":
					current.MediaType = "tv"
				case "stale_text":
					current.TitleUA = "Виправлена користувачем назва"
				case "unrelated_change":
					current.NeedsReview = false
					current.VoteCount++
				}
				if current != before {
					if err := a.db.SaveMovie(ctx, current); err != nil {
						t.Fatal(err)
					}
				}
				return localizationGeminiResponse(`[{"filename":"fish.mkv","title":"Здоровий, як риба","plot":""}]`), nil
			})
			t.Cleanup(func() { http.DefaultTransport = previous })
			a.aiClient = ai.NewClient(&config.Config{GeminiAPIKey: "test-key", GeminiModels: []string{"gemini-2.5-flash"}})
			a.eventEmitter = func(_ context.Context, event string, args ...interface{}) {
				if event != "log-message" || !strings.Contains(args[0].(string), "Назву локалізовано") {
					return
				}
				success++
				stored, err := a.db.GetMovieByFilename(ctx, before.Filename)
				if err != nil || stored == nil || stored.TitleUA != "Здоровий, як риба" {
					t.Errorf("success emitted before commit: movie=%+v err=%v", stored, err)
				}
			}
			a.processTranslationQueue(ctx, []string{before.Filename}, a.aiClient, nil)
			wantSuccess := scenario == "commit" || scenario == "unrelated_change"
			if networkCalls != 1 || (success == 1) != wantSuccess {
				t.Fatalf("network calls = %d, success messages = %d", networkCalls, success)
			}
			if scenario == "write_failure" {
				return
			}
			want := before
			switch scenario {
			case "stale_identity":
				want.MediaType = "tv"
			case "stale_text":
				want.TitleUA = "Виправлена користувачем назва"
			case "unrelated_change":
				want.NeedsReview = false
				want.VoteCount++
			}
			if wantSuccess {
				want.TitleUA = "Здоровий, як риба"
			}
			got, err := a.db.GetMovieByFilename(ctx, before.Filename)
			if err != nil || got == nil {
				t.Fatalf("fetch: %v", err)
			}
			want.ID = got.ID
			if *got != want {
				t.Fatalf("got %+v, want %+v", *got, want)
			}
		})
	}
}

func localizationGeminiResponse(text string) *http.Response {
	body, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]string{"text": text}}}}}})
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body)))}
}
func TestOriginalTitleAndTranslatedPlotMessage(t *testing.T) {
	message := localizationSavedMessage(localizationUpdate{Movie: storage.Movie{TitleUA: "xXx", TitleEN: "xXx"}, PlotChanged: true, TitleOutcome: "original_preserved"})
	if !strings.Contains(message, "Опис перекладено") || !strings.Contains(message, "оригінальну назву збережено") || strings.Contains(message, "Назву локалізовано") {
		t.Fatalf("plot-only update described as title translation: %s", message)
	}
}

func TestLocalizationUsesMetadataProvenance(t *testing.T) {
	for _, row := range []struct {
		title, source string
		needs         bool
	}{
		{"Ghosts: The Possession of Button House", tmdb.SourceENLocale, true},
		{"Coven Academy", tmdb.SourceOriginal, true},
		{"Мастер и Маргарита", tmdb.SourceUKLocale, true},
		{"Дом у озера", tmdb.SourceRULocale, true},
		{"Подарок", tmdb.SourceRULocale, true},
		{"Аватар", tmdb.SourceUKTranslation, false},
		{"Форсаж", tmdb.SourceUKLocale, false},
		{"Драма", "catalog", false},
		{"Майстер і Маргарита", tmdb.SourceUKLocale, false},
		{"Будинок біля озера", tmdb.SourceUKLocale, false},
		{"Їжак и мышь", tmdb.SourceUKLocale, true},
	} {
		movie := storage.Movie{TitleUA: row.title, TitleEN: "Foreign original"}
		item := localizationInput(movie, localizationSources{title: row.source})
		if (item.Title != "") != row.needs {
			t.Errorf("%q from %s: requested title %q", row.title, row.source, item.Title)
		}
	}
	if got := utils.LocalizationLanguage("Подарок"); got != utils.LanguageAmbiguousCyrillic {
		t.Errorf("ambiguous Cyrillic classified as %s", got)
	}
	if got := utils.LocalizationLanguage("Їжак, мышь"); got != utils.LanguageRussian {
		t.Errorf("Russian marker after Ukrainian letter classified as %s", got)
	}
}

func TestLocalizationTitleAndPlotPolicies(t *testing.T) {
	for _, row := range []struct {
		original, localized, outcome string
	}{
		{"Ghosts: The Possession of Button House", "Привиди: Одержимість Баттон-хауса", "applied"},
		{"Coven Academy", "Академія відьом", "applied"},
		{"John Wick", "Джон Вік", "applied"},
		{"The Matrix", "Матриця", "applied"},
		{"The Good Shepherd", "Хибна спокуса", "applied"},
		{"xXx", "xXx", "original_preserved"},
		{"HBO", "HBO", "original_preserved"},
		{"iPhone", "iPhone", "original_preserved"},
		{"HBO: Dark Secrets", "HBO: Темні таємниці", "applied"},
		{"HBO: Dark Secrets", "HBO: Dark Secrets", "untranslated"},
		{"Ghosts: The Possession of Button House", "Привиди: The Possession of Button House", "subtitle_untranslated"},
		{"COVEN", "COVEN", "untranslated"},
		{"Дом у озера", "Дом у озера!", "untranslated"},
	} {
		before := storage.Movie{TitleUA: row.original, TitleEN: row.original}
		request := localizationInput(before, localizationSources{title: tmdb.SourceOriginal})
		update := prepareLocalizationUpdate(before, request, ai.BulkTranslateItem{Title: row.localized, Plot: "Вигаданий опис."}, "")
		if update.TitleOutcome != row.outcome || update.Movie.Plot != "" || update.Movie.TitleEN != row.original {
			t.Errorf("%q localization: %+v", row.original, update)
		}
	}
}

func TestLocalizationKeepsTrustedFieldsWithUnsolicitedResponse(t *testing.T) {
	before := storage.Movie{TitleUA: "Аватар", TitleEN: "Avatar", Plot: "English plot"}
	request := localizationInput(before, localizationSources{title: tmdb.SourceUKLocale})
	update := prepareLocalizationUpdate(before, request, ai.BulkTranslateItem{Title: "Інша назва", Plot: "Розповідь про мандрівника."}, "")
	if request.Title != "" || update.Movie.TitleUA != before.TitleUA || !update.PlotChanged || !localizationCompleted(update) {
		t.Fatalf("trusted title did not survive an unsolicited response: %+v, %+v", request, update)
	}
	before.Plot = "Український опис."
	before.TitleUA = "Avatar"
	request = localizationInput(before, localizationSources{})
	update = prepareLocalizationUpdate(before, request, ai.BulkTranslateItem{Title: "Аватар", Plot: "Інший вигаданий опис."}, "")
	if request.Plot != "" || update.Movie.Plot != before.Plot || !update.TitleChanged || !localizationCompleted(update) {
		t.Fatalf("trusted plot did not survive an unsolicited response: %+v, %+v", request, update)
	}
}
