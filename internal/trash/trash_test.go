package trash

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFreeDesktopTrashAndEncoding(t *testing.T) {
	root := t.TempDir()
	trashDir := filepath.Join(root, "Trash")
	srcDir := filepath.Join(root, "Downloads", "Software", "Installers")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}

	fixed := time.Date(2026, 12, 3, 16, 30, 0, 0, time.UTC)
	tr, err := NewFreeDesktop(
		WithTrashDir(trashDir),
		WithClock(func() time.Time { return fixed }),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Filename with spaces, parens, and non-ASCII characters.
	name := "my installer (1) café.deb"
	src := filepath.Join(srcDir, name)
	if err := os.WriteFile(src, []byte("deb-payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := tr.Trash(src); err != nil {
		t.Fatalf("Trash failed: %v", err)
	}

	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("source file should have been moved to Trash")
	}

	trashedFile := filepath.Join(trashDir, "files", name)
	data, err := os.ReadFile(trashedFile)
	if err != nil {
		t.Fatalf("read trashed file: %v", err)
	}
	if string(data) != "deb-payload" {
		t.Fatalf("trashed content = %q", string(data))
	}

	infoData, err := os.ReadFile(filepath.Join(trashDir, "info", name+".trashinfo"))
	if err != nil {
		t.Fatalf("read trashinfo: %v", err)
	}
	infoStr := string(infoData)
	if !strings.HasPrefix(infoStr, "[Trash Info]\n") {
		t.Fatalf("missing [Trash Info] header:\n%s", infoStr)
	}
	if !strings.Contains(infoStr, "Path="+EncodeTrashPath(src)+"\n") {
		t.Fatalf("unexpected Path line:\n%s", infoStr)
	}
	if !strings.Contains(infoStr, "my%20installer") || !strings.Contains(infoStr, "caf%C3%A9") {
		t.Fatalf("expected percent-encoded path:\n%s", infoStr)
	}
	if !strings.Contains(infoStr, "DeletionDate=2026-12-03T16:30:00\n") {
		t.Fatalf("unexpected DeletionDate:\n%s", infoStr)
	}

	// Second file with the same name must resolve collision as <name>.2
	if err := os.WriteFile(src, []byte("deb-payload-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tr.Trash(src); err != nil {
		t.Fatalf("second Trash failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(trashDir, "files", name+".2")); err != nil {
		t.Fatalf("expected collided trash file %s.2: %v", name, err)
	}
	if _, err := os.Stat(filepath.Join(trashDir, "info", name+".2.trashinfo")); err != nil {
		t.Fatalf("expected collided trashinfo %s.2.trashinfo: %v", name, err)
	}
}
