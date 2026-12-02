package tmdb

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestReverseSpellingsGolden(t *testing.T) {
	file, err := os.Open("testdata/reverse_titles.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader := csv.NewReader(file)
	reader.Comma = '\t'
	rows, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows[1:] {
		group, input, want := row[0], row[1], row[2]
		t.Run(input, func(t *testing.T) {
			source := input
			year := 0
			kind := MediaType("")
			if group == "audit" {
				parsed := ParseFilename(input)
				source, year, kind = parsed.CleanTitle, parsed.Year, parsed.MediaType
			}
			score, _ := isLikelySlavicTransliteration(source)
			legacy := transliterationVariants(source)
			if len(legacy) > 0 {
				if soft := softSignTransliteration(source); soft != "" {
					legacy = append(legacy, soft)
				}
			}
			got := reverseSpellings(source)
			for i := 0; i < 10; i++ {
				if !slices.Equal(got, reverseSpellings(source)) {
					t.Fatal("unstable ordering")
				}
			}
			if len(got) > 3 {
				t.Fatal(got)
			}
			for i, v := range got {
				if strings.TrimSpace(v) == "" || slices.Contains(got[:i], v) {
					t.Fatal(got)
				}
			}
			rank := func(variants []string) int {
				for i, v := range variants {
					if strings.EqualFold(v, want) {
						return i + 1
					}
				}
				return 0
			}
			report, _ := json.Marshal(map[string]any{"group": group, "file": input, "source": source, "year": year, "type": kind, "oracle": row[3], "want": want, "score": score, "a": legacy, "b": got, "r1": rank(legacy), "r2": rank(got)})
			t.Log("REVERSE_GOLD", string(report))
			if want == "-" && len(got) != 0 {
				t.Fatal("unexpected probe", got)
			}
			if row[4] == "top3" && rank(got) == 0 {
				t.Fatalf("missing %q in %v", want, got)
			}
			if row[4] == "probe" && len(got) == 0 {
				t.Fatal("expected a weak spelling collision")
			}
			if score < transliterationMinScore && (TransliterationHint(source) != "" || (group == "audit" && TransliterationHintFromPath(input) != "")) {
				t.Fatal("weak evidence entered AI hint")
			}
		})
	}
}
