package tmdb

import (
	"net/http"
	"strings"
	"testing"

	ptn "github.com/razsteinmetz/go-ptn"
)

func TestProductionReleaseParsing(t *testing.T) {
	raw, err := ptn.Parse("Lovelace.(2013).BDRip-AVC.andre90.mkv")
	if err != nil || raw == nil || raw.IsMovie {
		t.Fatalf("expected reproduction of go-ptn release/episode confusion: %+v %v", raw, err)
	}
	for _, tt := range []struct {
		file, title string
		kind        MediaType
		year        int
	}{
		{"Lovelace.(2013).BDRip-AVC.andre90.mkv", "Lovelace", MediaTypeMovie, 2013},
		{"Prakticheskaya.magiya.1998.BDRip.TRIPLE.mkv", "Prakticheskaya magiya", MediaTypeMovie, 1998},
		{"Prakticheskaya.magiya.1998.TRIPLE.BDRip.XviD.AC3.-HQCLUB.avi", "Prakticheskaya magiya", MediaTypeMovie, 1998},
		{"Triple.2016.BDRip.mkv", "Triple", MediaTypeMovie, 2016},
		{"Series.S01.2020.WEBRip.mkv", "Series", MediaTypeTV, 2020},
		{"Series.S01E01.2020.WEBRip.mkv", "Series", MediaTypeTV, 2020},
		{"Series.2020.WEBRip.S01E01.mkv", "Series", MediaTypeTV, 2020},
	} {
		t.Run(tt.file, func(t *testing.T) {
			got := ParseFilename(tt.file)
			if got.CleanTitle != tt.title || got.Year != tt.year || got.MediaType != tt.kind {
				t.Fatalf("parsed=%+v", got)
			}
			for _, candidate := range generateTitleCandidates(got.CleanTitle, tt.file) {
				if strings.Contains(candidate, "andre90") || strings.Contains(candidate, "()") || (tt.title != "Triple" && strings.Contains(candidate, "TRIPLE")) {
					t.Fatalf("polluted candidate: %q", candidate)
				}
			}
		})
	}
	for _, title := range []string{"Lovelace - andre90", "Lovelace () - andre90"} {
		for _, candidate := range generateTitleCandidates(title, "Lovelace.(2013).BDRip-AVC.andre90.mkv") {
			if candidate != "Lovelace" {
				t.Fatalf("polluted parsed title: %q", candidate)
			}
		}
	}
	for _, title := range []string{"The Triple", "Triple Triple"} {
		if got := cleanReleaseTitle(title, strings.ReplaceAll(title, " ", ".")+".2016.BDRip.TRIPLE.mkv"); got != title {
			t.Fatalf("genuine title word removed: %q => %q", title, got)
		}
	}
}

func TestProviderMetadataCandidates(t *testing.T) {
	for _, tt := range []struct {
		filename string
		want     string
	}{
		{"Kak.ryba.v.vode.2026.AMZN.WEB-DLRip.AVC.mkv", "Kak ryba v vode"},
		{"Kak_ryba_v_vode_2026_amzn_WEB-DLRip_AVC.mkv", "Kak ryba v vode"},
		{"AMZN.2026.WEB-DLRip.AVC.mkv", "AMZN"},
		{"The.AMZN.Story.2026.AMZN.WEB-DLRip.AVC.mkv", "The AMZN Story"},
	} {
		t.Run(tt.filename, func(t *testing.T) {
			parsed := ParseFilename(tt.filename)
			got := generateTitleCandidates(parsed.CleanTitle, tt.filename)
			if len(got) != 1 || got[0] != tt.want {
				t.Fatalf("candidates=%q; want only %q", got, tt.want)
			}
		})
	}
	if got := trimTechnicalReleaseTail("The.AMZN.Story.mkv"); got != "The.AMZN.Story.mkv" {
		t.Fatalf("title without release evidence changed: %q", got)
	}
}

