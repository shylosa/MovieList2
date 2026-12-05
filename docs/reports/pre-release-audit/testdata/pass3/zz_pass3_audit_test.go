package web

// PASS 3 audit fixture (read-only for the repo): run via `go test -overlay`.
// Verifies that Generate's html/template output neutralizes untrusted catalog
// fields (titles, plot, genres, cast, filenames, poster URLs) in the published
// showcase, for both the mobile (Pages) and local variants.
//
// Markers are checked in RAW form only: html/template legitimately keeps
// substrings like "onerror=alert" inside escaped text (&lt;img ...&gt;), which
// is inert. What must never appear is an unescaped tag/attribute/URL breakout.

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
)

func pass3EvilMovies() []storage.Movie {
	return []storage.Movie{{
		Filename:        `evil"><script>alert(1)</script>.mkv`,
		TitleUA:         `"><img src=x onerror=alert(1)>`,
		TitleEN:         `javascript:alert(2)" onclick="alert(3)`,
		Plot:            `</div><script>alert(4)</script>`,
		Genres:          `"><svg onload=alert(5)>`,
		Cast:            `Actor<script>alert(6)</script>`,
		Year:            `2020"><script>alert(7)</script>`,
		PosterURL:       `javascript:alert(8)`,
		LocalPosterPath: `javascript:alert(9)`,
		TmdbID:          1,
		MediaType:       "movie",
		VoteCount:       10,
		VoteAverage:     7.5,
	}}
}

var pass3RawMarkers = []string{
	"<script>alert",       // unescaped script tag
	"<img src=x",          // unescaped injected img tag
	"<svg onload",         // unescaped injected svg tag
	`src="javascript:`,    // dangerous scheme in src attribute
	`href="javascript:`,   // dangerous scheme in href attribute
	`onclick="alert`,      // unescaped attribute breakout
	`"><script>`,          // attribute breakout into tag
}

func TestPass3ShowcaseEscapesUntrustedFields(t *testing.T) {
	for _, mobile := range []bool{true, false} {
		dir := t.TempDir()
		cfg := &config.Config{
			BaseDir:    dir,
			PostersDir: filepath.Join(dir, "posters"),
			HTMLPath:   filepath.Join(dir, "index.html"),
		}
		if err := Generate(cfg, pass3EvilMovies(), mobile); err != nil {
			t.Fatalf("mobile=%v generate: %v", mobile, err)
		}
		out, err := os.ReadFile(cfg.HTMLPath)
		if err != nil {
			t.Fatalf("mobile=%v read: %v", mobile, err)
		}
		for _, marker := range pass3RawMarkers {
			if bytes.Contains(out, []byte(marker)) {
				t.Errorf("mobile=%v: RAW marker %q present in generated HTML", mobile, marker)
			}
		}
		// Escaping must be present (not silent stripping): escaped forms exist.
		if !bytes.Contains(out, []byte("&lt;script&gt;")) {
			t.Errorf("mobile=%v: expected escaped &lt;script&gt; in output", mobile)
		}
		// URL contexts must be neutralized by html/template urlFilter.
		if bytes.Contains(out, []byte(`src="javascript`)) || bytes.Contains(out, []byte(`href="javascript`)) {
			t.Errorf("mobile=%v: javascript: URL survived into src/href", mobile)
		}
		// Report where the inert escaped remnants live (evidence for the audit report).
		for _, needle := range []string{"onerror=alert", "javascript:alert"} {
			idx := bytes.Index(out, []byte(needle))
			if idx >= 0 {
				lo := idx - 60
				if lo < 0 {
					lo = 0
				}
				hi := idx + len(needle) + 40
				if hi > len(out) {
					hi = len(out)
				}
				t.Logf("mobile=%v context around %q: %s", mobile, needle, string(out[lo:hi]))
			}
		}
		// data-* attributes used by the client-side sort must stay quoted.
		if !regexp.MustCompile(`data-title="[^"]*"`).Match(out) {
			t.Errorf("mobile=%v: data-title attribute missing/unquoted", mobile)
		}
	}
}
