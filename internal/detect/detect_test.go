package detect

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestMagicDetector(t *testing.T) {
	dir := t.TempDir()

	// Minimal valid headers for real magic-number detection.
	fixtures := []struct {
		name     string
		content  []byte
		wantMIME string
	}{
		{
			name:     "sample.pdf",
			content:  []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"),
			wantMIME: "application/pdf",
		},
		{
			// AC-1: PDF renamed to .txt must still detect as application/pdf.
			name:     "disguised.txt",
			content:  []byte("%PDF-1.4\n%fake text extension\n"),
			wantMIME: "application/pdf",
		},
		{
			name:     "sample.png",
			content:  []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R'},
			wantMIME: "image/png",
		},
		{
			name:     "sample.jpg",
			content:  []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01},
			wantMIME: "image/jpeg",
		},
		{
			name:     "sample.gz",
			content:  []byte{0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00},
			wantMIME: "application/gzip",
		},
		{
			name:     "sample.zst",
			content:  []byte{0x28, 0xb5, 0x2f, 0xfd, 0x04, 0x00, 0x11, 0x00, 0x00},
			wantMIME: "application/zstd",
		},
		{
			name:     "script.sh",
			content:  []byte("#!/bin/sh\necho hello\n"),
			wantMIME: "application/x-shellscript",
		},
		{
			// Parameter stripping: UTF-8 plain text yields exactly text/plain.
			name:     "notes.txt",
			content:  []byte("Hello, Karasu 烏!\n"),
			wantMIME: "text/plain",
		},
		{
			// Unknown random/null binary bytes -> application/octet-stream.
			name:     "unknown.bin",
			content:  []byte{0x00, 0x01, 0x02, 0x03, 0xfe, 0xed, 0xfa, 0xce},
			wantMIME: "application/octet-stream",
		},
	}

	det := New(2048, map[string]string{
		"text/x-shellscript": "application/x-shellscript",
	})

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name)
			if err := os.WriteFile(p, tc.content, 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := det.Detect(p)
			if err != nil {
				t.Fatalf("Detect(%s) error: %v", tc.name, err)
			}
			if got != tc.wantMIME {
				t.Fatalf("Detect(%s) = %q, want %q", tc.name, got, tc.wantMIME)
			}
		})
	}
}

func TestMagicDetectorELF(t *testing.T) {
	// Use the running test binary itself as a real ELF fixture.
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("cannot locate executable: %v", err)
	}
	det := New(2048, nil)
	got, err := det.Detect(exe)
	if err != nil {
		t.Fatalf("Detect(self ELF) error: %v", err)
	}
	switch got {
	case "application/x-executable", "application/x-elf", "application/x-sharedlib", "application/x-pie-executable":
		// Expected ELF MIME variants on Linux
	default:
		t.Fatalf("unexpected ELF MIME: %q", got)
	}
}

func TestMagicDetectorHeaderLimitAndMissingFile(t *testing.T) {
	dir := t.TempDir()
	// Create a 1 MB file starting with PDF magic.
	buf := bytes.NewBufferString("%PDF-1.7\n")
	buf.Write(bytes.Repeat([]byte("A"), 1024*1024))
	bigPath := filepath.Join(dir, "big.pdf")
	if err := os.WriteFile(bigPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	det := New(512, nil)
	got, err := det.Detect(bigPath)
	if err != nil {
		t.Fatalf("Detect(big.pdf) error: %v", err)
	}
	if got != "application/pdf" {
		t.Fatalf("got %q, want application/pdf", got)
	}

	if _, err := det.Detect(filepath.Join(dir, "does-not-exist")); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestNormalizeMIME(t *testing.T) {
	if got := NormalizeMIME("  Text/Plain; charset=utf-8 "); got != "text/plain" {
		t.Fatalf("got %q, want text/plain", got)
	}
}
