package tmdb

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestStage26UnicodeAndParser(t *testing.T) {
	for _, tc := range []struct {
		a, b  string
		exact bool
	}{
		{"Heat", "HEAT", true}, {"Рік", "рік", true}, {"Cafe\u0301", "CAFÉ", true},
		{"Cafe", "Café", false}, {"Щось", "Щос", false}, {"Все", "Всё", false},
		{"君の名は", "君の名は", true}, {"기생충", "기생충", true}, {"君の名は", "千と千尋", false},
		{"C++", "C", false}, {"C++", "c++", true}, {"—", "", false}, {"+ +", "+ +", false},
		{"О’Браєн", "о'браєн", true}, {"Straße", "STRASSE", true}, {"Aster", "Аster", false},
	} {
		if got := TitleSimilarity(tc.a, tc.b); (got == 1) != tc.exact {
			t.Errorf("%q / %q: similarity=%g, exact=%v", tc.a, tc.b, got, tc.exact)
		}
	}
	if matchTitle("Rick and Morty", "Rick and Morty The Anime").class != titlePartial ||
		matchTitle("Stone", "Stonework").class == titlePartial {
		t.Fatal("contains must respect token boundaries")
	}
	for _, tc := range []struct {
		file, title, imdb string
		year              int
		tv                bool
	}{
		{"1917.mkv", "1917", "", 0, false}, {"1917.2019.mkv", "1917", "", 2019, false},
		{"C++.mkv", "C++", "", 0, false}, {"君の名は.mkv", "君の名は", "", 0, false},
		{"Futurama S8.mkv", "Futurama", "", 0, true}, {"Futurama Season 8.mkv", "Futurama", "", 0, true},
		{"Futurama 8 сезон.mkv", "Futurama", "", 0, true}, {"S8E04.Futurama.mkv", "Futurama", "", 0, true},
		{"Rick and Morty S07E05 (2023).mkv", "Rick and Morty", "", 2023, true},
		{"tt1000001/tt1000002/Signal_tt1000003.mkv", "Signal", "tt1000003", 0, false},
		{"tt1000001/Signal_tt1000002_tt1000003.mkv", "Signal", "", 0, false},
		{"tt1000001/tt1000002/Signal.mkv", "Signal", "", 0, false},
		{"tt1000001/tt1000001/Signal_tt1000001.mkv", "Signal", "tt1000001", 0, false},
	} {
		p := ParseFilename(filepath.FromSlash(tc.file))
		if p.CleanTitle != tc.title || p.IMDBID != tc.imdb || p.Year != tc.year || p.StrictTV != tc.tv {
			t.Errorf("%s: parsed %+v", tc.file, p)
		}
	}
}

func TestStage26DecisionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		year, runtime                 int
		countries, review, unresolved string
		id                            int
	}{
		{"39", 2024, 39, "[]", "short_runtime", "", 8},
		{"40", 2024, 40, "[]", "short_runtime", "", 8},
		{"59", 2024, 59, "[]", "short_runtime", "", 8},
		{"60", 2024, 60, "[]", "", "", 8},
		{"no runtime", 2024, 0, "[]", "", "", 8},
		{"year -1", 2023, 90, "[]", "", "", 8},
		{"year +1", 2025, 90, "[]", "", "", 8},
		{"year -2", 2022, 90, "[]", "year_conflict", "", 8},
		{"year +2", 2026, 90, "[]", "year_conflict", "", 8},
		{"year -3", 2021, 90, "[]", "", "", 0},
		{"year +3", 2027, 90, "[]", "", "", 0},
		{"unknown year", 0, 90, "[]", "", "", 8},
		{"SU", 2024, 90, `[{"iso_3166_1":"SU"}]`, "", "", 8},
		{"RU unknown", 0, 90, `[{"iso_3166_1":"RU"}]`, "", "production_country_ru", 0},
		{"RU + PL", 2024, 90, `[{"iso_3166_1":"PL"},{"iso_3166_1":"RU"}]`, "", "", 8},
		{"incomplete", 2024, 90, `[{"iso_3166_1":"RU"},{}]`, "", "", 8},
		{"missing countries", 2024, 90, "null", "", "", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					return r2Response(200, `{"results":[{"id":8,"title":"Signal","release_date":"2024-01-01"}]}`)
				case "/3/movie/8":
					return r2Response(200, stage26Movie(8, "Signal", tc.year, tc.runtime, tc.countries, `,"credits":{"cast":[]}`))
				default:
					t.Fatalf("unexpected endpoint %s", req.URL.Path)
					return nil, nil
				}
			})
			got, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename("Signal.2024.mkv"), "Signal.2024.mkv")
			id, review := 0, ""
			if got != nil {
				id, review = got.TMDBID, got.ReviewReason
			}
			if err != nil || id != tc.id || reason != tc.unresolved || review != tc.review {
				t.Fatalf("id=%d review=%q unresolved=%q err=%v GET=%v", id, review, reason, err, *calls)
			}
		})
	}
	for _, tc := range []struct {
		countries string
		year      string
		want      int
	}{
		{`[{"iso_3166_1":" ru "},{"iso_3166_1":"RU"}]`, "1999", countryRUPre2000},
		{`[{"iso_3166_1":" ru "},{"iso_3166_1":"RU"}]`, "2000", countryRU2000s},
		{`[{"iso_3166_1":" ru "},{"iso_3166_1":"RU"}]`, "2009", countryRU2000s},
		{`[{"iso_3166_1":" ru "},{"iso_3166_1":"RU"}]`, "2010", countryBlocked},
		{`[{"iso_3166_1":" su "}]`, "1965", countrySU},
		{`[{"iso_3166_1":"SU"}]`, "", countrySU},
		{`[{"iso_3166_1":"SU"},{"iso_3166_1":"FR"}]`, "1965", countryNeutral},
		{`[{"iso_3166_1":"SU"},{"iso_3166_1":"RU"}]`, "2015", countryBlocked},
		{`[{"iso_3166_1":"SU"},{"iso_3166_1":"RU"}]`, "1995", countryRUPre2000},
	} {
		m := recognitionMetadata{ProductionCountries: []byte(tc.countries)}
		if got := m.countryPolicy(tc.year); got != tc.want {
			t.Errorf("countries=%s year=%s country policy %d, want %d", tc.countries, tc.year, got, tc.want)
		}
	}
	if !(countryNeutral < countrySU && countrySU < countryRUPre2000 && countryRUPre2000 < countryRU2000s && countryRU2000s < countryBlocked) {
		t.Fatalf("unexpected country priority ordering: neutral=%d su=%d ruPre2000=%d ru2000s=%d blocked=%d",
			countryNeutral, countrySU, countryRUPre2000, countryRU2000s, countryBlocked)
	}
}

