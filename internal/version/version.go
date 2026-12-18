// Package version provides the release version and build metadata embedded into the application.
package version

import (
	_ "embed"
	"strings"
)

//go:embed VERSION
var source string

// Current is release metadata, independent of runtime configuration.
var Current = strings.TrimSpace(source)

// BuildMode is set at link time via -ldflags ("release" in production builds,
// defaulting to "dev" for wails dev and plain go build/test).
var BuildMode = "dev"

// GitCommit is injected at link time via -ldflags in release builds.
var GitCommit = ""

// IsRelease reports whether the binary was built in release mode.
func IsRelease() bool {
	return strings.EqualFold(strings.TrimSpace(BuildMode), "release")
}
