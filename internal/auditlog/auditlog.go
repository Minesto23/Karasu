package auditlog

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Status represents the fixed-width audit log category tag.
type Status string

const (
	Karasu  Status = "KARASU"
	Sorted  Status = "SORTED"
	Renamed Status = "RENAMED"
	Cleaned Status = "CLEANED"
	Error   Status = "ERROR"
)

const (
	timeLayout = "2006-01-02 15:04:05"
	filePerm   = 0o600
)

// Option configures an audit Logger.
type Option func(*Logger)

// WithClock overrides the clock used for timestamps (primarily for tests).
func WithClock(fn func() time.Time) Option {
	return func(l *Logger) {
		if fn != nil {
			l.now = fn
		}
	}
}

// WithRotation configures size-based log rotation. Setting maxBytes <= 0 disables rotation.
func WithRotation(maxBytes int64, maxBackups int) Option {
	return func(l *Logger) {
		l.maxBytes = maxBytes
		if maxBackups < 0 {
			maxBackups = 0
		}
		l.maxBackups = maxBackups
	}
}

// Logger writes formatted, concurrency-safe audit entries to a file.
type Logger struct {
	mu         sync.Mutex
	path       string
	f          *os.File
	size       int64
	maxBytes   int64
	maxBackups int
	now        func() time.Time
	closed     bool
}

// New opens or creates the audit log file with mode 0600 (NFR-S6).
func New(path string, opts ...Option) (*Logger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create audit log dir: %w", err)
	}

	l := &Logger{
		path:       path,
		maxBytes:   5 * 1024 * 1024,
		maxBackups: 3,
		now:        time.Now,
	}
	for _, opt := range opts {
		opt(l)
	}

	if err := l.openFile(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Logger) openFile() error {
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, filePerm)
	if err != nil {
		return fmt.Errorf("open audit log %q: %w", l.path, err)
	}
	// Ensure restrictive permissions even if the file already existed with wider umask.
	_ = f.Chmod(filePerm)

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("stat audit log %q: %w", l.path, err)
	}
	l.f = f
	l.size = info.Size()
	return nil
}

// Log writes a single formatted line: [YYYY-MM-DD HH:MM:SS] [STATUS ] message.
func (l *Logger) Log(status Status, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	line := fmt.Sprintf("[%s] [%-7s] %s\n", l.now().Format(timeLayout), status, msg)

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed || l.f == nil {
		return
	}

	if l.maxBytes > 0 && l.size+int64(len(line)) > l.maxBytes && l.size > 0 {
		_ = l.rotateLocked()
	}

	n, err := l.f.WriteString(line)
	if err == nil {
		l.size += int64(n)
	}
}

func (l *Logger) rotateLocked() error {
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}

	if l.maxBackups == 0 {
		_ = os.Remove(l.path)
		return l.openFile()
	}

	// Shift karasu.log.(N-1) -> karasu.log.N down to karasu.log.1
	for i := l.maxBackups; i >= 1; i-- {
		dst := fmt.Sprintf("%s.%d", l.path, i)
		var src string
		if i == 1 {
			src = l.path
		} else {
			src = fmt.Sprintf("%s.%d", l.path, i-1)
		}
		if _, err := os.Stat(src); err == nil {
			_ = os.Rename(src, dst)
		}
	}

	return l.openFile()
}

// Path returns the active log file path.
func (l *Logger) Path() string {
	return l.path
}

// Close flushes and closes the underlying log file.
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed {
		return nil
	}
	l.closed = true
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
