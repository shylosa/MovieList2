package tmdb

import (
	"fmt"
	"net/http"
	"testing"
)

func TestRomanArabicSequelNumeralEquivalence(t *testing.T) {
	exactPairs := [][2]string{
		{"Rocky 2", "Rocky II"},
		{"Star Wars 3", "Star Wars III"},
		{"Fast 10", "Fast X"},
		{"Saw 10", "Saw X"},
		{"Зоряні війни 3: Помста ситхів", "Зоряні війни: Епізод III — Помста ситхів"},
	}
	for _, pair := range exactPairs {
		proof := matchTitle(pair[0], pair[1])
		if proof.class != titleExact {
			t.Errorf("matchTitle(%q, %q) = %+v; want titleExact", pair[0], pair[1], proof)
		}
		if sim := TitleSimilarity(pair[0], pair[1]); sim < 0.99 {
			t.Errorf("TitleSimilarity(%q, %q) = %v; want >= 0.99", pair[0], pair[1], sim)
		}
	}

	// Standalone "I" and leading single-letter Roman tokens must never be altered.
	preserved := []struct {
		input string
		want  string
	}{
		{"I, Robot", "i robot"},
		{"I Am Legend", "i am legend"},
		{"I, Tonya", "i tonya"},
		{"X", "x"},
		{"V", "v"},
		{"X-Men", "x men"},
		{"V for Vendetta", "v for vendetta"},
	}
	for _, tc := range preserved {
		got := canonicalizeSequelNumerals(normalizeForCompare(tc.input))
		if got != tc.want {
			t.Errorf("canonicalizeSequelNumerals(normalizeForCompare(%q)) = %q; want %q", tc.input, got, tc.want)
		}
	}
	if proof := matchTitle("I, Robot", "1, Robot"); proof.class >= titleStrong {
		t.Errorf("I, Robot falsely matched 1, Robot: %+v", proof)
	}
	if proof := matchTitle("X", "10"); proof.class != titleNone {
		t.Errorf("X falsely matched 10: %+v", proof)
	}
	if proof := matchTitle("V", "5"); proof.class != titleNone {
		t.Errorf("V falsely matched 5: %+v", proof)
	}
	if proof := matchTitle("X-Men", "10 Men"); proof.class >= titleStrong {
		t.Errorf("X-Men falsely matched 10 Men: %+v", proof)
	}
}

func TestFranchiseGlueAndSubtitledSequelTolerance(t *testing.T) {
	gluePairs := [][2]string{
		{"Сумерки. Новолуние", "Сумерки. Сага. Новолуние"},
		{"Сумерки. Затмение", "Сумерки. Сага. Затмение"},
		{"Зоряні війни 3: Помста ситхів", "Зоряні війни: Епізод III — Помста ситхів"},
		{"John Wick 3", "John Wick: Chapter 3"},
		{"Dune 2", "Dune: Part 2"},
	}
	for _, pair := range gluePairs {
		proof := matchTitle(pair[0], pair[1])
		if proof.class != titleExact || proof.match != "franchise_glue_exact" {
			t.Errorf("matchTitle(%q, %q) = %+v; want titleExact/franchise_glue_exact", pair[0], pair[1], proof)
		}
		if sim := TitleSimilarity(pair[0], pair[1]); sim < 0.99 {
			t.Errorf("TitleSimilarity(%q, %q) = %v; want >= 0.99", pair[0], pair[1], sim)
		}
	}

	subtitledSequelPairs := [][2]string{
		{"Аватар-2 Путь воды", "Аватар: Путь воды"},
		{"Avatar 2 The Way of Water", "Avatar: The Way of Water"},
		{"Аватар II Путь воды", "Аватар: Путь воды"},
	}
	for _, pair := range subtitledSequelPairs {
		proof := matchTitle(pair[0], pair[1])
		if proof.class != titleExact || proof.match != "subtitled_sequel_exact" {
			t.Errorf("matchTitle(%q, %q) = %+v; want titleExact/subtitled_sequel_exact", pair[0], pair[1], proof)
		}
		if sim := TitleSimilarity(pair[0], pair[1]); sim < 0.98 {
			t.Errorf("TitleSimilarity(%q, %q) = %v; want >= 0.98", pair[0], pair[1], sim)
		}
	}
}

