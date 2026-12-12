package tmdb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"golang.org/x/time/rate"
)

func TestCatalogDetailsAmbiguousCyrillicFetchesRUBeforeTrustingUK(t *testing.T) {
	tests := []struct {
		name      string
		mediaType MediaType
		ukBody    string
		ruBody    string
		enBody    string
		wantTitle string
		wantPlot  string
		wantTSrc  string
		wantPSrc  string
		wantLangs []string
	}{
		{
			name:      "movie_ambiguous_russian_duplicate_triggers_ru_and_en",
			mediaType: MediaTypeMovie,
			ukBody:    `{"id":101,"title":"Семь жизней","original_title":"Seven Pounds","original_language":"en","release_date":"2008-12-18","overview":"Драма про дом на острове.","genres":[],"credits":{"cast":[]}}`,
			ruBody:    `{"id":101,"title":"Семь жизней","original_title":"Seven Pounds","original_language":"en","release_date":"2008-12-18","overview":"Драма про дом на острове.","genres":[],"credits":{"cast":[]}}`,
			enBody:    `{"id":101,"title":"Seven Pounds","original_title":"Seven Pounds","original_language":"en","release_date":"2008-12-18","overview":"A drama about redemption.","genres":[],"credits":{"cast":[]}}`,
			wantTitle: "Seven Pounds",
			wantPlot:  "Драма про дом на острове.",
			wantTSrc:  SourceENLocale,
			wantPSrc:  SourceRULocale,
			wantLangs: []string{"uk-UA", "ru-RU", "en-US"},
		},
		{
			name:      "tv_ambiguous_russian_duplicate_triggers_ru_and_en",
			mediaType: MediaTypeTV,
			ukBody:    `{"id":202,"name":"Остров сокровищ","original_name":"Treasure Island","original_language":"en","first_air_date":"2012-01-01","overview":"Драма про дом на острове.","genres":[],"credits":{"cast":[]}}`,
			ruBody:    `{"id":202,"name":"Остров сокровищ","original_name":"Treasure Island","original_language":"en","first_air_date":"2012-01-01","overview":"Драма про дом на острове.","genres":[],"credits":{"cast":[]}}`,
			enBody:    `{"id":202,"name":"Treasure Island","original_name":"Treasure Island","original_language":"en","first_air_date":"2012-01-01","overview":"Adventure on an island.","genres":[],"credits":{"cast":[]}}`,
			wantTitle: "Treasure Island",
			wantPlot:  "Драма про дом на острове.",
			wantTSrc:  SourceENLocale,
			wantPSrc:  SourceRULocale,
			wantLangs: []string{"uk-UA", "ru-RU", "en-US"},
		},
		{
			name:      "movie_unambiguous_uk_stops_early_without_ru",
			mediaType: MediaTypeMovie,
			ukBody:    `{"id":303,"title":"Острів скарбів","original_title":"Treasure Island","original_language":"en","release_date":"2012-01-01","overview":"Пригодницька історія про пошук скарбів.","genres":[],"credits":{"cast":[]}}`,
			wantTitle: "Острів скарбів",
			wantPlot:  "Пригодницька історія про пошук скарбів.",
			wantTSrc:  SourceUKLocale,
			wantPSrc:  SourceUKLocale,
			wantLangs: []string{"uk-UA"},
		},
		{
			name:      "movie_single_word_cyrillic_with_unambiguous_uk_plot_stops_early",
			mediaType: MediaTypeMovie,
			ukBody:    `{"id":404,"title":"Аватар","original_title":"Avatar","original_language":"en","release_date":"2009-12-18","overview":"Фантастична історія про планету Пандора.","genres":[],"credits":{"cast":[]}}`,
			wantTitle: "Аватар",
			wantPlot:  "Фантастична історія про планету Пандора.",
			wantTSrc:  SourceUKLocale,
			wantPSrc:  SourceUKLocale,
			wantLangs: []string{"uk-UA"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var langs []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lang := r.URL.Query().Get("language")
				mu.Lock()
				langs = append(langs, lang)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch lang {
				case "uk-UA":
					_, _ = w.Write([]byte(tc.ukBody))
				case "ru-RU":
					_, _ = w.Write([]byte(tc.ruBody))
				case "en-US":
					_, _ = w.Write([]byte(tc.enBody))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			c := &Client{
				client:      &http.Client{Transport: &candidateDetailsTransport{server.URL}},
				rateLimiter: rate.NewLimiter(rate.Inf, 10),
			}
			id := 101
			switch tc.name {
			case "tv_ambiguous_russian_duplicate_triggers_ru_and_en":
				id = 202
			case "movie_unambiguous_uk_stops_early_without_ru":
				id = 303
			case "movie_single_word_cyrillic_with_unambiguous_uk_plot_stops_early":
				id = 404
			}

			info, err := c.GetDetails(context.Background(), tc.mediaType, id, "")
			if err != nil {
				t.Fatalf("GetDetails failed: %v", err)
			}
			if !reflect.DeepEqual(langs, tc.wantLangs) {
				t.Fatalf("languages = %v, want %v", langs, tc.wantLangs)
			}
			if info.TitleUA != tc.wantTitle || info.TitleSource != tc.wantTSrc {
				t.Fatalf("title = (%q, %q), want (%q, %q)", info.TitleUA, info.TitleSource, tc.wantTitle, tc.wantTSrc)
			}
			if info.Plot != tc.wantPlot || info.PlotSource != tc.wantPSrc {
				t.Fatalf("plot = (%q, %q), want (%q, %q)", info.Plot, info.PlotSource, tc.wantPlot, tc.wantPSrc)
			}
		})
	}
}

func TestGetDetailsPreservesTitleUAWhenRUAndENFailWithoutRoot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("language") {
		case "uk-UA":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":505,"title":"Inception","original_title":"Inception","original_language":"en","release_date":"2010-07-16","overview":"English overview.","genres":[],"credits":{"cast":[]}}`))
		case "ru-RU", "en-US":
			http.Error(w, "upstream error", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	c := &Client{
		client:      &http.Client{Transport: &candidateDetailsTransport{server.URL}},
		rateLimiter: rate.NewLimiter(rate.Inf, 10),
	}
	info, err := c.GetDetails(context.Background(), MediaTypeMovie, 505, "")
	if err != nil {
		t.Fatalf("GetDetails failed: %v", err)
	}
	if info.TitleUA != "Inception" || info.TitleSource != SourceUKFallback {
		t.Fatalf("TitleUA = (%q, %q), want (%q, %q)", info.TitleUA, info.TitleSource, "Inception", SourceUKFallback)
	}

	// Also verify TitleEN fallback when titles["uk-UA"] is empty and useRootFallback == false.
	var originalOnly MovieInfo
	originalOnly.TitleEN = "Original Fallback"
	selectCatalogLocalization(&originalOnly, map[string]string{}, map[string]string{}, "", "", "en", false)
	if originalOnly.TitleUA != "Original Fallback" || originalOnly.TitleSource != SourceOriginal {
		t.Fatalf("original fallback = (%q, %q), want (%q, %q)", originalOnly.TitleUA, originalOnly.TitleSource, "Original Fallback", SourceOriginal)
	}
}
