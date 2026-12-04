package tmdb

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	ptn "github.com/razsteinmetz/go-ptn"
)

func TestR15ANumericTitleParsing(t *testing.T) {
	raw, err := ptn.Parse("1917")
	if err != nil || raw == nil || raw.Title != "" || raw.Year != 1917 || !raw.IsMovie {
		t.Fatalf("go-ptn result = %+v, %v", raw, err)
	}
	for _, tc := range []struct {
		filename, original, title string
		year                      int
		mediaType                 MediaType
	}{
		{"1917.mkv", "1917", "1917", 0, MediaTypeMovie},
		{"1984.mp4", "1984", "1984", 0, MediaTypeMovie},
		{"2012.avi", "2012", "2012", 0, MediaTypeMovie},
		{"2000.mov", "2000", "2000", 0, MediaTypeMovie},
		{"1917.MKV", "1917", "1917", 0, MediaTypeMovie},
		{"1917", "1917", "1917", 0, MediaTypeMovie},
		{"1917.txt", "1917.txt", "1917 txt", 0, MediaTypeMovie},
		{"3000.mkv", "3000", "3000", 0, MediaTypeMovie},
		{"1917.2019.mkv", "1917.2019", "1917", 2019, MediaTypeMovie},
		{"Room.237.2012.mkv", "Room.237.2012", "Room 237", 2012, MediaTypeMovie},
		{"Signal.2016.1080p.WEB-DL.x264.mkv", "Signal.2016.1080p.WEB-DL.x264", "Signal", 2016, MediaTypeMovie},
		{"Signal.2O16.mkv", "Signal.2O16", "Signal", 2016, MediaTypeMovie},
		{"Signal.S01E02.mkv", "Signal.S01E02", "Signal", 0, MediaTypeTV},
		{"2019/Signal.mkv", "Signal", "Signal", 0, MediaTypeMovie},
		{"tt1234567/1917.mkv", "1917", "1917", 0, MediaTypeMovie},
	} {
		t.Run(tc.filename, func(t *testing.T) {
			parsed := ParseFilename(filepath.FromSlash(tc.filename))
			t.Logf("R15A parse %+v", parsed)
			if parsed.CleanTitle != tc.title || parsed.OriginalName != tc.original || parsed.Year != tc.year || parsed.MediaType != tc.mediaType {
				t.Errorf("got %+v, want title=%q original=%q year=%d type=%s", parsed, tc.title, tc.original, tc.year, tc.mediaType)
			}
			if strings.Contains(tc.filename, "/") {
				parent := strings.Split(tc.filename, "/")[0]
				if parsed.ParentDir != parent || (parent == "tt1234567" && parsed.IMDBID != parent) {
					t.Errorf("incorrect path metadata: %+v", parsed)
				}
			}
		})
	}
}

func TestR15ANumericTitleIdentity(t *testing.T) {
	const (
		movieQuery = "/search/movie?language=en-US&query=1917"
		tvQuery    = "/search/tv?language=en-US&query=1917"
		find       = "/find/tt1234567?external_source=imdb_id&language=uk-UA"
		details    = "?append_to_response=credits&language=uk-UA"
		combined   = "?append_to_response=alternative_titles%2Ctranslations&language=uk-UA"
		correct    = `{"id":101,"title":"1917","original_title":"1917","release_date":"2019-01-01"}`
		collision  = `{"id":102,"title":"1917","original_title":"1917","release_date":"2024-01-01","popularity":100,"vote_count":1000}`
	)
	for _, tc := range []struct {
		name, filename, results string
		oracle, actual          int
		wire                    []string
		review                  bool
	}{
		{"correct", "1917.mkv", correct, 101, 101, []string{movieQuery, "/movie/101" + details, "/movie/101?language=ru-RU", "/movie/101?language=en-US"}, true},
		{"only_namesake", "1917.mkv", collision, 101, 102, []string{movieQuery, "/movie/102" + details, "/movie/102?language=ru-RU", "/movie/102?language=en-US"}, true},
		// The namesake with a known Search vote_count receives its Details
		// first; the unknown-vote candidate waits behind it.
		{"two_namesakes", "1917.mkv", correct + "," + collision, 101, 0, []string{movieQuery, "/movie/102" + combined, "/movie/101" + combined}, false},
		{"empty_results", "1917.mkv", "", 101, 0, []string{movieQuery, tvQuery}, false},
		{"separate_year", "1917.2019.mkv", correct, 101, 101, []string{movieQuery + "&year=2019", "/movie/101" + details, "/movie/101?language=ru-RU", "/movie/101?language=en-US"}, false},
		{"year_only_parent", "2019/Signal.mkv", "", 0, 0, []string{"/search/movie?language=en-US&query=Signal", "/search/tv?language=en-US&query=Signal"}, false},
		{"imdb_first", "tt1234567/1917.mkv", collision, 101, 101, []string{find, "/movie/101?language=uk-UA", "/movie/101/credits?language=uk-UA", "/movie/101?language=ru-RU", "/movie/101?language=en-US"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					if req.URL.Query().Get("query") == "1917" {
						return r2Response(200, `{"results":[`+tc.results+`]}`)
					}
					return r2Response(200, r2Empty)
				case "/3/search/tv":
					return r2Response(200, r2Empty)
				case "/3/find/tt1234567":
					return r2Response(200, `{"movie_results":[{"id":101}],"tv_results":[]}`)
				case "/3/movie/101/credits":
					return r2Response(200, `{"id":101,"cast":[]}`)
				case "/3/movie/101", "/3/movie/102":
					id, year := 101, 2019
					if req.URL.Path == "/3/movie/102" {
						id, year = 102, 2024
					}
					extra := ""
					if req.URL.Query().Get("append_to_response") == "credits" {
						extra = `,"credits":{"cast":[]}`
					}
					return r2Response(200, fmt.Sprintf(`{"id":%d,"title":"1917","original_title":"1917","release_date":"%d-01-01","overview":"Опис фільму українською"%s}`, id, year, extra))
				default:
					t.Fatalf("unexpected local request %s", req.URL.Path)
					return nil, nil
				}
			})
			path := filepath.FromSlash(tc.filename)
			got, err := c.FetchFromParsed(t.Context(), ParseFilename(path), path)
			var id, typed int
			review, ambiguous, reason := false, false, ""
			if got != nil {
				id, review, ambiguous, reason = got.TMDBID, got.NeedsReview, got.AmbiguousExact, got.ReviewReason
			}
			for _, call := range *calls {
				if strings.HasPrefix(call, "/search/") {
					typed++
				}
			}
			t.Logf("R15A identity oracle=%d id=%d needs_review=%t review_reason=%q ambiguous_exact=%t typed=%d requests=%q",
				tc.oracle, id, review, reason, ambiguous, typed, *calls)
			wantReason := ""
			if tc.review {
				wantReason = "ambiguous_exact"
			}
			if err != nil || id != tc.actual || review != tc.review || ambiguous != tc.review || reason != wantReason ||
				(got != nil && got.MediaType != MediaTypeMovie) {
				t.Errorf("got %+v, %v; expected ID=%d review=%v (%s)", got, err, tc.actual, tc.review, wantReason)
			}
			r2CheckCalls(t, *calls, tc.wire)
		})
	}
}
