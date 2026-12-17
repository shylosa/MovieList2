package tmdb

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"movielist-app/internal/utils"
)

type goldenFilenameCase struct {
	Name                  string   `json:"name"`
	Filename              string   `json:"filename"`
	ExpectedCleanTitle    string   `json:"expected_clean_title"`
	ExpectedYear          int      `json:"expected_year,omitempty"`
	ExpectedMediaType     string   `json:"expected_media_type"`
	ExpectedStrictTV      *bool    `json:"expected_strict_tv,omitempty"`
	ExpectedRecoveryForms []string `json:"expected_recovery_forms,omitempty"`
	ForbidRecoveryForms   bool     `json:"forbid_recovery_forms,omitempty"`
}

func TestGoldenFilenames(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "golden_filenames.json"))
	if err != nil {
		t.Fatalf("read golden_filenames.json: %v", err)
	}

	var cases []goldenFilenameCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("unmarshal golden_filenames.json: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("golden_filenames.json must contain at least one test case")
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			parsed := ParseFilename(tc.Filename)

			if parsed.CleanTitle != tc.ExpectedCleanTitle {
				t.Errorf("ParseFilename(%q).CleanTitle = %q, want %q", tc.Filename, parsed.CleanTitle, tc.ExpectedCleanTitle)
			}
			if parsed.Year != tc.ExpectedYear {
				t.Errorf("ParseFilename(%q).Year = %d, want %d", tc.Filename, parsed.Year, tc.ExpectedYear)
			}
			if string(parsed.MediaType) != tc.ExpectedMediaType {
				t.Errorf("ParseFilename(%q).MediaType = %q, want %q", tc.Filename, parsed.MediaType, tc.ExpectedMediaType)
			}
			if tc.ExpectedStrictTV != nil && parsed.StrictTV != *tc.ExpectedStrictTV {
				t.Errorf("ParseFilename(%q).StrictTV = %v, want %v", tc.Filename, parsed.StrictTV, *tc.ExpectedStrictTV)
			}

			if len(tc.ExpectedRecoveryForms) > 0 {
				forms := manualReverseSpellings(parsed.CleanTitle)
				for _, want := range tc.ExpectedRecoveryForms {
					if !slices.Contains(forms, want) {
						t.Errorf("manualReverseSpellings(%q) = %q, missing expected form %q", parsed.CleanTitle, forms, want)
					}
				}
			}

			if tc.ForbidRecoveryForms {
				forms := recoveryForms(parsed.CleanTitle, false)
				for _, form := range forms {
					if utils.HasCyrillic(form) {
						t.Errorf("recoveryForms(%q, false) = %q, must not produce Cyrillic form %q", parsed.CleanTitle, forms, form)
					}
				}
				if variants := transliterationVariants(parsed.CleanTitle); len(variants) > 0 {
					t.Errorf("transliterationVariants(%q) = %q, must be empty", parsed.CleanTitle, variants)
				}
			}
		})
	}
}
