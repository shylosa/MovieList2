package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"movielist-app/internal/storage"
)

func TestManualTitleFixComparison(t *testing.T) {
	const hit = `{"id":157547,"title":"Oculus","original_title":"Oculus","release_date":"2014-01-01","popularity":8}`
	const competitor = `{"id":900001,"title":"Oculus","original_title":"Oculus","release_date":"2014-01-01","popularity":7.5}`
	const details = `{"id":157547,"title":"Окулус","original_title":"Oculus","original_language":"en","release_date":"2014-01-01","runtime":105,"overview":"Український опис фільму.","credits":{"cast":[]}}`
	for _, tt := range []struct {
		name, results, outcome, reason string
		requests                       int
	}{
		{"unique", hit, "confirmed", "", 2},
		{"explicit_id", "", "confirmed", "", 1},
		{"explicit_url", "", "confirmed", "", 1},
		{"ambiguity", competitor + "," + hit, "unchanged", "ambiguous_exact", 1},
		{"miss", "", "unchanged", "not_found", 1},
		{"unresolved_miss", "", "unresolved", "not_found", 1},
		{"year", strings.ReplaceAll(hit, "2014", "2006"), "unchanged", "year_conflict", 1},
		{"technical", "", "error", "tmdb_error", 3},
		{"cancelled", "", "cancelled", "", 1},
		{"timeout", "", "timeout", "", 3},
		{"read_error", "", "error", "storage_error", 0},
		{"write_error", hit, "error", "storage_error", 2},
		{"changed", hit, "changed", "", 2},
		{"deleted", hit, "changed", "", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var aiCalls atomic.Int32
			a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				aiCalls.Add(1)
				http.Error(w, "unexpected inference", http.StatusBadRequest)
			})
			const filename = "Oculus.2013.BDRip.mkv"
			initial := storage.Movie{Filename: filename, TmdbID: 157547, MediaType: "movie",
				TitleUA: "Окулус", Plot: "Збережений український опис.", LocalPosterPath: "posters/oculus.jpg"}
			if tt.name == "unresolved_miss" {
				initial = buildUnresolvedMovie(filename, filename)
			}
			if err := a.db.SaveMovie(t.Context(), initial); err != nil {
				t.Fatal(err)
			}
			before, err := a.db.GetMovieByFilename(t.Context(), filename)
			if err != nil {
				t.Fatal(err)
			}
			want := before
			closed := tt.name == "read_error" || tt.name == "write_error"
			if tt.name == "read_error" {
				a.db.Close()
			}
			var calls []string
			a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls = append(calls, r.URL.Path)
				if r.URL.Path == "/3/search/movie" {
					switch tt.name {
					case "technical":
						return fixtureResponse("malformed payload fixture-secret")
					case "cancelled":
						a.StopScan()
						return nil, r.Context().Err()
					case "timeout":
						return nil, context.DeadlineExceeded
					}
					return fixtureResponse(`{"results":[` + tt.results + `]}`)
				}
				if r.URL.Path != "/3/movie/157547" {
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					return nil, errors.New("unexpected endpoint")
				}
				switch tt.name {
				case "write_error":
					a.db.Close()
				case "changed":
					newer := *before
					newer.TmdbID, newer.TitleUA, newer.NeedsReview = 75, "Новий запис", true
					if err := a.db.SaveMovie(t.Context(), newer); err != nil {
						t.Fatal(err)
					}
					want, err = a.db.GetMovieByFilename(t.Context(), filename)
					if err != nil {
						t.Fatal(err)
					}
				case "deleted":
					if err := a.db.DeleteMovieByFilename(t.Context(), filename); err != nil {
						t.Fatal(err)
					}
					want = nil
				}
				return fixtureResponse(details)
			}))
			var lifecycle []string
			var finished []any
			a.eventEmitter = func(_ context.Context, name string, data ...any) {
				switch name {
				case "scan-started", "scan-finished":
					lifecycle = append(lifecycle, name)
					if name == "scan-finished" {
						finished = data
					}
				}
			}
			var logs bytes.Buffer
			logger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(logger) })
			request := FixRequest{Filename: filename, Hint: "Oculus", MediaType: "movie"}
			recognitionSource := "manual_title"
			switch tt.name {
			case "explicit_id":
				request.Hint, recognitionSource = "157547", "manual_id"
			case "explicit_url":
				request.Hint, recognitionSource = "https://www.themoviedb.org/movie/157547", "manual_id"
			}
			result := a.FixIndividual(request)
			wire, _ := json.Marshal(result)
			var dto struct {
				ReasonCode string `json:"reason_code"`
			}
			_ = json.Unmarshal(wire, &dto)
			var after *storage.Movie
			if !closed {
				after, err = a.db.GetMovieByFilename(t.Context(), filename)
				if err != nil {
					t.Fatal(err)
				}
			}
			identity := ""
			review, unchanged := false, reflect.DeepEqual(after, before)
			if after != nil {
				identity, review = after.MediaType+":"+strconv.Itoa(after.TmdbID), after.NeedsReview
			}
			t.Logf("outcome=%s reason=%s identity=%s review=%t unchanged=%t HTTP=%v AI=%d event=%v",
				result.Outcome, dto.ReasonCode, identity, review, unchanged, calls, aiCalls.Load(), finished)
			bridgeReason := tt.reason
			if tt.outcome == "unchanged" || tt.outcome == "unresolved" {
				bridgeReason = ""
				if !strings.Contains(logs.String(), `"outcome":"no_write"`) || strings.Contains(logs.String(), `"level":"ERROR"`) {
					t.Error("expected a neutral correction log")
				}
			}
			if !strings.Contains(logs.String(), `"outcome":"`+tt.outcome+`","reason_code":"`+tt.reason+`"`) {
				t.Errorf("completion log lacks outcome %q and reason %q", tt.outcome, tt.reason)
			}
			if result.Outcome != tt.outcome || dto.ReasonCode != bridgeReason ||
				!reflect.DeepEqual(finished, []any{"Пошук у TMDB", "individual_fix", tt.outcome, bridgeReason}) {
				t.Errorf("result=%+v finished=%v", result, finished)
			}
			if len(calls) != tt.requests || aiCalls.Load() != 0 ||
				!reflect.DeepEqual(lifecycle, []string{"scan-started", "scan-finished"}) || a.isScanning {
				t.Errorf("HTTP=%v AI=%d lifecycle=%v busy=%t", calls, aiCalls.Load(), lifecycle, a.isScanning)
			}
			if strings.Contains(string(wire), "fixture-secret") || strings.Contains(string(wire), "malformed payload") {
				t.Error("technical detail leaked into the DTO")
			}
			if tt.outcome == "confirmed" {
				if after == nil || after.TmdbID != 157547 || after.MediaType != "movie" || after.NeedsReview || after.RecognitionSource != recognitionSource {
					t.Errorf("unexpected committed record: %+v", after)
				}
			} else if !closed && !reflect.DeepEqual(after, want) {
				t.Errorf("unexpected persistence: got %+v, want %+v", after, want)
			}
		})
	}
}
