package version

import (
	"regexp"
	"strings"
	"testing"
)

func TestReleaseVersionIsEmbeddedAndIndependentOfEnvironment(t *testing.T) {
	t.Setenv("APP_VERSION", "runtime-override-must-be-ignored")
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(Current) {
		t.Fatalf("invalid release version: %q", Current)
	}
	if Current != strings.TrimSpace(source) {
		t.Fatal("environment changed release metadata")
	}
}

func TestBuildModeDefaultsToDevAndRecognizesRelease(t *testing.T) {
	orig := BuildMode
	t.Cleanup(func() { BuildMode = orig })

	if BuildMode != "dev" || IsRelease() {
		t.Fatalf("default BuildMode = %q (IsRelease=%v); want dev/false", BuildMode, IsRelease())
	}
	BuildMode = "release"
	if !IsRelease() {
		t.Fatal("expected IsRelease() = true when BuildMode == release")
	}
	BuildMode = "RELEASE"
	if !IsRelease() {
		t.Fatal("expected IsRelease() = true for case-insensitive release")
	}
	BuildMode = "dev"
	if IsRelease() {
		t.Fatal("expected IsRelease() = false when BuildMode == dev")
	}
}
