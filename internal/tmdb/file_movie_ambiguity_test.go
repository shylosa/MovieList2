package tmdb

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestFileMovieAmbiguity(t *testing.T) {
	film := func(id int, title, original, date, lang string, popularity int) string {
		return fmt.Sprintf("{\"id\":%d,\"title\":%q,\"original_title\":%q,\"release_date\":%q,\"original_language\":%q,\"popularity\":%d}",
			id, title, original, date, lang, popularity)
	}
	oculusShort := film(385938, "Oculus", "Oculus", "2013-01-01", "nl", 0)
	oculusFeature := film(157547, "Oculus", "Oculus", "2014-01-01", "en", 5)
	signal := film(101, "Signal", "Signal", "2024-01-01", "en", 0)
	signalOlder := film(102, "Сигнал", "SIGNAL!", "2023-01-01", "uk", 0)
	signalNewer := film(103, "Signal", "Other Original", "2025-01-01", "nl", 0)
	signalDuplicate := film(101, "Signal", "Other Original", "2025-01-01", "en", 0)
	signalTV := `{"id":104,"media_type":"tv","name":"Signal","original_name":"Signal","first_air_date":"2025-01-01"}`
	tvSameYear := `{"id":201,"name":"Signal","original_name":"Signal","first_air_date":"2024-01-01"}`
	tvAdjacentYear := `{"id":202,"name":"Signal","original_name":"Signal","first_air_date":"2025-01-01"}`
	splitOld := film(301, "Signal", "Signal", "2002-01-01", "ru", 0)
	splitWinner := film(302, "Signal", "Signal", "2001-01-01", "en", 0)
	for _, tc := range []struct {
		name, filename string
		search         []string
		unfiltered     []string
		winner, oracle int
		kind           MediaType
		year           string
		score          float64
		review         string
	}{
		{"oculus", "Oculus 2013 BDRip.avi", []string{oculusFeature, oculusShort}, nil, 385938, 157547, MediaTypeMovie, "2013", 1, "ambiguous_exact"},
		{"both_boundaries", "Signal.2024.mkv", []string{signalOlder, signalNewer}, nil, 102, 102, MediaTypeMovie, "2023", 1, "ambiguous_exact"},
		{"split_attempts", "Signal.2001.mkv", []string{splitOld}, []string{splitWinner}, 302, 302, MediaTypeMovie, "2001", 1, "ambiguous_exact"},
		{"single", "Signal.2024.mkv", []string{signal}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"duplicate_id", "Signal.2024.mkv", []string{signal, signalDuplicate}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"outside_year", "Signal.2024.mkv", []string{signal, film(104, "Signal", "Signal", "2026-01-01", "en", 0)}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"unknown_candidate_year", "Signal.2024.mkv", []string{signal, film(104, "Signal", "Signal", "", "en", 0)}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"unknown_file_year", "Signal.mkv", nil, []string{signal, film(104, "Signal", "Signal", "2025-01-01", "ru", 0)}, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"fuzzy_title", "Signal.2024.mkv", []string{signal, film(104, "Signel", "Signel", "2025-01-01", "en", 0)}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"partial_title", "Signal.2024.mkv", []string{signal, film(104, "Signal Returns", "Signal Returns", "2025-01-01", "en", 0)}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"mixed_media", "Signal.2024.mkv", []string{signal, signalTV}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"tv_only", "Signal.2024.S01E01.mkv", []string{tvSameYear, tvAdjacentYear}, nil, 201, 201, MediaTypeTV, "2024", 1, ""},
		{"folder_title", "Signal.2024/Beacon.2024.mkv", []string{signal, signalNewer}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"already_reviewed", "Signal.2024.mkv", []string{signal, film(104, "Signal", "Signal", "2024-01-01", "en", 0)}, nil, 101, 101, MediaTypeMovie, "2024", 1, "ambiguous_exact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filename := filepath.FromSlash(tc.filename)
			parsed := ParseFilename(filename)
			queryTitle := parsed.CleanTitle
			if tc.name == "folder_title" {
				queryTitle = "Signal"
			}
			client, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				query := req.URL.Query()
				if strings.HasPrefix(req.URL.Path, "/3/search/") {
					var hits []string
					if req.URL.Path == "/3/search/"+string(tc.kind) &&
						query.Get("query") == queryTitle {
						hits = tc.search
						if query.Get("year") == "" && query.Get("first_air_date_year") == "" {
							hits = tc.unfiltered
						}
					}
					return r2Response(http.StatusOK, `{"results":[`+strings.Join(hits, ",")+`]}`)
				}
				if strings.HasSuffix(req.URL.Path, "/alternative_titles") {
					return r2Response(http.StatusOK, `{"titles":[]}`)
				}
				if req.URL.Path == "/3/"+string(tc.kind)+"/"+strconv.Itoa(tc.winner) {
					fields := `"title":"Назва","original_title":%q,"release_date":%q`
					if tc.kind == MediaTypeTV {
						fields = `"name":"Назва","original_name":%q,"first_air_date":%q`
					}
					return r2Response(http.StatusOK, fmt.Sprintf(`{"id":%d,"overview":"Український опис.",`+fields+"}",
						tc.winner, queryTitle, tc.year+"-01-01"))
				}
				t.Fatalf("unexpected request %s", req.URL.Path)
				return nil, nil
			})
			got, err := client.FetchFromParsed(t.Context(), parsed, filename)
			if err != nil || got == nil {
				t.Fatalf("fetch: %+v, %v", got, err)
			}
			reason := got.ReviewReason
			// The scan already interpreted the legacy ranking flag as review.
			if got.AmbiguousExact {
				reason = "ambiguous_exact"
			}
			t.Logf("AMBIGUITY_AB oracle=%s:%d actual=%s:%d reason=%q calls=%q",
				tc.kind, tc.oracle, got.MediaType, got.TMDBID, reason, *calls)
			if got.TMDBID != tc.winner || got.MediaType != tc.kind || got.Year != tc.year || got.VerificationScore != tc.score {
				t.Fatalf("selected identity or verification changed: %+v", got)
			}
			if reason != tc.review || (tc.name != "already_reviewed" && got.NeedsReview != (tc.review != "")) {
				t.Errorf("review: NeedsReview=%t reason=%q, want %q", got.NeedsReview, reason, tc.review)
			}
		})
	}
}

