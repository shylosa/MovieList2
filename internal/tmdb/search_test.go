package tmdb

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/time/rate"
)

func TestManualCandidateUsesPopularityToResolveExactTitleCollision(t *testing.T) {
	norm := normalizeForCompare("Enemy")
	correct, _, ok := manualCandidateScore(tmdbSearchResult{
		ID: 181886, Title: "Enemy", OriginalTitle: "Enemy", ReleaseDate: "2014-03-14", MediaType: "movie", Popularity: 25,
	}, norm, 2013, MediaTypeMovie)
	if !ok {
		t.Fatal("exact original title was not accepted")
	}
	wrong, _, ok := manualCandidateScore(tmdbSearchResult{
		ID: 103663, Title: "Enemy", OriginalTitle: "Shatru", ReleaseDate: "2013-08-23", MediaType: "movie", Popularity: 2,
	}, norm, 2013, MediaTypeMovie)
	if !ok || correct <= wrong {
		t.Fatalf("authoritative title chose localized collision: correct=%d wrong=%d", correct, wrong)
	}
}

func TestSearchExactTitleStrictTVSkipsMovieEndpoint(t *testing.T) {
	movieCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/search/movie"):
			movieCalled = true
			w.Write([]byte(`{"results":[]}`))
		case strings.HasSuffix(r.URL.Path, "/search/tv"):
			w.Write([]byte(`{"results":[{"id":62476,"name":"The Bureau","original_name":"Le Bureau des légendes","first_air_date":"2015-04-27","popularity":35}]}`))
		case strings.HasSuffix(r.URL.Path, "/tv/62476"):
			w.Write([]byte(`{"id":62476,"name":"The Bureau","original_name":"Le Bureau des légendes","first_air_date":"2015-04-27"}`))
		case strings.Contains(r.URL.Path, "/movie/802663"):
			w.Write([]byte(`{"id":802663,"title":"The Bureau","original_title":"The Bureau","release_date":"2020-01-01"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1), postersDir: t.TempDir()}
	info, err := c.SearchExactTitle(context.Background(), "The Bureau", 2015, MediaTypeTV, true, "Bureau.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if movieCalled || info == nil || info.TMDBID != 62476 || info.MediaType != MediaTypeTV {
		t.Fatalf("movieCalled=%v info=%+v", movieCalled, info)
	}
}

func TestSetMediaRootUpdatesFolderFallbackContext(t *testing.T) {
	c := &Client{mediaRoot: "old"}
	c.SetMediaRoot("new")
	if got := c.mediaRootPath(); got != "new" {
		t.Fatalf("media root = %q; want new", got)
	}
}

func TestSearchCandidatesAutoTypedRankedAndLimited(t *testing.T) {
	var detailsCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/search/movie"):
			w.Write([]byte(`{"results":[{"id":802663,"title":"The Bureau","original_title":"The Bureau","release_date":"2015-01-01","popularity":1},{"id":802663,"title":"The Bureau","release_date":"2015-01-01"},{"id":3,"title":"Bureau 3"},{"id":4,"title":"Bureau 4"},{"id":5,"title":"Bureau 5"}]}`))
		case strings.HasSuffix(r.URL.Path, "/search/tv"):
			w.Write([]byte(`{"results":[{"id":62476,"name":"The Bureau","original_name":"Le Bureau des légendes","first_air_date":"2015-04-27","popularity":35},{"id":6,"name":"Bureau 6"}]}`))
		default:
			detailsCalls++
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1)}
	got, err := c.SearchCandidates(context.Background(), "The Bureau", 2015, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || got[0].TMDBID != 62476 || got[0].MediaType != MediaTypeTV {
		t.Fatalf("candidates=%+v", got)
	}
	if detailsCalls != 0 {
		t.Fatalf("preview made %d details calls", detailsCalls)
	}
	seen := map[string]bool{}
	for _, item := range got {
		key := fmt.Sprintf("%s:%d", item.MediaType, item.TMDBID)
		if seen[key] {
			t.Fatalf("duplicate %s", key)
		}
		seen[key] = true
	}
}

func TestSearchCandidatesRetriesTransliteratedFilenameWhenDirectSearchIsEmpty(t *testing.T) {
	const transliterated = "Ебигейл"
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		query := r.URL.Query().Get("query")
		queries = append(queries, r.URL.Query().Get("language")+":"+query)
		if query == transliterated && strings.HasSuffix(r.URL.Path, "/search/movie") {
			w.Write([]byte(`{"results":[{"id":1111873,"title":"Ебіґейл","original_title":"Abigail","release_date":"2024-04-18","popularity":50}]}`))
			return
		}
		w.Write([]byte(`{"results":[]}`))
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1)}
	got, err := c.SearchCandidates(context.Background(), "Ebigejl", 2024, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].TMDBID != 1111873 || got[0].Exact {
		t.Fatalf("candidates=%+v queries=%v", got, queries)
	}
	want := []string{
		"en-US:Ebigejl", "en-US:Ebigejl",
		"uk-UA:" + transliterated, "uk-UA:" + transliterated,
		"ru-RU:" + transliterated, "ru-RU:" + transliterated,
		"en-US:" + transliterated, "en-US:" + transliterated,
	}
	if !slices.Equal(queries, want) {
		t.Fatalf("queries=%v; want %v", queries, want)
	}
}

func TestLatinToCyrillicSuffixCorrections(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"Zhertva obstoyatelstv", "Жертва обстоятельств"},
		{"Dokazatelstvo", "Доказательство"},
		{"Uchitelskiy", "Учительский"},
		{"Vrag", "Враг"},
	}
	for _, tt := range tests {
		got := latinToCyrillic(tt.input)
		if got != tt.expected {
			t.Errorf("latinToCyrillic(%q) = %q; want %q", tt.input, got, tt.expected)
		}
	}
}

func TestSearchCandidatesTransliteratedFallsBackToRussianWhenUkrainianIsEmpty(t *testing.T) {
	languages := make([]string, 0, 6)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		lang := r.URL.Query().Get("language")
		languages = append(languages, lang)
		if lang == "ru-RU" && strings.HasSuffix(r.URL.Path, "/search/movie") {
			w.Write([]byte(`{"results":[{"id":1284186,"title":"Жертва обстоятельств","original_title":"Sacrifice","release_date":"2026-04-09","popularity":10}]}`))
			return
		}
		w.Write([]byte(`{"results":[]}`))
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1)}
	got, err := c.SearchCandidates(context.Background(), "Zhertva obstoyatelstv", 2025, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].TMDBID != 1284186 {
		t.Fatalf("expected candidate 1284186, got=%+v", got)
	}
	hasRu := false
	for _, lang := range languages {
		if lang == "ru-RU" {
			hasRu = true
			break
		}
	}
	if !hasRu {
		t.Fatalf("expected ru-RU fallback in languages, got: %v", languages)
	}
}

func TestSearchCandidatesProductionTransliterations(t *testing.T) {
	tests := []struct {
		title string
		year  int
		id    int
		cyr   string
		name  string
	}{
		{"Tretyi lishnyi", 2012, 72105, "Третий лишний", "Ted"},
		{"Dorozhnoe prikljuchenie", 2000, 9285, "Дорожное приключение", "Road Trip"},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("query") == tt.cyr && strings.HasSuffix(r.URL.Path, "/search/movie") {
					fmt.Fprintf(w, `{"results":[{"id":%d,"title":%q,"original_title":%q,"release_date":%q}]}`, tt.id, tt.cyr, tt.name, fmt.Sprintf("%d-01-01", tt.year))
					return
				}
				w.Write([]byte(`{"results":[]}`))
			}))
			defer server.Close()
			c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1)}
			got, err := c.SearchCandidates(context.Background(), tt.title, tt.year, "auto")
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].TMDBID != tt.id || !got[0].Exact {
				t.Fatalf("candidates=%+v", got)
			}
		})
	}
}

func TestGenerateTitleCandidatesContextualPartOne(t *testing.T) {
	got := generateTitleCandidates("Dorozhnoe prikljuchenie 1", "Dorozhnoe.prikljuchenie.1.2000.XviD.HDTVRip.avi")
	found := false
	for _, candidate := range got {
		if candidate == "Dorozhnoe prikljuchenie" {
			found = true
		}
		if strings.Contains(strings.ToLower(candidate), "xvid") {
			t.Fatalf("release noise leaked: %v", got)
		}
	}
	if !found {
		t.Fatalf("missing contextual no-part candidate: %v", got)
	}
	for _, fixture := range []string{"Formula.1.2025.mkv", "District.9.2009.mkv", "1917.2019.mkv"} {
		parsed := ParseFilename(fixture)
		if parsed.CleanTitle == "" || (fixture != "1917.2019.mkv" && !strings.Contains(parsed.CleanTitle, strings.Fields(strings.ReplaceAll(fixture, ".", " "))[1])) {
			t.Fatalf("numeric title damaged: %s => %+v", fixture, parsed)
		}
	}
}

func TestGenerateTitleCandidatesRemovesProductionReleaseGroups(t *testing.T) {
	tests := []struct {
		parsed   string
		filename string
		want     string
		noise    []string
	}{
		{
			parsed:   "Tretyi lishnyi",
			filename: "Tretyi_lishnyi_2012_BDRip_AVO_[TC]_by_Dalemake.avi",
			want:     "Tretyi lishnyi",
			noise:    []string{"bdrip", "avo", "tc", "by", "dalemake"},
		},
		{
			parsed:   "Obrazcovyj Samec",
			filename: "Obrazcovyj.Samec.2001.RUS.BDRip.XviD.AC3.-HELLYWOOD.avi",
			want:     "Obrazcovyj Samec",
			noise:    []string{"rus", "bdrip", "xvid", "ac3", "hellywood"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			candidates := generateTitleCandidates(tt.parsed, tt.filename)
			if len(candidates) == 0 || candidates[0] != tt.want {
				t.Fatalf("candidates=%v want first=%q", candidates, tt.want)
			}
			for _, candidate := range candidates {
				lower := strings.ToLower(candidate)
				for _, noise := range tt.noise {
					if strings.Contains(lower, noise) {
						t.Fatalf("release noise %q leaked into %q; candidates=%v", noise, candidate, candidates)
					}
				}
			}
		})
	}
}

func TestGenerateTitleCandidatesPreservesTitleByAndHyphenSuffix(t *testing.T) {
	for _, fixture := range []struct{ parsed, filename, forbidden string }{
		{"Stand by Me", "Stand.by.Me.1986.mkv", "Stand"},
		{"Written By", "Written.By.2016.mkv", "Written"},
		{"Spider-Man", "Spider-Man.2002.mkv", "Spider"},
	} {
		candidates := generateTitleCandidates(fixture.parsed, fixture.filename)
		if len(candidates) == 0 || candidates[0] != fixture.parsed {
			t.Fatalf("%s => %v", fixture.filename, candidates)
		}
		for _, candidate := range candidates {
			if candidate == fixture.forbidden {
				t.Fatalf("title suffix was treated as release group: %s => %v", fixture.filename, candidates)
			}
		}
	}
}

func TestPipelineLatinResolvesProductionTransliterationsWithoutAI(t *testing.T) {
	tests := []struct {
		filename, query, title string
		id, year               int
	}{
		{"Tretyi_lishnyi_2012_BDRip_AVO_[TC]_by_Dalemake.avi", "Третий лишний", "Третий лишний", 72105, 2012},
		{"Dorozhnoe.prikljuchenie.1.2000.XviD.HDTVRip.avi", "Дорожное приключение", "Дорожное приключение", 9285, 2000},
	}
	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/search/movie") {
					if r.URL.Query().Get("query") == tt.query {
						fmt.Fprintf(w, `{"results":[{"id":%d,"title":%q,"original_title":"Original","release_date":"%s-01-01","original_language":"en","popularity":20}]}`, tt.id, tt.title, r.URL.Query().Get("year"))
						return
					}
					w.Write([]byte(`{"results":[]}`))
					return
				}
				if strings.Contains(r.URL.Path, fmt.Sprintf("/movie/%d", tt.id)) {
					fmt.Fprintf(w, `{"id":%d,"title":%q,"original_title":"Original","release_date":"%d-01-01","overview":"Український опис історії.","genres":[],"credits":{"cast":[]}}`, tt.id, tt.title, tt.year)
					return
				}
				http.NotFound(w, r)
			}))
			defer server.Close()
			c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1), postersDir: t.TempDir()}
			parsed := ParseFilename(tt.filename)
			info, err := c.FetchFromParsed(context.Background(), parsed, tt.filename)
			if err != nil {
				t.Fatal(err)
			}
			if info == nil || info.TMDBID != tt.id {
				t.Fatalf("info=%+v", info)
			}
		})
	}
}

func TestManualCandidateYearIsTieBreakerNotRejection(t *testing.T) {
	score, year, ok := manualCandidateScore(tmdbSearchResult{
		ID: 1, Title: "Daniel's Gotta Die", OriginalTitle: "Daniel's Gotta Die", ReleaseDate: "2025-01-01", MediaType: "movie",
	}, normalizeForCompare("Daniel's Gotta Die"), 2022, MediaTypeMovie)
	if !ok || score <= 0 || year != 2025 {
		t.Fatalf("exact manual title rejected by year: score=%d year=%d ok=%v", score, year, ok)
	}
}

func TestManualCandidateAcceptsLocalizedEnglishTitle(t *testing.T) {
	_, _, ok := manualCandidateScore(tmdbSearchResult{
		ID: 89844, Name: "The Bureau", OriginalName: "Le Bureau des légendes", FirstAirDate: "2015-04-27", MediaType: "tv",
	}, normalizeForCompare("The Bureau"), 2015, MediaTypeTV)
	if !ok {
		t.Fatal("exact validated English search title was rejected")
	}
}

func TestManualCandidateAutoPrefersPopularSeriesForTheBureau(t *testing.T) {
	norm := normalizeForCompare("The Bureau")
	movieScore, _, _ := manualCandidateScore(tmdbSearchResult{
		ID: 1, Title: "The Bureau", OriginalTitle: "The Bureau", ReleaseDate: "2015-01-01", MediaType: "movie", Popularity: 1,
	}, norm, 2015, MediaTypeMovie)
	seriesScore, _, _ := manualCandidateScore(tmdbSearchResult{
		ID: 62476, Name: "The Bureau", OriginalName: "Le Bureau des légendes", FirstAirDate: "2015-04-27", MediaType: "tv", Popularity: 35,
	}, norm, 2015, MediaTypeMovie)
	if seriesScore <= movieScore {
		t.Fatalf("Auto would prefer obscure movie: movie=%d series=%d", movieScore, seriesScore)
	}
}

func TestSearchExactTitleUsesReleaseFolderToDisambiguateTheBureau(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/search/movie"):
			w.Write([]byte(`{"results":[{"id":802663,"title":"The Bureau","original_title":"The Bureau","release_date":"2020-01-01","popularity":999}]}`))
		case strings.HasSuffix(r.URL.Path, "/search/tv"):
			w.Write([]byte(`{"results":[{"id":62476,"name":"The Bureau","original_name":"Le Bureau des légendes","first_air_date":"2015-04-27","popularity":1}]}`))
		case strings.HasSuffix(r.URL.Path, "/tv/62476"):
			w.Write([]byte(`{"id":62476,"name":"The Bureau","original_name":"Le Bureau des légendes","first_air_date":"2015-04-27"}`))
		case strings.Contains(r.URL.Path, "/movie/802663"):
			w.Write([]byte(`{"id":802663,"title":"The Bureau","original_title":"The Bureau","release_date":"2020-01-01"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1), postersDir: t.TempDir()}
	filename := filepath.Join("Bjuro legend.HDTVRip.GeneralFilm", "Bjuro legend.08.HDTVRip.GeneralFilm.avi")
	info, err := c.SearchExactTitle(context.Background(), "The Bureau", 0, MediaTypeMovie, false, filename)
	if err != nil {
		t.Fatal(err)
	}
	if info == nil || info.TMDBID != 62476 || info.MediaType != MediaTypeTV {
		movieContext := exactFilenameContextScore(filename, tmdbSearchResult{Title: "The Bureau", OriginalTitle: "The Bureau"})
		tvContext := exactFilenameContextScore(filename, tmdbSearchResult{Name: "The Bureau", OriginalName: "Le Bureau des légendes"})
		t.Fatalf("release context selected %+v; want TV 62476 (movie_context=%d tv_context=%d similarity=%.3f)", info, movieContext, tvContext, TitleSimilarity("Bjuro legend", "Le Bureau des légendes"))
	}
}

func TestPopularityTieBreakIsBounded(t *testing.T) {
	if got := popularityTieBreak(999); got != 100 {
		t.Fatalf("popularity tie-break=%d", got)
	}
}

func TestSearchExactTitleUsesTypedEndpointsAndVerifiedDetails(t *testing.T) {
	var movieSearch, tvSearch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/search/movie"):
			movieSearch = true
			w.Write([]byte(`{"results":[{"id":103663,"title":"Enemy","original_title":"Shatru","release_date":"2013-08-23","popularity":2},{"id":181886,"title":"Enemy","original_title":"Enemy","release_date":"2014-03-14","popularity":25}]}`))
		case strings.HasSuffix(r.URL.Path, "/search/tv"):
			tvSearch = true
			w.Write([]byte(`{"results":[]}`))
		case strings.HasSuffix(r.URL.Path, "/movie/181886"):
			w.Write([]byte(`{"id":181886,"title":"Enemy","original_title":"Enemy","release_date":"2014-03-14"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1), postersDir: t.TempDir()}
	info, err := c.SearchExactTitle(context.Background(), "Enemy", 2013, MediaTypeMovie, false, "Enemy.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if info == nil || info.TMDBID != 181886 {
		t.Fatalf("resolved info = %+v; want verified TMDB 181886", info)
	}
	if !movieSearch || !tvSearch {
		t.Fatalf("typed endpoints used: movie=%v tv=%v", movieSearch, tvSearch)
	}
}

func TestSearchExactTitleDoesNotFallBackToFuzzyCandidate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/movie/1/alternative_titles":
			w.Write([]byte(`{"titles":[]}`))
			return
		case "/3/tv/1/alternative_titles":
			w.Write([]byte(`{"results":[]}`))
			return
		}
		w.Write([]byte(`{"results":[{"id":1,"title":"The Enemy Within","original_title":"The Enemy Within","release_date":"2013-01-01"}]}`))
	}))
	defer server.Close()
	c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1)}
	info, err := c.SearchExactTitle(context.Background(), "Enemy", 2013, MediaTypeMovie, false, "file.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if info != nil {
		t.Fatalf("fuzzy candidate was accepted: %+v", info)
	}
}

type searchRewriteTransport struct{ serverURL string }

func (t *searchRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base, _ := url.Parse(t.serverURL)
	clone := req.Clone(req.Context())
	clone.URL.Scheme = base.Scheme
	clone.URL.Host = base.Host
	return http.DefaultTransport.RoundTrip(clone)
}

func TestDownloadPosterPreservesFlattenedPathPrefix(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("poster"))
	}))
	defer server.Close()

	c := &Client{
		client:     server.Client(),
		postersDir: t.TempDir(),
	}

	path, err := c.DownloadPoster(context.Background(), server.URL, "12345_SeriesName/episode.mkv")
	if err != nil {
		t.Fatalf("DownloadPoster() error = %v", err)
	}

	got := filepath.Base(path)
	if !strings.HasPrefix(got, "12345_SeriesName_episode_mkv") {
		t.Fatalf("poster filename = %q, want flattened path prefix", got)
	}
}

func TestSearchManualCandidatesSlavicVariants(t *testing.T) {
	cases := []struct {
		name      string
		query     string
		year      int
		reverse   bool
		matchText string
		wantID    int
	}{
		{"reverse_dom_konca_vremjon_yo", "Dom konca vremjon", 2013, true, "Дом конца времён", 207686},
		{"reverse_dom_konca_vremjon_ye", "Dom konca vremjon", 2013, true, "Дом конца времен", 207686},
		{"reverse_bojcovskij_club", "Bojcovskij club", 1999, true, "Бойцовский клуб", 550},
		{"reverse_pojezd_je", "Pojezd v Pusan", 2016, true, "Поезд в Пусан", 396535},
		{"direct_dom_konca_vremjon_ye", "Dom konca vremjon", 2013, false, "Дом конца времен", 207686},
		{"direct_bojcovskij_club", "Bojcovskij club", 1999, false, "Бойцовский клуб", 550},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/search/multi") {
					t.Fatalf("forbidden /search/multi call: %s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/search/movie") && r.URL.Query().Get("query") == tc.matchText {
					fmt.Fprintf(w, `{"results":[{"id":%d,"title":%q,"original_title":"Original","release_date":"%d-01-01","vote_count":300}]}`, tc.wantID, tc.matchText, tc.year)
					return
				}
				_, _ = w.Write([]byte(`{"results":[]}`))
			}))
			defer server.Close()

			c := &Client{client: &http.Client{Transport: &searchRewriteTransport{serverURL: server.URL}}, rateLimiter: rate.NewLimiter(rate.Inf, 1)}
			var manual *ManualSearch
			if tc.reverse {
				manual = &ManualSearch{}
			}
			got, err := c.SearchManualCandidates(context.Background(), tc.query, tc.year, "auto", manual, tc.reverse)
			if err != nil {
				t.Fatalf("SearchManualCandidates error: %v", err)
			}
			if !slices.ContainsFunc(got, func(cand TMDBCandidate) bool {
				return cand.TMDBID == tc.wantID && cand.MediaType == MediaTypeMovie
			}) {
				t.Fatalf("expected movie %d (%q), got %+v", tc.wantID, tc.matchText, got)
			}
		})
	}
}
