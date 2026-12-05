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
		year string
		want int
	}{
		{"1999", countryRUPre2000}, {"2000", countryRU2000s}, {"2009", countryRU2000s}, {"2010", countryBlocked},
	} {
		m := recognitionMetadata{ProductionCountries: []byte(`[{"iso_3166_1":" ru "},{"iso_3166_1":"RU"}]`)}
		if got := m.countryPolicy(tc.year); got != tc.want {
			t.Errorf("year %s country policy %d, want %d", tc.year, got, tc.want)
		}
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