func stage26Movie(id int, title string, year, runtime int, countries, extra string) string {
	date := ""
	if year > 0 {
		date = fmt.Sprintf("%d-01-01", year)
	}
	return fmt.Sprintf(`{"id":%d,"title":"Українська назва","original_title":%q,"release_date":%q,"runtime":%d,"overview":"Розповідь про українські міста","production_countries":%s%s}`,
		id, title, date, runtime, countries, extra)
}

func TestStage26ExactMovieCompetition(t *testing.T) {
	const combined = "/movie/%d?append_to_response=alternative_titles%%2Ctranslations&language=uk-UA"
	for _, tc := range []struct {
		name                                   string
		yearA, runtimeA, yearB, runtimeB, want int
		countries                              string
	}{
		{"Oculus", 2013, 14, 2014, 105, 157547, "[]"},
		{"equal", 2013, 100, 2013, 100, 0, "[]"},
		{"blocked strongest", 2013, 100, 2014, 100, 0, `[{"iso_3166_1":"RU"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortlist := fmt.Sprintf(`{"results":[{"id":385938,"title":"Oculus","release_date":"%d-01-01"},
				{"id":157547,"title":"Oculus","release_date":"%d-01-01"}]}`, tc.yearA, tc.yearB)
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					return r2Response(200, shortlist)
				case "/3/movie/385938":
					return r2Response(200, stage26Movie(385938, "Oculus", tc.yearA, tc.runtimeA, tc.countries, ""))
				case "/3/movie/157547":
					return r2Response(200, stage26Movie(157547, "Oculus", tc.yearB, tc.runtimeB, "[]", ""))
				case "/3/movie/157547/credits":
					return r2Response(200, `{"id":157547,"cast":[{"name":"Karen Gillan"}]}`)
				default:
					t.Fatalf("unexpected endpoint %s", req.URL.Path)
					return nil, nil
				}
			})
			got, unresolved, err := c.RecognizeFromParsed(t.Context(), ParseFilename("Oculus.2013.mkv"), "Oculus.2013.mkv")
			id := 0
			if got != nil {
				id = got.TMDBID
			}
			if err != nil || id != tc.want || (tc.name == "blocked strongest") != (unresolved == "production_country_ru") {
				t.Fatalf("got %+v unresolved %q err %v calls=%v", got, unresolved, err, *calls)
			}
			expected := []string{"/search/movie?language=en-US&query=Oculus&year=2013", fmt.Sprintf(combined, 385938),
				"/search/movie?language=en-US&query=Oculus", fmt.Sprintf(combined, 157547)}
			if tc.yearB == 2013 {
				expected[2], expected[3] = expected[3], expected[2]
			}
			if got != nil {
				expected = append(expected, "/movie/157547/credits?language=uk-UA")
				if got.Cast != "Karen Gillan" || got.Runtime != 105 || got.NeedsReview {
					t.Fatalf("catalog %+v", got)
				}
			}
			r2CheckCalls(t, *calls, expected)
		})
	}
}

func TestStage26StrictTV(t *testing.T) {
	for _, tc := range []struct {
		file, title string
		id          int
	}{
		{"Futurama S8.mkv", "Futurama", 615}, {"Rick and Morty S07E05 (2023).mkv", "Rick and Morty", 60625},
	} {
		c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/tv":
				return r2Response(200, fmt.Sprintf(`{"results":[{"id":202282,"name":%q,"popularity":999},
					{"id":%d,"name":%q,"first_air_date":"2013-01-01"}]}`, tc.title+" The Anime", tc.id, tc.title))
			case fmt.Sprintf("/3/tv/%d", tc.id):
				return r2Response(200, fmt.Sprintf(`{"id":%d,"name":"Українська назва","original_name":%q,"first_air_date":"2013-01-01","overview":"Розповідь про українські міста","credits":{"cast":[]}}`, tc.id, tc.title))
			default:
				t.Fatalf("unexpected endpoint %s", req.URL.Path)
				return nil, nil
			}
		})
		got, err := c.FetchFromFilename(t.Context(), tc.file)
		r2Check(t, tc.file, got, err, r2Identity{MediaTypeTV, tc.id}, *calls)
		if len(*calls) != 2 || strings.Contains((*calls)[0], "year") || got == nil || got.NeedsReview {
			t.Fatalf("TV control: %+v %v", got, *calls)
		}
	}
}

func TestStage26VerificationBudget(t *testing.T) {
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			if req.URL.Query().Has("year") {
				return r2Response(200, `{"results":[{"id":1,"title":"Nimbus"},{"id":2,"title":"Station"},{"id":3,"title":"Horizon"}]}`)
			}
			return r2Response(200, `{"results":[{"id":4,"title":"Signal","release_date":"2024-01-01"}]}`)
		case "/3/movie/4":
			return r2Response(200, stage26Movie(4, "Signal", 2024, 100, "[]", `,"credits":{"cast":[]}`))
		default:
			t.Fatalf("a weak candidate displaced the reserve: %s", req.URL.Path)
			return nil, nil
		}
	})
	got, err := c.FetchFromFilename(t.Context(), "Signal.2024.mkv")
	r2Check(t, "reserve", got, err, r2Identity{MediaTypeMovie, 4}, *calls)
	r2CheckCalls(t, *calls, []string{"/search/movie?language=en-US&query=Signal&year=2024",
		"/search/movie?language=en-US&query=Signal", "/movie/4?append_to_response=credits&language=uk-UA"})
}

func TestStage26IMDbTypedCollision(t *testing.T) {
	for _, strict := range []bool{false, true} {
		c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/find/tt1234567":
				return r2Response(200, `{"movie_results":[{"id":42}],"tv_results":[{"id":42},{"id":42}]}`)
			case "/3/search/movie", "/3/search/tv":
				return r2Response(200, r2Empty)
			case "/3/tv/42":
				return r2Response(200, `{"id":42,"name":"Українська назва","original_name":"Signal","overview":"Розповідь про українські міста"}`)
			case "/3/tv/42/credits":
				return r2Response(200, `{"id":42,"cast":[]}`)
			default:
				t.Fatalf("unexpected endpoint %s", req.URL.Path)
				return nil, nil
			}
		})
		path := "Signal.tt1234567.mkv"
		if strict {
			path = "Signal.S8.tt1234567.mkv"
		}
		got, err := c.FetchFromFilename(t.Context(), path)
		if strict {
			r2Check(t, path, got, err, r2Identity{MediaTypeTV, 42}, *calls)
			r2CheckCalls(t, *calls, []string{"/find/tt1234567?external_source=imdb_id&language=uk-UA", "/tv/42?language=uk-UA", "/tv/42/credits?language=uk-UA"})
		} else {
			r2Check(t, path, got, err, r2Identity{}, *calls)
			r2CheckCalls(t, *calls, []string{"/find/tt1234567?external_source=imdb_id&language=uk-UA", "/search/movie?language=en-US&query=Signal", "/search/tv?language=en-US&query=Signal"})
		}
	}
}

func TestStage26TitleSectionStates(t *testing.T) {
	for _, tc := range []struct {
		kind         MediaType
		section, raw string
		embedded     bool
		state        titleSectionState
	}{
		{MediaTypeMovie, "alternative_titles", "", true, titleSectionMissing},
		{MediaTypeMovie, "alternative_titles", "null", true, titleSectionNull},
		{MediaTypeMovie, "alternative_titles", `{"titles":[]}`, true, titleSectionValid},
		{MediaTypeMovie, "alternative_titles", `{"titles":null}`, true, titleSectionInvalid},
		{MediaTypeMovie, "alternative_titles", `{"id":9,"titles":[{"title":"Foreign"}]}`, true, titleSectionWrongID},
		{MediaTypeMovie, "alternative_titles", `{"titles":[]}`, false, titleSectionInvalid},
		{MediaTypeTV, "alternative_titles", `{"id":8,"titles":[]}`, false, titleSectionInvalid},
		{MediaTypeTV, "alternative_titles", `{"id":8,"results":[{"title":"Alias"}]}`, false, titleSectionValid},
		{MediaTypeMovie, "translations", `{"translations":[{"data":{"title":"Translation"}}]}`, true, titleSectionValid},
		{MediaTypeTV, "translations", `{"translations":[{"data":{"name":"Translation"}}]}`, true, titleSectionValid},
		{MediaTypeTV, "translations", `{"translations":[{"data":{"title":"Wrong type"}}]}`, true, titleSectionInvalid},
	} {
		p := decodeTitleSection([]byte(tc.raw), recognitionID{tc.kind, 8}, tc.section, tc.embedded)
		if p.state != tc.state {
			t.Errorf("%s/%s: %q got %s want %s", tc.kind, tc.section, tc.raw, p.state, tc.state)
		}
	}
}

func TestStage26RootAndSectionReuse(t *testing.T) {
	for _, tc := range []struct {
		name, rootSections, reserved string
		missingStandalone            bool
	}{
		{"alias", `,"alternative_titles":{"titles":[{"title":"Охрана звёзд"}]},"translations":{"translations":[]}`, "", false},
		{"translation", `,"alternative_titles":{"titles":[]},"translations":{"translations":[{"data":{"title":"Охрана звёзд"}}]}`, "", false},
		{"missing alias", `,"translations":{"translations":[]}`, `{"id":8,"titles":[{"title":"Охрана звёзд"}]}`, false},
		{"invalid alias", `,"alternative_titles":{"titles":null},"translations":{"translations":[]}`, `{"id":8,"titles":[{"title":"Охрана звёзд"}]}`, false},
		{"missing standalone", `,"alternative_titles":null,"translations":{"translations":[]}`, "", true},
		{"locale", `,"alternative_titles":{"titles":[]},"translations":{"translations":[]}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			roots, aliases, ru, searches := 0, 0, 0, 0
			file := "Охрана звёзд.mkv"
			if tc.name == "alias" {
				file = "Охрана звёзд.2024.mkv"
			}
			if tc.name == "locale" {
				file = "40 свиданий, 40 ночей.mkv"
			}
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					searches++
					title := "Guarding Stars"
					if req.URL.Query().Get("language") == "ru-RU" {
						title = "40 свиданий, 40 ночей"
						ru++
					}
					return r2Response(200, fmt.Sprintf(`{"results":[{"id":8,"title":%q}]}`, title))
				case "/3/search/tv":
					return r2Response(200, r2Empty)
				case "/3/movie/8":
					roots++
					return r2Response(200, stage26Movie(8, "Guarding Stars", 2024, 100, "[]", tc.rootSections))
				case "/3/movie/8/alternative_titles":
					aliases++
					if tc.missingStandalone {
						return r2Response(404, "")
					}
					return r2Response(200, tc.reserved)
				case "/3/movie/8/credits":
					return r2Response(200, `{"id":8,"cast":[{"name":"Actor"}]}`)
				default:
					t.Fatalf("unexpected endpoint %s", req.URL.Path)
					return nil, nil
				}
			})
			got, err := c.FetchFromFilename(t.Context(), file)
			if tc.missingStandalone {
				if got != nil || err != nil || roots != 1 || aliases != 1 || len(*calls) != 5 {
					t.Fatalf("missing title evidence should give a bounded clean miss: %+v %v GET=%v", got, err, *calls)
				}
				return
			}
			r2Check(t, tc.name, got, err, r2Identity{MediaTypeMovie, 8}, *calls)
			if got == nil || got.Cast != "Actor" || roots != 1 || (aliases == 1) != (tc.reserved != "") || (ru == 1) != (tc.name == "locale") {
				t.Fatalf("unexpected catalog or redundant GET: %+v %v", got, *calls)
			}
			if tc.name == "alias" && searches != 1 {
				t.Fatalf("exact alias and confirmed year should avoid the unfiltered search: %v", *calls)
			}
		})
	}
}

