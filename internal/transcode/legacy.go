package transcode

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func catalogIDLike(name string) bool {
	if len(name) != 36 {
		return false
	}
	for i, ch := range name {
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return false
			}
		default:
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
				return false
			}
		}
	}
	return true
}

func (s *Service) recoverLegacyTmp(ctx context.Context) error {
	tmp := filepath.Join(s.cfg.DataDir, "tmp")
	entries, err := os.ReadDir(tmp)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case name == "trash" && entry.IsDir():
			s.restoreLegacyTrash(ctx, filepath.Join(tmp, name))
		case strings.HasPrefix(name, "old-"):
			rest := strings.TrimPrefix(name, "old-")
			if len(rest) < 37 || !catalogIDLike(rest[:36]) {
				continue
			}
			if _, err := strconv.ParseInt(rest[37:], 10, 64); err != nil {
				continue
			}
			s.restoreLegacyLibrary(ctx, rest[:36], filepath.Join(tmp, name))
		case strings.HasPrefix(name, "orig-backup-"):
			slog.Warn("legacy original backup kept for manual inspection", "path", filepath.Join(tmp, name))
		}
	}
	return nil
}

func (s *Service) restoreLegacyTrash(ctx context.Context, root string) {
	var candidates []string
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() && catalogIDLike(entry.Name()) {
			candidates = append(candidates, path)
			return filepath.SkipDir
		}
		return nil
	})
	for _, path := range candidates {
		s.restoreLegacyTrack(ctx, filepath.Base(path), path)
	}
}

func (s *Service) restoreLegacyLibrary(ctx context.Context, trackID, path string) {
	s.restoreLegacyTrack(ctx, trackID, path)
}

func (s *Service) restoreLegacyTrack(ctx context.Context, trackID, path string) {
	track, err := s.catalog.Track(ctx, trackID)
	if err != nil {
		slog.Warn("legacy tmp directory has no matching track, kept", "path", path)
		return
	}
	libraryDir := filepath.Join(s.cfg.DataDir, "library", filepath.FromSlash(track.LibraryPath))
	if _, err := os.Stat(libraryDir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(libraryDir), 0o755); err == nil {
			if err := os.Rename(path, libraryDir); err == nil {
				slog.Warn("restored legacy library files", "track", trackID, "from", path, "to", libraryDir)
				return
			}
		}
	}
	originalDir := filepath.Join(s.cfg.DataDir, "originals", trackID)
	if track.OriginalKept && track.OriginalPath != "" {
		if _, err := os.Stat(originalDir); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(filepath.Dir(originalDir), 0o755); err == nil {
				if err := os.Rename(path, originalDir); err == nil {
					slog.Warn("restored legacy original files", "track", trackID, "from", path, "to", originalDir)
					return
				}
			}
		}
	}
	slog.Warn("legacy tmp directory could not be matched safely, kept", "path", path, "track", trackID)
}
