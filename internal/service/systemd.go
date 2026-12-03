package service

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
)

const ServiceName = "karasu.service"

const unitTemplateText = `[Unit]
Description=Karasu - Smart MIME-Type Download Organizer

[Service]
Type=simple
ExecStart={{.BinaryPath}} run --config {{.ConfigPath}}
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`

var unitTemplate = template.Must(template.New("karasu.service").Parse(unitTemplateText))

// Runner executes external commands (abstracted for testing).
type Runner interface {
	Run(name string, args ...string) ([]byte, error)
}

// ExecRunner runs commands via os/exec.
type ExecRunner struct{}

// Run executes name with args and returns combined stdout/stderr.
func (ExecRunner) Run(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

// UnitConfig holds parameters rendered into the systemd unit file.
type UnitConfig struct {
	BinaryPath string
	ConfigPath string
}

// RenderUnit renders the systemd user service file content.
func RenderUnit(uc UnitConfig) (string, error) {
	if strings.TrimSpace(uc.BinaryPath) == "" {
		return "", errors.New("binary path is required")
	}
	if strings.TrimSpace(uc.ConfigPath) == "" {
		return "", errors.New("config path is required")
	}
	var buf bytes.Buffer
	if err := unitTemplate.Execute(&buf, uc); err != nil {
		return "", fmt.Errorf("render unit template: %w", err)
	}
	return buf.String(), nil
}

// DefaultUnitPath returns ~/.config/systemd/user/karasu.service (respecting XDG_CONFIG_HOME).
func DefaultUnitPath() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(filepath.Clean(xdg), "systemd", "user", ServiceName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "systemd", "user", ServiceName), nil
}

// ResolveExecutable returns the resolved absolute path of the running karasu binary.
func ResolveExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return filepath.Clean(exe), nil
	}
	return filepath.Clean(resolved), nil
}

// IsTemporaryBinary reports whether exePath appears to be a temporary `go run` build.
func IsTemporaryBinary(exePath string) bool {
	clean := filepath.Clean(exePath)
	tmp := filepath.Clean(os.TempDir())
	if strings.HasPrefix(clean, tmp+string(filepath.Separator)) && strings.Contains(clean, "go-build") {
		return true
	}
	return false
}

// InstallOptions controls systemd unit installation.
type InstallOptions struct {
	BinaryPath string
	ConfigPath string
	UnitPath   string
	Runner     Runner
}

// Install writes the systemd user service file and enables + starts it (FR-CLI-3).
func Install(opts InstallOptions) (string, error) {
	if opts.Runner == nil {
		opts.Runner = ExecRunner{}
	}
	if opts.UnitPath == "" {
		p, err := DefaultUnitPath()
		if err != nil {
			return "", err
		}
		opts.UnitPath = p
	}
	if opts.BinaryPath == "" {
		exe, err := ResolveExecutable()
		if err != nil {
			return "", err
		}
		opts.BinaryPath = exe
	}
	if IsTemporaryBinary(opts.BinaryPath) {
		return "", fmt.Errorf("refusing to install temporary go-run binary %q; build and install the binary first (e.g. ~/.local/bin/karasu)", opts.BinaryPath)
	}

	unitContent, err := RenderUnit(UnitConfig{
		BinaryPath: opts.BinaryPath,
		ConfigPath: opts.ConfigPath,
	})
	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(filepath.Dir(opts.UnitPath), 0o755); err != nil {
		return "", fmt.Errorf("create systemd user dir: %w", err)
	}
	if err := os.WriteFile(opts.UnitPath, []byte(unitContent), 0o644); err != nil {
		return "", fmt.Errorf("write unit file %q: %w", opts.UnitPath, err)
	}

	if out, err := opts.Runner.Run("systemctl", "--user", "daemon-reload"); err != nil {
		return opts.UnitPath, fmt.Errorf("systemctl --user daemon-reload: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := opts.Runner.Run("systemctl", "--user", "enable", "--now", ServiceName); err != nil {
		return opts.UnitPath, fmt.Errorf("systemctl --user enable --now %s: %w (%s)", ServiceName, err, strings.TrimSpace(string(out)))
	}
	return opts.UnitPath, nil
}

// Uninstall disables the systemd service, removes the unit file, and reloads systemd (FR-CLI-4).
// User files, config, and audit logs are preserved.
func Uninstall(unitPath string, runner Runner) error {
	if runner == nil {
		runner = ExecRunner{}
	}
	if unitPath == "" {
		p, err := DefaultUnitPath()
		if err != nil {
			return err
		}
		unitPath = p
	}

	// Ignore errors if the unit is not currently enabled/loaded.
	_, _ = runner.Run("systemctl", "--user", "disable", "--now", ServiceName)

	if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove unit file %q: %w", unitPath, err)
	}

	if out, err := runner.Run("systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl --user daemon-reload: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
