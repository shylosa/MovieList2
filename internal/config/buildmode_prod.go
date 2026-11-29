//go:build !dev

package config

// devMode is false for every regular build (`wails build`, `go build`):
// such executables always use their own directory as the base directory.
const devMode = false
