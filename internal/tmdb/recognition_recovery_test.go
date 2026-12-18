package tmdb

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFinalizationFilenameRecoveryWithoutRawYear(t *testing.T) {
	// detailYear shifts the typed Details year away from the OCR-suspect year.
	for _, tc := range []struct {
		file, query      string
		year, detailYear int
		accept           bool
	}{
		{"Konec.tura.2O15.mkv", "Конец тура", 2015, 2015, true},
		{"Konec.tura.mkv", "Конец тура", 0, 2015, false},
		{"Iz.Tmy.2O16.D.mkv", "Из Тьмы", 2016, 2016, true},
		{"Iz.Tmy.2O16.D.mkv", "Из Тьмы", 2016, 2010, false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			query := tc.query
			var localized int
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					if strings.EqualFold(req.URL.Query().Get("query"), query) {
						localized++
						return r2Response(200, fmt.Sprintf(`{"results":[{"id":42,"title":%q,"release_date":"%d-01-01"}]}`, query, tc.year))
					}
				case "/3/movie/42":
					return r2Response(200, stage26Movie(42, "Opaque Title", tc.detailYear, 96, "[]",
						fmt.Sprintf(`,"alternative_titles":{"titles":[{"title":%q}]},"translations":{"translations":[]},"credits":{"cast":[]}`, query)))
				}
				return r2Response(200, r2Empty)
			})
			parsed := ParseFilename(tc.file)
			info, _, err := c.RecognizeFromParsed(t.Context(), parsed, tc.file)
			if err != nil || localized == 0 || localized > recoverySearchLimit {
				t.Fatalf("no bounded recovery for %+v, err=%v calls=%v", parsed, err, *calls)
			}
			if tc.accept {
				// A reliable release year, or an OCR-suspect year with a typed
				// candidate within one year of it, settles a verified exact alias.
				if info == nil || info.TMDBID != 42 || info.NeedsReview {
					t.Fatalf("verified alias with compatible year should settle the identity: %+v", info)
				}
			} else if info != nil {
				t.Fatalf("missing or distant year must not promote this transformed evidence: %+v", info)
			}
		})
	}
}

func TestFinalizationPostAIRecoveryEvidenceAndReuse(t *testing.T) {
	const form = "Дом конца времён"
	for _, mode := range []string{"verified", "reused_details", "ai_title_only", "search_error", "cancelled", "shared_details_budget"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			counts := map[searchKey]int{}
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				q := req.URL.Query()
				if strings.HasPrefix(req.URL.Path, "/3/search/") {
					key := searchKey{MediaType(strings.TrimPrefix(req.URL.Path, "/3/search/")), q.Get("query"), q.Get("language"), mustAtoi(q.Get("year"))}
					counts[key]++
					switch {
					case key.query == "Dom kontsa vremyon" && mode == "search_error":
						return r2Response(404, `{}`)
					case key.query == "Dom kontsa vremyon" && mode == "cancelled":
						cancel()
					case key.query == "Dom kontsa vremyon" && mode == "reused_details" && key.year == 2013:
						return r2Response(200, `{"results":[{"id":42,"title":"Dom kontsa vremyon","release_date":"2013-01-01"}]}`)
					case key.query == "Dom kontsa vremyon" && mode == "shared_details_budget" && key.year == 2013:
						return r2Response(200, `{"results":[{"id":40,"title":"Dom kontsa vremyon","release_date":"2013-01-01"},{"id":41,"title":"Dom kontsa vremyon","release_date":"2013-01-01"},{"id":42,"title":"Dom kontsa vremyon","release_date":"2013-01-01"}]}`)
					case key.query == form && key.locale == "ru-RU" && key.year == 2013:
						return r2Response(200, `{"results":[{"id":42,"title":"Дом конца времён","release_date":"2013-01-01"}]}`)
					}
					return r2Response(200, r2Empty)
				}
				id := mustAtoi(filepath.Base(req.URL.Path))
				alias := form
				if mode == "shared_details_budget" {
					alias = "Dom kontsa vremyon"
				}
				return r2Response(200, stage26Movie(id, "Original Title", 2013, 98, "[]",
					fmt.Sprintf(`,"alternative_titles":{"titles":[{"title":%q}]},"translations":{"translations":[]},"credits":{"cast":[]}`, alias)))
			})
			file := "Dom.konca.vremjon.2013.mkv"
			if mode == "ai_title_only" || mode == "shared_details_budget" {
				file = "Unrelated.Title.2013.mkv"
			}
			lookup := c.NewFileRecognition(ctx, ParseFilename(file), file)
			if info, _, err := lookup.Lookup(); err != nil || info != nil {
				t.Fatalf("need clean primary miss, got %+v, %v", info, err)
			}
			before := c.RequestMetrics()
			info, _, _, err := lookup.VerifyHypothesis(ctx, "", "Dom kontsa vremyon", 0)
			if (mode == "search_error" || mode == "cancelled") != (err != nil) {
				t.Fatalf("unexpected error %v, calls=%v", err, *calls)
			}
			if mode == "verified" || mode == "reused_details" {
				if info == nil || info.TMDBID != 42 || info.NeedsReview {
					t.Fatalf("independent post-AI recovery failed: %+v, calls=%v", info, *calls)
				}
			} else if info != nil {
				t.Fatalf("unexpected acceptance: %+v", info)
			}
			postSearch := 0
			for key, n := range counts {
				if n != 1 {
					t.Fatalf("repeated typed key: %+v", key)
				}
				if key.query == form && key.year > 0 {
					postSearch += n
				}
			}
			newDetails := c.RequestMetrics().DetailsCalls - before.DetailsCalls
			if postSearch > recoverySearchLimit || newDetails > recognitionCandidateLimit {
				t.Fatalf("recovery exceeded request budgets: %v", *calls)
			}
			if mode == "reused_details" && newDetails != 1 {
				t.Fatalf("post-AI repeated verified Details: %v", *calls)
			}
			if mode != "verified" && mode != "reused_details" && mode != "ai_title_only" && postSearch != 0 {
				t.Fatalf("unexpected recovery after %s: %v", mode, *calls)
			}
		})
	}
}

