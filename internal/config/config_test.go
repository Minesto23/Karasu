package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultTOMLValid(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg, err := Parse(DefaultTOML)
	if err != nil {
		t.Fatalf("Parse(DefaultTOML) failed: %v", err)
	}

	wantWatch := filepath.Join(home, "Downloads")
	if cfg.General.WatchDir != wantWatch {
		t.Fatalf("WatchDir = %q, want %q", cfg.General.WatchDir, wantWatch)
	}
	if cfg.General.HeaderBytes != 2048 {
		t.Fatalf("HeaderBytes = %d, want 2048", cfg.General.HeaderBytes)
	}
	if !cfg.GC.Enabled || cfg.GC.MaxAgeDays != 7 {
		t.Fatalf("unexpected GC defaults: %+v", cfg.GC)
	}

	mimeMap := cfg.MimeMap()
	if got := mimeMap["application/pdf"]; got != filepath.Join(wantWatch, "Documents") {
		t.Fatalf("application/pdf mapped to %q", got)
	}
	extMap := cfg.ExtMap()
	if got := extMap[".pkg.tar.zst"]; got != filepath.Join(wantWatch, "Software", "Installers") {
		t.Fatalf(".pkg.tar.zst mapped to %q", got)
	}
}

func TestLoadAndExpandEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KARASU_TEST_SUB", "CustomDocs")

	cfgPath := filepath.Join(home, "config.toml")
	raw := `
[general]
watch_dir = "~/Sandbox"
log_file = "~/Sandbox/karasu.log"
fallback_dir = "~/Sandbox/Misc"
debounce_seconds = 0.25
use_trash = true

[gc]
enabled = false

[rules.docs]
destination = "~/Sandbox/$KARASU_TEST_SUB"
mimes = ["application/pdf"]
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	wantDest := filepath.Join(home, "Sandbox", "CustomDocs")
	if got := cfg.Rules["docs"].Destination; got != wantDest {
		t.Fatalf("docs destination = %q, want %q", got, wantDest)
	}
}

func TestValidationErrors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	tests := []struct {
		name    string
		toml    string
		wantErr string
	}{
		{
			name: "missing watch_dir",
			toml: `
[general]
log_file = "~/Downloads/karasu.log"
fallback_dir = "~/Downloads/Misc"
`,
			wantErr: "watch_dir is required",
		},
		{
			name: "destination outside watch_dir",
			toml: `
[general]
watch_dir = "~/Downloads"
log_file = "~/Downloads/karasu.log"
fallback_dir = "~/Downloads/Misc"

[rules.escape]
destination = "~/Downloads/../Documents"
mimes = ["application/pdf"]
`,
			wantErr: "must be inside watch_dir",
		},
		{
			name: "destination equals watch_dir",
			toml: `
[general]
watch_dir = "~/Downloads"
log_file = "~/Downloads/karasu.log"
fallback_dir = "~/Downloads/Misc"

[rules.root]
destination = "~/Downloads"
mimes = ["application/pdf"]
`,
			wantErr: "must not equal watch_dir",
		},
		{
			name: "duplicate MIME across rules",
			toml: `
[general]
watch_dir = "~/Downloads"
log_file = "~/Downloads/karasu.log"
fallback_dir = "~/Downloads/Misc"

[rules.a]
destination = "~/Downloads/A"
mimes = ["application/pdf"]

[rules.b]
destination = "~/Downloads/B"
mimes = ["application/pdf"]
`,
			wantErr: "mapped in both",
		},
		{
			name: "negative debounce",
			toml: `
[general]
watch_dir = "~/Downloads"
log_file = "~/Downloads/karasu.log"
fallback_dir = "~/Downloads/Misc"
debounce_seconds = -1
`,
			wantErr: "debounce_seconds must be >= 0",
		},
		{
			name: "invalid header_bytes",
			toml: `
[general]
watch_dir = "~/Downloads"
log_file = "~/Downloads/karasu.log"
fallback_dir = "~/Downloads/Misc"
header_bytes = 128
`,
			wantErr: "header_bytes must be between",
		},
		{
			name: "gc target outside watch_dir",
			toml: `
[general]
watch_dir = "~/Downloads"
log_file = "~/Downloads/karasu.log"
fallback_dir = "~/Downloads/Misc"

[gc]
enabled = true
check_interval_hours = 6
max_age_days = 7
target_dirs = ["~/Documents"]
`,
			wantErr: "must be inside watch_dir",
		},
		{
			name: "unknown key rejected",
			toml: `
[general]
watch_dir = "~/Downloads"
log_file = "~/Downloads/karasu.log"
fallback_dir = "~/Downloads/Misc"
bogus_key = true
`,
			wantErr: "unknown configuration keys",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.toml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func FuzzParse(f *testing.F) {
	f.Add(DefaultTOML)
	f.Add([]byte("[general]\nwatch_dir = \"/tmp/d\"\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = Parse(data)
	})
}
