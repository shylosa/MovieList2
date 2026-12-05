package web

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
)

func TestStage102ShowcasePrivacy(t *testing.T) {
	dir := t.TempDir()
	posters := filepath.Join(dir, "posters")
	cfg := &config.Config{BaseDir: dir, PostersDir: posters, HTMLPath: filepath.Join(dir, "index.html")}
	movies := []storage.Movie{
		{Filename: "PrivateFlat.mkv", FilePath: filepath.Join(dir, "PrivateFlat.mkv"), FileLabel: "PrivateUITitle",
			TitleUA: `<script id="injected">x</script>`, TmdbID: 1,
			LocalPosterPath: filepath.Join("posters", "private-relative.jpg"), PosterURL: "https://image.tmdb.org/remote.jpg"},
		{Filename: "PrivateSeries/PrivateSeason/PrivateEpisode.mkv", TitleUA: "A series", TmdbID: 2,
			LocalPosterPath: filepath.Join(posters, "private-legacy.jpg"), PosterURL: "file:///private-legacy.jpg"},
		{Filename: "source:synthetic/PrivateFolder/PrivateUnknown.mkv", TitleUA: "source:synthetic/PrivateFolder/PrivateUnknown.mkv",
			TitleEN: "Unresolved: PrivateUnknown.mkv", Plot: "PrivateUnknown.mkv", PosterURL: "https://127.0.0.1/private.jpg"},
	}
	for _, public := range []bool{false, true} {
		if err := Generate(cfg, movies, public); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(cfg.HTMLPath)
		if err != nil {
			t.Fatal(err)
		}
		html := string(data)
		if strings.Contains(html, `<script id="injected">`) || !strings.Contains(html, "&lt;script") {
			t.Fatal("untrusted metadata was not escaped by the HTML template")
		}
		private := []string{"PrivateFlat", "PrivateSeries", "PrivateUnknown", "private-relative.jpg", "private-legacy.jpg", `class="file-path-badge"`}
		for _, token := range private {
			if strings.Contains(html, token) == public {
				t.Fatalf("public=%t: unexpected presence of %q", public, token)
			}
		}
		if public {
			for _, token := range []string{"PrivateSeason", "PrivateEpisode", "PrivateFolder", "PrivateUITitle", "source:synthetic", "127.0.0.1"} {
				if strings.Contains(html, token) {
					t.Fatalf("public showcase leaked %q", token)
				}
			}
			if !strings.Contains(html, "https://image.tmdb.org/remote.jpg") || !strings.Contains(html, "Потребує уточнення") ||
				strings.Count(html, `src="data:image/svg+xml`) != 2 {
				t.Fatal("public showcase lost remote poster or placeholder fallback")
			}
		}
	}
}

func TestStage102ShowcasePreservesFileOnRenderFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.html")
	if err := os.WriteFile(path, []byte("old showcase"), 0o600); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("template fixture failed")
	err := replaceShowcase(path, func(w io.Writer) error {
		if _, err := io.WriteString(w, "incomplete replacement"); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("generation error: %v", err)
	}
	data, err := os.ReadFile(path)
	files, readErr := os.ReadDir(dir)
	if err != nil || string(data) != "old showcase" || readErr != nil || len(files) != 1 {
		t.Fatalf("failed render changed prior output or leaked a temp file: data=%q files=%v err=%v/%v", data, files, err, readErr)
	}
}

func TestStage102ConcurrentShowcaseReplacement(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{BaseDir: dir, HTMLPath: filepath.Join(dir, "index.html")}
	const rows = 48
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, title := range []string{"FIRST-SNAPSHOT", "SECOND-SNAPSHOT"} {
		wg.Go(func() {
			<-start
			movies := make([]storage.Movie, rows)
			for i := range movies {
				movies[i] = storage.Movie{Filename: title + ".mkv", TitleUA: title}
			}
			if err := Generate(cfg, movies, false); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	data, err := os.ReadFile(cfg.HTMLPath)
	html := string(data)
	if err != nil || !strings.HasSuffix(strings.TrimSpace(html), "</html>") {
		t.Fatalf("incomplete HTML: %v", err)
	}
	first := strings.Count(html, `data-title="FIRST-SNAPSHOT"`)
	second := strings.Count(html, `data-title="SECOND-SNAPSHOT"`)
	if !((first == rows && second == 0) || (first == 0 && second == rows)) {
		t.Fatalf("mixed snapshots: first=%d second=%d", first, second)
	}
}
