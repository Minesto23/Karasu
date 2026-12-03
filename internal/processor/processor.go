package processor

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/minesto/karasu/internal/auditlog"
	"github.com/minesto/karasu/internal/router"
)

// Detector identifies a file's normalized MIME type from its header bytes.
type Detector interface {
	Detect(path string) (string, error)
}

// Mover resolves destinations and safely moves files.
type Mover interface {
	DestFor(mime string) string
	RouteTo(srcPath, destDir string) (router.Result, error)
}

// Logger records structured audit log entries.
type Logger interface {
	Log(status auditlog.Status, format string, args ...any)
}

// Options configures a Processor.
type Options struct {
	WatchDir          string
	LogFile           string
	IgnoredExtensions map[string]struct{}
	ExtensionFallback bool
	ExtMap            map[string]string
	Detector          Detector
	Mover             Mover
	Logger            Logger
}

// Processor filters, detects, routes, and logs files in watchDir.
type Processor struct {
	watchDir          string
	logPath           string
	ignored           map[string]struct{}
	extensionFallback bool
	extMap            map[string]string
	sortedExts        []string // longest-first so compound suffixes match before single suffixes
	det               Detector
	mover             Mover
	log               Logger
}

// New creates a Processor.
func New(opts Options) *Processor {
	ignored := make(map[string]struct{}, len(opts.IgnoredExtensions))
	for k := range opts.IgnoredExtensions {
		ignored[strings.ToLower(k)] = struct{}{}
	}
	extMap := make(map[string]string, len(opts.ExtMap))
	sortedExts := make([]string, 0, len(opts.ExtMap))
	for k, v := range opts.ExtMap {
		lk := strings.ToLower(k)
		extMap[lk] = filepath.Clean(v)
		sortedExts = append(sortedExts, lk)
	}
	sort.Slice(sortedExts, func(i, j int) bool {
		if len(sortedExts[i]) != len(sortedExts[j]) {
			return len(sortedExts[i]) > len(sortedExts[j])
		}
		return sortedExts[i] < sortedExts[j]
	})

	return &Processor{
		watchDir:          filepath.Clean(opts.WatchDir),
		logPath:           filepath.Clean(opts.LogFile),
		ignored:           ignored,
		extensionFallback: opts.ExtensionFallback,
		extMap:            extMap,
		sortedExts:        sortedExts,
		det:               opts.Detector,
		mover:             opts.Mover,
		log:               opts.Logger,
	}
}

// Process filters, inspects, moves, and audit-logs a single file path.
func (p *Processor) Process(path string) {
	cleanPath := filepath.Clean(path)

	// NFR-S3: only operate on direct children of watchDir.
	if filepath.Dir(cleanPath) != p.watchDir {
		return
	}

	// NFR-S2: use Lstat so symlinks are never followed.
	info, err := os.Lstat(cleanPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		p.log.Log(auditlog.Error, "stat %s: %v", filepath.Base(cleanPath), err)
		return
	}

	if p.ShouldSkip(cleanPath, info) {
		return
	}

	base := filepath.Base(cleanPath)
	mime, err := p.det.Detect(cleanPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		p.log.Log(auditlog.Error, "detect %s: %v", base, err)
		return
	}

	destDir := p.resolveDestination(base, mime)
	res, err := p.mover.RouteTo(cleanPath, destDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		p.log.Log(auditlog.Error, "move %s (%s): %v", base, mime, err)
		return
	}

	relDest, relErr := filepath.Rel(p.watchDir, res.Dest)
	if relErr != nil {
		relDest = res.Dest
	}

	status := auditlog.Sorted
	if res.Renamed {
		status = auditlog.Renamed
	}
	if res.DryRun {
		p.log.Log(status, "[dry-run] %s (%s) -> %s", base, mime, relDest)
		return
	}
	p.log.Log(status, "%s (%s) -> %s", base, mime, relDest)
}

// SweepExisting processes all pre-existing direct child files in watchDir (FR-WATCH-6).
func (p *Processor) SweepExisting() error {
	entries, err := os.ReadDir(p.watchDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		p.Process(filepath.Join(p.watchDir, entry.Name()))
	}
	return nil
}

// ShouldSkip evaluates all filtering rules (FR-FILTER-1..4, FR-WATCH-5, NFR-S2..S3).
func (p *Processor) ShouldSkip(path string, info fs.FileInfo) bool {
	cleanPath := filepath.Clean(path)
	if filepath.Dir(cleanPath) != p.watchDir {
		return true
	}
	if info == nil {
		return true
	}
	// Ignore directories, symlinks, FIFOs, sockets, device nodes.
	if info.IsDir() || info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return true
	}
	// Ignore the audit log file and its rotated backups.
	if p.isLogFile(cleanPath) {
		return true
	}

	base := filepath.Base(cleanPath)
	// Ignore hidden dotfiles.
	if strings.HasPrefix(base, ".") {
		return true
	}
	// Ignore partial-download extensions (case-insensitive).
	lowerBase := strings.ToLower(base)
	for ext := range p.ignored {
		if strings.HasSuffix(lowerBase, ext) {
			return true
		}
	}
	// FR-FILTER-4: ignore zero-byte files until they have content.
	if info.Size() == 0 {
		return true
	}
	return false
}

func (p *Processor) isLogFile(cleanPath string) bool {
	if cleanPath == p.logPath {
		return true
	}
	prefix := p.logPath + "."
	if strings.HasPrefix(cleanPath, prefix) {
		suffix := cleanPath[len(prefix):]
		if suffix != "" && isAllDigits(suffix) {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (p *Processor) resolveDestination(baseName, mime string) string {
	if p.extensionFallback && len(p.sortedExts) > 0 {
		lower := strings.ToLower(baseName)
		if isGenericMIME(mime) {
			for _, ext := range p.sortedExts {
				if len(lower) > len(ext) && strings.HasSuffix(lower, ext) {
					return p.extMap[ext]
				}
			}
		} else if isCompressionContainerMIME(mime) {
			// Allow compound archive/package extensions (e.g. .pkg.tar.zst) to route to Installers
			// instead of Archives while never overriding concrete formats with single extensions.
			for _, ext := range p.sortedExts {
				if strings.Count(ext, ".") >= 2 && len(lower) > len(ext) && strings.HasSuffix(lower, ext) {
					return p.extMap[ext]
				}
			}
		}
	}
	return p.mover.DestFor(mime)
}

func isGenericMIME(mime string) bool {
	switch mime {
	case "text/plain", "application/octet-stream":
		return true
	default:
		return false
	}
}

func isCompressionContainerMIME(mime string) bool {
	switch mime {
	case "application/zstd", "application/gzip", "application/x-gzip", "application/x-xz", "application/x-bzip2":
		return true
	default:
		return false
	}
}
