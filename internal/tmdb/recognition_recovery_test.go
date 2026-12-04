package tmdb

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProposeEndpointFollowsFileType(t *testing.T) {
	for _, tc := range []struct {
		name, filename string
		explicit       MediaType
		endpoints      []string
		years          []string
	}{
		{"movie hint", "Zabiraja.Chjensa.2009.mkv", "", []string{"movie", "movie", "tv"}, []string{"2009", "", ""}},
		{"strict TV episode", "Signal.1x03.2024.mkv", "", []string{"tv"}, []string{""}},
		{"explicit movie", "Signal.2024.mkv", MediaTypeMovie, []string{"movie", "movie"}, []string{"2024", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var endpoints, years []string
			c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
				endpoints = append(endpoints, strings.TrimPrefix(req.URL.Path, "/3/search/"))
				query := req.URL.Query()
				if query.Get("query") != "Відомий твір" || query.Has("first_air_date_year") {
					t.Errorf("unexpected query %v", query)
				}
				years = append(years, query.Get("year"))
				return r2Response(200, `{"results":[]}`)
			})
			parsed := ParseFilename(tc.filename)
			parsed.ExplicitType = tc.explicit
			lookup := c.NewFileRecognition(t.Context(), parsed, tc.filename)
			info, hint, reason, err := lookup.VerifyHypothesis(t.Context(), "", "Відомий твір", 2020)
			if err != nil || info != nil || hint.TMDBID != 0 || reason != "tmdb_no_match" ||
				!slices.Equal(endpoints, tc.endpoints) || !slices.Equal(years, tc.years) {
				t.Fatalf("result=%+v, hint=%+v, reason=%s, err=%v, endpoint=%v, years=%v", info, hint, reason, err, endpoints, years)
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