func TestQualityRecoveryIndependentTitle(t *testing.T) {
	for _, tc := range []struct {
		name, alias string
		want        int
	}{
		{"confirmed by Details", `[{"title":"Человек с мешком"}]`, 1137888},
		{"Search title alone", `[]`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					q := req.URL.Query()
					if q.Get("query") == "Человек с мешком" && q.Get("language") == "ru-RU" {
						return r2Response(200, `{"results":[{"id":1137888,"title":"Человек с мешком","release_date":"2026-01-01"}]}`)
					}
					return r2Response(200, r2Empty)
				case "/3/search/tv":
					return r2Response(200, r2Empty)
				case "/3/movie/1137888":
					return r2Response(200, stage26Movie(1137888, "Opaque", 2026, 91, "[]",
						`,"alternative_titles":{"titles":`+tc.alias+`},"translations":{"translations":[]}`))
				case "/3/movie/1137888/credits":
					return r2Response(200, `{"id":1137888,"cast":[]}`)
				default:
					t.Fatalf("unexpected %s", req.URL.Path)
					return nil, nil
				}
			})
			const file = "Chelovek.s.meshkom.2026.mkv"
			info, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename(file), file)
			if err != nil || reason != "" || tc.want == 0 && info != nil ||
				tc.want != 0 && (info == nil || info.TMDBID != tc.want || info.NeedsReview) {
				t.Fatalf("result=%+v reason=%s error=%v calls=%v", info, reason, err, *calls)
			}
		})
	}
}

func TestQualityRecoverySkipsErroredOrCancelledPrimary(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
			return r2Response(404, `{}`)
		})
		ctx, cancel := context.WithCancel(t.Context())
		if canceled {
			cancel()
		}
		const file = "Chelovek.s.meshkom.2026.mkv"
		info, _, err := c.RecognizeFromParsed(ctx, ParseFilename(file), file)
		cancel()
		wantCalls := 1
		if canceled {
			wantCalls = 0
		}
		if info != nil || err == nil || len(*calls) != wantCalls {
			t.Fatalf("cancelled=%v result=%+v error=%v calls=%v", canceled, info, err, *calls)
		}
	}
}

