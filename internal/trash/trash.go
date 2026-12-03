package trash

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/minesto/karasu/internal/router"
)

// ErrCrossDevice is returned when moving a file to the home trash would cross
// filesystem boundaries and cross-device copying is disabled (FR-GC-5).
var ErrCrossDevice = errors.New("trash directory is on a different filesystem")

// Trasher moves a file to the user's trash.
type Trasher interface {
	Trash(path string) error
}

// Option configures a FreeDesktopTrasher.
type Option func(*FreeDesktopTrasher)

// WithTrashDir overrides the trash root directory (default: $XDG_DATA_HOME/Trash or ~/.local/share/Trash).
func WithTrashDir(dir string) Option {
	return func(t *FreeDesktopTrasher) {
		if dir != "" {
			t.trashDir = filepath.Clean(dir)
		}
	}
}

// WithClock overrides the clock used for DeletionDate timestamps.
func WithClock(fn func() time.Time) Option {
	return func(t *FreeDesktopTrasher) {
		if fn != nil {
			t.now = fn
		}
	}
}

// WithAllowCrossDevice controls whether Trash falls back to copy+remove when the
// trash directory is on another filesystem. Default is false (FR-GC-5).
func WithAllowCrossDevice(allow bool) Option {
	return func(t *FreeDesktopTrasher) {
		t.allowCrossDevice = allow
	}
}

// FreeDesktopTrasher implements the FreeDesktop.org Trash Specification 1.0.
type FreeDesktopTrasher struct {
	trashDir         string
	now              func() time.Time
	allowCrossDevice bool
}

// NewFreeDesktop creates a FreeDesktopTrasher.
func NewFreeDesktop(opts ...Option) (*FreeDesktopTrasher, error) {
	t := &FreeDesktopTrasher{
		now: time.Now,
	}
	for _, opt := range opts {
		opt(t)
	}
	if t.trashDir == "" {
		dir, err := DefaultTrashDir()
		if err != nil {
			return nil, err
		}
		t.trashDir = dir
	}
	return t, nil
}

// DefaultTrashDir resolves $XDG_DATA_HOME/Trash or ~/.local/share/Trash.
func DefaultTrashDir() (string, error) {
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(filepath.Clean(xdg), "Trash"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".local", "share", "Trash"), nil
}

// Trash moves path into Trash/files and writes the corresponding Trash/info/*.trashinfo metadata.
func (t *FreeDesktopTrasher) Trash(path string) error {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("abs path %q: %w", path, err)
	}
	absPath = filepath.Clean(absPath)

	srcInfo, err := os.Lstat(absPath)
	if err != nil {
		return fmt.Errorf("stat %q: %w", absPath, err)
	}

	filesDir := filepath.Join(t.trashDir, "files")
	infoDir := filepath.Join(t.trashDir, "info")
	if err := os.MkdirAll(filesDir, 0o700); err != nil {
		return fmt.Errorf("create trash files dir %q: %w", filesDir, err)
	}
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		return fmt.Errorf("create trash info dir %q: %w", infoDir, err)
	}

	if !t.allowCrossDevice {
		trashFilesInfo, err := os.Stat(filesDir)
		if err != nil {
			return fmt.Errorf("stat trash files dir %q: %w", filesDir, err)
		}
		srcStat, ok1 := srcInfo.Sys().(*syscall.Stat_t)
		dstStat, ok2 := trashFilesInfo.Sys().(*syscall.Stat_t)
		if ok1 && ok2 && srcStat.Dev != dstStat.Dev {
			return fmt.Errorf("%w: %s -> %s", ErrCrossDevice, absPath, filesDir)
		}
	}

	base := filepath.Base(absPath)
	trashName, infoPath, err := reserveTrashEntry(infoDir, filesDir, base)
	if err != nil {
		return fmt.Errorf("reserve trash entry for %q: %w", base, err)
	}

	// FreeDesktop spec: write .trashinfo before moving the file.
	content := fmt.Sprintf("[Trash Info]\nPath=%s\nDeletionDate=%s\n",
		EncodeTrashPath(absPath),
		t.now().Format("2006-01-02T15:04:05"),
	)
	if err := writeTrashInfo(infoPath, content); err != nil {
		_ = os.Remove(infoPath)
		return fmt.Errorf("write trashinfo %q: %w", infoPath, err)
	}

	dstFile := filepath.Join(filesDir, trashName)
	var moveErr error
	if t.allowCrossDevice {
		moveErr = router.MoveFile(absPath, dstFile)
	} else {
		moveErr = os.Rename(absPath, dstFile)
		if errors.Is(moveErr, syscall.EXDEV) {
			moveErr = fmt.Errorf("%w: %v", ErrCrossDevice, moveErr)
		}
	}
	if moveErr != nil {
		_ = os.Remove(infoPath)
		return fmt.Errorf("move %q to trash %q: %w", absPath, dstFile, moveErr)
	}

	return nil
}

// reserveTrashEntry atomically creates info/<name>.trashinfo with O_EXCL and ensures
// files/<name> is also unoccupied.
func reserveTrashEntry(infoDir, filesDir, base string) (trashName, infoPath string, err error) {
	for counter := 1; ; counter++ {
		if counter == 1 {
			trashName = base
		} else {
			trashName = fmt.Sprintf("%s.%d", base, counter)
		}
		infoPath = filepath.Join(infoDir, trashName+".trashinfo")
		filePath := filepath.Join(filesDir, trashName)

		if _, statErr := os.Lstat(filePath); statErr == nil {
			continue
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", "", statErr
		}

		f, openErr := os.OpenFile(infoPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(openErr, os.ErrExist) {
			continue
		}
		if openErr != nil {
			return "", "", openErr
		}
		if closeErr := f.Close(); closeErr != nil {
			_ = os.Remove(infoPath)
			return "", "", closeErr
		}
		return trashName, infoPath, nil
	}
}

func writeTrashInfo(infoPath, content string) error {
	f, err := os.OpenFile(infoPath, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// EncodeTrashPath percent-encodes each path segment while preserving '/' separators
// per the FreeDesktop.org Trash Specification 1.0.
func EncodeTrashPath(absPath string) string {
	parts := strings.Split(absPath, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}
