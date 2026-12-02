package tmdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
)

// All works and responses here are invented. The oracle is attached to the
// file, independently of the candidate IDs returned by the fixture.
func TestReverseRecognition(t *testing.T) {
	const movie = MediaTypeMovie
	const tv = MediaTypeTV
	type hit struct {
		query string
		id    int
	}
	one := []hit{{"Вренок", 51}}
	ukrainian := []hit{{"Кнівка", 72}}
	for _, f := range []struct {
		name, file                   string
		kind                         MediaType
		hits                         []hit
		alias, fault                 string
		oracle, acceptedA, acceptedB int
	}{
		{"direct", "Vrenok.2024.mkv", movie, []hit{{"Vrenok", 51}}, "", "", 51, 51, 51},
		{"weak_alias", "Vrenok.2024.mkv", movie, one, "Vrenok", "", 51, 0, 51},
		{"uk_tv", "Knivka.2024.S01E01.mkv", tv, ukrainian, "Knivka", "", 72, 0, 72},
		{"strong_spelling", "Ebrej.2024.mkv", movie, []hit{{"Эбрей", 63}}, "Ebrej", "", 63, 0, 63},
		{"latin_original", "Vrenok.2024.mkv", movie, one, "", "original", 51, 0, 51},
		{"conflicting_variants", "Knivka.2024.mkv", movie, []hit{{"Книвка", 71}, {"Кнівка", 72}}, "Knivka", "", 72, 0, 0},
		{"duplicate_id", "Knivka.2024.mkv", movie, []hit{{"Книвка", 72}, {"Кнівка", 72}, {"Кнівка", 72}}, "Knivka", "", 72, 0, 72},
		{"same_response_conflict", "Vrenok.2024.mkv", movie, []hit{{"Вренок", 51}, {"Вренок", 52}}, "Vrenok", "", 52, 0, 0},
		{"generated_collision", "Vrenok.2024.mkv", movie, one, "", "", 53, 0, 0},
		{"bare_correct", "Vrenok.2024.mkv", movie, one, "", "", 51, 0, 0},
		{"adjacent_movie", "Vrenok.2024.mkv", movie, one, "Vrenok", "previous", 51, 0, 51},
		{"adjacent_tv", "Knivka.2024.S01E01.mkv", tv, ukrainian, "Knivka", "next", 72, 0, 72},
		{"adjacent_without_source", "Vrenok.2024.mkv", movie, one, "", "previous", 53, 0, 0},
		{"adjacent_homonym", "Vrenok.2024.mkv", movie, []hit{{"Вренок", 51}, {"Вренок", 52}}, "Vrenok", "homonym", 52, 0, 0},
		{"filtered_only", "Vrenok.2024.mkv", movie, one, "Vrenok", "filtered_only", 51, 0, 51},
		{"dated_parent", "Other Original 2024/Vrenok.2024.mkv", movie, one, "", "", 51, 0, 51},
		{"parent_wrong_title", "Other Story 2024/Vrenok.2024.mkv", movie, one, "", "", 53, 0, 0},
		{"parent_wrong_year", "Other Original 2019/Vrenok.2024.mkv", movie, one, "", "", 53, 0, 0},
		{"parent_no_year", "Other Original/Vrenok.2024.mkv", movie, one, "", "", 53, 0, 0},
		{"parent_is_root", "Other Original 2024/Vrenok.2024.mkv", movie, one, "", "root", 53, 0, 0},
		{"parent_repeats_spelling", "Vrenoq 2024/Vrenok.2024.mkv", movie, one, "", "respelling", 53, 0, 0},
		{"parent_details_disagree", "Other Original 2024/Vrenok.2024.mkv", movie, one, "", "details_title", 53, 0, 0},
		{"missing_date", "Vrenok.2024.mkv", movie, one, "Vrenok", "missing_date", 51, 0, 0},
		{"missing_details_date", "Vrenok.2024.mkv", movie, one, "Vrenok", "missing_details_date", 51, 0, 0},
		{"wrong_year", "Vrenok.2024.mkv", movie, one, "Vrenok", "year", 51, 0, 0},
		{"details_year", "Vrenok.2024.mkv", movie, one, "Vrenok", "details_year", 51, 0, 0},
		{"wrong_type", "Vrenok.2024.mkv", movie, one, "Vrenok", "type", 51, 0, 0},
		{"no_year", "Vrenok.mkv", movie, one, "Vrenok", "", 51, 0, 0},
		{"english", "Amber Clock.2024.mkv", movie, []hit{{"Амбер Цлоцк", 54}}, "", "", 0, 0, 0},
		{"unknown", "Zqxv.2024.mkv", movie, nil, "", "", 0, 0, 0},
		{"empty", "Vrenok.2024.mkv", movie, nil, "", "", 51, 0, 0},
		{"ordinary_error", "Vrenok.2024.mkv", movie, one, "Vrenok", "ordinary_error", 51, 0, 0},
		{"ordinary_cancel", "Vrenok.2024.mkv", movie, one, "Vrenok", "ordinary_cancel", 51, 0, 0},
		{"supplement_error", "Vrenok.2024.mkv", movie, one, "Vrenok", "supplement_error", 51, 0, 0},
		{"supplement_cancel", "Vrenok.2024.mkv", movie, one, "Vrenok", "supplement_cancel", 51, 0, 0},
	} {
		t.Run(f.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				parsed := ParseFilename(f.file)
				var logs bytes.Buffer
				oldLogger := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
				defer slog.SetDefault(oldLogger)
				var wire, found []string
				c, _ := r2Fixture(func(r *http.Request) (*http.Response, error) {
					path := strings.TrimPrefix(r.URL.Path, "/3/")
					p := r.URL.Query()
					q := p.Get("query")
					year := p.Get("year") + p.Get("first_air_date_year")
					wire = append(wire, strings.Join([]string{path, q, p.Get("language"), year}, "/"))
					if strings.HasPrefix(path, "search/") {
						supplemental := strings.EqualFold(q, "Вренок")
						if (!supplemental && f.fault == "ordinary_cancel") || (supplemental && f.fault == "supplement_cancel") {
							cancel()
							return nil, ctx.Err()
						}
						if (!supplemental && f.fault == "ordinary_error") || (supplemental && f.fault == "supplement_error") {
							return r2Response(503, "interrupted")
						}
						var results = []map[string]any{}
						for _, h := range f.hits {
							if !strings.EqualFold(q, h.query) || path != "search/"+string(f.kind) {
								continue
							}
							original := "Other Original"
							if f.fault == "original" {
								original = parsed.CleanTitle
							} else if f.fault == "respelling" {
								original = "Vrenoq"
							}
							date := "2024-01-01"
							switch {
							case f.fault == "year":
								date = "2019-01-01"
							case f.fault == "previous" || (f.fault == "homonym" && h.id == 52):
								date = "2023-01-01"
							case f.fault == "next":
								date = "2025-01-01"
							case f.fault == "missing_date":
								date = ""
							}
							if f.fault == "filtered_only" && year == "" {
								continue
							}
							if year != "" && !strings.HasPrefix(date, year) {
								continue
							}
							record := map[string]any{"id": h.id, "title": h.query, "original_title": original, "release_date": date}
							if f.kind == tv {
								record = map[string]any{"id": h.id, "name": h.query, "original_name": original, "first_air_date": date}
							}
							if f.fault == "type" {
								record["media_type"] = "tv"
							}
							results = append(results, record)
							found = append(found, fmt.Sprintf("%v:%d", f.kind, h.id))
						}
						body, _ := json.Marshal(map[string]any{"results": results})
						return r2Response(200, string(body))
					}
					if strings.HasSuffix(path, "/alternative_titles") {
						body, _ := json.Marshal(map[string]any{"titles": []map[string]string{{"title": f.alias}}, "results": []map[string]string{{"title": f.alias}}})
						return r2Response(200, string(body))
					}
					if strings.HasSuffix(path, "/translations") {
						return r2Response(200, `{"id":51,"translations":[]}`)
					}
					id, err := strconv.Atoi(strings.TrimPrefix(path, string(f.kind)+"/"))
					if err != nil {
						t.Fatalf("unexpected path %q", path)
					}
					year = "2024"
					switch f.fault {
					case "details_year":
						year = "2019"
					case "previous":
						year = "2023"
					case "next":
						year = "2025"
					case "missing_details_date":
						year = ""
					}
					original := "Other Original"
					if f.fault == "original" {
						original = parsed.CleanTitle
					} else if f.fault == "details_title" {
						original = "A Different Original"
					} else if f.fault == "respelling" {
						original = "Vrenoq"
					}
					field, date := "title", "release_date"
					if f.kind == tv {
						field, date = "name", "first_air_date"
					}
					body, _ := json.Marshal(map[string]any{"id": id, field: "Українська назва", "original_" + field: original, date: year + "-01-01", "overview": "Українська історія."})
					return r2Response(200, string(body))
				})
				if f.fault == "root" {
					abs, err := filepath.Abs(f.file)
					if err != nil {
						t.Fatal(err)
					}
					c.mediaRoot = filepath.Dir(abs)
					f.file = abs
				}
				info, err := c.FetchFromFilename(ctx, f.file)
				baseline := os.Getenv("MOVIELIST_REVERSE_BASELINE") == "1"
				want := f.acceptedB
				if baseline {
					want = f.acceptedA
				} else if os.Getenv("MOVIELIST_REVERSE_BASELINE") == "strict" {
					switch f.name {
					case "dated_parent", "adjacent_movie", "adjacent_tv":
						want = 0
					case "adjacent_homonym":
						want = 51 // The exact-year filter hides the correct adjacent work.
					}
				}
				got := 0
				review := false
				if info != nil {
					got = info.TMDBID
					review = info.NeedsReview
					if info.MediaType != f.kind {
						t.Fatal(info.MediaType)
					}
				}
				wantError := strings.HasPrefix(f.fault, "ordinary_") || (!baseline && strings.HasPrefix(f.fault, "supplement_"))
				if got != want || review || (err != nil) != wantError || (wantError && strings.HasSuffix(f.fault, "cancel") && !errors.Is(err, context.Canceled)) {
					t.Errorf("identity=%d review=%v err=%v want=%d error=%v", got, review, err, want, wantError)
				}
				score, _ := isLikelySlavicTransliteration(parsed.CleanTitle)
				outcome := "miss"
				if got != 0 {
					outcome = "found"
				} else if errors.Is(err, context.Canceled) {
					outcome = "canceled"
				} else if err != nil {
					outcome = "error"
				}
				logical := 0
				for line := range strings.Lines(logs.String()) {
					if strings.Contains(line, "msg=search_attempt ") && strings.Contains(line, "component=tmdb_search_cascade ") {
						logical++
					}
				}
				if f.name == "direct" && (logical != 1 || len(wire) != 2) {
					t.Fatalf("direct match issued extra requests: %v", wire)
				}
				row, _ := json.Marshal(map[string]any{"case": f.name, "file": filepath.ToSlash(filepath.Join(parsed.ParentDir, filepath.Base(f.file))), "title": parsed.CleanTitle, "year": parsed.Year, "type": f.kind, "score": score, "variants": reverseSpellings(parsed.CleanTitle), "logical": logical, "wire": wire, "found": found, "selected": got, "oracle": f.oracle, "review": review, "outcome": outcome})
				t.Log("REVERSE_AB", string(row))
			})
		})
	}
}