func TestQualityHypothesisFiltersBeforeDetailsAndFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name              string
		fallback, crowded bool
	}{
		{"verified with year", false, false},
		{"unfiltered late compatible ID", true, false},
		{"equivalent copies exceed budget", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var years []string
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					year := req.URL.Query().Get("year")
					years = append(years, year)
					results := []string{}
					if (year == "") != tc.crowded {
						for i := range 19 {
							release := 1980 + i
							if tc.crowded {
								release = 2009
							}
							results = append(results, fmt.Sprintf(`{"id":%d,"title":"Taking Chance","release_date":"%d-01-01"}`, 200+i, release))
						}
					}
					release := 2009
					if tc.fallback && year != "" && !tc.crowded {
						release = 1999
					}
					results = append(results, fmt.Sprintf(`{"id":25405,"title":"Taking Chance","release_date":"%d-01-01"}`, release))
					return r2Response(200, `{"results":[`+strings.Join(results, ",")+`]}`)
				case "/3/movie/25405":
					return r2Response(200, stage26Movie(25405, "Taking Chance", 2009, 77, "[]",
						`,"alternative_titles":{"titles":[{"title":"Забирая Чэнса"}]},"translations":{"translations":[]}`))
				case "/3/movie/25405/credits":
					return r2Response(200, `{"id":25405,"cast":[]}`)
				default:
					t.Fatalf("unexpected request %s", req.URL.Path)
					return nil, nil
				}
			})
			const file = "Zabiraja.Chjensa.2009.mkv"
			lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
			wantYears := []string{"2009"}
			if tc.fallback {
				wantYears = append(wantYears, "")
			}
			info, hint, reason, err := lookup.VerifyHypothesis(t.Context(), "", "Taking Chance", 0)
			if err != nil || hint.TMDBID > 0 || !slices.Equal(years, wantYears) {
				t.Fatalf("result=%+v hint=%+v reason=%s err=%v calls=%v", info, hint, reason, err, *calls)
			}
			if tc.crowded {
				if info != nil || reason != "ambiguous_tmdb_hypothesis" || c.RequestMetrics().DetailsCalls != 0 {
					t.Fatalf("accepted one of equivalent titles: %+v, %s; calls=%v", info, reason, *calls)
				}
			} else if info == nil || info.NeedsReview || info.TMDBID != 25405 || c.RequestMetrics().DetailsCalls != 1 {
				t.Fatalf("expected verified identity: %+v, %s; calls=%v", info, reason, *calls)
			}
		})
	}
}

func TestProposeEndpointFollowsFileType(t *testing.T) {
	for _, tc := range []struct {
		name, filename string
		explicit       MediaType
		endpoints      []string
		years          []string
		locales        []string
	}{
		{"movie hint", "Zabiraja.Chjensa.2009.mkv", "", []string{"movie", "movie", "tv", "movie", "movie", "movie", "movie"},
			[]string{"2009", "", "", "2009", "", "2009", ""}, []string{"uk-UA", "uk-UA", "uk-UA", "ru-RU", "ru-RU", "en-US", "en-US"}},
		{"strict TV episode", "Signal.1x03.2024.mkv", "", []string{"tv", "tv", "tv"},
			[]string{"", "", ""}, []string{"uk-UA", "ru-RU", "en-US"}},
		{"explicit movie", "Signal.2024.mkv", MediaTypeMovie, []string{"movie", "movie", "movie", "movie", "movie", "movie"},
			[]string{"2024", "", "2024", "", "2024", ""}, []string{"uk-UA", "uk-UA", "ru-RU", "ru-RU", "en-US", "en-US"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var endpoints, years, locales []string
			c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
				endpoints = append(endpoints, strings.TrimPrefix(req.URL.Path, "/3/search/"))
				query := req.URL.Query()
				if query.Get("query") != "Відомий твір" || query.Has("first_air_date_year") {
					t.Errorf("unexpected query %v", query)
				}
				years = append(years, query.Get("year"))
				locales = append(locales, query.Get("language"))
				return r2Response(200, `{"results":[]}`)
			})
			parsed := ParseFilename(tc.filename)
			parsed.ExplicitType = tc.explicit
			lookup := c.NewFileRecognition(t.Context(), parsed, tc.filename)
			info, hint, reason, err := lookup.VerifyHypothesis(t.Context(), "", "Відомий твір", 2020)
			if err != nil || info != nil || hint.TMDBID != 0 || reason != "tmdb_no_match" ||
				!slices.Equal(endpoints, tc.endpoints) || !slices.Equal(years, tc.years) || !slices.Equal(locales, tc.locales) {
				t.Fatalf("result=%+v, hint=%+v, reason=%s, err=%v, endpoint=%v, years=%v, locales=%v", info, hint, reason, err, endpoints, years, locales)
			}
		})
	}
}