func TestStreamingTagsStrippedWithoutCorruptingRealTitles(t *testing.T) {
	cases := []struct {
		filename  string
		wantTitle string
		wantYear  int
		wantType  MediaType
	}{
		{"Dom.Sevidzhej.S01.AMZN.WEB-DLRip.mkv", "Dom Sevidzhej", 0, MediaTypeTV},
		{"Dom.Sevidzhej.AMZN.WEB-DLRip.AVC.mkv", "Dom Sevidzhej", 0, MediaTypeMovie},
		{"Dom.Sevidzhej.AMZN.AVC.mkv", "Dom Sevidzhej", 0, MediaTypeMovie},
		{"Dom.Sevidzhej.2O26.AMZN.WEB-DLRip.mkv", "Dom Sevidzhej", 2026, MediaTypeMovie},
		{"Dom.Sevidzhej.AMZN.2026.WEB-DLRip.mkv", "Dom Sevidzhej", 2026, MediaTypeMovie},
		{"Dom.Sevidzhej.PCOK.1080p.mkv", "Dom Sevidzhej", 0, MediaTypeMovie},
		{"Dom.Sevidzhej.PMTP.x264.mkv", "Dom Sevidzhej", 0, MediaTypeMovie},
		{"Dom.Sevidzhej.MA.WEB-DL.mkv", "Dom Sevidzhej", 0, MediaTypeMovie},
		{"AMZN.WEB-DLRip.mkv", "AMZN", 0, MediaTypeMovie},
		{"The.AMZN.Story.WEB-DLRip.mkv", "The AMZN Story", 0, MediaTypeMovie},
		{"AMZN.mkv", "AMZN", 0, MediaTypeMovie},
	}
	for _, tc := range cases {
		t.Run(tc.filename, func(t *testing.T) {
			parsed := ParseFilename(tc.filename)
			if parsed.CleanTitle != tc.wantTitle || parsed.Year != tc.wantYear || parsed.MediaType != tc.wantType {
				t.Fatalf("ParseFilename(%q) = (%q, %d, %s), want (%q, %d, %s)",
					tc.filename, parsed.CleanTitle, parsed.Year, parsed.MediaType, tc.wantTitle, tc.wantYear, tc.wantType)
			}
		})
	}

	if got := CleanRecoveryTitle("Dom Sevidzhej AMZN WEB-DLRip"); got != "Dom Sevidzhej" {
		t.Fatalf("CleanRecoveryTitle = %q, want %q", got, "Dom Sevidzhej")
	}
	if got := CleanRecoveryTitle("AMZN"); got != "AMZN" {
		t.Fatalf("CleanRecoveryTitle(%q) = %q, want %q", "AMZN", got, "AMZN")
	}
	if got := CleanRecoveryTitle("The AMZN Story"); got != "The AMZN Story" {
		t.Fatalf("CleanRecoveryTitle(%q) = %q, want %q", "The AMZN Story", got, "The AMZN Story")
	}

	// Ensure Dom.Sevidzhej.S01.AMZN.WEB-DLRip.mkv never queries TMDB with "AMZN" or "АМЗН".
	var queries []string
	c, _ := r2Fixture(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/3/search/") {
			q := r.URL.Query().Get("query")
			queries = append(queries, q)
			if strings.Contains(strings.ToUpper(q), "AMZN") || strings.Contains(strings.ToUpper(q), "АМЗН") {
				t.Errorf("streaming tag leaked into TMDB query: %q", q)
			}
		}
		return r2Response(200, r2Empty)
	})
	_, err := c.FetchFromFilename(t.Context(), "Dom.Sevidzhej.S01.AMZN.WEB-DLRip.mkv")
	if err != nil {
		t.Fatalf("FetchFromFilename error: %v", err)
	}
	if len(queries) == 0 {
		t.Fatal("expected at least one TMDB search query")
	}
}

func TestWeakSingleEpisodeTVFallbackAndMovieNumberGuard(t *testing.T) {
	t.Run("single_episode_in_meaningful_folder_resolves_tv_with_review", func(t *testing.T) {
		var sawTVParentSearch bool
		c, _ := r2Fixture(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/3/search/movie":
				return r2Response(200, r2Empty)
			case "/3/search/tv":
				if r.URL.Query().Get("query") == "Скарпетта" {
					sawTVParentSearch = true
					return r2Response(200, `{"results":[{"id":777,"name":"Скарпетта","original_name":"Scarpetta","first_air_date":"2026-03-01"}]}`)
				}
				return r2Response(200, r2Empty)
			case "/3/tv/777":
				return r2Response(200, `{"id":777,"name":"Скарпетта","original_name":"Scarpetta","original_language":"en","first_air_date":"2026-03-01","overview":"Детективний серіал про судову експертизу.","genres":[],"credits":{"cast":[]}}`)
			case "/3/tv/777/credits":
				return r2Response(200, `{"id":777,"cast":[]}`)
			default:
				t.Errorf("unexpected endpoint %s", r.URL.Path)
				return r2Response(404, `{}`)
			}
		})
		info, err := c.FetchFromFilename(t.Context(), "D:/Media/Скарпетта/Скарпетта 8.WEB-DLRip.mkv")
		if err != nil {
			t.Fatalf("FetchFromFilename error: %v", err)
		}
		if !sawTVParentSearch {
			t.Fatal("expected typed /3/search/tv query for parent folder")
		}
		if info == nil || info.TMDBID != 777 || info.MediaType != MediaTypeTV || !info.NeedsReview || info.ReviewReason != "weak_episode_number" {
			t.Fatalf("got %+v, want TV:777 with NeedsReview=true and ReviewReason=weak_episode_number", info)
		}
	})

	t.Run("movie_with_year_and_number_does_not_trigger_weak_episode_tv_fallback", func(t *testing.T) {
		var tvParentQueries int
		c, _ := r2Fixture(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/3/search/tv" && r.URL.Query().Get("query") == "Superkopy" {
				tvParentQueries++
			}
			return r2Response(200, r2Empty)
		})
		info, err := c.FetchFromFilename(t.Context(), "D:/Media/Superkopy/Superkopy.80.2026.WEB-DLRip.mkv")
		if err != nil {
			t.Fatalf("FetchFromFilename error: %v", err)
		}
		if info != nil {
			t.Fatalf("expected nil info, got %+v", info)
		}
		if tvParentQueries != 0 {
			t.Fatalf("movie with release year triggered weak episode TV fallback (%d queries)", tvParentQueries)
		}
	})

	t.Run("file_without_release_markers_does_not_trigger_weak_episode_tv_fallback", func(t *testing.T) {
		var tvParentQueries int
		c, _ := r2Fixture(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/3/search/tv" && r.URL.Query().Get("query") == "Скарпетта" {
				tvParentQueries++
			}
			return r2Response(200, r2Empty)
		})
		info, err := c.FetchFromFilename(t.Context(), "D:/Media/Скарпетта/Скарпетта 8.mkv")
		if err != nil {
			t.Fatalf("FetchFromFilename error: %v", err)
		}
		if info != nil || tvParentQueries != 0 {
			t.Fatalf("file without release markers should not trigger weak episode TV fallback: info=%+v tvParentQueries=%d", info, tvParentQueries)
		}
	})
}
