package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(args ...string) (stdout, stderr string, err error) {
	cmd := newRootCmd()
	var outBuf, errBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs(args)
	err = cmd.Execute()
	return outBuf.String(), errBuf.String(), err
}

func TestCLIVersion(t *testing.T) {
	out, _, err := runCLI("version")
	if err != nil {
		t.Fatalf("version failed: %v", err)
	}
	if !strings.HasPrefix(out, "karasu ") {
		t.Fatalf("unexpected version output: %q", out)
	}
}

func TestCLIInitValidateSortGC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

	cfgPath := filepath.Join(home, ".config", "karasu", "config.toml")

	// First init creates config and folders.
	out, _, err := runCLI("init", "--config", cfgPath)
	if err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if !strings.Contains(out, "Created default config:") {
		t.Fatalf("unexpected init output: %s", out)
	}

	// Second init is idempotent and does not overwrite existing config.
	out2, _, err := runCLI("init", "--config", cfgPath)
	if err != nil {
		t.Fatalf("second init failed: %v", err)
	}
	if !strings.Contains(out2, "Config already exists:") {
		t.Fatalf("expected idempotent message, got: %s", out2)
	}

	// Validate succeeds.
	valOut, _, err := runCLI("validate", "--config", cfgPath)
	if err != nil {
		t.Fatalf("validate failed: %v", err)
	}
	if !strings.Contains(valOut, "Config is valid:") {
		t.Fatalf("unexpected validate output: %s", valOut)
	}

	// Sort --dry-run and gc --dry-run run cleanly.
	pdfPath := filepath.Join(home, "Downloads", "doc.pdf")
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.7\nhello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI("sort", "--config", cfgPath, "--dry-run"); err != nil {
		t.Fatalf("sort --dry-run failed: %v", err)
	}
	if _, err := os.Stat(pdfPath); err != nil {
		t.Fatalf("dry-run should leave file in place: %v", err)
	}
	if _, _, err := runCLI("gc", "--config", cfgPath, "--dry-run"); err != nil {
		t.Fatalf("gc --dry-run failed: %v", err)
	}

	// Invalid config fails validate.
	badCfg := filepath.Join(home, "bad.toml")
	if err := os.WriteFile(badCfg, []byte("[general]\nwatch_dir = \"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI("validate", "--config", badCfg); err == nil {
		t.Fatal("expected validate to fail for invalid config")
	}
}
