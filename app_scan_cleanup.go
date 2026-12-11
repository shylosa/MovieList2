package main

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"

	"movielist-app/internal/config"
	"movielist-app/internal/scanner"
	"movielist-app/internal/storage"
	"movielist-app/internal/utils"
)

type sourceCleanup struct {
	scanner.SourceResult
	known, protected, deleted int
	reason                    string
}

type scanCleanup struct {
	sources    []sourceCleanup
	owners     map[string]int
	missing    []string
	skip       map[string]bool
	blocked    bool
	hasCatalog bool
}

func (a *App) planScanCleanup(sources []scanner.SourceResult, paths []string, movies []storage.Movie) scanCleanup {
	plan := scanCleanup{owners: make(map[string]int), skip: make(map[string]bool), hasCatalog: movies != nil}
	for _, source := range sources {
		plan.sources = append(plan.sources, sourceCleanup{SourceResult: source})
	}
	actual := make(map[string]bool, len(paths))
	actualPaths := make(map[string]bool, len(paths))
	for _, path := range paths {
		actual[a.getFileIdentifier(path)] = true
		actualPaths[scanPathKey(path)] = true
	}
	cfg := a.configSnapshot()
	unknown := len(plan.sources)
	plan.sources = append(plan.sources, sourceCleanup{reason: "unknown_source"})
	for _, movie := range movies {
		key := movie.Filename
		owner := unknown
		var path string
		var resolved bool
		if cfg != nil {
			path, resolved = cfg.ScannedMediaPath(key)
		}
		if resolved {
			owner = cleanupSource(sources, path, unknown)
		}
		plan.owners[key] = owner
		source := &plan.sources[owner]
		source.known++
		if actual[key] {
			continue
		}
		// A change of case or a different namespace for the same physical
		// path is not evidence that the file disappeared.
		if resolved && actualPaths[scanPathKey(path)] {
			continue
		}
		plan.skip[key] = true
		if source.State == scanner.SourceNonempty {
			plan.missing = append(plan.missing, key)
			continue
		}
		source.protected++
		plan.blocked = true
		if owner != unknown {
			source.reason = string(source.State)
		}
	}
	return plan
}

func scanPathKey(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func cleanupSource(sources []scanner.SourceResult, path string, unknown int) int {
	owner := unknown
	for i, source := range sources {
		if !config.PathWithin(source.Root, path) {
			continue
		}
		if owner == unknown || (sources[owner].State == scanner.SourceNonempty && source.State != scanner.SourceNonempty) ||
			(sources[owner].State == source.State && config.PathWithin(sources[owner].Root, source.Root)) {
			owner = i
		}
	}
	return owner
}

func (p scanCleanup) log(ctx context.Context, outcome, cleanup, posters string) {
	for _, source := range p.sources {
		state, id := source.State, utils.FileKey(strings.ToLower(filepath.Clean(source.Root)))
		if source.Root == "" {
			if source.known == 0 {
				continue
			}
			state, id = "unknown", "unmapped"
		}
		decision, reason, protected := cleanup, source.reason, source.protected
		switch {
		case cleanup != "completed":
			reason, protected = outcome, source.known
			if outcome == "cleanup_blocked" && source.reason != "" {
				reason = source.reason
			}
		case source.reason != "":
			decision = "skipped"
		}
		var known, preserved any
		if p.hasCatalog {
			known, preserved = source.known, protected
		}
		utils.LoggerWithTrace(ctx).Info("scan_source_cleanup", "source_id", id, "source_state", state,
			"video_count", source.VideoCount, "selected_count", source.Files, "known_count", known,
			"protected_count", preserved, "deleted_count", source.deleted,
			"cleanup", decision, "reason_code", reason, "poster_cleanup", posters, "scan_outcome", outcome)
	}
}
