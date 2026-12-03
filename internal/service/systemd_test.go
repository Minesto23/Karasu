package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls [][]string
}

func (f *fakeRunner) Run(name string, args ...string) ([]byte, error) {
	call := append([]string{name}, args...)
	f.calls = append(f.calls, call)
	return []byte("ok"), nil
}

func TestRenderUnit(t *testing.T) {
	got, err := RenderUnit(UnitConfig{
		BinaryPath: "/home/miguel/.local/bin/karasu",
		ConfigPath: "/home/miguel/.config/karasu/config.toml",
	})
	if err != nil {
		t.Fatalf("RenderUnit failed: %v", err)
	}

	want := `[Unit]
Description=Karasu - Smart MIME-Type Download Organizer

[Service]
Type=simple
ExecStart=/home/miguel/.local/bin/karasu run --config /home/miguel/.config/karasu/config.toml
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`
	if got != want {
		t.Fatalf("unit mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestInstallAndUninstall(t *testing.T) {
	dir := t.TempDir()
	unitPath := filepath.Join(dir, "systemd", "user", ServiceName)
	runner := &fakeRunner{}

	writtenPath, err := Install(InstallOptions{
		BinaryPath: "/home/miguel/.local/bin/karasu",
		ConfigPath: "/home/miguel/.config/karasu/config.toml",
		UnitPath:   unitPath,
		Runner:     runner,
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if writtenPath != unitPath {
		t.Fatalf("writtenPath = %q, want %q", writtenPath, unitPath)
	}

	if _, err := os.Stat(unitPath); err != nil {
		t.Fatalf("unit file missing: %v", err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("expected 2 systemctl calls, got %v", runner.calls)
	}
	if strings.Join(runner.calls[0], " ") != "systemctl --user daemon-reload" {
		t.Fatalf("call 0 = %v", runner.calls[0])
	}
	if strings.Join(runner.calls[1], " ") != "systemctl --user enable --now karasu.service" {
		t.Fatalf("call 1 = %v", runner.calls[1])
	}

	// Uninstall
	runner.calls = nil
	if err := Uninstall(unitPath, runner); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Fatal("unit file should be removed after Uninstall")
	}
	if len(runner.calls) != 2 {
		t.Fatalf("expected 2 systemctl calls on uninstall, got %v", runner.calls)
	}
	if strings.Join(runner.calls[0], " ") != "systemctl --user disable --now karasu.service" {
		t.Fatalf("uninstall call 0 = %v", runner.calls[0])
	}
	if strings.Join(runner.calls[1], " ") != "systemctl --user daemon-reload" {
		t.Fatalf("uninstall call 1 = %v", runner.calls[1])
	}
}

func TestInstallRefusesGoRunBinary(t *testing.T) {
	tmpExe := filepath.Join(os.TempDir(), "go-build12345", "b001", "exe", "karasu")
	_, err := Install(InstallOptions{
		BinaryPath: tmpExe,
		ConfigPath: "/home/miguel/.config/karasu/config.toml",
		UnitPath:   filepath.Join(t.TempDir(), ServiceName),
		Runner:     &fakeRunner{},
	})
	if err == nil || !strings.Contains(err.Error(), "temporary go-run binary") {
		t.Fatalf("expected error refusing go-run binary, got %v", err)
	}
}