func TestNonStrictTVYearAndSingleVideoFileGuard(t *testing.T) {
	const tvSearchOfficeGirls = `{"results":[{"id":40480,"name":"Office Girls","original_name":"小資女孩向前衝","first_air_date":"2011-08-21","vote_count":10}]}`
	const tvDetailsOfficeGirls = `{"id":40480,"name":"Office Girls","original_name":"小資女孩向前衝","first_air_date":"2011-08-21","overview":"Тайванський серіал.","production_countries":[{"iso_3166_1":"TW"},{"iso_3166_1":"US"}],"credits":{"cast":[]}}`

	t.Run("non_strict_tv_rejects_incompatible_release_year", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, r2Empty)
			case "/3/search/tv":
				return r2Response(200, tvSearchOfficeGirls)
			case "/3/tv/40480":
				return r2Response(200, tvDetailsOfficeGirls)
			default:
				t.Fatalf("unexpected endpoint %s", req.URL.Path)
				return nil, nil
			}
		})
		parsed := ParseFilename("Office Girls (1989).avi")
		info, unresolved, err := c.RecognizeFromParsed(t.Context(), parsed, "Office Girls (1989).avi")
		if err != nil || info != nil || unresolved != "" {
			t.Fatalf("expected clean miss for 1989 vs 2011 TV, got info=%+v unresolved=%q err=%v", info, unresolved, err)
		}
	})

	t.Run("non_strict_tv_accepts_matching_year_and_reviews_two_year_gap", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			tvYear     int
			wantReview string
		}{
			{"exact_year", 2024, ""},
			{"two_year_gap", 2026, "year_conflict"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
					switch req.URL.Path {
					case "/3/search/movie":
						return r2Response(200, r2Empty)
					case "/3/search/tv":
						return r2Response(200, fmt.Sprintf(`{"results":[{"id":40480,"name":"Signal","original_name":"Signal","first_air_date":"%d-01-01"}]}`, tc.tvYear))
					case "/3/tv/40480":
						return r2Response(200, fmt.Sprintf(`{"id":40480,"name":"Сигнал","original_name":"Signal","first_air_date":"%d-01-01","overview":"Український опис серіалу.","credits":{"cast":[]}}`, tc.tvYear))
					default:
						t.Fatalf("unexpected endpoint %s", req.URL.Path)
						return nil, nil
					}
				})
				info, unresolved, err := c.RecognizeFromParsed(t.Context(), ParseFilename("Signal (2024).mkv"), "Signal (2024).mkv")
				if err != nil || unresolved != "" || info == nil || info.TMDBID != 40480 || info.MediaType != MediaTypeTV ||
					info.ReviewReason != tc.wantReview || info.NeedsReview != (tc.wantReview != "") {
					t.Fatalf("got info=%+v unresolved=%q err=%v, want tv:40480 review=%q", info, unresolved, err, tc.wantReview)
				}
			})
		}
	})

	t.Run("strict_tv_still_ignores_episode_year_mismatch", func(t *testing.T) {
		c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/tv":
				return r2Response(200, `{"results":[{"id":60625,"name":"Rick and Morty","original_name":"Rick and Morty","first_air_date":"2013-12-02"}]}`)
			case "/3/tv/60625":
				return r2Response(200, `{"id":60625,"name":"Рік та Морті","original_name":"Rick and Morty","first_air_date":"2013-12-02","overview":"Анімаційний серіал.","credits":{"cast":[]}}`)
			default:
				t.Fatalf("unexpected endpoint %s", req.URL.Path)
				return nil, nil
			}
		})
		parsed := ParseFilename("Rick and Morty S07E05 (2023).mkv")
		parsed.SingleVideoFile = true
		info, unresolved, err := c.RecognizeFromParsed(t.Context(), parsed, "Rick and Morty S07E05 (2023).mkv")
		if err != nil || unresolved != "" || info == nil || info.TMDBID != 60625 || info.MediaType != MediaTypeTV || info.NeedsReview {
			t.Fatalf("strict TV regressed: info=%+v unresolved=%q err=%v calls=%v", info, unresolved, err, *calls)
		}
	})

	t.Run("single_video_file_skips_tv_fallback_in_deterministic_and_ai_propose", func(t *testing.T) {
		tvCalls := 0
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/3/search/tv" {
				tvCalls++
				return r2Response(200, tvSearchOfficeGirls)
			}
			return r2Response(200, r2Empty)
		})
		parsed := ParseFilename("Office Girls.avi")
		parsed.SingleVideoFile = true
		lookup := c.NewFileRecognition(t.Context(), parsed, "Office Girls.avi")
		info, unresolved, err := lookup.Lookup()
		if err != nil || info != nil || unresolved != "" {
			t.Fatalf("deterministic lookup = (%+v, %q, %v), want clean miss", info, unresolved, err)
		}
		aiInfo, hint, reason, err := lookup.VerifyHypothesis(t.Context(), "", "Office Girls", 0)
		if err != nil || aiInfo != nil || hint.TMDBID != 0 || reason != "tmdb_no_match" {
			t.Fatalf("AI propose = (%+v, %+v, %q, %v), want tmdb_no_match", aiInfo, hint, reason, err)
		}
		if tvCalls != 0 {
			t.Fatalf("expected 0 /3/search/tv calls for single video file without TV markers, got %d", tvCalls)
		}
	})

	t.Run("ai_propose_rejects_non_strict_tv_with_incompatible_release_year", func(t *testing.T) {
		detailsCalls := 0
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, r2Empty)
			case "/3/search/tv":
				return r2Response(200, tvSearchOfficeGirls)
			case "/3/tv/40480":
				detailsCalls++
				return r2Response(200, tvDetailsOfficeGirls)
			default:
				t.Fatalf("unexpected endpoint %s", req.URL.Path)
				return nil, nil
			}
		})
		parsed := ParseFilename("Office Girls (1989).avi")
		lookup := c.NewFileRecognition(t.Context(), parsed, "Office Girls (1989).avi")
		info, hint, reason, err := lookup.VerifyHypothesis(t.Context(), "", "Office Girls", 0)
		if err != nil || info != nil || hint.TMDBID != 0 || reason != "tmdb_no_match" || detailsCalls != 0 {
			t.Fatalf("AI propose search-year 1989 vs 2011 TV = (%+v, %+v, %q, %v) details=%d, want tmdb_no_match without Details GET", info, hint, reason, err, detailsCalls)
		}

		// When Search omits first_air_date, Details verification must still reject the mismatch.
		c2, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, r2Empty)
			case "/3/search/tv":
				return r2Response(200, `{"results":[{"id":40480,"name":"Office Girls","original_name":"小資女孩向前衝"}]}`)
			case "/3/tv/40480":
				return r2Response(200, tvDetailsOfficeGirls)
			default:
				t.Fatalf("unexpected endpoint %s", req.URL.Path)
				return nil, nil
			}
		})
		lookup2 := c2.NewFileRecognition(t.Context(), parsed, "Office Girls (1989).avi")
		info2, hint2, reason2, err2 := lookup2.VerifyHypothesis(t.Context(), "", "Office Girls", 0)
		if err2 != nil || info2 != nil || hint2.TMDBID != 0 || reason2 != "filename_year_mismatch" {
			t.Fatalf("AI propose details-year 1989 vs 2011 TV = (%+v, %+v, %q, %v), want filename_year_mismatch", info2, hint2, reason2, err2)
		}
	})

	t.Run("single_video_file_preserves_weak_episode_folder_fallback", func(t *testing.T) {
		var tvQueries []string
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, r2Empty)
			case "/3/search/tv":
				tvQueries = append(tvQueries, req.URL.Query().Get("query"))
				if req.URL.Query().Get("query") == "Скарпетта" {
					return r2Response(200, `{"results":[{"id":777,"name":"Скарпетта","original_name":"Scarpetta","first_air_date":"2026-03-01"}]}`)
				}
				return r2Response(200, r2Empty)
			case "/3/tv/777":
				return r2Response(200, `{"id":777,"name":"Скарпетта","original_name":"Scarpetta","first_air_date":"2026-03-01","overview":"Детективний серіал.","credits":{"cast":[]}}`)
			default:
				t.Fatalf("unexpected endpoint %s", req.URL.Path)
				return nil, nil
			}
		})
		path := filepath.FromSlash("D:/Media/Скарпетта/Скарпетта 8.WEB-DLRip.mkv")
		parsed := ParseFilename(path)
		parsed.SingleVideoFile = true
		info, unresolved, err := c.RecognizeFromParsed(t.Context(), parsed, path)
		if err != nil || unresolved != "" || info == nil || info.TMDBID != 777 || info.MediaType != MediaTypeTV ||
			!info.NeedsReview || info.ReviewReason != "weak_episode_number" {
			t.Fatalf("weak episode single file = (%+v, %q, %v), want tv:777 weak_episode_number", info, unresolved, err)
		}
		if len(tvQueries) != 1 || tvQueries[0] != "Скарпетта" {
			t.Fatalf("expected only parent folder TV query, got %v", tvQueries)
		}
	})
}

