package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/time/rate"
)

func TestGetCandidateDetailsShortFilmAndFreshReads(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if strings.Contains(r.URL.RawQuery, "append_to_response") {
			t.Error("candidate details requested appended data")
		}
		if r.URL.Query().Get("language") != "uk-UA" {
			t.Error("candidate details must use a single uk-UA request")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"id":385938,"title":"Oculus %d","original_title":"Oculus","release_date":"2013-01-18","runtime":14,"vote_average":4.2,"vote_count":%d,"poster_path":"/oculus.jpg","genres":[{"name":"Horror"}],"overview":"Short."}`, n, n)))
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &candidateDetailsTransport{server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1)}
	first, err := c.GetCandidateDetails(context.Background(), MediaTypeMovie, 385938)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.GetCandidateDetails(context.Background(), MediaTypeMovie, 385938)
	if err != nil {
		t.Fatal(err)
	}
	if !first.ShortFilm || first.Runtime != 14 || first.VoteCount != 1 || second.TMDBID != first.TMDBID {
		t.Fatalf("details: first=%+v second=%+v", first, second)
	}
	// R7: кешу preview немає — повторне відкриття отримує актуальну відповідь TMDB.
	if second.Title == first.Title || second.VoteCount != 2 {
		t.Fatalf("second preview was not fresh: first=%+v second=%+v", first, second)
	}
	if calls.Load() != 2 {
		t.Fatalf("requests=%d, want 2 (one per preview open)", calls.Load())
	}
}

func TestPreferredLocalizedTextPriorities(t *testing.T) {
	var info MovieInfo
	titles := map[string]string{"uk-UA": "Суперкопы 80", "en-US": "Super Troopers 80", "ru-RU": "Суперкопы 80"}
	plots := map[string]string{"uk-UA": "Russian plot with ы", "en-US": "English plot", "ru-RU": "Російський опис"}
	selectCatalogLocalization(&info, titles, plots, "", "", "en", false)
	if info.TitleUA != "Super Troopers 80" || info.TitleSource != SourceENLocale ||
		info.Plot != "Російський опис" || info.PlotSource != SourceRULocale {
		t.Fatalf("unexpected fallback metadata: %+v", info)
	}
	titles["uk-UA"] = "Українська назва"
	selectCatalogLocalization(&info, titles, plots, "", "", "en", false)
	if info.TitleUA != "Українська назва" || info.TitleSource != SourceUKLocale {
		t.Fatalf("unexpected Ukrainian metadata: %+v", info)
	}
}

// R8: singleflight видалено — 20 одночасних читачів виконують 20 незалежних
// waterfall-запитів (раніше об'єднувалися в 1), кожен отримує правильну identity.
func TestGetDetailsConcurrentReadersIndependentRequests(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":42,"title":"Українська назва","original_title":"English Title","release_date":"2024-01-01","overview":"Український опис","genres":[],"credits":{"cast":[]}}`))
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &candidateDetailsTransport{server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 20)}
	const readers = 20
	var wg sync.WaitGroup
	errs := make(chan error, readers)
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := c.GetDetails(context.Background(), MediaTypeMovie, 42, "")
			if err == nil && (info == nil || info.TMDBID != 42) {
				err = fmt.Errorf("unexpected details: %+v", info)
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := calls.Load(); got != readers {
		t.Fatalf("independent waterfall requests=%d, want %d (one per reader, no singleflight)", got, readers)
	}
}

// R8: без singleflight другий читач робить власний HTTP-запит; скасування його
// власного context перериває лише його запит — перший завершується успішно.
func TestGetDetailsWaitingReaderHonorsCancellation(t *testing.T) {
	started := make(chan struct{})
	var once sync.Once
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":43,"title":"Українська назва","original_title":"English","release_date":"2024-01-01","overview":"Український опис","genres":[],"credits":{"cast":[]}}`))
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &candidateDetailsTransport{server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 2)}
	firstDone := make(chan error, 1)
	go func() {
		_, err := c.GetDetails(context.Background(), MediaTypeMovie, 43, "")
		firstDone <- err
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	secondDone := make(chan error, 1)
	go func() {
		_, err := c.GetDetails(ctx, MediaTypeMovie, 43, "")
		secondDone <- err
	}()
	cancel()
	if err := <-secondDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting reader error=%v, want context.Canceled", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
}

type candidateDetailsTransport struct{ serverURL string }

func (t *candidateDetailsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base, _ := url.Parse(t.serverURL)
	clone := req.Clone(req.Context())
	clone.URL.Scheme, clone.URL.Host = base.Scheme, base.Host
	return http.DefaultTransport.RoundTrip(clone)
}
