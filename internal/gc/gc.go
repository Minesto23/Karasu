package gc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/minesto/karasu/internal/auditlog"
	"github.com/minesto/karasu/internal/trash"
)

// Logger records structured audit log entries.
type Logger interface {
	Log(status auditlog.Status, format string, args ...any)
}

// Result summarizes a single garbage-collection pass.
type Result struct {
	Scanned int
	Cleaned int
	Errors  int
}

// Options configures a garbage Collector.
type Options struct {
	WatchDir   string
	TargetDirs []string
	MaxAge     time.Duration
	Interval   time.Duration
	UseTrash   bool
	DryRun     bool
	Trasher    trash.Trasher
	Logger     Logger
	Clock      func() time.Time
}

// Collector periodically removes or trashes stale files from configured directories.
type Collector struct {
	watchDir   string
	targetDirs []string
	maxAge     time.Duration
	interval   time.Duration
	useTrash   bool
	dryRun     bool
	trasher    trash.Trasher
	log        Logger
	now        func() time.Time
}

// New creates a Collector.
func New(opts Options) *Collector {
	dirs := make([]string, len(opts.TargetDirs))
	for i, d := range opts.TargetDirs {
		dirs[i] = filepath.Clean(d)
	}
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}
	return &Collector{
		watchDir:   filepath.Clean(opts.WatchDir),
		targetDirs: dirs,
		maxAge:     opts.MaxAge,
		interval:   opts.Interval,
		useTrash:   opts.UseTrash,
		dryRun:     opts.DryRun,
		trasher:    opts.Trasher,
		log:        opts.Logger,
		now:        clock,
	}
}

// Run executes one immediate GC pass and then repeats on interval until ctx is cancelled (FR-GC-4).
func (c *Collector) Run(ctx context.Context) {
	c.RunOnce()

	if c.interval <= 0 {
		return
	}
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.RunOnce()
		}
	}
}

// RunOnce scans every configured target directory non-recursively and cleans files older than MaxAge.
// Note (FR-GC-7): age is computed from file mtime; moved files preserve their original mtime.
func (c *Collector) RunOnce() Result {
	var res Result
	now := c.now()

	for _, dir := range c.targetDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			c.log.Log(auditlog.Error, "gc read %s: %v", c.rel(dir), err)
			res.Errors++
			continue
		}

		for _, entry := range entries {
			fullPath := filepath.Join(dir, entry.Name())
			info, err := os.Lstat(fullPath)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				c.log.Log(auditlog.Error, "gc stat %s: %v", c.rel(fullPath), err)
				res.Errors++
				continue
			}

			// Ignore subdirectories, symlinks, and non-regular files.
			if info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				continue
			}

			res.Scanned++
			age := now.Sub(info.ModTime())
			if age <= c.maxAge {
				continue
			}

			ageDays := int(age / (24 * time.Hour))
			relPath := c.rel(fullPath)

			if c.dryRun {
				action := "Deleted"
				if c.useTrash {
					action = "Moved to Trash"
				}
				c.log.Log(auditlog.Cleaned, "[dry-run] %s (Age: %dd) -> %s", relPath, ageDays, action)
				res.Cleaned++
				continue
			}

			if c.useTrash {
				if c.trasher == nil {
					c.log.Log(auditlog.Error, "gc trash %s: trasher unavailable", relPath)
					res.Errors++
					continue
				}
				if err := c.trasher.Trash(fullPath); err != nil {
					// FR-GC-5: never fall back to permanent delete when use_trash is true.
					c.log.Log(auditlog.Error, "gc trash %s: %v", relPath, err)
					res.Errors++
					continue
				}
				c.log.Log(auditlog.Cleaned, "%s (Age: %dd) -> Moved to Trash", relPath, ageDays)
				res.Cleaned++
				continue
			}

			if err := os.Remove(fullPath); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				c.log.Log(auditlog.Error, "gc delete %s: %v", relPath, err)
				res.Errors++
				continue
			}
			c.log.Log(auditlog.Cleaned, "%s (Age: %dd) -> Deleted", relPath, ageDays)
			res.Cleaned++
		}
	}

	return res
}

func (c *Collector) rel(path string) string {
	rel, err := filepath.Rel(c.watchDir, path)
	if err != nil {
		return path
	}
	return rel
}
