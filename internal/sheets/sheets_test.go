package sheets

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"movielist-app/internal/storage"
)

func TestMovieValues(t *testing.T) {
	values := movieValues([]storage.Movie{{
		Filename: "Series/Season 1/Episode.mkv", TitleUA: "Назва", TitleEN: "Title", Year: "2026",
		VoteAverage: 7.4, VoteCount: 120, Genres: "Drama", Cast: "Actor", Plot: "Plot", PosterURL: "https://example/poster.jpg",
	}})
	if len(values) != 2 || len(values[0]) != 10 {
		t.Fatalf("dimensions = %dx%d", len(values), len(values[0]))
	}
	want := []interface{}{"Series", "Назва", "Title", "2026", 7.4, 120, "Drama", "Actor", "Plot", "https://example/poster.jpg"}
	if !reflect.DeepEqual(values[1], want) {
		t.Fatalf("row = %#v; want %#v", values[1], want)
	}
}

func TestSheetHelpers(t *testing.T) {
	c := &Client{}
	for n, want := range map[int]string{1: "A", 26: "Z", 27: "AA", 52: "AZ", 53: "BA"} {
		if got := c.colLetter(n); got != want {
			t.Errorf("colLetter(%d) = %q; want %q", n, got, want)
		}
	}
	const id = "1AbCdEf"
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "edit with fragment", input: "https://docs.google.com/spreadsheets/d/" + id + "/edit#gid=0", want: id},
		{name: "query usp sharing", input: "https://docs.google.com/spreadsheets/d/" + id + "?usp=sharing", want: id},
		{name: "fragment without edit", input: "https://docs.google.com/spreadsheets/d/" + id + "#gid=0", want: id},
		{name: "multi-account u/0/d path", input: "https://docs.google.com/spreadsheets/u/0/d/" + id + "/edit?usp=sharing#gid=0", want: id},
		{name: "trimmed URL", input: "  https://docs.google.com/spreadsheets/d/" + id + "  ", want: id},
		{name: "bare ID", input: id, want: id},
		{name: "empty", input: "   ", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.extractID(tc.input); got != tc.want {
				t.Fatalf("extractID(%q) = %q; want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestSyncMoviesLegacyHeaderDiagnostics(t *testing.T) {
	const metadataPath = "/v4/spreadsheets/fixture"
	const valuesPath = metadataPath + "/values/"
	const batchPath = metadataPath + ":batchUpdate"
	batchCalled := false
	client := newSheetFixture(t, func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == metadataPath:
			return sheetFixtureResponse(req, 200, `{"sheets":[{"properties":{"sheetId":0,"title":"O'Reilly","sheetType":"GRID","gridProperties":{"rowCount":20,"columnCount":10}}}]}`)
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, valuesPath):
			legacy := [][]interface{}{
				{"File", "Title (UA)", "Title (EN)", "Year", "Genre", "Cast", "Plot", "Poster URL"},
				{"Old.mkv", "Старий фільм", "Old", "2020", "Drama", "Cast", "Plot", ""},
			}
			body, err := json.Marshal(map[string]any{"values": legacy})
			if err != nil {
				t.Fatal(err)
			}
			return sheetFixtureResponse(req, 200, string(body))
		case req.Method == http.MethodPost && req.URL.Path == batchPath:
			batchCalled = true
			return sheetFixtureResponse(req, 200, `{}`)
		default:
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
			return nil, nil
		}
	})

	err := client.SyncMovies(t.Context(), []storage.Movie{{Filename: "New.mkv", TitleUA: "Новий"}})
	if err == nil {
		t.Fatal("expected legacy header diagnostic error")
	}
	if !strings.Contains(err.Error(), "застарілий формат заголовка каталогу (8 колонок замість 10)") {
		t.Fatalf("unexpected error: %v", err)
	}
	if batchCalled {
		t.Fatal("SyncMovies must not overwrite sheet on legacy header mismatch")
	}
}