func TestCyrillicNoYearReservesRuSlotAndRejectsWeakSUAgainstDominantModern(t *testing.T) {
	t.Run("ru_fallback_verifies_dominant_modern_movie_and_demotes_SU", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				if req.URL.Query().Get("language") == "ru-RU" {
					return r2Response(200, `{"results":[
						{"id":13972,"title":"Женщины","original_title":"The Women","release_date":"2008-09-12","vote_count":393},
						{"id":77770,"title":"Женщины","original_title":"Женщины","release_date":"1965-03-07","vote_count":8}
					]}`)
				}
				return r2Response(200, `{"results":[
					{"id":77770,"title":"Женщины","original_title":"Женщины","release_date":"1965-03-07","vote_count":8},
					{"id":534230,"title":"Женщины","original_title":"Женщины","release_date":"2016-01-01","vote_count":0},
					{"id":552391,"title":"Женщины","original_title":"Женщины","release_date":"2018-01-01","vote_count":0}
				]}`)
			case "/3/movie/77770":
				return r2Response(200, stage26Movie(77770, "Женщины", 1965, 106, `[{"iso_3166_1":"SU"}]`,
					`,"vote_count":8,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
			case "/3/movie/534230":
				return r2Response(200, stage26Movie(534230, "Женщины", 2016, 14, `[{"iso_3166_1":"RU"}]`,
					`,"vote_count":0,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
			case "/3/movie/552391":
				return r2Response(200, stage26Movie(552391, "Женщины", 2018, 61, `[{"iso_3166_1":"RU"}]`,
					`,"vote_count":0,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
			case "/3/movie/13972":
				return r2Response(200, `{"id":13972,"title":"Жінки","original_title":"The Women","release_date":"2008-09-12","runtime":114,"overview":"Український опис фільму.","production_countries":[{"iso_3166_1":"US"}],"vote_count":393,"alternative_titles":{"titles":[]},"translations":{"translations":[{"iso_639_1":"ru","iso_3166_1":"RU","data":{"title":"Женщины"}}]},"credits":{"cast":[]}}`)
			default:
				return r2Response(200, r2Empty)
			}
		})

		file := "Женщины.mkv"
		parsed := ParseFilename(file)
		parsed.SingleVideoFile = true
		lookup := c.NewFileRecognition(t.Context(), parsed, file)
		info, unresolved, err := lookup.Lookup()
		if err != nil || info != nil || unresolved != "" {
			t.Fatalf("expected AI escalation, got info=%+v unresolved=%q err=%v", info, unresolved, err)
		}

		evidence := lookup.Evidence()
		if len(evidence.Candidates) < 2 {
			t.Fatalf("expected at least 2 AI candidates, got %+v", evidence.Candidates)
		}
		if evidence.Candidates[0].Identity != "movie:13972" || !evidence.Candidates[0].Verified {
			t.Fatalf("expected verified movie:13972 first in AI evidence, got %+v", evidence.Candidates)
		}

		rejectedSU, _, suReason, err := lookup.VerifyHypothesis(t.Context(), "movie:77770", "", 0)
		if err != nil || rejectedSU != nil || suReason != "b1_competitor_equal_or_stronger" {
			t.Fatalf("AI selection of 1965 SU film must be rejected, got info=%+v reason=%q err=%v", rejectedSU, suReason, err)
		}

		selectedUS, _, selReason, err := lookup.VerifyHypothesis(t.Context(), "movie:13972", "", 0)
		if err != nil || selectedUS == nil || selectedUS.TMDBID != 13972 || !selectedUS.NeedsReview || selReason != "ai_selected_ambiguous" {
			t.Fatalf("AI selection of 2008 US film = (%+v, %q, %v), want movie:13972 ai_selected_ambiguous", selectedUS, selReason, err)
		}
	})

	t.Run("plausible_ai_selection_rejects_weak_candidate_against_dominant_unverified_competitor", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, `{"results":[
					{"id":101,"title":"Shadow","original_title":"Shadow","release_date":"1970-01-01","vote_count":8},
					{"id":102,"title":"Shadow","original_title":"Shadow","release_date":"1990-01-01","vote_count":5},
					{"id":103,"title":"Shadow","original_title":"Shadow","release_date":"2001-01-01","vote_count":4},
					{"id":104,"title":"Shadow","original_title":"Shadow","release_date":"2015-01-01","vote_count":500}
				]}`)
			case "/3/movie/101":
				return r2Response(200, stage26Movie(101, "Shadow", 1970, 95, `[{"iso_3166_1":"US"}]`, `,"vote_count":8,"credits":{"cast":[]}`))
			case "/3/movie/102":
				return r2Response(200, stage26Movie(102, "Shadow", 1990, 95, `[{"iso_3166_1":"US"}]`, `,"vote_count":5,"credits":{"cast":[]}`))
			case "/3/movie/103":
				return r2Response(200, stage26Movie(103, "Shadow", 2001, 95, `[{"iso_3166_1":"US"}]`, `,"vote_count":4,"credits":{"cast":[]}`))
			case "/3/movie/104":
				return r2Response(200, stage26Movie(104, "Shadow", 2015, 110, `[{"iso_3166_1":"US"}]`, `,"vote_count":500,"credits":{"cast":[]}`))
			default:
				return r2Response(200, r2Empty)
			}
		})

		file := "Shadow.mkv"
		parsed := ParseFilename(file)
		parsed.SingleVideoFile = true
		lookup := c.NewFileRecognition(t.Context(), parsed, file)
		// Verify 101..103 directly while leaving 104 (500 votes) unverified in the pool.
		if err := lookup.search(MediaTypeMovie, titleQuery{"Shadow", "basename"}, 0); err != nil {
			t.Fatalf("search failed: %v", err)
		}
		for _, id := range []int{101, 102, 103} {
			cand := lookup.candidates[recognitionID{MediaTypeMovie, id}]
			if err := lookup.verify(cand, ""); err != nil {
				t.Fatalf("verify %d failed: %v", id, err)
			}
			cand.proof = lookup.candidateProof(cand)
		}
		if lookup.candidates[recognitionID{MediaTypeMovie, 104}].verified() {
			t.Fatalf("expected movie:104 to remain unverified")
		}

		rejected, _, reason, err := lookup.VerifyHypothesis(t.Context(), "movie:101", "", 0)
		if err != nil || rejected != nil || reason != "b1_competitor_equal_or_stronger" {
			t.Fatalf("expected weak candidate rejected against dominant unverified 500-vote competitor, got info=%+v reason=%q err=%v", rejected, reason, err)
		}
	})

	t.Run("neutral_movie_outranks_SU_when_no_year_and_no_blocked_competitor", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, `{"results":[
					{"id":77770,"title":"Женщины","original_title":"Женщины","release_date":"1965-03-07","vote_count":8},
					{"id":13972,"title":"Женщины","original_title":"The Women","release_date":"2008-09-12","vote_count":393}
				]}`)
			case "/3/movie/77770":
				return r2Response(200, stage26Movie(77770, "Женщины", 1965, 106, `[{"iso_3166_1":"SU"}]`,
					`,"vote_count":8,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
			case "/3/movie/13972":
				return r2Response(200, `{"id":13972,"title":"Жінки","original_title":"The Women","release_date":"2008-09-12","runtime":114,"overview":"Український опис фільму.","production_countries":[{"iso_3166_1":"US"}],"vote_count":393,"alternative_titles":{"titles":[]},"translations":{"translations":[{"iso_639_1":"ru","iso_3166_1":"RU","data":{"title":"Женщины"}}]},"credits":{"cast":[]}}`)
			default:
				return r2Response(200, r2Empty)
			}
		})

		file := "Женщины.mkv"
		parsed := ParseFilename(file)
		parsed.SingleVideoFile = true
		info, unresolved, err := c.RecognizeFromParsed(t.Context(), parsed, file)
		if err != nil || unresolved != "" || info == nil || info.TMDBID != 13972 {
			t.Fatalf("expected neutral US movie:13972 to outrank SU movie:77770, got info=%+v unresolved=%q err=%v", info, unresolved, err)
		}
	})
}