func TestStage261CompetitorPriorities(t *testing.T) {
	for _, tc := range []struct {
		name, thirdDate, fourthDate string
		want                        int
	}{
		{"incompatible fourth", "", "2005-01-01", 157547},
		{"equal fourth", "2014-01-01", "2014-01-01", 0},
		{"unknown fourth", "2014-01-01", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					return r2Response(200, fmt.Sprintf(`{"results":[
						{"id":385938,"title":"Oculus","release_date":"2013-01-01"},
						{"id":157547,"title":"Oculus","release_date":"2014-01-01"},
						{"id":76,"title":"Oculus","release_date":%q},
						{"id":42,"title":"Oculus","release_date":%q}]}`, tc.thirdDate, tc.fourthDate))
				case "/3/movie/385938":
					return r2Response(200, stage26Movie(385938, "Oculus", 2013, 14, "[]", ""))
				case "/3/movie/157547":
					return r2Response(200, stage26Movie(157547, "Oculus", 2014, 105, "[]", ""))
				case "/3/movie/76":
					return r2Response(200, stage26Movie(76, "Oculus", 2024, 10, "[]", ""))
				case "/3/movie/42":
					t.Fatal("the fourth candidate consumed a verification slot")
					return nil, nil
				case "/3/movie/157547/credits":
					return r2Response(200, `{"cast":[]}`)
				default:
					return r2Response(200, `{"results":[]}`)
				}
			})
			const path = "Oculus.2013.BDRip.mkv"
			info, _, err := c.RecognizeFromParsed(t.Context(), ParseFilename(path), path)
			got := 0
			if info != nil {
				got = info.TMDBID
			}
			if err != nil || got != tc.want {
				t.Fatalf("id=%d want=%d err=%v calls=%v", got, tc.want, err, *calls)
			}
		})
	}
}

func TestStage261CorrectedSearchDate(t *testing.T) {
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			return r2Response(200, `{"results":[{"id":42,"title":"Signal","release_date":"2005-01-01"}]}`)
		case "/3/movie/42":
			return r2Response(200, stage26Movie(42, "Signal", 2024, 100, "[]", `,"credits":{"cast":[]}`))
		default:
			t.Fatalf("unexpected request: %s", req.URL)
			return nil, nil
		}
	})
	info, err := c.FetchFromFilename(t.Context(), "Signal.2024.mkv")
	r2Check(t, "Search date differs from Details", info, err, r2Identity{MediaTypeMovie, 42}, *calls)
	r2CheckCalls(t, *calls, []string{"/search/movie?language=en-US&query=Signal&year=2024",
		"/search/movie?language=en-US&query=Signal", "/movie/42?append_to_response=credits&language=uk-UA"})
}

func TestStage261CreditsSections(t *testing.T) {
	for _, tc := range []struct {
		name, fragment, standalone, cast string
		gets                             int
	}{
		{"valid", `,"credits":{"id":42,"cast":[{"name":"Embedded"}]}`, "", "Embedded", 0},
		{"empty", `,"credits":{"cast":[]}`, "", "", 0},
		{"missing", "", `{"id":42,"cast":[{"name":"Recovered"}]}`, "Recovered", 1},
		{"null", `,"credits":null`, `{"id":42,"cast":[]}`, "", 1},
		{"malformed", `,"credits":{"cast":{}}`, `{"cast":[{"name":"Recovered"}]}`, "Recovered", 1},
		{"wrong ID", `,"credits":{"id":43,"cast":[]}`, `{"id":43,"cast":[{"name":"Other"}]}`, "", 1},
		{"invalid cast member", `,"credits":{"cast":[null]}`, `{"cast":null}`, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gets := 0
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					return r2Response(200, r2Movie)
				case "/3/movie/42":
					return r2Response(200, stage26Movie(42, "Signal", 2024, 90, "[]", tc.fragment))
				case "/3/movie/42/credits":
					gets++
					return r2Response(200, tc.standalone)
				default:
					t.Fatalf("unexpected request %s", req.URL.Path)
					return nil, nil
				}
			})
			info, err := c.FetchFromFilename(t.Context(), "Signal.2024.mkv")
			if err != nil || info == nil || info.TMDBID != 42 || info.Cast != tc.cast || gets != tc.gets || len(*calls) != 2+tc.gets {
				t.Fatalf("info=%+v err=%v requests=%v", info, err, *calls)
			}
		})
	}
}

