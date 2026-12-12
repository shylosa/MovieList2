package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"movielist-app/internal/config"
)

func TestGetDiskFilesEmptyDirectory(t *testing.T) {
	root := t.TempDir()
	s := NewScanner(&config.Config{MediaFolderPath: root})

	files, err := s.GetDiskFiles(context.Background())
	if err != nil {
		t.Fatalf("GetDiskFiles() error = %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("GetDiskFiles() returned %d files, want 0", len(files))
	}
}

func TestGetDiskFilesReturnsLargestVideoPerDirectory(t *testing.T) {
	root := t.TempDir()
	releaseDir := filepath.Join(root, "Release")
	if err := os.Mkdir(releaseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(releaseDir, "sample.mkv")
	large := filepath.Join(releaseDir, "movie.mp4")
	if err := os.WriteFile(small, []byte("small"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(large, []byte("larger-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewScanner(&config.Config{MediaFolderPath: root})

	files, err := s.GetDiskFiles(context.Background())
	if err != nil {
		t.Fatalf("GetDiskFiles() error = %v", err)
	}
	if len(files) != 1 || files[0] != large {
		t.Fatalf("GetDiskFiles() = %v, want [%s]", files, large)
	}
}

func TestGetDiskFilesHonorsCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := NewScanner(&config.Config{MediaFolderPath: t.TempDir()})

	_, err := s.GetDiskFiles(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("GetDiskFiles() error = %v, want context.Canceled", err)
	}
}

func TestGetLargestVideoInDirReturnsWalkError(t *testing.T) {
	s := NewScanner(&config.Config{})
	missing := filepath.Join(t.TempDir(), "missing")

	_, _, err := s.getLargestVideoInDir(context.Background(), missing)
	if err == nil {
		t.Fatal("getLargestVideoInDir() error = nil, want walk error")
	}
}

func TestGetLargestVideoInDirPrefersMainOverLargerAuxiliary(t *testing.T) {
	root := t.TempDir()
	showDir := filepath.Join(root, "Show.S01")
	extrasDir := filepath.Join(showDir, "Extras")
	if err := os.MkdirAll(extrasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	episode := filepath.Join(showDir, "Show.S01E01.mkv")
	hugeExtra := filepath.Join(extrasDir, "huge.mkv")
	if err := os.WriteFile(episode, []byte("episode"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hugeExtra, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}

	s := NewScanner(&config.Config{MediaFolderPath: root})
	files, evidence, err := s.GetDiskFilesWithEvidence(context.Background())
	if err != nil {
		t.Fatalf("GetDiskFilesWithEvidence() error = %v", err)
	}
	if len(files) != 1 || files[0] != episode {
		t.Fatalf("GetDiskFilesWithEvidence() = %v, want [%s]", files, episode)
	}
	if ev := evidence[episode]; len(ev.MainVideos) != 1 || ev.AuxiliaryCount != 1 {
		t.Fatalf("evidence = %+v, want 1 main and 1 aux", ev)
	}
}

func TestGetLargestVideoInDirFallsBackToAuxiliaryAndAcceptsZeroByteVideo(t *testing.T) {
	root := t.TempDir()
	auxOnlyDir := filepath.Join(root, "AuxOnly")
	extrasDir := filepath.Join(auxOnlyDir, "Extras")
	zeroDir := filepath.Join(root, "ZeroByte")
	if err := os.MkdirAll(extrasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(zeroDir, 0o755); err != nil {
		t.Fatal(err)
	}
	auxFile := filepath.Join(extrasDir, "trailer.mkv")
	zeroFile := filepath.Join(zeroDir, "empty.mkv")
	if err := os.WriteFile(auxFile, []byte("trailer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zeroFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	s := NewScanner(&config.Config{MediaFolderPath: root})
	files, _, sources, err := s.GetDiskSnapshot(context.Background())
	if err != nil {
		t.Fatalf("GetDiskSnapshot() error = %v", err)
	}
	if len(sources) != 1 || sources[0].State != SourceNonempty || sources[0].Files != 2 {
		t.Fatalf("sources = %+v, want 1 nonempty source with 2 files", sources)
	}
	found := map[string]bool{}
	for _, f := range files {
		found[f] = true
	}
	if !found[auxFile] || !found[zeroFile] {
		t.Fatalf("GetDiskSnapshot() files = %v, want %q and %q", files, auxFile, zeroFile)
	}
}
