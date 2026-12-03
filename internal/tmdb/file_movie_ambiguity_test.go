package tmdb

import (
	"encoding/json"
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
		{"oculus", "Oculus 2013 BDRip.avi", []string{oculusFeature, oculusShort}, nil, 157547, 157547, MediaTypeMovie, "2014", 1, ""},
		{"both_boundaries", "Signal.2024.mkv", []string{signalOlder, signalNewer}, nil, 0, 102, MediaTypeMovie, "", 0, ""},
		{"split_attempts", "Signal.2001.mkv", []string{splitOld}, []string{splitWinner}, 302, 302, MediaTypeMovie, "2001", 1, ""},
		{"single", "Signal.2024.mkv", []string{signal}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"duplicate_id", "Signal.2024.mkv", []string{signal, signalDuplicate}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"outside_year", "Signal.2024.mkv", []string{signal, film(104, "Signal", "Signal", "2026-01-01", "en", 0)}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"unknown_candidate_year", "Signal.2024.mkv", []string{signal, film(104, "Signal", "Signal", "", "en", 0)}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"unknown_file_year", "Signal.mkv", nil, []string{signal, film(104, "Signal", "Signal", "2025-01-01", "ru", 0)}, 104, 101, MediaTypeMovie, "2025", 1, "ambiguous_exact"},
		{"fuzzy_title", "Signal.2024.mkv", []string{signal, film(104, "Signel", "Signel", "2025-01-01", "en", 0)}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"partial_title", "Signal.2024.mkv", []string{signal, film(104, "Signal Returns", "Signal Returns", "2025-01-01", "en", 0)}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"mixed_media", "Signal.2024.mkv", []string{signal, signalTV}, nil, 101, 101, MediaTypeMovie, "2024", 1, ""},
		{"tv_only", "Signal.2024.S01E01.mkv", []string{tvSameYear, tvAdjacentYear}, nil, 202, 202, MediaTypeTV, "2025", 1, "ambiguous_exact"},
		{"folder_title", "Signal.2024/Beacon.2024.mkv", []string{signal, signalNewer}, nil, 0, 101, MediaTypeMovie, "", 0, ""},
		{"already_reviewed", "Signal.2024.mkv", []string{signal, film(104, "Signal", "Signal", "2024-01-01", "en", 0)}, nil, 0, 101, MediaTypeMovie, "", 0, ""},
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
						if query.Get("year") == "" && tc.unfiltered != nil {
							hits = tc.unfiltered
						}
					}
					return r2Response(http.StatusOK, `{"results":[`+strings.Join(hits, ",")+`]}`)
				}
				parts := strings.Split(req.URL.Path, "/")
				if len(parts) == 5 && parts[4] == "credits" {
					return r2Response(200, fmt.Sprintf(`{"id":%s,"cast":[]}`, parts[3]))
				}
				if len(parts) == 4 {
					id, _ := strconv.Atoi(parts[3])
					for _, payload := range append(append([]string(nil), tc.search...), tc.unfiltered...) {
						var row tmdbSearchResult
						if err := json.Unmarshal([]byte(payload), &row); err != nil {
							t.Fatal(err)
						}
						if row.ID != id {
							continue
						}
						aliases, fields := "titles", fmt.Sprintf(`"title":%q,"original_title":%q,"release_date":%q`, "Українська назва", coalesce(row.OriginalTitle, row.Title), row.ReleaseDate)
						if tc.kind == MediaTypeTV {
							aliases, fields = "results", fmt.Sprintf(`"name":%q,"original_name":%q,"first_air_date":%q`, "Українська назва", coalesce(row.OriginalName, row.Name), row.FirstAirDate)
						}
						runtime := 0
						switch id {
						case 385938:
							runtime = 14
						case 157547:
							runtime = 105
						}
						return r2Response(200, fmt.Sprintf(`{"id":%d,"runtime":%d,"overview":"Український опис.",%s,"alternative_titles":{%q:[]},"translations":{"translations":[]}}`, id, runtime, fields, aliases))
					}
				}
				t.Fatalf("unexpected request %s", req.URL.Path)
				return nil, nil
			})
			got, err := client.FetchFromParsed(t.Context(), parsed, filename)
			if err != nil || (got == nil) != (tc.winner == 0) {
				t.Fatalf("fetch: %+v, %v", got, err)
			}
			if got == nil {
				return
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
			if reason != tc.review || got.NeedsReview != (tc.review != "") {
				t.Errorf("review: NeedsReview=%t reason=%q, want %q", got.NeedsReview, reason, tc.review)
			}
		})
	}
}

func TestFileMovieAmbiguityDoesNotFlagTVWinner(t *testing.T) {
	filename := filepath.FromSlash("Beacon.2001.S01/S01E01.mkv")
	client, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		query := req.URL.Query().Get("query")
		switch req.URL.Path {
		case "/3/search/tv":
			if query == "Beacon" {
				return r2Response(http.StatusOK, `{"results":[{"id":201,"name":"Beacon","original_name":"Beacon","first_air_date":"2001-01-01"}]}`)
			}
			return r2Response(http.StatusOK, r2Empty)

		case "/3/tv/201":
			return r2Response(http.StatusOK, `{"id":201,"name":"Маяк","original_name":"Beacon","first_air_date":"2001-01-01","overview":"Український опис.","credits":{"cast":[]}}`)
		default:
			t.Fatalf("unexpected request %s", req.URL.Path)
			return nil, nil
		}
	})

	got, err := client.FetchFromParsed(t.Context(), ParseFilename(filename), filename)
	r2Check(t, filename, got, err, r2Identity{MediaTypeTV, 201}, *calls)
	r2CheckCalls(t, *calls, []string{
		"/search/tv?language=en-US&query=Beacon",
		"/tv/201?append_to_response=credits&language=uk-UA",
	})
	if got != nil && (got.NeedsReview || got.ReviewReason != "" || got.AmbiguousExact) {
		t.Errorf("movie ambiguity flagged TV winner: %+v", got)
	}
}
