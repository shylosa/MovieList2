package utils

import (
	"path"
	"strings"
)

// DisplayFileLabel returns the raw directory name (when nested) or file name
// (when flat in the media root) for a movies.filename relative key.
func DisplayFileLabel(relativePath string) string {
	cleanPath := strings.ReplaceAll(relativePath, "\\", "/")
	if strings.HasPrefix(cleanPath, "source:") {
		if _, suffix, found := strings.Cut(cleanPath, "/"); found {
			cleanPath = suffix
		}
	}
	cleanPath = strings.TrimLeft(cleanPath, "/")
	if cleanPath == "" {
		return ""
	}
	parts := strings.SplitN(cleanPath, "/", 2)
	if len(parts) == 2 {
		return parts[0]
	}
	return path.Base(cleanPath)
}
