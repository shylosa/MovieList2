package tmdb

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestSearchCandidatesLocales(t *testing.T) {
	const (
		ukMovie = "uk-UA/movie"
		ruMovie = "ru-RU/movie"
		enMovie = "en-US/movie"
		ukTV    = "uk-UA/tv"
		ruTV    = "ru-RU/tv"
	)
	for _, tt := range []struct {
		name, title, mediaType string
		year                   int
		responses              map[string]string
		wantCalls              []string
		wantCandidates         []string
	}{
		{
			name: "ukrainian_exact_stops_after_requested_types", title: "Спільна назва", mediaType: "auto", year: 2026,
			responses: map[string]string{
				ukMovie: `[{"id":11,"title":"Спільна назва","release_date":"2026-01-01"}]`,
				ukTV:    `[{"id":11,"name":"Спільна назва","first_air_date":"2026-01-01"}]`,
			},
			wantCalls:      []string{ukMovie, ukTV},
			wantCandidates: []string{"tv:11:true:Спільна назва", "movie:11:true:Спільна назва"},
		},
		{
			name: "russian_upgrades_localized_duplicate", title: "Тихий берег", mediaType: "tv", year: 2026,
			responses: map[string]string{
				ukTV: `[{"id":21,"name":"Тихе узбережжя","first_air_date":"2026-01-01","popularity":900},
				         {"id":22,"name":"Інший серіал","first_air_date":"2026-01-01","popularity":1000}]`,
				ruTV: `[{"id":21,"name":"Тихий берег","first_air_date":"2026-01-01","popularity":1}]`,
			},
			wantCalls:      []string{ukTV, ruTV},
			wantCandidates: []string{"tv:21:true:Тихий берег", "tv:22:false:Інший серіал"},
		},
		{
			name: "ukrainian_exact_with_unknown_year_beats_english_noise", title: "Геніальний план", mediaType: "movie", year: 2026,
			responses: map[string]string{
				ukMovie: `[{"id":1561726,"title":"Геніальний план","original_title":"Masterplan"}]`,
				enMovie: `[{"id":31,"title":"Another Movie","release_date":"2026-01-01","popularity":1000}]`,
			},
			wantCalls:      []string{ukMovie, ruMovie, enMovie},
			wantCandidates: []string{"movie:1561726:true:Геніальний план", "movie:31:false:Another Movie"},
		},
		{
			name: "rank_full_result_pool_before_limit", title: "Червона лінія", mediaType: "movie", year: 2026,
			responses: map[string]string{
				ukMovie: `[{"id":41,"title":"Фільм 1","release_date":"2026-01-01","popularity":9},
				            {"id":42,"title":"Фільм 2","release_date":"2026-01-01","popularity":8},
				            {"id":43,"title":"Фільм 3","release_date":"2026-01-01","popularity":7},
				            {"id":44,"title":"Фільм 4","release_date":"2026-01-01","popularity":6},
				            {"id":45,"title":"Фільм 5","release_date":"2026-01-01","popularity":5}]`,
				ruMovie: `[{"id":46,"title":"Фильм 6"}, {"id":47,"title":"Фильм 7"}, {"id":48,"title":"Фильм 8"},
				            {"id":49,"title":"Фильм 9"}, {"id":50,"title":"Фильм 10"},
				            {"id":51,"title":"Красная линия","original_title":"Червона лінія","release_date":"2026-01-01"}]`,
			},
			wantCalls:      []string{ukMovie, ruMovie},
			wantCandidates: []string{"movie:51:true:Красная линия", "movie:41:false:Фільм 1", "movie:42:false:Фільм 2", "movie:43:false:Фільм 3", "movie:44:false:Фільм 4"},
		},
		{
			name: "english_stays_english", title: "Signal", mediaType: "movie", year: 2026,
			responses:      map[string]string{enMovie: `[{"id":61,"title":"Signal","release_date":"2026-01-01"}]`},
			wantCalls:      []string{enMovie},
			wantCandidates: []string{"movie:61:true:Signal"},
		},
		{
			name: "empty_responses", title: "Невідома назва", mediaType: "movie", year: 2026,
			wantCalls: []string{ukMovie, ruMovie, enMovie},
		},
		{
			name: "english_locale_can_supply_match", title: "Далека зірка", mediaType: "movie", year: 2026,
			responses:      map[string]string{enMovie: `[{"id":71,"title":"Distant Star","original_title":"Далека зірка","release_date":"2026-01-01"}]`},
			wantCalls:      []string{ukMovie, ruMovie, enMovie},
			wantCandidates: []string{"movie:71:true:Distant Star"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, calls := newSearchFixture(t, func(call string) (int, string) {
				u, err := url.Parse(call)
				if err != nil {
					t.Fatal(err)
				}
				q := u.Query()
				if q.Get("query") != tt.title || q.Has("year") || q.Has("first_air_date_year") {
					t.Fatalf("unexpected search parameters %v", q)
				}
				results := tt.responses[q.Get("language")+"/"+strings.TrimPrefix(u.Path, "/search/")]
				if results == "" {
					results = "[]"
				}
				return 200, `{"results":` + results + `}`
			})
			got, err := c.SearchCandidates(context.Background(), tt.title, tt.year, tt.mediaType)
			wantCalls := make([]string, 0, len(tt.wantCalls))
			for _, call := range tt.wantCalls {
				lang, mediaType, _ := strings.Cut(call, "/")
				wantCalls = append(wantCalls, "/search/"+mediaType+"?api_key=REDACTED&language="+lang+"&query="+url.QueryEscape(tt.title))
			}
			assertSearchFixture(t, *calls, wantCalls, got, err)
			var candidates []string
			for _, item := range got {
				candidates = append(candidates, fmt.Sprintf("%s:%d:%t:%s", item.MediaType, item.TMDBID, item.Exact, item.Title))
			}
			if err != nil || got == nil || !slices.Equal(candidates, tt.wantCandidates) {
				t.Fatalf("candidates = %v, %v; want %v", candidates, err, tt.wantCandidates)
			}
		})
	}
}

func TestSearchCandidatesRestoresSoftSignAfterUncorrectedTransliteration(t *testing.T) {
	const query = "Centralnyj dom"
	const uncorrected = "Централный дом"
	const corrected = "Центральный дом"
	movieCall := func(title, lang string) string {
		return "/search/movie?api_key=REDACTED&language=" + lang + "&query=" + url.QueryEscape(title)
	}
	c, calls := newSearchFixture(t, func(call string) (int, string) {
		if call == movieCall(corrected, "uk-UA") {
			return 200, `{"results":[{"id":42,"title":"Центральный дом","release_date":"2026-01-01"}]}`
		}
		return 200, `{"results":[]}`
	})
	got, err := c.SearchCandidates(context.Background(), query, 2026, "movie")
	assertSearchFixture(t, *calls, []string{
		movieCall(query, "en-US"), movieCall(uncorrected, "uk-UA"),
		movieCall(uncorrected, "ru-RU"), movieCall(uncorrected, "en-US"),
		movieCall(corrected, "uk-UA"),
	}, got, err)
	if err != nil || len(got) != 1 || got[0].TMDBID != 42 || !got[0].Exact {
		t.Fatalf("candidates = %+v, %v; want exact movie:42", got, err)
	}
}
