package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
)

func newRecognitionFixture(t *testing.T, inference http.HandlerFunc) (*App, string) {
	t.Helper()
	a, dir := newTestAppDB(t, nil)
	a.ctx = t.Context()
	a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, t.TempDir()
	a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "fixture", "fixture"
	a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
	a.tmdbClient, a.aiClient = tmdb.NewClient(a.cfg), ai.NewClient(a.cfg)
	server := httptest.NewServer(inference)
	t.Cleanup(server.Close)
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	return a, dir
}

func fakeInference(w http.ResponseWriter, response any) {
	payload, _ := json.Marshal(response)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, payload)
}

func readRecognitionInput(t *testing.T, r *http.Request) []ai.FileRecognitionContext {
	t.Helper()
	var envelope struct {
		Contents []struct{ Parts []struct{ Text string } }
	}
	if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil || len(envelope.Contents) != 1 || len(envelope.Contents[0].Parts) != 1 {
		t.Errorf("recognition request envelope: %v", err)
		return nil
	}
	_, payload, ok := strings.Cut(envelope.Contents[0].Parts[0].Text, "Input JSON:\n")
	var input []ai.FileRecognitionContext
	if !ok || json.Unmarshal([]byte(payload), &input) != nil {
		t.Errorf("recognition request input missing")
	}
	return input
}

