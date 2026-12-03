package auditlog

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoggerFormattingAndPermissions(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "karasu.log")

	fixed := time.Date(2026, 12, 3, 10, 15, 4, 0, time.UTC)
	l, err := New(logPath, WithClock(func() time.Time { return fixed }), WithRotation(0, 0))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	l.Log(Karasu, "Daemon started.")
	l.Log(Sorted, "invoice_nov.pdf (application/pdf) -> Documents/invoice_nov.pdf")
	l.Log(Cleaned, "Software/Installers/discord.pkg.tar.zst (Age: 8d) -> Moved to Trash")

	if err := l.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("permissions = %o, want 0600", perm)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"[2026-12-03 10:15:04] [KARASU ] Daemon started.",
		"[2026-12-03 10:15:04] [SORTED ] invoice_nov.pdf (application/pdf) -> Documents/invoice_nov.pdf",
		"[2026-12-03 10:15:04] [CLEANED] Software/Installers/discord.pkg.tar.zst (Age: 8d) -> Moved to Trash",
		"",
	}, "\n")
	if string(raw) != want {
		t.Fatalf("log content mismatch:\ngot:\n%s\nwant:\n%s", string(raw), want)
	}
}

func TestLoggerConcurrency(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "karasu.log")
	l, err := New(logPath, WithRotation(0, 0))
	if err != nil {
		t.Fatal(err)
	}

	const goroutines = 50
	const perG = 20
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perG; i++ {
				l.Log(Sorted, "worker-%02d item-%02d -> Documents/file.pdf", id, i)
			}
		}(g)
	}
	wg.Wait()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != goroutines*perG {
		t.Fatalf("got %d lines, want %d", len(lines), goroutines*perG)
	}
	for i, line := range lines {
		if !strings.Contains(line, "[SORTED ]") || !strings.HasPrefix(line, "[") {
			t.Fatalf("corrupted line %d: %q", i, line)
		}
	}
}

func TestLoggerRotation(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "karasu.log")
	l, err := New(logPath, WithRotation(150, 2))
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 15; i++ {
		l.Log(Sorted, "entry-%02d some payload to trigger rotation quickly", i)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"karasu.log", "karasu.log.1", "karasu.log.2"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("expected rotated file %s to exist: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "karasu.log.3")); !os.IsNotExist(err) {
		t.Fatalf("expected karasu.log.3 not to exist with maxBackups=2")
	}
}
