package tmdb

import (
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
