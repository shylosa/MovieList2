package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestStage102RecognitionDetails404(t *testing.T) {
	for _, tc := range []struct {
		name          string
		candidates    int
		primaryStatus int
		rootStatus    int
		secondTitle   string
		wantID        int
		wantRoots     []string
		wantErr       error
	}{
		{"continue", 2, 404, 404, "Signal", 43, []string{"42 combined", "42 root", "43 root"}, nil},
		{"insufficient_evidence", 2, 404, 404, "Unrelated", 0, []string{"42 combined", "42 root", "43 root"}, nil},
		{"all_checked_missing", 2, 404, 404, "", 0, []string{"42 combined", "42 root", "43 root"}, nil},
		{"outside_budget", 3, 404, 404, "Signal", 0, []string{"42 combined", "42 root", "43 root"}, nil},
		{"root_exists_after_combined_404", 1, 404, 200, "", 42, []string{"42 combined", "42 root"}, nil},
		{"combined_without_probe_slot", 3, 200, 404, "Signal", 0, []string{"42 combined", "43 combined", "44 combined"}, errCombinedDetailsNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var roots []string
			creditsCalls := 0
			var titleSections []string
			client, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
				path := req.URL.Path
				switch path {
				case "/3/search/movie":
					var rows []string
					for i := 0; i < tc.candidates; i++ {
						rows = append(rows, searchRow(42+i, "Signal", 2024, 0, ""))
					}
					return r2Response(200, `{"results":[`+strings.Join(rows, ",")+`]}`)
				case "/3/movie/42", "/3/movie/43", "/3/movie/44":
					combined := req.URL.Query().Get("append_to_response") != ""
					name := strings.TrimPrefix(path, "/3/movie/")
					if combined {
						roots = append(roots, name+" combined")
					} else {
						roots = append(roots, name+" root")
					}
					if name == "42" && combined && tc.primaryStatus != 200 ||
						name == "42" && !combined && tc.rootStatus != 200 || name == "44" ||
						name == "43" && tc.secondTitle == "" {
						return r2Response(404, `{}`)
					}
					title := tc.secondTitle
					if name == "42" {
						title = "Signal"
					}
					credits := `{"cast":[]}`
					if !combined {
						credits = "null"
					}
					return r2Response(200, fmt.Sprintf(`{"id":%s,"title":"Історія зі своїм сюжетом","original_title":%q,"original_language":"en","release_date":"2024-01-01","runtime":111,"overview":"Це український опис фільму, в якому є достатньо українських слів і літер.","credits":%s}`,
						name, title, credits))
				case "/3/movie/42/credits", "/3/movie/43/credits":
					creditsCalls++
					return r2Response(404, `{}`)
				case "/3/movie/43/alternative_titles", "/3/movie/43/translations":
					titleSections = append(titleSections, strings.TrimPrefix(path, "/3/movie/43/"))
					return r2Response(404, `{}`)
				default:
					return r2Response(200, r2Empty)
				}
			})
			r := client.NewFileRecognition(t.Context(), ParsedFile{CleanTitle: "Signal", Year: 2024,
				MediaType: MediaTypeMovie, ExplicitType: MediaTypeMovie, TitleLang: TitleLangLatin}, "Signal.2024.mkv")
			info, unresolved, err := r.Lookup()
			id := 0
			if info != nil {
				id = info.TMDBID
				if info.NeedsReview || info.MediaType != MediaTypeMovie {
					t.Fatalf("unexpected accepted identity or review: %+v", info)
				}
			}
			if id != tc.wantID || !errors.Is(err, tc.wantErr) || unresolved != "" || !reflect.DeepEqual(roots, tc.wantRoots) {
				t.Fatalf("id=%d unresolved=%q err=%v roots=%v, want id=%d err=%v roots=%v", id, unresolved, err, roots, tc.wantID, tc.wantErr, tc.wantRoots)
			}
			if r.slots != len(tc.wantRoots) {
				t.Fatalf("recorded Details slots %d, want %d", r.slots, len(tc.wantRoots))
			}
			if tc.name == "root_exists_after_combined_404" && creditsCalls != 1 {
				t.Fatalf("expected one standalone credits 404, got %d", creditsCalls)
			}
			if tc.name == "insufficient_evidence" && !reflect.DeepEqual(titleSections, []string{"alternative_titles", "translations"}) {
				t.Fatalf("expected both optional title sections to be checked once: %v", titleSections)
			}
		})
	}
}

func TestStage102RecognitionCombined404InAI(t *testing.T) {
	client, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/3/movie/42" && req.URL.Query().Get("append_to_response") != "" {
			return r2Response(404, `{}`)
		}
		t.Errorf("unexpected physical request: %s", req.URL.Path)
		return r2Response(500, `{}`)
	})
	ctx := t.Context()
	r := client.NewFileRecognition(ctx, ParseFilename("Signal.2024.mkv"), "Signal.2024.mkv")
	p := &recognitionCandidate{key: recognitionID{MediaTypeMovie, 42}, ctx: ctx, eligible: true}
	info, _, reason, err := r.verifyProposals(ctx, []*recognitionCandidate{p}, nil, make(map[recognitionID]bool), "", "Signal", 2024, nil)
	if info != nil || reason != "typed_details_failed" || !errors.Is(err, errCombinedDetailsNotFound) || p.rootUnavailable {
		t.Fatalf("unconfirmed root was classified as absent: info=%+v reason=%q err=%v", info, reason, err)
	}
}

func TestStage102RecognitionDetailsErrorsStayTechnical(t *testing.T) {
	for _, status := range []int{401, 403, 429, 503, -1, -2} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/3/search/movie" {
					return r2Response(200, `{"results":[`+searchRow(42, "Signal", 2024, 0, "")+`]}`)
				}
				if status == -1 {
					cancel()
					return nil, ctx.Err()
				}
				if status == -2 {
					return r2Response(200, `{"id":999,"title":"Signal"}`)
				}
				return r2Response(status, `{}`)
			})
			parsed := ParsedFile{CleanTitle: "Signal", Year: 2024, MediaType: MediaTypeMovie, TitleLang: TitleLangLatin}
			info, reason, err := client.RecognizeFromParsed(ctx, parsed, "Signal.2024.mkv")
			wantCalls := 2
			if status == 429 || status == 503 {
				wantCalls = 4
			}
			if info != nil || reason != "" || err == nil || errors.Is(err, ErrNotFound) || len(*calls) != wantCalls {
				t.Fatalf("technical error became clean miss: info=%+v reason=%q err=%v calls=%v", info, reason, err, *calls)
			}
		})
	}
}
