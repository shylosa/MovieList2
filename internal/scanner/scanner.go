package scanner

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"movielist-app/internal/config"
)

type Scanner struct {
	cfg *config.Config
}

func NewScanner(cfg *config.Config) *Scanner {
	return &Scanner{cfg: cfg}
}

var videoExts = map[string]bool{
	".mkv": true, ".mp4": true, ".avi": true, ".mov": true,
}

type FolderEvidence struct {
	MainVideos     []string
	AuxiliaryCount int
}

type SourceState string

const (
	SourceNotStarted  SourceState = "not_started"
	SourceNonempty    SourceState = "complete_nonempty"
	SourceEmpty       SourceState = "complete_empty"
	SourceUnavailable SourceState = "unavailable"
	SourceIncomplete  SourceState = "incomplete"
	SourceCancelled   SourceState = "cancelled"
)

type SourceResult struct {
	Root       string
	State      SourceState
	Files      int
	VideoCount int
}

func (s *Scanner) GetDiskFiles(ctx context.Context) ([]string, error) {
	files, _, err := s.getDiskFiles(ctx, nil)
	return files, err
}

func (s *Scanner) GetDiskFilesWithEvidence(ctx context.Context) ([]string, map[string]FolderEvidence, error) {
	files, evidence, _, err := s.GetDiskSnapshot(ctx)
	return files, evidence, err
}

func (s *Scanner) GetDiskSnapshot(ctx context.Context) ([]string, map[string]FolderEvidence, []SourceResult, error) {
	evidence := make(map[string]FolderEvidence)
	files, sources, err := s.getDiskFiles(ctx, evidence)
	return files, evidence, sources, err
}

func (s *Scanner) getDiskFiles(ctx context.Context, evidence map[string]FolderEvidence) ([]string, []SourceResult, error) {
	var results []string
	roots := s.cfg.ScanRoots()
	sources := make([]SourceResult, len(roots))
	for i, root := range roots {
		sources[i] = SourceResult{Root: root, State: SourceNotStarted}
	}
	if err := ctx.Err(); err != nil {
		return nil, sources, err
	}

	if len(roots) == 0 {
		return nil, sources, fmt.Errorf("Не вибрано жодної папки для сканування")
	}
	for i := range roots {
		if err := ctx.Err(); err != nil {
			return nil, sources, err
		}
		files, state, err := s.scanRoot(ctx, sources[i].Root, evidence, &sources[i])
		if ctx.Err() != nil {
			state, err = SourceCancelled, ctx.Err()
		}
		sources[i].State, sources[i].Files = state, len(files)
		if err != nil {
			return nil, sources, err
		}
		results = append(results, files...)
	}
	slog.Info("disk_scan_completed", slog.Int("total_files", len(results)))
	return results, sources, nil
}

func (s *Scanner) excluded(path string, matchNames bool) bool {
	if s.cfg == nil {
		return false
	}
	for _, folder := range s.cfg.ExcludeFolders {
		if filepath.IsAbs(folder) {
			if config.PathWithin(folder, path) {
				return true
			}
		} else if matchNames && strings.EqualFold(folder, filepath.Base(path)) {
			return true
		}
	}
	return false
}

func (s *Scanner) scanRoot(ctx context.Context, root string, evidence map[string]FolderEvidence, source *SourceResult) ([]string, SourceState, error) {
	var results []string
	if _, err := os.Stat(root); err != nil {
		return nil, SourceUnavailable, err
	}
	if s.excluded(root, false) {
		return results, SourceEmpty, nil
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, SourceUnavailable, err
	}

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return results, SourceCancelled, err
		}
		name := entry.Name()
		fullPath := filepath.Join(root, name)

		if s.excluded(fullPath, true) {
			continue
		}

		if !entry.IsDir() {
			ext := strings.ToLower(filepath.Ext(name))
			if videoExts[ext] {
				results = append(results, fullPath)
				source.VideoCount++
			}
		} else {
			largestVideo, folder, err := s.getLargestVideoInDir(ctx, fullPath)
			source.VideoCount += len(folder.MainVideos) + folder.AuxiliaryCount
			if err != nil {
				return results, SourceIncomplete, fmt.Errorf("scan directory %q: %w", fullPath, err)
			}
			if largestVideo != "" {
				results = append(results, largestVideo)
				if evidence != nil {
					evidence[largestVideo] = folder
				}
			}
		}
	}

	if len(results) == 0 {
		return results, SourceEmpty, nil
	}
	return results, SourceNonempty, nil
}

var auxiliaryVideo = regexp.MustCompile(`(?i)(?:^|[ ._-])(?:sample|trailers?|extras?|featurettes?)(?:[ ._-]*\d+)?$`)

func isAuxiliaryVideo(path, root string) bool {
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if auxiliaryVideo.MatchString(stem) {
		return true
	}
	for dir := filepath.Dir(path); dir != root; dir = filepath.Dir(dir) {
		switch strings.ToLower(filepath.Base(dir)) {
		case "sample", "samples", "trailer", "trailers", "extras", "featurettes":
			return true
		}
	}
	return false
}

// MainVideosInDir returns primary (non-auxiliary) video files inside dirPath.
func (s *Scanner) MainVideosInDir(ctx context.Context, dirPath string) ([]string, error) {
	_, evidence, err := s.getLargestVideoInDir(ctx, dirPath)
	if err != nil {
		return nil, err
	}
	return evidence.MainVideos, nil
}

func (s *Scanner) getLargestVideoInDir(ctx context.Context, dirPath string) (string, FolderEvidence, error) {
	var largestMain, largestAux string
	maxMainSize := int64(-1)
	maxAuxSize := int64(-1)
	var evidence FolderEvidence

	err := filepath.WalkDir(dirPath, func(path string, d os.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		if d.IsDir() && s.excluded(path, false) {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			ext := strings.ToLower(filepath.Ext(path))
			if videoExts[ext] {
				info, err := d.Info()
				if err != nil {
					return err
				}
				if isAuxiliaryVideo(path, dirPath) {
					evidence.AuxiliaryCount++
					if info.Size() > maxAuxSize {
						maxAuxSize = info.Size()
						largestAux = path
					}
				} else {
					evidence.MainVideos = append(evidence.MainVideos, path)
					if info.Size() > maxMainSize {
						maxMainSize = info.Size()
						largestMain = path
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		slog.Warn("walkdir_error", slog.String("dir", dirPath), slog.Any("error", err))
		return "", evidence, err
	}

	if largestMain != "" {
		return largestMain, evidence, nil
	}
	return largestAux, evidence, nil
}