func fixtureResponse(body string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestRecognitionActionsUseIndependentEvidenceAndReuseDetails(t *testing.T) {
	names := []string{"Signal.2024.mkv", "Beacon.2024.mkv", "Unknown.2024.mkv", "Wrong.2024.mkv", "Abstain.2024.mkv"}
	aiCalls, selectedDetails, proposalSearch, proposalFiltered := 0, 0, 0, 0
	a, dir := newRecognitionFixture(t, func(w http.ResponseWriter, r *http.Request) {
		aiCalls++
		var output []ai.RecognizedTitle
		for _, slot := range readRecognitionInput(t, r) {
			record := ai.RecognizedTitle{RequestID: slot.RequestID}
			switch slot.OriginalFile {
			case names[0]:
				if len(slot.Candidates) != 1 || slot.Candidates[0].Identity != "movie:42" || !slot.Candidates[0].Verified {
					t.Errorf("selected candidate evidence = %+v", slot.Candidates)
				}
				record.Action, record.Candidate = "select", "movie:42"
			case names[1], names[2]:
				record.Action, record.SearchTitle, record.MediaType = "propose", "Harbor", "movie"
			case names[3]:
				record.Action, record.Candidate = "select", "movie:42"
			case names[4]:
				record.Action = "abstain"
			default:
				t.Errorf("unexpected file %q", slot.OriginalFile)
			}
			output = append([]ai.RecognizedTitle{record}, output...)
		}
		fakeInference(w, output)
	})
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/3/search/movie":
			switch r.URL.Query().Get("query") {
			case "Signal":
				return fixtureResponse(`{"results":[{"id":42,"title":"Unknown Work","release_date":"2024-01-01"}]}`)
			case "Harbor":
				proposalSearch++
				if r.URL.Query().Get("year") == "2024" {
					proposalFiltered++
				}
				return fixtureResponse(`{"results":[{"id":43,"title":"Harbor","release_date":"2024-01-01"}]}`)
			case "Unknown Work":
				t.Error("select repeated Search")
			}
		case "/3/movie/42":
			selectedDetails++
			return fixtureResponse(`{"id":42,"title":"Unknown Work","original_title":"Unknown Work","runtime":90,"release_date":"2024-01-01","alternative_titles":{"titles":[]},"translations":{"translations":[]}}`)
		case "/3/movie/43":
			return fixtureResponse(`{"id":43,"title":"Harbor","original_title":"Harbor","runtime":90,"release_date":"2024-01-01","overview":"??????????? ???? ?????.","alternative_titles":{"titles":[{"title":"Beacon"}]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
		case "/3/movie/43/credits":
			return fixtureResponse(`{"id":43,"cast":[]}`)
		}
		return fixtureResponse(`{"results":[]}`)
	}))
	var paths []string
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
	}
	result := a.recognizeAutomaticScan(t.Context(), paths)
	// Both Beacon and Unknown resolve from the year-filtered Harbor page.
	if result.aiAccepted != 2 || result.unresolved != 3 || aiCalls != 1 || selectedDetails != 1 || proposalSearch != 2 || proposalFiltered != 2 {
		t.Fatalf("scan=%+v AI=%d selected details=%d proposed search=%d with year=%d", result, aiCalls, selectedDetails, proposalSearch, proposalFiltered)
	}
	for i, name := range names {
		movie, hint, err := a.db.GetMovieAndReviewCandidate(t.Context(), name)
		wantID, wantHint, wantReview, wantReason := 0, 0, false, ""
		switch i {
		case 0:
			wantHint = 42
			wantReview, wantReason = true, "unresolved"
		case 1:
			wantID = 43
		case 2:
			wantID = 43
			wantReview, wantReason = true, "filename_title_unverified"
		case 3, 4:
			wantReview, wantReason = true, "unresolved"
		}
		if err != nil || movie == nil || movie.TmdbID != wantID || hint.TMDBID != wantHint ||
			movie.NeedsReview != wantReview || movie.ReviewReason != wantReason {
			t.Fatalf("%s movie=%+v hint=%+v err=%v", name, movie, hint, err)
		}
	}
}

func TestIndividualAndBulkSelectWithReview(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		t.Run(fmt.Sprintf("bulk=%t", bulk), func(t *testing.T) {
			const filename = "Signal.2024.mkv"
			calls := 0
			a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				input := readRecognitionInput(t, r)
				if len(input) != 1 || len(input[0].Candidates) != 2 || !input[0].Candidates[0].Verified {
					t.Errorf("missing typed alternatives: %+v", input)
				}
				fakeInference(w, []map[string]any{{"request_id": "recognition-0", "action": "select",
					"candidate": "movie:42", "year": nil}})
			})
			a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/3/search/movie":
					if r.URL.Query().Get("query") == "Signal" {
						return fixtureResponse(`{"results":[
							{"id":42,"title":"Signal","release_date":"2024-01-01"},
							{"id":43,"title":"Signal","release_date":"2024-01-01"}]}`)
					}
				case "/3/movie/42", "/3/movie/43":
					id := filepath.Base(r.URL.Path)
					return fixtureResponse(fmt.Sprintf(`{"id":%s,"title":"Сигнал","original_title":"Signal","runtime":90,
						"release_date":"2024-01-01","overview":"Достатній український опис.","credits":{"cast":[]},
						"alternative_titles":{"titles":[]},"translations":{"translations":[]}}`, id))
				default:
					if !strings.HasPrefix(r.URL.Path, "/3/search/") {
						t.Errorf("unexpected GET: %s", r.URL.Path)
					}
				}
				return fixtureResponse(`{"results":[]}`)
			}))
			if err := a.db.SaveMovie(t.Context(), storage.Movie{Filename: filename, NeedsReview: true}); err != nil {
				t.Fatal(err)
			}
			if bulk {
				a.FixSelected([]FixRequest{{Filename: filename}})
			} else {
				result := a.FixIndividual(FixRequest{Filename: filename})
				if result.Outcome != "accepted_with_review" || result.Movie == nil || !result.Movie.NeedsReview {
					t.Fatalf("individual outcome: %+v", result)
				}
			}
			movie, hint, err := a.db.GetMovieAndReviewCandidate(t.Context(), filename)
			if err != nil || movie == nil || movie.TmdbID != 42 || !movie.NeedsReview ||
				movie.ReviewReason != "ai_selected_ambiguous" || hint.Valid() || calls != 1 {
				t.Fatalf("committed result: %+v hint=%+v AI=%d err=%v", movie, hint, calls, err)
			}
		})
	}
}
