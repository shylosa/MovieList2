package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func internalPathValue(baseDir, key, raw, fallback string) (string, error) {
	path := strings.TrimSpace(raw)
	if path == "" {
		path = fallback
	}
	path = filepath.FromSlash(path)
	if filepath.IsAbs(path) {
		if rel, ok := relativeInside(baseDir, path); ok {
			path = rel
		}
	}
	if !filepath.IsLocal(path) || filepath.Clean(path) == "." {
		return "", fmt.Errorf("%s must point to a file or directory inside the executable directory", key)
	}
	return filepath.Join(baseDir, path), nil
}

func relativeInside(baseDir, path string) (string, bool) {
	rel, err := filepath.Rel(baseDir, path)
	return rel, err == nil && filepath.IsLocal(rel)
}

func LogsDir(baseDir string) string {
	return filepath.Join(baseDir, "logs")
}

// PosterReference preserves the relative path stored by downloads in a portable installation.
func (c *Config) PosterReference(path string) string {
	if rel, ok := relativeInside(c.BaseDir, path); ok {
		return rel
	}
	return path
}

// ResolvePosterPath finds a stored poster in the current installation.
func (c *Config) ResolvePosterPath(path string) string {
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		if filepath.IsLocal(path) && filepath.Clean(path) != "." {
			return filepath.Join(c.BaseDir, path)
		}
		return ""
	}
	path = filepath.Clean(path)
	if rel, ok := relativeInside(c.PostersDir, path); ok && rel != "." {
		return path
	}
	var currentPath string
	if rel, ok := relativeInside(c.BaseDir, path); ok && rel != "." {
		currentPath = path
	}

	// A legacy download is flat in POSTERS_DIR. Match its full directory
	// suffix and prefer the copied file even if the old installation is
	// a subdirectory of the current one.
	posterDir, ok := relativeInside(c.BaseDir, c.PostersDir)
	if !ok || posterDir == "." {
		return currentPath
	}
	oldDir := filepath.Dir(path)
	oldBase := oldDir
	for range strings.Split(posterDir, string(filepath.Separator)) {
		parent := filepath.Dir(oldBase)
		if parent == oldBase {
			return currentPath
		}
		oldBase = parent
	}
	if rel, ok := relativeInside(oldDir, filepath.Join(oldBase, posterDir)); !ok || rel != "." {
		return currentPath
	}
	local := filepath.Join(c.PostersDir, filepath.Base(path))
	if info, err := os.Stat(local); err == nil && info.Mode().IsRegular() {
		return local
	}
	return currentPath
}