func TestStage261TVReleaseAndFolderEvidence(t *testing.T) {
	for _, tc := range []struct {
		file, parsed string
		id           int
	}{
		{"Kill.Jackie.S01.E02.RG.Anonymous.mkv", "Kill Jackie", 284558},
		{"Kill.Jackie.S01E02.2026.WEB-DL.R.G.Anonymous.mkv", "Kill Jackie", 284558},
		{"S01E02.RG.Anonymous.mkv", "", 284558},
		{"Other.Show.S01E02.RG.Anonymous.mkv", "Other Show", 0},
	} {
		t.Run(tc.file, func(t *testing.T) {
			path := filepath.Join("Убить Джеки", tc.file)
			p := ParseFilename(path)
			if p.CleanTitle != tc.parsed || !p.StrictTV {
				t.Fatalf("parsed %+v", p)
			}
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/tv":
					q := req.URL.Query().Get("query")
					if strings.Contains(q, "Anonymous") || req.URL.Query().Has("year") {
						t.Fatalf("release metadata in query: %s", req.URL)
					}
					if q == "Kill Jackie" || q == "Убить Джеки" {
						return r2Response(200, `{"results":[{"id":284558,"name":"Убить Джеки","original_name":"Kill Jackie"}]}`)
					}
					return r2Response(200, `{"results":[]}`)
				case "/3/tv/284558":
					return r2Response(200, `{"id":284558,"name":"Убить Джеки","original_name":"Kill Jackie","first_air_date":"2026-01-01","overview":"Українська розповідь про місто.","credits":{"cast":[]},"alternative_titles":{"results":[]},"translations":{"translations":[]}}`)
				default:
					t.Fatalf("unexpected strict-TV request %s", req.URL.Path)
					return nil, nil
				}
			})
			info, _, err := c.RecognizeFromParsed(t.Context(), p, path)
			got := 0
			if info != nil {
				got = info.TMDBID
			}
			if err != nil || got != tc.id || len(*calls) == 0 {
				t.Fatalf("id=%d want=%d err=%v calls=%v", got, tc.id, err, *calls)
			}
		})
	}
}

func TestStage261DualTitleConflict(t *testing.T) {
	c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			switch req.URL.Query().Get("query") {
			case "Птичий короб":
				return r2Response(200, `{"results":[{"id":12,"title":"Птичий короб","release_date":"2018-01-01"}]}`)
			case "Bird Box":
				return r2Response(200, `{"results":[{"id":405774,"title":"Bird Box","release_date":"2018-01-01"}]}`)
			}
		case "/3/movie/12":
			return r2Response(200, stage26Movie(12, "Птичий короб", 2018, 90, "[]", ""))
		case "/3/movie/405774":
			return r2Response(200, stage26Movie(405774, "Bird Box", 2018, 124, "[]", ""))
		}
		t.Fatalf("unexpected request %s", req.URL)
		return nil, nil
	})
	const path = "Птичий.короб.-.Bird.Box.2018.BDRip.mkv"
	info, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename(path), path)
	if info != nil || reason != "conflicting_release_titles" || err != nil {
		t.Fatalf("info=%+v reason=%q err=%v", info, reason, err)
	}
}

