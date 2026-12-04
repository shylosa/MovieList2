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

func (s *Scanner) GetDiskFiles(ctx context.Context) ([]string, error) {
	return s.getDiskFiles(ctx, nil)
}

func (s *Scanner) GetDiskFilesWithEvidence(ctx context.Context) ([]string, map[string]FolderEvidence, error) {
	evidence := make(map[string]FolderEvidence)
	files, err := s.getDiskFiles(ctx, evidence)
	return files, evidence, err
}

func (s *Scanner) getDiskFiles(ctx context.Context, evidence map[string]FolderEvidence) ([]string, error) {
	var results []string
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	roots := s.cfg.ScanRoots()
	if len(roots) == 0 {
		return nil, fmt.Errorf("Не вибрано жодної папки для сканування")
	}
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		files, err := s.scanRoot(ctx, root, evidence)
		if err != nil {
			return nil, err
		}
		results = append(results, files...)
	}
	slog.Info("disk_scan_completed", slog.Int("total_files", len(results)))
	return results, nil
}

func (s *Scanner) excluded(path string, matchNames bool) bool {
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

func (s *Scanner) scanRoot(ctx context.Context, root string, evidence map[string]FolderEvidence) ([]string, error) {
	var results []string
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil, err
	}
	if s.excluded(root, false) {
		return results, nil
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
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
			}
		} else {
			largestVideo, folder, err := s.getLargestVideoInDir(ctx, fullPath)
			if err != nil {
				return nil, fmt.Errorf("scan directory %q: %w", fullPath, err)
			}
			if largestVideo != "" {
				results = append(results, largestVideo)
				if evidence != nil {
					evidence[largestVideo] = folder
				}
			}
		}
	}

	return results, nil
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

func (s *Scanner) getLargestVideoInDir(ctx context.Context, dirPath string) (string, FolderEvidence, error) {
	var largestVideo string
	var maxSize int64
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
				if isAuxiliaryVideo(path, dirPath) {
					evidence.AuxiliaryCount++
				} else {
					evidence.MainVideos = append(evidence.MainVideos, path)
				}
				info, err := d.Info()
				if err == nil && info.Size() > maxSize {
					maxSize = info.Size()
					largestVideo = path
				}
			}
		}
		return nil
	})
	if err != nil {
		slog.Warn("walkdir_error", slog.String("dir", dirPath), slog.Any("error", err))
		return "", FolderEvidence{}, err
	}

	return largestVideo, evidence, nil
}
