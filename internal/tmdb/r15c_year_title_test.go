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

var r15cOverlay = flag.Bool("r15c-overlay", false, "check the documented R15-C experiment")

func TestR15CYearTitleParsing(t *testing.T) {
	for _, tc := range []struct {
		file, title string
		year        int
		kind        MediaType
		lang        TitleLanguage
	}{
		{"Film.2O16.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2o16.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2О16.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2о16.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2016.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2O16.D.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2016.D.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2O16.WEB-DL.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2O16.1080p.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2O16.H264.NNM-CLUB.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film (2O16).mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film_2O16.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film_2О16_D.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film-2O16-D.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2016.2O16.mkv", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		// R15-A compatibility for a number with no separate release year.
		{"1917.mkv", "", 1917, MediaTypeMovie, TitleLangLatin},
		{"1984.mkv", "", 1984, MediaTypeMovie, TitleLangLatin},
		{"2012.mkv", "", 2012, MediaTypeMovie, TitleLangLatin},
		{"1917.2019.mkv", "1917", 2019, MediaTypeMovie, TitleLangLatin},
		{"2012.2009.mkv", "2012", 2009, MediaTypeMovie, TitleLangLatin},
		{"Blade.Runner.2049.mkv", "Blade Runner 2049", 0, MediaTypeMovie, TitleLangLatin},
		{"Blade.Runner.2049.2017.mkv", "Blade Runner 2049", 2017, MediaTypeMovie, TitleLangLatin},
		{"Room.237.2012.mkv", "Room 237", 2012, MediaTypeMovie, TitleLangLatin},
		{"Area.51.Story.2O16.D.mkv", "Area 51 Story", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2O16.D.Story.mkv", "Film 2O16 D Story", 2016, MediaTypeMovie, TitleLangLatin},
		{"Film.2O16.D.2020.mkv", "Film 2O16 D", 2020, MediaTypeMovie, TitleLangLatin},
		{"Film.2O16.S01E02.mkv", "Film", 2016, MediaTypeTV, TitleLangLatin},
		{"Film.S01E02.2О16.D.mkv", "Film", 2016, MediaTypeTV, TitleLangLatin},
		{"Зоря.2О16.D.mkv", "Зоря", 2016, MediaTypeMovie, TitleLangCyrillic},
		{"Film (2O16)", "Film", 2016, MediaTypeMovie, TitleLangLatin},
		{"2016/Film.mkv", "Film", 0, MediaTypeMovie, TitleLangLatin},
		{"2O16.D.mkv", "2O16 D", 2016, MediaTypeMovie, TitleLangLatin},
		{"Route.2O16.D.mkv", "Route 2O16 D", 0, MediaTypeMovie, TitleLangLatin},
	} {
		t.Run(tc.file, func(t *testing.T) {
			path := filepath.FromSlash(tc.file)
			got := ParseFilename(path)
			raw, err := ptn.Parse(got.OriginalName)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("R15C parse original=%q clean=%q year=%d type=%s lang=%s ptn_title=%q ptn_year=%d", got.OriginalName,
				got.CleanTitle, got.Year, got.MediaType, got.TitleLang, raw.Title, raw.Year)
			if !*r15cOverlay {
				switch tc.file {
				case "Film.2O16.D.mkv":
					tc.title = "Film 2O16 D"
				case "Film_2O16.mkv":
					tc.title, tc.year = "Film 2O16", 0
				case "Film_2О16_D.mkv":
					tc.title, tc.year, tc.lang = "Film 2О16 D", 0, TitleLangCyrillic
				case "Film-2O16-D.mkv":
					tc.title = "Film-2O16"
				case "Area.51.Story.2O16.D.mkv":
					tc.title = "Area 51 Story 2O16 D"
				case "Зоря.2О16.D.mkv":
					tc.title = "Зоря 2О16 D"
				}
			}
			// Known divergences from the title/year oracle are recorded explicitly.
			switch tc.file {
			case "Blade.Runner.2049.mkv":
				tc.title, tc.year = "Blade Runner", 2049
			case "Route.2O16.D.mkv":
				tc.year = 2016
				if *r15cOverlay {
					tc.title = "Route"
				}
			}
			if got.OriginalName != strings.TrimSuffix(filepath.Base(path), ".mkv") ||
				got.CleanTitle != tc.title || got.Year != tc.year || got.MediaType != tc.kind || got.TitleLang != tc.lang {
				t.Errorf("want title=%q year=%d type=%s lang=%s", tc.title, tc.year, tc.kind, tc.lang)
			}
		})
	}
}

func TestR15CYearTitleIdentity(t *testing.T) {
	type work struct {
		id, year int
		title    string
		kind     MediaType
	}
	film := work{101, 2016, "Film", MediaTypeMovie}
	namesake := work{102, 1998, "Film", MediaTypeMovie}
	wrongTitle := work{103, 2016, "Completely Unrelated", MediaTypeMovie}
	route := work{104, 2016, "Route 2O16 D", MediaTypeMovie}
	shortRoute := work{105, 2016, "Route", MediaTypeMovie}
	for _, tc := range []struct {
		name, file string
		oracle     int
		works      []work
		absent     bool
	}{
		{"terminal_marker", "Film.2O16.D.mkv", 101, []work{film}, false},
		{"underscore", "Film_2O16.mkv", 101, []work{film}, false},
		{"plain_year", "Film.2016.D.mkv", 101, []work{film}, false},
		{"namesake", "Film.2O16.D.mkv", 101, []work{namesake}, true},
		{"wrong_title_same_year", "Film.2O16.D.mkv", 101, []work{wrongTitle}, true},
		{"literal_token_collision", "Route.2O16.D.mkv", 104, []work{route, shortRoute}, false},
		{"literal_token_separate_year", "Route.2O16.D.2020.mkv", 106, []work{{106, 2020, route.title, route.kind}, shortRoute}, false},
		{"numeric_only", "1917.mkv", 107, []work{{107, 2019, "1917", MediaTypeMovie}}, false},
		{"numeric_with_year", "1917.2019.mkv", 107, []work{{107, 2019, "1917", MediaTypeMovie}}, false},
		{"multiple_numbers", "Room.237.2012.mkv", 108, []work{{108, 2012, "Room 237", MediaTypeMovie}}, false},
		{"empty_title_guard", "2O16.D.mkv", 0, nil, false},
		{"tv", "Film.2O16.S01E02.mkv", 109, []work{{109, 2016, "Film", MediaTypeTV}}, false},
		{"year_folder", "Film (2O16)/Unrelated.mkv", 101, []work{film}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := func(w work) string {
				fields := `"title":%q,"original_title":%q,"release_date":"%d-01-01"`
				if w.kind == MediaTypeTV {
					fields = `"name":%q,"original_name":%q,"first_air_date":"%d-01-01"`
				}
				return fmt.Sprintf(`{"id":%d,`+fields+`,"overview":"Опис українською","runtime":90}`, w.id, w.title, w.title, w.year)
			}
			client, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				for _, w := range tc.works {
					if req.URL.Path == fmt.Sprintf("/3/%s/%d", w.kind, w.id) {
						return r2Response(200, payload(w))
					}
					if req.URL.Path == fmt.Sprintf("/3/movie/%d/alternative_titles", w.id) {
						return r2Response(200, `{"titles":[]}`)
					}
				}
				if req.URL.Path == "/3/search/movie" || req.URL.Path == "/3/search/tv" {
					var matches []string
					for _, w := range tc.works {
						query := req.URL.Query()
						filter := query.Get("year") + query.Get("first_air_date_year")
						if req.URL.Path == "/3/search/"+string(w.kind) &&
							(query.Get("query") == w.title || tc.name == "wrong_title_same_year") &&
							(filter == "" || filter == fmt.Sprint(w.year)) {
							matches = append(matches, payload(w))
						}
					}
					return r2Response(200, `{"results":[`+strings.Join(matches, ",")+`]}`)
				}
				t.Fatalf("unexpected local request %s", req.URL.Path)
				return nil, nil
			})
			file := filepath.FromSlash(tc.file)
			if tc.name == "year_folder" {
				client.mediaRoot = "fixture-root"
			}
			got, err := client.FetchFromParsed(t.Context(), ParseFilename(file), file)
			var actual r2Identity
			var review, reason string
			if got != nil {
				actual = r2Identity{got.MediaType, got.TMDBID}
				review, reason = fmt.Sprint(got.NeedsReview), got.ReviewReason
			}
			typed := 0
			for _, call := range *calls {
				if strings.HasPrefix(call, "/search/") {
					typed++
				}
			}
			t.Logf("R15C http oracle=%d actual=%s:%d review=%q reason=%q typed=%d total=%d urls=%q",
				tc.oracle, actual.typeID, actual.id, review, reason, typed, len(*calls), *calls)
			want := tc.oracle
			switch {
			case tc.absent || tc.name == "numeric_only":
				want = 0
			case !*r15cOverlay && (tc.name == "terminal_marker" || tc.name == "underscore"):
				want = 0
			case *r15cOverlay && tc.name == "literal_token_collision":
				// A new false positive is evidence for rejecting this overlay.
				want = shortRoute.id
			}
			if err != nil || actual.id != want {
				t.Errorf("got %+v, %v, expected observed ID %d", got, err, want)
			}
			if got != nil && (got.NeedsReview || got.ReviewReason != "") {
				t.Errorf("unexpected review for %s:%d: %q", got.MediaType, got.TMDBID, got.ReviewReason)
			}
		})
	}
}
