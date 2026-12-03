package processor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/minesto/karasu/internal/auditlog"
	"github.com/minesto/karasu/internal/detect"
	"github.com/minesto/karasu/internal/router"
)

type memLogger struct {
	mu      sync.Mutex
	entries []string
}

func (m *memLogger) Log(s auditlog.Status, format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, fmt.Sprintf("[%-7s] %s", s, fmt.Sprintf(format, args...)))
}

func (m *memLogger) joined() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(m.entries, "\n")
}

func TestProcessorAcceptanceCriteria(t *testing.T) {
	watchDir := t.TempDir()
	logPath := filepath.Join(watchDir, "karasu.log")

	docsDir := filepath.Join(watchDir, "Documents")
	archivesDir := filepath.Join(watchDir, "Archives")
	installersDir := filepath.Join(watchDir, "Software", "Installers")
	miscDir := filepath.Join(watchDir, "Misc")

	det := detect.New(2048, nil)
	rt := router.New(map[string]string{
		"application/pdf":  docsDir,
		"text/plain":       docsDir,
		"application/zstd": archivesDir,
	}, miscDir, false)
	ml := &memLogger{}

	proc := New(Options{
		WatchDir: watchDir,
		LogFile:  logPath,
		IgnoredExtensions: map[string]struct{}{
			".crdownload": {},
			".part":       {},
			".tmp":        {},
			".download":   {},
		},
		ExtensionFallback: true,
		ExtMap: map[string]string{
			".md":          docsDir,
			".csv":         docsDir,
			".pkg.tar.zst": installersDir,
		},
		Detector: det,
		Mover:    rt,
		Logger:   ml,
	})

	// AC-1: PDF renamed to .txt -> Documents with application/pdf
	pdfAsTxt := filepath.Join(watchDir, "invoice.txt")
	if err := os.WriteFile(pdfAsTxt, []byte("%PDF-1.7\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// AC-2: Partial download (.crdownload) must never be moved
	partial := filepath.Join(watchDir, "movie.mkv.CRDOWNLOAD")
	if err := os.WriteFile(partial, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	// AC-5: Unknown binary -> Misc
	unknown := filepath.Join(watchDir, "mystery.bin")
	if err := os.WriteFile(unknown, []byte{0x00, 0x01, 0x02, 0x03, 0xff, 0xee}, 0o600); err != nil {
		t.Fatal(err)
	}

	// Section 8 #2: .pkg.tar.zst (zstd header) -> Software/Installers, plain .zst -> Archives
	zstdHeader := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x04, 0x00, 0x11, 0x00, 0x00}
	archPkg := filepath.Join(watchDir, "discord.pkg.tar.zst")
	plainZst := filepath.Join(watchDir, "backup.zst")
	if err := os.WriteFile(archPkg, zstdHeader, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plainZst, zstdHeader, 0o600); err != nil {
		t.Fatal(err)
	}

	// Skipped items: hidden file, zero-byte file, symlink, log file, rotated log file
	if err := os.WriteFile(filepath.Join(watchDir, ".hidden.pdf"), []byte("%PDF-1.4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(watchDir, "empty.pdf"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath+".1", []byte("old log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(watchDir, "link.txt")); err != nil {
		t.Fatal(err)
	}

	if err := proc.SweepExisting(); err != nil {
		t.Fatalf("SweepExisting failed: %v", err)
	}

	// Verify AC-1
	if _, err := os.Stat(filepath.Join(docsDir, "invoice.txt")); err != nil {
		t.Fatalf("expected invoice.txt in Documents: %v", err)
	}
	// Verify AC-2
	if _, err := os.Stat(partial); err != nil {
		t.Fatalf("partial download should remain untouched: %v", err)
	}
	// Verify AC-5
	if _, err := os.Stat(filepath.Join(miscDir, "mystery.bin")); err != nil {
		t.Fatalf("expected mystery.bin in Misc: %v", err)
	}
	// Verify zstd disambiguation
	if _, err := os.Stat(filepath.Join(installersDir, "discord.pkg.tar.zst")); err != nil {
		t.Fatalf("expected discord.pkg.tar.zst in Software/Installers: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archivesDir, "backup.zst")); err != nil {
		t.Fatalf("expected backup.zst in Archives: %v", err)
	}
	// Verify skipped files remained in place
	for _, kept := range []string{".hidden.pdf", "empty.pdf", "karasu.log", "karasu.log.1", "link.txt"} {
		if _, err := os.Lstat(filepath.Join(watchDir, kept)); err != nil {
			t.Fatalf("expected %s to remain untouched: %v", kept, err)
		}
	}

	// AC-3: Second file with same name produces RENAMED
	if err := os.WriteFile(pdfAsTxt, []byte("%PDF-1.7\nsecond\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proc.Process(pdfAsTxt)
	if _, err := os.Stat(filepath.Join(docsDir, "invoice (1).txt")); err != nil {
		t.Fatalf("expected collision file invoice (1).txt: %v", err)
	}

	logs := ml.joined()
	if !strings.Contains(logs, "[SORTED ] invoice.txt (application/pdf) -> Documents/invoice.txt") {
		t.Fatalf("missing SORTED log entry:\n%s", logs)
	}
	if !strings.Contains(logs, "[RENAMED] invoice.txt (application/pdf) -> Documents/invoice (1).txt") {
		t.Fatalf("missing RENAMED log entry:\n%s", logs)
	}
}