func TestDominantVotesBeatsNewestWithReview(t *testing.T) {
	t.Run("sherlock_tv_dominant_votes_beats_newest_with_review", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/tv":
				return r2Response(200, `{"results":[
					{"id":19885,"name":"Sherlock","original_name":"Sherlock","first_air_date":"2010-07-25","vote_count":6967},
					{"id":224755,"name":"SHErlock","original_name":"女子推理社","first_air_date":"2023-04-20","vote_count":4}
				]}`)
			case "/3/tv/19885":
				return r2Response(200, `{"id":19885,"name":"Шерлок","original_name":"Sherlock","first_air_date":"2010-07-25","overview":"Британський детективний серіал.","production_countries":[{"iso_3166_1":"GB"}],"vote_count":6967,"alternative_titles":{"results":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
			case "/3/tv/224755":
				return r2Response(200, `{"id":224755,"name":"SHErlock","original_name":"女子推理社","first_air_date":"2023-04-20","overview":"Chinese variety show.","production_countries":[{"iso_3166_1":"CN"}],"vote_count":4,"alternative_titles":{"results":[{"title":"SHErlock"}]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
			default:
				return r2Response(200, r2Empty)
			}
		})

		path := filepath.FromSlash("D:/TestMovies/Sherlock_S01_04/Season 1/Sherlock.s01e01.avi")
		info, unresolved, err := c.RecognizeFromParsed(t.Context(), ParseFilename(path), path)
		if err != nil || unresolved != "" || info == nil || info.TMDBID != 19885 || info.MediaType != MediaTypeTV ||
			!info.NeedsReview || info.ReviewReason != "ambiguous_exact" {
			t.Fatalf("Sherlock recognition = (%+v, %q, %v), want tv:19885 ambiguous_exact with NeedsReview", info, unresolved, err)
		}
	})

	t.Run("movie_no_year_dominant_votes_beats_newest_with_review", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, `{"results":[
					{"id":101,"title":"Signal","original_title":"Signal","release_date":"2010-05-01","vote_count":1500},
					{"id":102,"title":"Signal","original_title":"Signal","release_date":"2024-05-01","vote_count":5}
				]}`)
			case "/3/movie/101":
				return r2Response(200, stage26Movie(101, "Signal", 2010, 105, `[{"iso_3166_1":"US"}]`, `,"vote_count":1500,"credits":{"cast":[]}`))
			case "/3/movie/102":
				return r2Response(200, stage26Movie(102, "Signal", 2024, 92, `[{"iso_3166_1":"US"}]`, `,"vote_count":5,"credits":{"cast":[]}`))
			default:
				return r2Response(200, r2Empty)
			}
		})

		parsed := ParseFilename("Signal.mkv")
		parsed.SingleVideoFile = true
		info, unresolved, err := c.RecognizeFromParsed(t.Context(), parsed, "Signal.mkv")
		if err != nil || unresolved != "" || info == nil || info.TMDBID != 101 ||
			!info.NeedsReview || info.ReviewReason != "ambiguous_exact" {
			t.Fatalf("Signal movie recognition = (%+v, %q, %v), want movie:101 ambiguous_exact with NeedsReview", info, unresolved, err)
		}
	})

	t.Run("tv_without_vote_dominance_keeps_newest_with_review", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/tv":
				return r2Response(200, `{"results":[
					{"id":19885,"name":"Sherlock","original_name":"Sherlock","first_air_date":"2010-07-25","vote_count":200},
					{"id":224755,"name":"Sherlock","original_name":"Sherlock","first_air_date":"2023-04-20","vote_count":80}
				]}`)
			case "/3/tv/19885":
				return r2Response(200, `{"id":19885,"name":"Шерлок","original_name":"Sherlock","first_air_date":"2010-07-25","overview":"Опис 1.","production_countries":[{"iso_3166_1":"GB"}],"vote_count":200,"alternative_titles":{"results":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
			case "/3/tv/224755":
				return r2Response(200, `{"id":224755,"name":"Шерлок","original_name":"Sherlock","first_air_date":"2023-04-20","overview":"Опис 2.","production_countries":[{"iso_3166_1":"US"}],"vote_count":80,"alternative_titles":{"results":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
			default:
				return r2Response(200, r2Empty)
			}
		})

		path := filepath.FromSlash("D:/TestMovies/Sherlock_S01_04/Season 1/Sherlock.s01e01.avi")
		info, unresolved, err := c.RecognizeFromParsed(t.Context(), ParseFilename(path), path)
		if err != nil || unresolved != "" || info == nil || info.TMDBID != 224755 ||
			!info.NeedsReview || info.ReviewReason != "ambiguous_exact" {
			t.Fatalf("non-dominant TV recognition = (%+v, %q, %v), want tv:224755 ambiguous_exact", info, unresolved, err)
		}
	})
}