func TestBareSequelAntiRegressionGuardrails(t *testing.T) {
	forbiddenPairs := [][2]string{
		{"Терминатор 2", "Терминатор"},
		{"Шрек 2", "Шрек"},
		{"Дюна 2", "Дюна"},
		{"Джон Уик 3", "Джон Уик 2"},
		{"Rocky II", "Rocky 3"},
		{"Rocky II", "Rocky"},
		{"Shrek 2", "Shrek"},
		{"Пираты Карибского моря 2", "Пираты Карибского моря"},
		{"Аватар-2 Путь воды", "Аватар-3 Путь воды"},
		{"Сумерки", "Сумерки. Сага"},
		{"Дюна", "Дюна: Часть 2"},
	}
	for _, pair := range forbiddenPairs {
		proof := matchTitle(pair[0], pair[1])
		if proof.class >= titleStrong {
			t.Errorf("anti-regression violation: matchTitle(%q, %q) = %+v; want < titleStrong",
				pair[0], pair[1], proof)
		}
	}
}

func TestSequelGlueAndRomanRecognitionE2E(t *testing.T) {
	positiveCases := []struct {
		filename      string
		tmdbID        int
		year          int
		displayTitle  string
		originalTitle string
	}{
		{
			filename:      "Аватар-2 Путь воды (2022).mkv",
			tmdbID:        76600,
			year:          2022,
			displayTitle:  "Аватар: Путь воды",
			originalTitle: "Avatar: The Way of Water",
		},
		{
			filename:      "Сумерки. Новолуние (2009).mkv",
			tmdbID:        18239,
			year:          2009,
			displayTitle:  "Сумерки. Сага. Новолуние",
			originalTitle: "The Twilight Saga: New Moon",
		},
		{
			filename:      "Сумерки. Затмение (2010).mkv",
			tmdbID:        24021,
			year:          2010,
			displayTitle:  "Сумерки. Сага. Затмение",
			originalTitle: "The Twilight Saga: Eclipse",
		},
		{
			filename:      "Rocky 2 (1979).mkv",
			tmdbID:        1367,
			year:          1979,
			displayTitle:  "Rocky II",
			originalTitle: "Rocky II",
		},
		{
			filename:      "Зоряні війни 3 Помста ситхів (2005).mkv",
			tmdbID:        1895,
			year:          2005,
			displayTitle:  "Зоряні війни: Епізод III — Помста ситхів",
			originalTitle: "Star Wars: Episode III - Revenge of the Sith",
		},
	}

	for _, tc := range positiveCases {
		t.Run(tc.filename, func(t *testing.T) {
			c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					return r2Response(200, fmt.Sprintf(
						`{"results":[{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-06-10","vote_count":5000}]}`,
						tc.tmdbID, tc.displayTitle, tc.originalTitle, tc.year))
				case fmt.Sprintf("/3/movie/%d", tc.tmdbID):
					return r2Response(200, fmt.Sprintf(
						`{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-06-10","runtime":130,"overview":"Опис українською","production_countries":[{"iso_3166_1":"US"}],"vote_count":5000,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`,
						tc.tmdbID, tc.displayTitle, tc.originalTitle, tc.year))
				case fmt.Sprintf("/3/movie/%d/credits", tc.tmdbID):
					return r2Response(200, fmt.Sprintf(`{"id":%d,"cast":[]}`, tc.tmdbID))
				default:
					return r2Response(200, r2Empty)
				}
			})
			parsed := ParseFilename(tc.filename)
			info, unresolved, err := c.RecognizeFromParsed(t.Context(), parsed, tc.filename)
			if err != nil || info == nil || info.TMDBID != tc.tmdbID || info.NeedsReview || info.ReviewReason != "" || unresolved != "" {
				t.Fatalf("RecognizeFromParsed(%q) = (%+v, %q, %v); want clean auto-accept for ID %d",
					tc.filename, info, unresolved, err, tc.tmdbID)
			}
		})
	}
}

