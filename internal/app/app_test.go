package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minesto/karasu/internal/config"
	"github.com/minesto/karasu/internal/trash"
)

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for file %s", path)
}

func TestAppEndToEndDaemon(t *testing.T) {
	root := t.TempDir()
	watchDir := filepath.Join(root, "Downloads")
	trashDir := filepath.Join(root, "Trash")
	cfgPath := filepath.Join(root, "config.toml")

	cfgText := fmt.Sprintf(`
[general]
watch_dir = %q
log_file = %q
fallback_dir = %q
debounce_seconds = 0.05
use_trash = true
header_bytes = 2048
ignored_extensions = [".crdownload", ".part"]
extension_fallback = true

[gc]
enabled = true
check_interval_hours = 1
max_age_days = 7
target_dirs = [%q]

[rules.documents]
destination = %q
mimes = ["application/pdf", "text/plain"]
extensions = [".md", ".txt"]

[rules.images]
destination = %q
mimes = ["image/png"]

[rules.installers]
destination = %q
mimes = ["application/vnd.debian.binary-package"]
extensions = [".pkg.tar.zst"]
`,
		watchDir,
		filepath.Join(watchDir, "karasu.log"),
		filepath.Join(watchDir, "Misc"),
		filepath.Join(watchDir, "Software", "Installers"),
		filepath.Join(watchDir, "Documents"),
		filepath.Join(watchDir, "Images"),
		filepath.Join(watchDir, "Software", "Installers"),
	)

	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load config: %v", err)
	}

	// Pre-populate files BEFORE startup (AC-7 startup sweep + AC-4 startup GC).
	if err := os.MkdirAll(filepath.Join(watchDir, "Software", "Installers"), 0o755); err != nil {
		t.Fatal(err)
	}
	preExisting := filepath.Join(watchDir, "preexisting.pdf")
	if err := os.WriteFile(preExisting, []byte("%PDF-1.5\npre\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	staleInstaller := filepath.Join(watchDir, "Software", "Installers", "old-app.pkg.tar.zst")
	if err := os.WriteFile(staleInstaller, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-9 * 24 * time.Hour)
	if err := os.Chtimes(staleInstaller, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	tr, err := trash.NewFreeDesktop(trash.WithTrashDir(trashDir))
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(Options{
		Config:     cfg,
		ConfigPath: cfgPath,
		Workers:    2,
		DiagLogger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Trasher:    tr,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- a.Run(ctx)
	}()

	// Verify startup sweep (AC-7) & startup GC (AC-4).
	waitForFile(t, filepath.Join(watchDir, "Documents", "preexisting.pdf"), 2*time.Second)
	waitForFile(t, filepath.Join(trashDir, "files", "old-app.pkg.tar.zst"), 2*time.Second)

	// Drop a live PNG file while daemon is watching.
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R'}
	if err := os.WriteFile(filepath.Join(watchDir, "shot.png"), pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, filepath.Join(watchDir, "Images", "shot.png"), 2*time.Second)

	// Simulate Chrome .crdownload -> rename -> PDF with collision.
	part := filepath.Join(watchDir, "preexisting.pdf.crdownload")
	if err := os.WriteFile(part, []byte("%PDF-1.5\ndup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := os.Rename(part, filepath.Join(watchDir, "preexisting.pdf")); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, filepath.Join(watchDir, "Documents", "preexisting (1).pdf"), 2*time.Second)

	// Shutdown cleanly.
	cancel()
	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("App.Run returned error: %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("App.Run did not shut down cleanly")
	}

	logBytes, err := os.ReadFile(filepath.Join(watchDir, "karasu.log"))
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(logBytes)
	for _, want := range []string{
		"[KARASU ] Daemon started.",
		"[SORTED ] preexisting.pdf (application/pdf) -> Documents/preexisting.pdf",
		"[SORTED ] shot.png (image/png) -> Images/shot.png",
		"[RENAMED] preexisting.pdf (application/pdf) -> Documents/preexisting (1).pdf",
		"[CLEANED] Software/Installers/old-app.pkg.tar.zst",
		"[KARASU ] Daemon stopped.",
	} {
		if !strings.Contains(logStr, want) {
			t.Errorf("audit log missing %q:\n%s", want, logStr)
		}
	}
}
