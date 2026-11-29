package tmdb

import (
	"flag"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	ptn "github.com/razsteinmetz/go-ptn"
)

// Enable only when the experimental parser is supplied through a Go overlay.
var r15aParserFix = flag.Bool("r15a-parser-fix", false, "check the R15-A experimental parser")

func TestR15ANumericTitleParsing(t *testing.T) {
	raw, err := ptn.Parse("1917")
	if err != nil || raw == nil || raw.Title != "" || raw.Year != 1917 || !raw.IsMovie {
		t.Fatalf("go-ptn result = %+v, %v", raw, err)
	}
	for _, tc := range []struct {
		filename, original, title string
		year                      int
		mediaType                 MediaType
		isolatedYear              bool
	}{
		{"1917.mkv", "1917", "", 1917, MediaTypeMovie, true},
		{"1984.mp4", "1984", "", 1984, MediaTypeMovie, true},
		{"2012.avi", "2012", "", 2012, MediaTypeMovie, true},
		{"2000.mov", "2000", "", 2000, MediaTypeMovie, true},
		{"1917.MKV", "1917", "", 1917, MediaTypeMovie, true},
		{"1917", "1917", "", 1917, MediaTypeMovie, false},
		{"1917.txt", "1917.txt", "txt", 1917, MediaTypeMovie, false},
		{"3000.mkv", "3000", "3000", 0, MediaTypeMovie, false},
		{"1917.2019.mkv", "1917.2019", "1917", 2019, MediaTypeMovie, false},
		{"Room.237.2012.mkv", "Room.237.2012", "Room 237", 2012, MediaTypeMovie, false},
		{"Signal.2016.1080p.WEB-DL.x264.mkv", "Signal.2016.1080p.WEB-DL.x264", "Signal", 2016, MediaTypeMovie, false},
		{"Signal.2O16.mkv", "Signal.2O16", "Signal", 2016, MediaTypeMovie, false},
		{"Signal.S01E02.mkv", "Signal.S01E02", "Signal", 0, MediaTypeTV, false},
		{"2019/Signal.mkv", "Signal", "Signal", 0, MediaTypeMovie, false},
		{"tt1234567/1917.mkv", "1917", "", 1917, MediaTypeMovie, true},
	} {
		t.Run(tc.filename, func(t *testing.T) {
			parsed := ParseFilename(filepath.FromSlash(tc.filename))
			t.Logf("R15A parse %+v", parsed)
			title, year := tc.title, tc.year
			if *r15aParserFix && tc.isolatedYear {
				title, year = tc.original, 0
			}
			if parsed.CleanTitle != title || parsed.OriginalName != tc.original || parsed.Year != year || parsed.MediaType != tc.mediaType {
				t.Errorf("got %+v, want title=%q original=%q year=%d type=%s", parsed, title, tc.original, year, tc.mediaType)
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
		details    = "?append_to_response=credits&language="
		correct    = `{"id":101,"title":"1917","original_title":"1917","release_date":"2019-01-01"}`
		collision  = `{"id":102,"title":"1917","original_title":"1917","release_date":"2024-01-01","popularity":100,"vote_count":1000}`
	)
	for _, tc := range []struct {
		name, filename, results string
		oracle, actual          int
		baseline, experimental  []string
	}{
		{"correct", "1917.mkv", correct, 101, 101, nil, []string{movieQuery}},
		{"only_namesake", "1917.mkv", collision, 101, 102, nil, []string{movieQuery}},
		{"two_namesakes", "1917.mkv", correct + "," + collision, 101, 102, nil, []string{movieQuery}},
		{"empty_results", "1917.mkv", "", 101, 0, nil, []string{movieQuery, tvQuery}},
		{"separate_year", "1917.2019.mkv", correct, 101, 101,
			[]string{movieQuery + "&year=2019"}, []string{movieQuery + "&year=2019"}},
		{"year_only_parent", "2019/Signal.mkv", "", 0, 0,
			[]string{"/search/movie?language=en-US&query=Signal", "/search/tv?language=en-US&query=Signal"},
			[]string{"/search/movie?language=en-US&query=Signal", "/search/tv?language=en-US&query=Signal"}},
		{"imdb_first", "tt1234567/1917.mkv", collision, 101, 101,
			[]string{find}, []string{find}},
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
				case "/3/movie/101", "/3/movie/102":
					id, year := 101, 2019
					if req.URL.Path == "/3/movie/102" {
						id, year = 102, 2024
					}
					return r2Response(200, fmt.Sprintf(`{"id":%d,"title":"1917","original_title":"1917","release_date":"%d-01-01","overview":"Опис фільму українською"}`, id, year))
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
			wantID, wantCalls := tc.actual, tc.baseline
			if *r15aParserFix {
				wantCalls = tc.experimental
			} else if len(wantCalls) == 0 {
				wantID = 0
			}
			if wantID != 0 {
				for _, lang := range []string{"uk-UA", "ru-RU", "en-US"} {
					wantCalls = append(wantCalls, fmt.Sprintf("/movie/%d%s%s", wantID, details, lang))
				}
			}
			// The observed ID can differ from the oracle. These are documented false positives.
			if err != nil || id != wantID || (got != nil && (got.MediaType != MediaTypeMovie || ambiguous || review || reason != "")) {
				t.Errorf("got %+v, %v; observed ID should be %d", got, err, wantID)
			}
			r2CheckCalls(t, *calls, wantCalls)
		})
	}
}
