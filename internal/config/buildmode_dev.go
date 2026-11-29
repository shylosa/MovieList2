//go:build dev

package config

// devMode is true only in binaries compiled by `wails dev`. The Wails CLI
// builds dev output with OutputType "dev", which adds the "dev" build tag
// (pkg/commands/build/base.go: tags.Add(options.OutputType)) — the same tag
// Wails itself uses for its dev runtime (internal/app/app_dev.go).
// `wails build` and plain `go build` never set this tag, so a production
// executable in build/bin is not mistaken for a dev build.
const devMode = true