func TestSubtitledSequelYearAndCompetitorGuardsE2E(t *testing.T) {
	t.Run("wrong year blocks subtitled sequel tolerance", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, `{"results":[{"id":76600,"title":"Аватар: Путь воды","original_title":"Avatar: The Way of Water","release_date":"2021-12-14","vote_count":5000}]}`)
			case "/3/movie/76600":
				return r2Response(200, `{"id":76600,"title":"Аватар: Путь воды","original_title":"Avatar: The Way of Water","release_date":"2021-12-14","runtime":192,"overview":"Опис","production_countries":[{"iso_3166_1":"US"}],"vote_count":5000,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
			default:
				return r2Response(200, r2Empty)
			}
		})
		filename := "Аватар-2 Путь воды (2022).mkv"
		info, _, err := c.RecognizeFromParsed(t.Context(), ParseFilename(filename), filename)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info != nil && !info.NeedsReview {
			t.Fatalf("wrong-year candidate auto-accepted cleanly: %+v", info)
		}
	})

	t.Run("targetYear 0 with competing original blocks subtitled sequel tolerance", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, `{"results":[{"id":76600,"title":"Аватар: Путь воды","original_title":"Avatar: The Way of Water","release_date":"2022-12-14","vote_count":5000},{"id":19995,"title":"Аватар","original_title":"Avatar","release_date":"2009-12-15","vote_count":30000}]}`)
			case "/3/movie/76600":
				return r2Response(200, `{"id":76600,"title":"Аватар: Путь воды","original_title":"Avatar: The Way of Water","release_date":"2022-12-14","runtime":192,"overview":"Опис","production_countries":[{"iso_3166_1":"US"}],"vote_count":5000,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
			case "/3/movie/19995":
				return r2Response(200, `{"id":19995,"title":"Аватар","original_title":"Avatar","release_date":"2009-12-15","runtime":162,"overview":"Опис","production_countries":[{"iso_3166_1":"US"}],"vote_count":30000,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
			default:
				return r2Response(200, r2Empty)
			}
		})
		filename := "Аватар-2 Путь воды.mkv"
		info, _, err := c.RecognizeFromParsed(t.Context(), ParseFilename(filename), filename)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info != nil {
			t.Fatalf("targetYear=0 with competing original should not auto-accept: %+v", info)
		}
	})

	t.Run("stronger direct exact competitor beats franchise glue match", func(t *testing.T) {
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, `{"results":[{"id":18239,"title":"Сумерки. Сага. Новолуние","original_title":"The Twilight Saga: New Moon","release_date":"2009-11-18","vote_count":9000},{"id":99999,"title":"Сумерки. Новолуние","original_title":"Twilight New Moon","release_date":"2009-11-18","vote_count":100}]}`)
			case "/3/movie/18239":
				return r2Response(200, `{"id":18239,"title":"Сумерки. Сага. Новолуние","original_title":"The Twilight Saga: New Moon","release_date":"2009-11-18","runtime":130,"overview":"Опис","production_countries":[{"iso_3166_1":"US"}],"vote_count":9000,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
			case "/3/movie/99999":
				return r2Response(200, `{"id":99999,"title":"Сумерки. Новолуние","original_title":"Twilight New Moon","release_date":"2009-11-18","runtime":130,"overview":"Опис","production_countries":[{"iso_3166_1":"US"}],"vote_count":100,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
			default:
				return r2Response(200, r2Empty)
			}
		})
		filename := "Сумерки. Новолуние (2009).mkv"
		info, _, err := c.RecognizeFromParsed(t.Context(), ParseFilename(filename), filename)
		if err != nil || info == nil || info.TMDBID != 99999 || info.NeedsReview {
			t.Fatalf("expected direct exact competitor 99999 to beat glue match; got (%+v, %v)", info, err)
		}
	})

	t.Run("bare sequel never matches original or another part", func(t *testing.T) {
		cases := []struct {
			filename string
			id       int
			title    string
			year     int
		}{
			{"Терминатор 2 (1991).mkv", 218, "Терминатор", 1991},
			{"Джон Уик 3 (2019).mkv", 324552, "Джон Уик 2", 2019},
		}
		for _, tc := range cases {
			t.Run(tc.filename, func(t *testing.T) {
				c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
					switch req.URL.Path {
					case "/3/search/movie":
						return r2Response(200, fmt.Sprintf(
							`{"results":[{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-05-10","vote_count":8000}]}`,
							tc.id, tc.title, tc.title, tc.year))
					case fmt.Sprintf("/3/movie/%d", tc.id):
						return r2Response(200, fmt.Sprintf(
							`{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-05-10","runtime":120,"overview":"Опис","production_countries":[{"iso_3166_1":"US"}],"vote_count":8000,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`,
							tc.id, tc.title, tc.title, tc.year))
					default:
						return r2Response(200, r2Empty)
					}
				})
				info, _, err := c.RecognizeFromParsed(t.Context(), ParseFilename(tc.filename), tc.filename)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if info != nil {
					t.Fatalf("bare sequel %q falsely matched %q: %+v", tc.filename, tc.title, info)
				}
			})
		}
	})
}
