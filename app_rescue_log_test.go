package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
)

func TestIndividualRecognitionKeepsConfirmedIdentity(t *testing.T) {
	const filename = "Signal.2024.mkv"
	a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, r *http.Request) {
		outputs := []ai.RecognizedTitle{{RequestID: "recognition-0", Action: "propose", SearchTitle: "Other Title", MediaType: "movie"}}
		fakeInference(w, outputs)
	})
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/3/search/movie" && r.URL.Query().Get("query") == "Other Title":
			return fixtureResponse(`{"results":[{"id":8,"title":"Other Title","release_date":"2024-01-01"}]}`)
		case r.URL.Path == "/3/movie/8":
			return fixtureResponse(`{"id":8,"title":"Other Title","original_title":"Other Title","overview":"??????????? ????.","release_date":"2024-01-01","runtime":98,"alternative_titles":{"titles":[{"title":"Signal"}]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
		case r.URL.Path == "/3/movie/8/credits":
			return fixtureResponse(`{"id":8,"cast":[]}`)
		}
		return fixtureResponse(`{"results":[]}`)
	}))
	var completion []any
	a.eventEmitter = func(_ context.Context, event string, data ...any) {
		if event == "scan-finished" {
			completion = data
		}
	}
	before := storage.Movie{Filename: filename, TmdbID: 9, MediaType: "movie", TitleEN: "Stored", NeedsReview: true}
	if err := a.db.SaveMoviesBatch(t.Context(), []storage.Movie{before}); err != nil {
		t.Fatal(err)
	}
	result := a.FixIndividual(FixRequest{Filename: filename})
	if result.Outcome != "confirmation_required" || result.Candidate == nil || result.Candidate.TMDBID != 8 ||
		result.Movie == nil || result.Movie.TmdbID != 9 || !result.Movie.NeedsReview {
		t.Fatalf("unexpected result %+v", result)
	}
	if len(completion) != 4 || completion[0] != "Виправлення ШІ" || completion[2] != "confirmation_required" {
		t.Fatalf("unexpected AI completion: %v", completion)
	}
	_, release := a.beginScanOperation("fixture")
	if release == nil {
		t.Fatal("fix failed to release lifecycle")
	}
	defer release()
	if got := a.FixIndividual(FixRequest{Filename: filename}); got.Outcome != "busy" {
		t.Fatalf("busy fix returned %+v", got)
	}
}

func TestIndividualRecognitionStopKeepsPriorHint(t *testing.T) {
	const filename = "Unresolved.2024.mkv"
	var stop func()
	var calls atomic.Int32
	a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		stop()
		fakeInference(w, []ai.RecognizedTitle{{RequestID: "recognition-0", Action: "propose", SearchTitle: "Late", MediaType: "movie"}})
	})
	stop = a.StopScan
	a.eventEmitter = func(context.Context, string, ...interface{}) {}
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("query") == "Late" {
			t.Error("STOP allowed Search for a late AI response")
		}
		return fixtureResponse(`{"results":[]}`)
	}))
	prior := storage.ReviewCandidate{TMDBID: 15, MediaType: "movie", Title: "Prior hint", Year: 2024}
	if _, err := a.db.SaveUnconfirmedRecognition(t.Context(), []storage.Movie{buildUnresolvedMovie(filename, filename)},
		nil, map[string]storage.ReviewCandidate{filename: prior}); err != nil {
		t.Fatal(err)
	}
	got := a.FixIndividual(FixRequest{Filename: filename})
	movie, hint, err := a.db.GetMovieAndReviewCandidate(t.Context(), filename)
	if got.Outcome != "cancelled" || calls.Load() != 1 || err != nil || movie == nil || movie.TmdbID != 0 || hint != prior {
		t.Fatalf("fix=%+v calls=%d movie=%+v hint=%+v err=%v", got, calls.Load(), movie, hint, err)
	}
}