func TestRecoveryCyrillicYoFallback(t *testing.T) {
	const filename = "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi"
	const movieID = 207686
	movieDetails := stage26Movie(movieID, "La casa del fin de los tiempos", 2013, 101, "[]",
		`,"vote_count":450,"alternative_titles":{"titles":[{"title":"Дом конца времен"}]},"translations":{"translations":[{"iso_639_1":"ru","iso_3166_1":"RU","data":{"title":"Дом конца времен"}}]},"credits":{"cast":[]}`)

	t.Run("automatic recovery matches е when TMDB rejects ё", func(t *testing.T) {
		c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				q := req.URL.Query()
				if q.Get("query") == "Дом конца времен" && q.Get("language") == "ru-RU" {
					return r2Response(200, `{"results":[{"id":207686,"title":"Дом конца времен","original_title":"La casa del fin de los tiempos","release_date":"2013-06-21","vote_count":450}]}`)
				}
				return r2Response(200, r2Empty)
			case "/3/search/tv":
				return r2Response(200, r2Empty)
			case "/3/movie/207686":
				return r2Response(200, movieDetails)
			default:
				t.Fatalf("unexpected request %s", req.URL)
				return nil, nil
			}
		})
		lookup := c.NewFileRecognition(t.Context(), ParseFilename(filename), filename)
		info, reason, err := lookup.Lookup()
		if err != nil || info == nil || info.TMDBID != movieID || info.NeedsReview || reason != "" {
			t.Fatalf("info=%+v reason=%q err=%v calls=%v", info, reason, err, *calls)
		}
	})

	t.Run("post-AI Cyrillic hypothesis with ё falls back to е", func(t *testing.T) {
		c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				q := req.URL.Query()
				// Only match when year-filtered AI verification searches with folded е.
				if q.Get("query") == "Дом конца времен" && q.Get("year") == "2013" {
					return r2Response(200, `{"results":[{"id":207686,"title":"Дом конца времен","original_title":"La casa del fin de los tiempos","release_date":"2013-06-21","vote_count":450}]}`)
				}
				return r2Response(200, r2Empty)
			case "/3/search/tv":
				return r2Response(200, r2Empty)
			case "/3/movie/207686":
				return r2Response(200, movieDetails)
			default:
				t.Fatalf("unexpected request %s", req.URL)
				return nil, nil
			}
		})
		lookup := c.NewFileRecognition(t.Context(), ParseFilename(filename), filename)
		if info, _, err := lookup.Lookup(); err != nil || info != nil {
			t.Fatalf("expected clean pre-AI miss, got info=%+v err=%v", info, err)
		}
		info, _, reason, err := lookup.VerifyHypothesis(t.Context(), "", "Дом конца времён", 2013)
		if err != nil || info == nil || info.TMDBID != movieID || info.NeedsReview {
			t.Fatalf("VerifyHypothesis failed: info=%+v reason=%q err=%v calls=%v", info, reason, err, *calls)
		}
	})
}

func TestRecoverySlavicCAndJeVariantsWithinBudget(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		wantID   int
		wantYear int
		match    string
	}{
		{"dom_konca_vremjon_yo", "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi", 207686, 2013, "Дом конца времён"},
		{"mixed_c_club", "Bojcovskij.club.1999.mkv", 550, 1999, "Бойцовский клуб"},
		{"loanword_c_doctor", "Chernyj.doctor.2020.mkv", 991, 2020, "Черный доктор"},
		{"je_digraph_pojezd", "Pojezd.v.Pusan.2016.mkv", 396535, 2016, "Поезд в Пусан"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recoverySearches := 0
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/3/search/multi" {
					t.Fatalf("forbidden /search/multi call: %s", req.URL)
				}
				switch req.URL.Path {
				case "/3/search/movie":
					q := req.URL.Query()
					if q.Get("language") != "en-US" {
						recoverySearches++
					}
					if q.Get("query") == tc.match && q.Get("language") == "ru-RU" {
						return r2Response(200, fmt.Sprintf(`{"results":[{"id":%d,"title":%q,"original_title":"Original","release_date":"%d-01-01","vote_count":300}]}`, tc.wantID, tc.match, tc.wantYear))
					}
					return r2Response(200, r2Empty)
				case "/3/search/tv":
					return r2Response(200, r2Empty)
				case fmt.Sprintf("/3/movie/%d", tc.wantID):
					return r2Response(200, stage26Movie(tc.wantID, "Original", tc.wantYear, 100, "[]",
						fmt.Sprintf(`,"vote_count":300,"alternative_titles":{"titles":[{"title":%q}]},"translations":{"translations":[{"iso_639_1":"ru","iso_3166_1":"RU","data":{"title":%q}}]},"credits":{"cast":[]}`, tc.match, tc.match)))
				default:
					t.Fatalf("unexpected request %s", req.URL)
					return nil, nil
				}
			})
			info, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename(tc.filename), tc.filename)
			if err != nil || info == nil || info.TMDBID != tc.wantID || info.NeedsReview || reason != "" {
				t.Fatalf("info=%+v reason=%q err=%v calls=%v", info, reason, err, *calls)
			}
			if recoverySearches == 0 || recoverySearches > recoverySearchLimit {
				t.Fatalf("recoverySearches=%d, want 1..%d; calls=%v", recoverySearches, recoverySearchLimit, *calls)
			}
		})
	}

	t.Run("english_title_unaffected", func(t *testing.T) {
		c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				q := req.URL.Query()
				if q.Get("language") != "en-US" || q.Get("query") != "Chicago" {
					t.Fatalf("unexpected transliteration/locale search for English title: %s", req.URL)
				}
				return r2Response(200, `{"results":[{"id":1574,"title":"Chicago","original_title":"Chicago","release_date":"2002-12-26","vote_count":2500}]}`)
			case "/3/movie/1574":
				return r2Response(200, stage26Movie(1574, "Chicago", 2002, 113, "[]", `,"vote_count":2500,"credits":{"cast":[]}`))
			default:
				t.Fatalf("unexpected request %s", req.URL)
				return nil, nil
			}
		})
		info, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename("Chicago.2002.mkv"), "Chicago.2002.mkv")
		if err != nil || info == nil || info.TMDBID != 1574 || reason != "" {
			t.Fatalf("info=%+v reason=%q err=%v calls=%v", info, reason, err, *calls)
		}
	})
}

