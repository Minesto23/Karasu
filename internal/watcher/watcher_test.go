package watcher

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDebouncerCoalescesRapidEvents(t *testing.T) {
	d := NewDebouncer(80*time.Millisecond, 16)
	defer d.Close()

	for i := 0; i < 10; i++ {
		d.Push("/tmp/a.pdf")
		time.Sleep(10 * time.Millisecond)
	}

	select {
	case got := <-d.Events():
		if got != "/tmp/a.pdf" {
			t.Fatalf("got %q, want /tmp/a.pdf", got)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for debounced event")
	}

	// Ensure no duplicate emission follows.
	select {
	case extra := <-d.Events():
		t.Fatalf("unexpected extra event %q", extra)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestDebouncerCancelAndIndependentPaths(t *testing.T) {
	d := NewDebouncer(60*time.Millisecond, 16)
	defer d.Close()

	d.Push("/tmp/keep.pdf")
	d.Push("/tmp/drop.pdf")
	d.Cancel("/tmp/drop.pdf")

	select {
	case got := <-d.Events():
		if got != "/tmp/keep.pdf" {
			t.Fatalf("got %q, want /tmp/keep.pdf", got)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for /tmp/keep.pdf")
	}

	select {
	case extra := <-d.Events():
		t.Fatalf("cancelled path should not emit, got %q", extra)
	case <-time.After(120 * time.Millisecond):
	}
}

func TestFSWatcherChunkedWriteAndBrowserRename(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "karasu.log")

	w, err := NewFSWatcher(FSOptions{
		WatchDir:          dir,
		LogFile:           logPath,
		DebounceDelay:     60 * time.Millisecond,
		StabilityInterval: 40 * time.Millisecond,
		IgnoredExtensions: map[string]struct{}{".crdownload": {}},
	})
	if err != nil {
		t.Fatalf("NewFSWatcher failed: %v", err)
	}
	defer w.Close()

	// Simulate browser writing .crdownload and renaming to final .pdf on completion.
	partPath := filepath.Join(dir, "report.pdf.crdownload")
	finalPath := filepath.Join(dir, "report.pdf")

	f, err := os.Create(partPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("%PDF-1.4\nchunk1\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	if _, err := f.WriteString("chunk2\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	// Ensure .crdownload never emits.
	select {
	case ev := <-w.Events():
		t.Fatalf("partial download should not emit, got %q", ev)
	case <-time.After(150 * time.Millisecond):
	}

	// Browser completes download via atomic rename.
	if err := os.Rename(partPath, finalPath); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-w.Events():
		if got != finalPath {
			t.Fatalf("got %q, want %q", got, finalPath)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for renamed final file")
	}
}
