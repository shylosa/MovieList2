package tmdb

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"movielist-app/internal/config"
)

func TestSharedScriptEvidence(t *testing.T) {
	for _, tc := range []struct {
		file, title string
		want        int
	}{
		{"Zabiraja Chjensa", "Забирая Чэнса", titleTransliterated},
		{"Genialnyj plan", "Гениальный план", titleTransliterated},
		{"Shchuka", "Щука", titleTransliterated},
		{"Schuka", "Щука", titleTransliterated},
		{"Chens", "Чэнс", titleTransliterated},
		{"A", "А", titleNone},
		{"2000", "2000", titleNone},
		{"???", "!!!", titleNone},
		{"Kanikuly mechty", "Дежурство", titleNone},
	} {
		if got := commonScriptTitle(tc.file, tc.title); got.class != tc.want {
			t.Errorf("%q / %q = %+v (%q / %q), want %d", tc.file, tc.title, got, phoneticTitle(tc.file), phoneticTitle(tc.title), tc.want)
		}
	}
}

func TestManualReverseSpellings(t *testing.T) {
	for _, tc := range []struct {
		title, spelling string
	}{
		{"Zabiraja Chjensa", "Забирая Чэнса"},
		{"Ubiystvennyiy podkast", "Убийственный подкаст"},
		{"Chelovek s meshkom", "Человек с мешком"},
		{"Iz Tmy", "Из Тмы"},
		{"Iz Tmy", "Из Тьмы"},
		{"Dom kontsa vremyon", "Дом конца времён"},
		{"Konec tura", "Конец тура"},
		{"Vorovka knig", "Воровка книг"},
		{"Vremya Ubivat", "Время Убиват"},
		{"Genialnyj plan", "Гениальный план"},
		{"Uspet Do Polunochi", "Успеть До Полуночи"},
		{"The Good Shepherds", "The Good Shepherd"},
		{"tt1234567", ""},
		{"https://example.com/movie/42", ""},
		{"{tmdb-movie-42}", ""},
		{"1080p x264", ""},
		{"1234", ""},
	} {
		got := manualReverseSpellings(tc.title)
		if len(got) > 2 || (tc.spelling == "" && len(got) != 0) || (tc.spelling != "" && !slices.Contains(got, tc.spelling)) {
			t.Errorf("%q → %q, want %q", tc.title, got, tc.spelling)
		}
	}
}

func TestExplicitTMDBMarkerAndIMDbConflict(t *testing.T) {
	for _, tc := range []struct {
		name, path, terminal string
		want                 int
	}{
		{"basename", "Batman Begins (2005) {tmdb-272}.mkv", "", 272},
		{"folder", filepath.Join("Batman Begins (2005) {tmdb-272}", "feature.mkv"), "", 272},
		{"strict tv", "Batman.S01E01.{tmdb-movie-272}.mkv", "external_id_type_conflict", 0},
		{"IMDb agrees", "Batman Begins.tt1234567.{tmdb-272}.mkv", "", 272},
		{"IMDb conflicts", "Batman Begins.tt1234567.{tmdb-tv-272}.mkv", "external_id_conflict", 0},
		{"markers conflict", "Batman Begins.{tmdb-272}.{tmdb-273}.mkv", "external_id_conflict", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/find/tt1234567":
					return r2Response(200, `{"movie_results":[{"id":272}],"tv_results":[]}`)
				case "/3/movie/272":
					return r2Response(200, `{"id":272,"title":"Бетмен: Початок","original_title":"Batman Begins","release_date":"2005-01-01","runtime":140,"overview":"Опис фільму українською.","credits":{"cast":[]}}`)
				default:
					t.Errorf("unexpected request %s", req.URL.Path)
					return r2Response(404, "")
				}
			})
			info, reason, err := client.RecognizeFromParsed(t.Context(), ParseFilename(tc.path), tc.path)
			if err != nil || reason != tc.terminal || (tc.want == 0 && info != nil) ||
				(tc.want > 0 && (info == nil || info.TMDBID != tc.want || info.MediaType != MediaTypeMovie)) {
				t.Fatalf("info=%+v reason=%s err=%v calls=%v", info, reason, err, *calls)
			}
		})
	}
	if ParseFilename("Batman Begins 272.mkv").TMDBID != 0 {
		t.Fatal("unmarked number was treated as a TMDB ID")
	}
}

func TestManualPageTwoIsOneTypedRequest(t *testing.T) {
	for _, strong := range []bool{false, true} {
		c := NewClient(&config.Config{TMDBAPIKey: "fixture"})
		t.Cleanup(c.Close)
		var pages []string
		c.SetTransport(searchFixtureTransport(func(req *http.Request) (*http.Response, error) {
			page := req.URL.Query().Get("page")
			if page == "2" {
				pages = append(pages, req.URL.Path)
				return r2Response(200, `{"total_pages":7,"results":[{"id":12,"title":"Signal","release_date":"2024-01-01"}]}`)
			}
			if strings.HasSuffix(req.URL.Path, "/tv") {
				return r2Response(200, `{"total_pages":8,"results":[{"id":12,"name":"Different","first_air_date":"2024-01-01"}]}`)
			}
			title := "Signal Echo"
			if strong {
				title = "Signal"
			}
			return r2Response(200, `{"total_pages":7,"results":[{"id":13,"title":"`+title+`","release_date":"2024-01-01"}]}`)
		}))
		op := &ManualSearch{}
		initial, err := c.SearchManualCandidates(t.Context(), "Signal", 2024, "auto", op, false)
		if err != nil {
			t.Fatal(err)
		}
		more, err := c.SearchManualNextPage(t.Context(), op, 2024)
		if err != nil {
			t.Fatal(err)
		}
		again, err := c.SearchManualNextPage(t.Context(), op, 2024)
		got := RankManualCandidates(append(initial, more...), 2024)
		if err != nil || len(again) > 0 || (strong && len(pages) > 0) ||
			(!strong && (!slices.Equal(pages, []string{"/3/search/movie"}) || len(got) != 3 || got[0].TMDBID != 12 || got[0].MediaType != MediaTypeMovie)) {
			t.Fatalf("strong=%t page=%v result=%+v error=%v", strong, pages, got, err)
		}
	}
}
