package router

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSplitName(t *testing.T) {
	tests := []struct {
		in       string
		wantStem string
		wantExt  string
	}{
		{"invoice.pdf", "invoice", ".pdf"},
		{"archive.tar.gz", "archive", ".tar.gz"},
		{"discord-0.0.75.pkg.tar.zst", "discord-0.0.75", ".pkg.tar.zst"},
		{"UPPER.TAR.XZ", "UPPER", ".TAR.XZ"},
		{"README", "README", ""},
		{".bashrc", ".bashrc", ""},
		{"my.report.v2.pdf", "my.report.v2", ".pdf"},
		{"", "", ""},
	}
	for _, tc := range tests {
		stem, ext := SplitName(tc.in)
		if stem != tc.wantStem || ext != tc.wantExt {
			t.Errorf("SplitName(%q) = (%q, %q), want (%q, %q)", tc.in, stem, ext, tc.wantStem, tc.wantExt)
		}
	}
}

func TestRouterCollisionsAndFallback(t *testing.T) {
	root := t.TempDir()
	docs := filepath.Join(root, "Documents")
	archives := filepath.Join(root, "Archives")
	misc := filepath.Join(root, "Misc")

	rt := New(map[string]string{
		"application/pdf":  docs,
		"application/gzip": archives,
	}, misc, false)

	// Pre-populate collisions in Documents
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docs, "a.pdf"), []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docs, "a (1).pdf"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}

	src := filepath.Join(root, "a.pdf")
	if err := os.WriteFile(src, []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := rt.Route(src, "application/pdf")
	if err != nil {
		t.Fatalf("Route failed: %v", err)
	}
	want := filepath.Join(docs, "a (2).pdf")
	if res.Dest != want || !res.Renamed {
		t.Fatalf("got %+v, want Dest=%q Renamed=true", res, want)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("source file should have been moved")
	}

	// Compound extension collision
	if err := os.MkdirAll(archives, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archives, "x.tar.gz"), []byte("orig"), 0o600); err != nil {
		t.Fatal(err)
	}
	srcTar := filepath.Join(root, "x.tar.gz")
	if err := os.WriteFile(srcTar, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	resTar, err := rt.Route(srcTar, "application/gzip")
	if err != nil {
		t.Fatal(err)
	}
	if wantTar := filepath.Join(archives, "x (1).tar.gz"); resTar.Dest != wantTar || !resTar.Renamed {
		t.Fatalf("compound collision = %+v, want %q", resTar, wantTar)
	}

	// Unknown MIME -> fallback Misc
	srcMisc := filepath.Join(root, "mystery.dat")
	if err := os.WriteFile(srcMisc, []byte("?"), 0o600); err != nil {
		t.Fatal(err)
	}
	resMisc, err := rt.Route(srcMisc, "application/x-unknown")
	if err != nil {
		t.Fatal(err)
	}
	if wantMisc := filepath.Join(misc, "mystery.dat"); resMisc.Dest != wantMisc || resMisc.Renamed {
		t.Fatalf("fallback = %+v, want %q", resMisc, wantMisc)
	}
}

func TestRouterDryRun(t *testing.T) {
	root := t.TempDir()
	docs := filepath.Join(root, "Documents")
	rt := New(map[string]string{"application/pdf": docs}, filepath.Join(root, "Misc"), true)

	src := filepath.Join(root, "report.pdf")
	if err := os.WriteFile(src, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := rt.Route(src, "application/pdf")
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.Dest != filepath.Join(docs, "report.pdf") {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("dry-run should leave source in place: %v", err)
	}
}

func TestRouterConcurrentCollisions(t *testing.T) {
	root := t.TempDir()
	docs := filepath.Join(root, "Documents")
	rt := New(map[string]string{"application/pdf": docs}, filepath.Join(root, "Misc"), false)

	const count = 20
	var wg sync.WaitGroup
	errs := make(chan error, count)

	for i := 0; i < count; i++ {
		sub := filepath.Join(root, fmt.Sprintf("src-%d", i))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(sub, "same.pdf")
		if err := os.WriteFile(p, []byte(fmt.Sprintf("payload-%d", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(srcPath string) {
			defer wg.Done()
			if _, err := rt.Route(srcPath, "application/pdf"); err != nil {
				errs <- err
			}
		}(p)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Route error: %v", err)
	}

	entries, err := os.ReadDir(docs)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != count {
		t.Fatalf("got %d files in Documents, want %d", len(entries), count)
	}
}

func TestCopyThenRemove(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")

	if err := os.WriteFile(src, []byte("cross-device payload"), 0o640); err != nil {
		t.Fatal(err)
	}
	past := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(src, past, past); err != nil {
		t.Fatal(err)
	}

	if err := CopyThenRemove(src, dst); err != nil {
		t.Fatalf("CopyThenRemove failed: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("source should be removed after CopyThenRemove")
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "cross-device payload" {
		t.Fatalf("dst content = %q", string(data))
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(past) {
		t.Fatalf("mtime = %v, want %v", info.ModTime(), past)
	}
}

func FuzzSplitName(f *testing.F) {
	f.Add("report.tar.gz")
	f.Add("discord.pkg.tar.zst")
	f.Add(".hidden")
	f.Add("plain")
	f.Fuzz(func(t *testing.T, name string) {
		stem, ext := SplitName(name)
		if stem+ext != name {
			t.Fatalf("lossy split for %q: %q + %q != %q", name, stem, ext, name)
		}
	})
}