func TestVerifyHypothesisUnverifiedProposalGuardrails(t *testing.T) {
	const movieID = 207686
	const originalTitle = "La casa del fin de los tiempos"
	for _, tc := range []struct {
		name          string
		filename      string
		searchTitle   string
		selection     string
		detailYear    int
		runtime       int
		country       string
		alias         string
		twoCandidates bool
		wantID        int
		wantReview    bool
		wantHintID    int
		wantReason    string
	}{
		{
			name:        "dom_konca_vremjon_2013_accepted_with_review",
			filename:    "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi",
			searchTitle: originalTitle,
			detailYear:  2013,
			runtime:     101,
			wantID:      movieID,
			wantReview:  true,
			wantReason:  "filename_title_unverified",
		},
		{
			name:        "clean_auto_accept_with_independent_alias",
			filename:    "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi",
			searchTitle: originalTitle,
			detailYear:  2013,
			runtime:     101,
			alias:       `[{"title":"Дом конца времён"}]`,
			wantID:      movieID,
			wantReview:  false,
			wantReason:  "",
		},
		{
			name:        "no_filename_year_stays_unresolved",
			filename:    "Dom.konca.vremjon.L1.HDRip.1400Mb.avi",
			searchTitle: originalTitle,
			detailYear:  2013,
			runtime:     101,
			wantReason:  "insufficient_independent_evidence",
		},
		{
			name:        "adjacent_year_stays_b1",
			filename:    "Dom.konca.vremjon.2012.L1.HDRip.1400Mb.avi",
			searchTitle: originalTitle,
			detailYear:  2013,
			runtime:     101,
			wantHintID:  movieID,
			wantReason:  "filename_title_unverified",
		},
		{
			name:        "short_runtime_stays_b1",
			filename:    "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi",
			searchTitle: originalTitle,
			detailYear:  2013,
			runtime:     45,
			wantHintID:  movieID,
			wantReason:  "filename_title_unverified",
		},
		{
			name:          "two_compatible_candidates_stays_unresolved",
			filename:      "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi",
			searchTitle:   originalTitle,
			detailYear:    2013,
			runtime:       101,
			twoCandidates: true,
			wantReason:    "multiple_verified_hypotheses",
		},
		{
			name:        "non_exact_strong_hypothesis_stays_b1",
			filename:    "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi",
			searchTitle: "La casa del fin de los tiempo",
			detailYear:  2013,
			runtime:     101,
			wantHintID:  movieID,
			wantReason:  "filename_title_unverified",
		},
		{
			name:        "ru_country_still_rejected",
			filename:    "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi",
			searchTitle: originalTitle,
			detailYear:  2013,
			runtime:     101,
			country:     "RU",
			wantReason:  AutomaticCountryRejection,
		},
		{
			name:        "strict_tv_conflict_still_rejected",
			filename:    "Dom.konca.vremjon.S01E01.2013.avi",
			searchTitle: originalTitle,
			detailYear:  2013,
			runtime:     101,
			wantReason:  "tmdb_no_match",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			aliases := tc.alias
			if aliases == "" {
				aliases = "[]"
			}
			countryJSON := "[]"
			if tc.country != "" {
				countryJSON = fmt.Sprintf(`[{"iso_3166_1":%q}]`, tc.country)
			}
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					if req.URL.Query().Get("query") == tc.searchTitle {
						rows := fmt.Sprintf(`{"id":%d,"title":"The House at the End of Time","original_title":%q,"release_date":"%d-06-21","vote_count":450}`,
							movieID, originalTitle, tc.detailYear)
						if tc.twoCandidates {
							rows += fmt.Sprintf(`,{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-01-01","vote_count":100}`,
								movieID+1, originalTitle, originalTitle, tc.detailYear)
						}
						return r2Response(200, `{"results":[`+rows+`]}`)
					}
					return r2Response(200, r2Empty)
				case "/3/search/tv":
					return r2Response(200, r2Empty)
				case fmt.Sprintf("/3/movie/%d", movieID), fmt.Sprintf("/3/movie/%d", movieID+1):
					id := movieID
					if strings.HasSuffix(req.URL.Path, fmt.Sprintf("/%d", movieID+1)) {
						id = movieID + 1
					}
					return r2Response(200, stage26Movie(id, originalTitle, tc.detailYear, tc.runtime, countryJSON,
						fmt.Sprintf(`,"vote_count":450,"alternative_titles":{"titles":%s},"translations":{"translations":[]},"credits":{"cast":[]}`, aliases)))
				default:
					return r2Response(200, r2Empty)
				}
			})
			lookup := c.NewFileRecognition(t.Context(), ParseFilename(tc.filename), tc.filename)
			info, hint, reason, err := lookup.VerifyHypothesis(t.Context(), tc.selection, tc.searchTitle, 2013)
			if err != nil {
				t.Fatalf("VerifyHypothesis error: %v, calls=%v", err, *calls)
			}
			gotID := 0
			gotReview := false
			gotReviewReason := ""
			if info != nil {
				gotID = info.TMDBID
				gotReview = info.NeedsReview
				gotReviewReason = info.ReviewReason
			}
			if gotID != tc.wantID || gotReview != tc.wantReview || hint.TMDBID != tc.wantHintID || reason != tc.wantReason ||
				(tc.wantReview && gotReviewReason != "filename_title_unverified") {
				t.Fatalf("got info=%+v hint=%+v reason=%q; want id=%d review=%t hint=%d reason=%q; calls=%v",
					info, hint, reason, tc.wantID, tc.wantReview, tc.wantHintID, tc.wantReason, *calls)
			}
		})
	}
}