func TestFileMovieAmbiguityDoesNotFlagTVWinner(t *testing.T) {
	filename := filepath.FromSlash("Beacon.2001.S01/Signal.2001.S01E01.mkv")
	client, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		query := req.URL.Query().Get("query")
		switch req.URL.Path {
		case "/3/search/tv":
			if query == "Beacon" {
				return r2Response(http.StatusOK, `{"results":[{"id":201,"name":"Beacon","original_name":"Beacon","first_air_date":"2001-01-01"}]}`)
			}
			return r2Response(http.StatusOK, r2Empty)
		case "/3/search/movie":
			// Both names match the filename, but both candidates score below the movie threshold.
			return r2Response(http.StatusOK, `{"results":[
				{"id":301,"title":"Signal","original_title":"Signal","release_date":"2000-01-01","original_language":"ru"},
				{"id":302,"title":"Signal","original_title":"Signal","release_date":"2002-01-01","original_language":"ru"}
			]}`)
		case "/3/tv/201":
			return r2Response(http.StatusOK, `{"id":201,"name":"Маяк","original_name":"Beacon","first_air_date":"2001-01-01","overview":"Український опис."}`)
		default:
			t.Fatalf("unexpected request %s", req.URL.Path)
			return nil, nil
		}
	})

	got, err := client.FetchFromParsed(t.Context(), ParseFilename(filename), filename)
	r2Check(t, filename, got, err, r2Identity{MediaTypeTV, 201}, *calls)
	r2CheckCalls(t, *calls, []string{
		"/search/tv?first_air_date_year=2001&language=en-US&query=Signal",
		"/search/tv?language=en-US&query=Signal",
		"/search/tv?first_air_date_year=2001&language=en-US&query=Signal+S01E01",
		"/search/tv?language=en-US&query=Signal+S01E01",
		"/search/movie?language=en-US&query=Signal",
		"/search/tv?first_air_date_year=2001&language=en-US&query=Beacon",
		"/tv/201?append_to_response=credits&language=uk-UA",
	})
	if got != nil && (got.NeedsReview || got.ReviewReason != "" || got.AmbiguousExact) {
		t.Errorf("movie ambiguity flagged TV winner: %+v", got)
	}
}
