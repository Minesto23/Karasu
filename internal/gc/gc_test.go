package gc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minesto/karasu/internal/auditlog"
	"github.com/minesto/karasu/internal/trash"
)

type fakeTrasher struct {
	mu      sync.Mutex
	trashed []string
	err     error
}

func (f *fakeTrasher) Trash(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.trashed = append(f.trashed, path)
	return os.Remove(path)
}

type fakeLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *fakeLogger) Log(s auditlog.Status, format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf("[%-7s] %s", s, fmt.Sprintf(format, args...)))
}

func TestGCAgeThresholdAndTrash(t *testing.T) {
	watchDir := t.TempDir()
	installers := filepath.Join(watchDir, "Software", "Installers")
	otherDir := filepath.Join(watchDir, "Documents")
	if err := os.MkdirAll(installers, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	oldFile := filepath.Join(installers, "discord-0.0.75.pkg.tar.zst")
	newFile := filepath.Join(installers, "recent.deb")
	untouchedDoc := filepath.Join(otherDir, "ancient.pdf")

	for _, p := range []string{oldFile, newFile, untouchedDoc} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// AC-4: 8 days old -> cleaned; 6 days old -> untouched
	eightDaysAgo := now.Add(-8 * 24 * time.Hour)
	sixDaysAgo := now.Add(-6 * 24 * time.Hour)
	_ = os.Chtimes(oldFile, eightDaysAgo, eightDaysAgo)
	_ = os.Chtimes(newFile, sixDaysAgo, sixDaysAgo)
	_ = os.Chtimes(untouchedDoc, eightDaysAgo, eightDaysAgo)

	ft := &fakeTrasher{}
	fl := &fakeLogger{}

	col := New(Options{
		WatchDir:   watchDir,
		TargetDirs: []string{installers},
		MaxAge:     7 * 24 * time.Hour,
		Interval:   time.Hour,
		UseTrash:   true,
		Trasher:    ft,
		Logger:     fl,
		Clock:      func() time.Time { return now },
	})

	res := col.RunOnce()
	if res.Scanned != 2 || res.Cleaned != 1 || res.Errors != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatal("8-day-old installer should have been trashed")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatal("6-day-old installer should remain")
	}
	if _, err := os.Stat(untouchedDoc); err != nil {
		t.Fatal("file outside target_dirs should remain")
	}

	joined := strings.Join(fl.lines, "\n")
	if !strings.Contains(joined, "[CLEANED] Software/Installers/discord-0.0.75.pkg.tar.zst (Age: 8d) -> Moved to Trash") {
		t.Fatalf("unexpected log output:\n%s", joined)
	}
}

func TestGCTrashErrorDoesNotDelete(t *testing.T) {
	watchDir := t.TempDir()
	installers := filepath.Join(watchDir, "Software", "Installers")
	if err := os.MkdirAll(installers, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oldFile := filepath.Join(installers, "app.deb")
	if err := os.WriteFile(oldFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(oldFile, now.Add(-10*24*time.Hour), now.Add(-10*24*time.Hour))

	ft := &fakeTrasher{err: fmt.Errorf("failed: %w", trash.ErrCrossDevice)}
	fl := &fakeLogger{}

	col := New(Options{
		WatchDir:   watchDir,
		TargetDirs: []string{installers},
		MaxAge:     7 * 24 * time.Hour,
		UseTrash:   true,
		Trasher:    ft,
		Logger:     fl,
		Clock:      func() time.Time { return now },
	})

	res := col.RunOnce()
	if res.Errors != 1 || res.Cleaned != 0 {
		t.Fatalf("expected 1 error and 0 cleaned, got %+v", res)
	}
	// FR-GC-5: must NOT permanently delete when Trash fails.
	if _, err := os.Stat(oldFile); err != nil {
		t.Fatalf("file must not be deleted when Trash fails: %v", err)
	}
	if !strings.Contains(strings.Join(fl.lines, "\n"), "[ERROR  ]") {
		t.Fatalf("expected ERROR log entry, got %v", fl.lines)
	}
}

func TestGCRunStopsOnCancel(t *testing.T) {
	dir := t.TempDir()
	col := New(Options{
		WatchDir:   dir,
		TargetDirs: []string{dir},
		MaxAge:     24 * time.Hour,
		Interval:   20 * time.Millisecond,
		UseTrash:   false,
		Logger:     &fakeLogger{},
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		col.Run(ctx)
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("GC Run did not stop on context cancel")
	}
}