func TestAIProposeGuardedReviewIgnoresWeakPartialMakingOfCompetitor(t *testing.T) {
	const filename = "Scott.Pilgrim.Protiv.Vseh.2010.D.BDRip.x264.mkv"
	const proposal = "Scott Pilgrim vs. the World"
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			if req.URL.Query().Get("query") == proposal {
				return r2Response(200, `{"results":[
					{"id":22538,"title":"Scott Pilgrim vs. the World","original_title":"Scott Pilgrim vs. the World","release_date":"2010-08-12","vote_count":9131},
					{"id":597717,"title":"The Making of 'Scott Pilgrim vs. the World'","original_title":"The Making of 'Scott Pilgrim vs. the World'","release_date":"2010-11-09","vote_count":6}
				]}`)
			}
			return r2Response(200, r2Empty)
		case "/3/movie/22538":
			return r2Response(200, stage26Movie(22538, proposal, 2010, 113, `[{"iso_3166_1":"US"},{"iso_3166_1":"GB"}]`,
				`,"vote_count":9131,"alternative_titles":{"titles":[]},"translations":{"translations":[{"data":{"title":"Scott Pilgrim proti vsem"}}]},"credits":{"cast":[]}`))
		default:
			t.Fatalf("unexpected endpoint %s", req.URL.Path)
			return nil, nil
		}
	})
	lookup := c.NewFileRecognition(t.Context(), ParseFilename(filename), filename)
	info, hint, reason, err := lookup.VerifyHypothesis(t.Context(), "", proposal, 2010)
	if err != nil {
		t.Fatalf("VerifyHypothesis error: %v, calls=%v", err, *calls)
	}
	if info == nil || info.TMDBID != 22538 || info.MediaType != MediaTypeMovie || !info.NeedsReview ||
		info.ReviewReason != "filename_title_unverified" || hint.TMDBID != 0 || reason != "filename_title_unverified" {
		t.Fatalf("got info=%+v hint=%+v reason=%q, want movie:22538 accepted with NeedsReview=true (filename_title_unverified); calls=%v",
			info, hint, reason, *calls)
	}
}
