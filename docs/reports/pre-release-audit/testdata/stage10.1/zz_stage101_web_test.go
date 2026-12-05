package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
)

func TestStage101ShowcasePrivacy(t *testing.T) {
	dir := t.TempDir()
	const filename = "Synthetic tracker marker.mkv"
	const poster = "synthetic-local-marker.jpg"
	const remote = "https://image.tmdb.org/t/p/w500/synthetic-remote.jpg"
	cfg := &config.Config{BaseDir: dir, HTMLPath: filepath.Join(dir, "index.html"), PostersDir: filepath.Join(dir, "posters")}
	movies := []storage.Movie{
		{Filename: filename, LocalPosterPath: "posters/" + poster, TmdbID: 42},
		{Filename: "Remote.mkv", LocalPosterPath: filepath.Join(cfg.PostersDir, "hidden-local-marker.jpg"), PosterURL: remote, TmdbID: 43},
		{Filename: "WindowsAbs.mkv", LocalPosterPath: "C:/synthetic-home/absolute-marker.jpg", TmdbID: 44},
	}
	for _, mobile := range []bool{true, false} {
		if err := Generate(cfg, movies, mobile); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(cfg.HTMLPath)
		if err != nil {
			t.Fatal(err)
		}
		html := string(data)
		if !strings.Contains(html, filename) || !strings.Contains(html, poster) {
			t.Fatalf("mobile=%t: missing filename marker or local poster fallback", mobile)
		}
		if mobile && (!strings.Contains(html, remote) || strings.Contains(html, "hidden-local-marker.jpg")) {
			t.Fatal("public remote-poster preference changed")
		}
		if mobile && (!strings.Contains(html, "#ZgotmplZ") || strings.Contains(html, "absolute-marker.jpg")) {
			t.Fatal("expected html/template to neutralize the drive-letter poster URL")
		}
		t.Logf("mobile=%t filename=true relative_poster=true remote_used=%t drive_letter_neutralized=%t", mobile, strings.Contains(html, remote), strings.Contains(html, "#ZgotmplZ"))
	}
}
