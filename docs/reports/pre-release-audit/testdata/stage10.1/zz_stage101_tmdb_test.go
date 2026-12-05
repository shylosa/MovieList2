package tmdb

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestStage101Details404(t *testing.T) {
	for _, test := range []struct {
		name, search, special string
		status                int
		wantID, attempts      int
	}{
		{"a_404_b_valid", `{"results":[{"id":42,"title":"Signal","release_date":"2024-01-01"},{"id":43,"title":"Signal","release_date":"2024-01-01"}]}`, "/3/movie/42", 404, 0, 1},
		{"all_404", `{"results":[{"id":42,"title":"Signal","release_date":"2024-01-01"},{"id":44,"title":"Signal","release_date":"2024-01-01"}]}`, "/3/movie/42", 404, 0, 1},
		{"b_alone", `{"results":[{"id":43,"title":"Signal","release_date":"2024-01-01"}]}`, "", 0, 43, 0},
		{"credits_404", `{"results":[{"id":43,"title":"Signal","release_date":"2024-01-01"}]}`, "/3/movie/43/credits", 404, 43, 1},
		{"unauthorized", "", "/3/movie/42", 401, 0, 1},
		{"forbidden", "", "/3/movie/42", 403, 0, 1},
		{"rate_limit", "", "/3/movie/42", 429, 0, 3},
		{"transport", "", "/3/movie/42", -1, 0, 3},
		{"mismatch", "", "/3/movie/42", -2, 0, 1},
		{"cancel", "", "/3/movie/42", -3, 0, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, _, stop := WithScanAuthorization(ctx)
			defer stop()
			search := test.search
			if search == "" {
				search = `{"results":[{"id":42,"title":"Signal","release_date":"2024-01-01"}]}`
			}
			var specialCalls int
			client, calls := pass2Client(t, func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == test.special {
					specialCalls++
					switch test.status {
					case -1:
						return nil, errors.New("synthetic transport failure")
					case -2:
						return pass2Resp(200, `{"id":99,"title":"Signal","original_title":"Signal"}`)
					case -3:
						cancel()
						return nil, req.Context().Err()
					default:
						return pass2Resp(test.status, `{}`)
					}
				}
				switch req.URL.Path {
				case "/3/search/movie":
					return pass2Resp(200, search)
				case "/3/movie/43":
					return pass2Resp(200, `{"id":43,"title":"Signal","original_title":"Signal","release_date":"2024-01-01","runtime":110}`)
				case "/3/movie/44":
					return pass2Resp(404, `{}`)
				case "/3/movie/43/credits":
					return pass2Resp(200, `{"id":43,"cast":[]}`)
				default:
					return pass2Resp(200, `{"results":[]}`)
				}
			})
			parsed := ParsedFile{CleanTitle: "Signal", Year: 2024, MediaType: MediaTypeMovie, TitleLang: TitleLangLatin}
			info, unresolved, err := client.RecognizeFromParsed(ctx, parsed, "Signal.2024.mkv")
			id := 0
			if info != nil {
				id = info.TMDBID
			}
			t.Logf("id=%d unresolved=%q error=%v calls=%v", id, unresolved, err, *calls)
			if id != test.wantID || specialCalls != test.attempts || (err == nil) != (test.wantID > 0) || (test.wantID == 0 && unresolved != "") {
				t.Fatal("unexpected recognition route")
			}
			if (test.name == "a_404_b_valid" && slices.Contains(*calls, "/3/movie/43")) || (test.name == "all_404" && slices.Contains(*calls, "/3/movie/44")) {
				t.Fatal("second candidate unexpectedly inspected")
			}
			if test.status == 404 && test.wantID == 0 && !errors.Is(err, ErrNotFound) {
				t.Fatal("missing 404 cause")
			}
			if test.status == 401 || test.status == 403 {
				var auth *AuthorizationError
				if !errors.As(err, &auth) || auth.Status != test.status || ScanAuthorizationError(ctx) == nil {
					t.Fatal("missing authorization stop")
				}
			}
			if test.status == -3 && !errors.Is(err, context.Canceled) {
				t.Fatal("missing cancellation cause")
			}
		})
	}
}

func TestStage101TitleSection404(t *testing.T) {
	for _, resource := range []string{"alternative_titles", "translations"} {
		t.Run(resource, func(t *testing.T) {
			const root = "/3/movie/43"
			client, calls := pass2Client(t, func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case root:
					return pass2Resp(200, `{"id":43,"title":"Unrelated","original_title":"Unrelated","release_date":"2024-01-01","runtime":110}`)
				case root + "/" + resource:
					return pass2Resp(404, `{}`)
				case root + "/alternative_titles":
					return pass2Resp(200, `{"id":43,"titles":[]}`)
				default:
					return nil, errors.New("unexpected endpoint")
				}
			})
			ctx := t.Context()
			lookup := &fileRecognition{client: client, ctx: ctx}
			candidate := &recognitionCandidate{key: recognitionID{kind: MediaTypeMovie, id: 43}, ctx: ctx}
			if err := lookup.verify(candidate, "alternative_titles,translations"); err != nil || !candidate.verified() {
				t.Fatalf("typed Details must be valid: %v", err)
			}
			err := lookup.ensureTitleEvidence(candidate, lookup.candidateProof)
			if !errors.Is(err, ErrNotFound) || !strings.HasSuffix((*calls)[len(*calls)-1], "/"+resource) {
				t.Fatalf("standalone error=%v calls=%v", err, *calls)
			}
			t.Logf("typed Details verified; standalone 404 propagated; calls=%v", *calls)
		})
	}
}