func TestReverseSearchBudget(t *testing.T) {
	const filename = "Esna.Dolivka.2024.mkv"
	var tried []string
	c, _ := r2Fixture(func(r *http.Request) (*http.Response, error) {
		p := r.URL.Query()
		if lang := p.Get("language"); lang != "en-US" {
			if r.URL.Path != "/3/search/movie" {
				t.Fatal(r.URL)
			}
			tried = append(tried, p.Get("query")+"/"+lang+"/"+p.Get("year"))
		}
		return r2Response(200, r2Empty)
	})
	got, err := c.FetchFromFilename(t.Context(), filename)
	want := []string{
		"есна доливка/ru-RU/2024", "есна доливка/ru-RU/",
		"эсна доливка/ru-RU/2024", "эсна доливка/ru-RU/",
		"есна долівка/uk-UA/2024", "есна долівка/uk-UA/",
	}
	if got != nil || err != nil || !slices.Equal(tried, want) {
		t.Fatalf("got %v err=%v queries=%v", got, err, tried)
	}
}

func TestReverseSearchAfterLegacyOptionalFailure(t *testing.T) {
	c, _ := r2Fixture(func(r *http.Request) (*http.Response, error) {
		p := r.URL.Query()
		switch {
		case strings.EqualFold(p.Get("query"), "Эбрей"):
			t.Fatal("new fallback ran after a failed optional lookup")
		case strings.EqualFold(p.Get("query"), "Ебрей") && p.Get("language") == "en-US":
			return r2Response(404, "")
		}
		return r2Response(200, r2Empty)
	})
	got, err := c.FetchFromFilename(t.Context(), "Ebrej.2024.mkv")
	if got != nil || err != nil {
		t.Fatalf("legacy optional outcome changed: %v, %v", got, err)
	}
}
