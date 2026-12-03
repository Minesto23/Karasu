package router

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// compoundExtensions are checked longest-first before falling back to filepath.Ext.
var compoundExtensions = []string{
	".pkg.tar.zst",
	".pkg.tar.xz",
	".pkg.tar.gz",
	".pkg.tar.bz2",
	".tar.gz",
	".tar.xz",
	".tar.bz2",
	".tar.zst",
	".tar.lz4",
	".tar.lz",
}

// Result describes the outcome of routing a file.
type Result struct {
	Dest    string
	Renamed bool
	DryRun  bool
}

// Router resolves destination folders, handles filename collisions safely, and moves files.
type Router struct {
	mimeMap  map[string]string
	fallback string
	dryRun   bool
}

// New creates a Router from a MIME -> destination map and a fallback directory.
func New(mimeMap map[string]string, fallbackDir string, dryRun bool) *Router {
	copied := make(map[string]string, len(mimeMap))
	for k, v := range mimeMap {
		copied[strings.ToLower(strings.TrimSpace(k))] = filepath.Clean(v)
	}
	return &Router{
		mimeMap:  copied,
		fallback: filepath.Clean(fallbackDir),
		dryRun:   dryRun,
	}
}

// DestFor returns the target directory for the given normalized MIME type.
func (r *Router) DestFor(mime string) string {
	if dest, ok := r.mimeMap[strings.ToLower(strings.TrimSpace(mime))]; ok {
		return dest
	}
	return r.fallback
}

// Route moves srcPath into the destination directory determined by mime.
func (r *Router) Route(srcPath, mime string) (Result, error) {
	return r.RouteTo(srcPath, r.DestFor(mime))
}

// RouteTo moves srcPath into destDir with race-safe collision avoidance (FR-ROUTE-3, FR-ROUTE-7).
func (r *Router) RouteTo(srcPath, destDir string) (Result, error) {
	baseName := filepath.Base(srcPath)
	stem, ext := SplitName(baseName)
	destDir = filepath.Clean(destDir)

	if r.dryRun {
		dst, renamed, err := findFreeDryRun(destDir, stem, ext)
		if err != nil {
			return Result{}, err
		}
		return Result{Dest: dst, Renamed: renamed, DryRun: true}, nil
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("ensure destination dir %q: %w", destDir, err)
	}

	dst, renamed, err := reserveFreePath(destDir, stem, ext)
	if err != nil {
		return Result{}, fmt.Errorf("reserve destination for %q: %w", baseName, err)
	}

	if err := MoveFile(srcPath, dst); err != nil {
		// Clean up the reserved placeholder if the move failed.
		_ = os.Remove(dst)
		return Result{}, fmt.Errorf("move %q to %q: %w", srcPath, dst, err)
	}

	return Result{Dest: dst, Renamed: renamed, DryRun: false}, nil
}

// SplitName separates a filename into its stem and extension, preserving known compound suffixes.
func SplitName(name string) (stem, ext string) {
	if name == "" {
		return "", ""
	}
	lower := strings.ToLower(name)
	for _, c := range compoundExtensions {
		if len(name) > len(c) && strings.HasSuffix(lower, c) {
			idx := len(name) - len(c)
			// Avoid treating a leading dot as an extension for dotfiles like ".tar.gz".
			if idx > 0 && name[:idx] != "." {
				return name[:idx], name[idx:]
			}
		}
	}

	ext = filepath.Ext(name)
	// Preserve dotfiles without another extension (e.g., ".bashrc" -> stem=".bashrc", ext="").
	if ext == name {
		return name, ""
	}
	return name[:len(name)-len(ext)], ext
}

func candidatePath(destDir, stem, ext string, counter int) string {
	if counter == 0 {
		return filepath.Join(destDir, stem+ext)
	}
	return filepath.Join(destDir, fmt.Sprintf("%s (%d)%s", stem, counter, ext))
}

func findFreeDryRun(destDir, stem, ext string) (string, bool, error) {
	for counter := 0; ; counter++ {
		cand := candidatePath(destDir, stem, ext, counter)
		_, err := os.Lstat(cand)
		if errors.Is(err, os.ErrNotExist) {
			return cand, counter > 0, nil
		}
		if err != nil {
			return "", false, fmt.Errorf("stat %q: %w", cand, err)
		}
	}
}

// reserveFreePath atomically creates a placeholder using O_CREATE|O_EXCL to eliminate TOCTOU races.
func reserveFreePath(destDir, stem, ext string) (string, bool, error) {
	for counter := 0; ; counter++ {
		cand := candidatePath(destDir, stem, ext, counter)
		f, err := os.OpenFile(cand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", false, err
		}
		if closeErr := f.Close(); closeErr != nil {
			_ = os.Remove(cand)
			return "", false, closeErr
		}
		return cand, counter > 0, nil
	}
}

// MoveFile renames src to dst, falling back to CopyThenRemove on cross-device (EXDEV) errors.
func MoveFile(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil {
		return nil
	}
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	return CopyThenRemove(src, dst)
}

// CopyThenRemove copies src to dst with fsync, preserves permissions and timestamps, then removes src.
func CopyThenRemove(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open source %q: %w", src, err)
	}
	defer srcFile.Close()

	info, err := srcFile.Stat()
	if err != nil {
		return fmt.Errorf("stat source %q: %w", src, err)
	}

	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return fmt.Errorf("open destination %q: %w", dst, err)
	}

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		_ = dstFile.Close()
		_ = os.Remove(dst)
		return fmt.Errorf("copy %q -> %q: %w", src, dst, err)
	}
	if err := dstFile.Sync(); err != nil {
		_ = dstFile.Close()
		_ = os.Remove(dst)
		return fmt.Errorf("fsync %q: %w", dst, err)
	}
	if err := dstFile.Close(); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("close %q: %w", dst, err)
	}

	_ = os.Chmod(dst, info.Mode().Perm())
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	_ = srcFile.Close()

	if err := os.Remove(src); err != nil {
		return fmt.Errorf("remove source %q after copy: %w", src, err)
	}
	return nil
}
