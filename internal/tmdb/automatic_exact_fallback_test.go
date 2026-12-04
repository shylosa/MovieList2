package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestAutomaticExactFallback(t *testing.T) {
	const (
		movie = "/3/search/movie"
		tv    = "/3/search/tv"
	)
	for _, tt := range []struct {
		name, file, query, locale, endpoint string
		results, aliases, translations      string
		want                                r2Identity
		wantDetails                         int64
		wantReview, apiError                bool
		detailsYear                         string
		mustOmitYear                        bool
	}{
		{
			name: "ordinary_english", file: "Signal.2024.mkv", query: "Signal", locale: "en-US", endpoint: movie,
			results: r2Movie, want: r2Identity{MediaTypeMovie, 42}, wantDetails: 1,
		},
		{
			name: "ordinary_ukrainian", file: "Синя.хвиля.2024.mkv", query: "Синя хвиля", locale: "uk-UA", endpoint: movie,
			results: `{"results":[{"id":42,"title":"Синя хвиля","release_date":"2024-01-01"}]}`,
			want:    r2Identity{MediaTypeMovie, 42}, wantDetails: 1,
		},
		{
			name: "ordinary_russian", file: "Тихий.мыс.2024.mkv", query: "Тихий мыс", locale: "ru-RU", endpoint: movie,
			results: `{"results":[{"id":42,"title":"Тихий мыс","release_date":"2024-01-01"}]}`,
			want:    r2Identity{MediaTypeMovie, 42}, wantDetails: 1,
		},
		{
			name: "ordinary_latin_regional_fallback", file: "Zhertva.obstoyatelstv.2024.mkv", query: "Жертва обстоятельств", locale: "uk-UA", endpoint: movie,
			results: `{"results":[{"id":42,"title":"Жертва обстоятельств","release_date":"2024-01-01"}]}`,
			aliases: `{"titles":[{"title":"Жертва обстоятельств"}]}`,
			want:    r2Identity{MediaTypeMovie, 42}, wantDetails: 1,
		},
		{
			name: "regional_search_of_ukrainian_title", file: "Синя.хвиля.2024.mkv", query: "Синя хвиля", locale: "ru-RU", endpoint: movie,
			results: `{"results":[{"id":43,"title":"Синя хвиля","release_date":"2003-01-01","popularity":1000},
				{"id":42,"original_title":"Синя хвиля","title":"Blue Wave","release_date":"2024-01-01"}]}`,
			want: r2Identity{MediaTypeMovie, 42}, wantDetails: 2, mustOmitYear: true,
		},
		{
			name: "latin_transliteration_with_exact_alias", file: "Zhertva.obstoyatelstv.2024.mkv", query: "Жертва обстоятельств", locale: "uk-UA", endpoint: movie,
			results: r2Movie,
			aliases: `{"titles":[{"title":"Жертва обстоятельств 2"},{"title":"Жертва обстоятельств"}]}`,
			want:    r2Identity{MediaTypeMovie, 42}, wantDetails: 1, mustOmitYear: true,
		},
		{
			name: "tv_with_exact_translation", file: "Далекий.берег.S01E01.2024.mkv", query: "Далекий берег", locale: "uk-UA", endpoint: tv,
			results:      `{"results":[{"id":73,"name":"Distant Shore","first_air_date":"2024-01-01"}]}`,
			translations: `{"id":73,"translations":[{"data":{"name":"Далекий берег"}}]}`,
			want:         r2Identity{MediaTypeTV, 73}, wantDetails: 1, mustOmitYear: true,
		},
		{
			name: "soft_sign_missing_from_release", file: "Genialnyj.plan.2026.AMZN.WEB-DLRip.AVC.mkv", query: "Гениальный план", locale: "uk-UA", endpoint: movie,
			results:      `{"results":[{"id":1561726,"title":"Masterplan","release_date":"2026-01-01"}]}`,
			translations: `{"id":1561726,"translations":[{"data":{"title":"Гениальный план"}}]}`,
			want:         r2Identity{MediaTypeMovie, 1561726}, wantDetails: 1, detailsYear: "2026", mustOmitYear: true,
		},
		{
			name: "soft_sign_regional_hit", file: "Centralnyj.dom.2024.mkv", query: "Центральный дом", locale: "ru-RU", endpoint: movie,
			results: `{"results":[{"id":42,"title":"Центральный дом","release_date":"2024-01-01"}]}`,
			aliases: `{"titles":[{"title":"Центральный дом"}]}`,
			want:    r2Identity{MediaTypeMovie, 42}, wantDetails: 1, mustOmitYear: true,
		},
		{
			name: "no_year_unique_title", file: "Синя.хвиля.mkv", query: "Синя хвиля", locale: "ru-RU", endpoint: movie,
			results: `{"results":[{"id":42,"title":"Синя хвиля","release_date":"2024-01-01"}]}`,
			want:    r2Identity{MediaTypeMovie, 42}, wantDetails: 1, mustOmitYear: true,
		},
		{
			name: "close_title_and_fuzzy_alias", file: "Синя.хвиля.2024.mkv", query: "Синя хвиля", locale: "ru-RU", endpoint: movie,
			results:      `{"results":[{"id":42,"title":"Синя хвиля 2","release_date":"2024-01-01","popularity":1000}]}`,
			aliases:      `{"titles":[{"title":"Синя хвиля 2"}]}`,
			translations: `{"id":42,"translations":[{"data":{"title":"Синя хвиля 2"}}]}`,
			wantDetails:  1, mustOmitYear: true,
		},
		{
			name: "same_year_homonyms", file: "Синя.хвиля.2024.mkv", query: "Синя хвиля", locale: "ru-RU", endpoint: movie,
			results: `{"results":[{"id":42,"title":"Синя хвиля","release_date":"2024-01-01","popularity":1000},
				{"id":43,"title":"Синя хвиля","release_date":"2024-02-01"}]}`,
			wantDetails: 2, mustOmitYear: true,
		},
		{
			name: "no_year_homonyms", file: "Синя.хвиля.mkv", query: "Синя хвиля", locale: "ru-RU", endpoint: movie,
			results: `{"results":[{"id":42,"title":"Синя хвиля","release_date":"2024-01-01","popularity":1000},
				{"id":43,"title":"Синя хвиля","release_date":"2000-01-01"}]}`,
			wantDetails: 2, mustOmitYear: true,
			want: r2Identity{MediaTypeMovie, 42}, wantReview: true,
		},
		{
			name: "unknown_or_incompatible_year", file: "Синя.хвиля.2024.mkv", query: "Синя хвиля", locale: "ru-RU", endpoint: movie,
			results:     `{"results":[{"id":42,"title":"Синя хвиля"},{"id":43,"title":"Синя хвиля","release_date":"2020-01-01"}]}`,
			wantDetails: 2, mustOmitYear: true,
			want: r2Identity{MediaTypeMovie, 42},
		},
		{
			name: "details_year_disagrees", file: "Синя.хвиля.2024.mkv", query: "Синя хвиля", locale: "ru-RU", endpoint: movie,
			results:     `{"results":[{"id":42,"title":"Синя хвиля","release_date":"2024-01-01"}]}`,
			wantDetails: 1, detailsYear: "2000", mustOmitYear: true,
		},
		{
			name: "translation_identity_mismatch", file: "Синя.хвиля.2024.mkv", query: "Синя хвиля", locale: "ru-RU", endpoint: movie,
			results: r2Movie, translations: `{"id":43,"translations":[{"data":{"title":"Синя хвиля"}}]}`, mustOmitYear: true,
			wantDetails: 1, apiError: true,
		},
		{
			name: "ordinary_english_miss", file: "Signal.2024.mkv",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, calls := r2Fixture(func(r *http.Request) (*http.Response, error) {
				q := r.URL.Query()
				path := r.URL.Path
				switch {
				case strings.HasPrefix(path, "/3/search/"):
					if tt.name == "soft_sign_regional_hit" && path == tt.endpoint && q.Get("query") == tt.query && q.Get("language") == "uk-UA" {
						return r2Response(200, `{"results":[{"id":42,"title":"An unrelated display title","release_date":"2024-01-01"}]}`)
					}
					if path == tt.endpoint && q.Get("query") == tt.query && q.Get("language") == tt.locale {
						if tt.mustOmitYear && (q.Has("year") || q.Has("first_air_date_year")) {
							t.Error("supplemental query filtered by year")
						}
						return r2Response(200, tt.results)
					}
					return r2Response(200, r2Empty)
				case strings.HasSuffix(path, "/translations"):
					return r2Response(200, tt.translations)
				case strings.HasSuffix(path, "/credits"):
					parts := strings.Split(path, "/")
					return r2Response(200, fmt.Sprintf(`{"id":%s,"cast":[]}`, parts[3]))
				case path == "/3/movie/42" || path == "/3/movie/43" || path == "/3/movie/1561726" || path == "/3/tv/73":
					var found tmdbSearchResponse
					if err := json.Unmarshal([]byte(tt.results), &found); err != nil {
						t.Fatal(err)
					}
					id, _ := strconv.Atoi(path[strings.LastIndex(path, "/")+1:])
					var date string
					for _, row := range found.Results {
						if row.ID == id {
							date = coalesce(row.ReleaseDate, row.FirstAirDate)
						}
					}
					if tt.detailsYear != "" {
						date = tt.detailsYear + "-01-01"
					}
					aliases, trans := tt.aliases, tt.translations
					if path == "/3/tv/73" {
						aliases = coalesce(aliases, `{"results":[]}`)
					} else {
						aliases = coalesce(aliases, `{"titles":[]}`)
					}
					trans = coalesce(trans, `{"translations":[]}`)
					titleKey, dateKey := "title", "release_date"
					if path == "/3/tv/73" {
						titleKey, dateKey = "name", "first_air_date"
					}
					return r2Response(200, fmt.Sprintf(`{"id":%d,%q:"Назва","overview":"Розповідь українською",%q:%q,"alternative_titles":%s,"translations":%s}`,
						id, titleKey, dateKey, date, aliases, trans))
				default:
					t.Errorf("unexpected HTTP path %s", path)
					return r2Response(200, r2Empty)
				}
			})
			got, err := c.FetchFromFilename(t.Context(), tt.file)
			metrics := c.RequestMetrics()
			id := 0
			if got != nil {
				id = got.TMDBID
			}
			t.Logf("AUTO_AB %s actual=%d want=%d search=%d details=%d http=%d", tt.name, id, tt.want.id, metrics.SearchCalls, metrics.DetailsCalls, len(*calls))
			if tt.apiError {
				if got != nil || err == nil {
					t.Fatalf("expected typed section error; got %+v %v", got, err)
				}
			} else {
				r2Check(t, tt.file, got, err, tt.want, *calls)
				if got != nil && got.NeedsReview != tt.wantReview {
					t.Fatalf("unexpected review: %+v", got)
				}
			}
			if metrics.DetailsCalls != tt.wantDetails {
				t.Errorf("details requests = %d; want %d", metrics.DetailsCalls, tt.wantDetails)
			}
		})
	}
}

func TestAutomaticExactFallbackPreservesCancellationAndCleanMiss(t *testing.T) {
	for _, cancelLookup := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelLookup), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			attempts := 0
			c, _ := r2Fixture(func(r *http.Request) (*http.Response, error) {
				q := r.URL.Query()
				if q.Get("language") == "ru-RU" && q.Get("query") == "Синя хвиля" {
					attempts++
					if cancelLookup {
						cancel()
						return nil, context.Canceled
					}
					return r2Response(200, r2Empty)
				}
				return r2Response(200, r2Empty)
			})
			got, err := c.FetchFromFilename(ctx, "Синя.хвиля.2024.mkv")
			if got != nil || attempts != 1 || (cancelLookup && !errors.Is(err, context.Canceled)) || (!cancelLookup && err != nil) {
				t.Fatalf("got %+v, %v after %d supplemental requests", got, err, attempts)
			}
		})
	}
}
