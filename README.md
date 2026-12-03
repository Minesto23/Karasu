<p align="center">
  <img src="assets/karasu-banner.jpg" alt="Karasu (烏) — Smart MIME-Type Download Organizer for Linux" width="100%">
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.23%2B-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.23+">
  <img src="https://img.shields.io/badge/Platform-Linux%20(systemd)-FCC624?style=flat-square&logo=linux&logoColor=black" alt="Linux">
  <img src="https://img.shields.io/badge/CGO-0%20(Static%20Binary)-2EA44F?style=flat-square" alt="Static Binary">
  <img src="https://img.shields.io/badge/License-MIT-blue?style=flat-square" alt="MIT License">
</p>

# Karasu (烏)

**Karasu** is a lightweight, zero-dependency Go background daemon for Linux that watches `~/Downloads`, identifies every arriving file by its **real binary header (magic number)** rather than trusting its filename extension, organizes it into clean category folders without ever overwriting existing files, records every action in a structured audit log, and automatically moves stale installers to the FreeDesktop Trash.

---

## Why Karasu?

- **True magic-byte detection** — Reads only the leading header bytes (512–2048 B) using pure Go (`gabriel-vasile/mimetype`). No `libmagic`, no Python virtualenv, no CGO. A PDF misnamed `invoice.txt` still lands in `Documents/`.
- **Event-driven & featherweight** — Backed by Linux `inotify` (`fsnotify`) with per-file debouncing and size/mtime stability checks. ~0% idle CPU, tiny memory footprint.
- **Browser-safe** — Automatically ignores partial downloads (`.crdownload`, `.part`, `.tmp`, `.download`), hidden dotfiles, directories, symlinks, and zero-byte placeholders until downloads finish.
- **Collision-safe & atomic** — Never overwrites files. Uses `O_EXCL` reservation (`file (1).pdf`, preserving compound suffixes like `archive (1).tar.gz`) with `EXDEV` copy+fsync+remove fallback.
- **Installer Garbage Collector** — Periodically cleans stale installers (default: older than 7 days in `Software/Installers`) into your native FreeDesktop Trash (`~/.local/share/Trash`) with valid `.trashinfo` metadata so files can be restored from any Linux file manager.
- **Self-installing `systemd --user` service** — One command (`karasu install`) creates your folder layout, writes `~/.config/karasu/config.toml`, and enables the background service.
- **Live reload & dry-run** — Reload configuration on `SIGHUP`, validate configs via `karasu validate`, or preview actions safely with `--dry-run`.

---

## Default Directory Layout

All organization happens **strictly inside `~/Downloads`** — Karasu never touches files outside your configured `watch_dir` (except moving stale installers to Trash).

```text
~/Downloads/
├── Archives/              # .zip, .tar.gz, .7z, .rar, .zst, .xz, .bz2
├── Audio/                 # .mp3, .flac, .wav, .ogg, .m4a, .aac
├── Documents/             # .pdf, .docx, .xlsx, .pptx, .odt, .epub, .txt, .md, .csv
├── Images/                # .png, .jpg, .webp, .gif, .svg, .avif, .psd
├── Misc/                  # Fallback for unrecognized MIME types
├── Videos/                # .mp4, .mkv, .webm, .mov, .avi
├── Software/
│   ├── Binaries/          # ELF executables, AppImages, shell scripts, PE binaries
│   └── Installers/        # .deb, .rpm, .pkg.tar.zst, .iso, .msi, .dmg, .apk (GC target)
└── karasu.log             # Structured audit log (mode 0600, auto-rotated)
```

---

## Architecture

```text
fsnotify (inotify) ─► early filter ─► per-path debouncer ─► stability check
        ─► worker pool ─► magic-header MIME detect ─► rule / ext fallback
        ─► O_EXCL collision resolve ─► atomic rename (or EXDEV copy+fsync)
        ─► audit log (karasu.log)

GC ticker (6h) ─► scan target_dirs ─► mtime age check ─► FreeDesktop Trash ─► audit log
```

---

## Quick Start

### 1. Build and install the binary

Requires Go 1.23+ on Linux:

```bash
git clone https://github.com/minesto/karasu.git
cd karasu
make install-bin
```

Or build a static binary manually:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=1.0.0" -o karasu ./cmd/karasu
install -Dm755 karasu ~/.local/bin/karasu
```

### 2. Initialize & enable the `systemd --user` service

```bash
karasu install
```

This single command:
1. Writes the default config to `~/.config/karasu/config.toml` (if it doesn't already exist).
2. Creates all category subdirectories and `~/Downloads/karasu.log` (mode `0600`).
3. Installs and starts `~/.config/systemd/user/karasu.service`.

Verify it's running:

```bash
systemctl --user status karasu.service
journalctl --user -u karasu -f       # diagnostics
tail -f ~/Downloads/karasu.log       # audit log
```

---

## CLI Reference

| Command | Description |
|---|---|
| `karasu run [--config path] [--dry-run]` | Start the daemon in the foreground |
| `karasu init [--config path]` | Create default config, category layout, and audit log (idempotent) |
| `karasu install [--config path]` | Run `init`, write systemd user unit, and `enable --now` |
| `karasu uninstall` | Disable and remove systemd unit (preserves config, folders, and logs) |
| `karasu sort [--config path] [--dry-run]` | One-shot sort of existing files in `watch_dir` |
| `karasu gc [--config path] [--dry-run]` | One-shot installer garbage-collection pass |
| `karasu validate [--config path]` | Validate `config.toml` and exit with status code |
| `karasu version` | Print version |

Reload configuration while running without restarting:

```bash
systemctl --user kill -s SIGHUP karasu.service
```

---

## Configuration

Default location: `~/.config/karasu/config.toml` (respects `XDG_CONFIG_HOME`, overridable via `--config`).

```toml
[general]
watch_dir = "~/Downloads"
log_file = "~/Downloads/karasu.log"
fallback_dir = "~/Downloads/Misc"
debounce_seconds = 0.8
use_trash = true
header_bytes = 2048
ignored_extensions = [".crdownload", ".part", ".tmp", ".download"]
extension_fallback = true
max_log_size_mb = 5
max_log_backups = 3

[gc]
enabled = true
check_interval_hours = 6
max_age_days = 7
target_dirs = ["~/Downloads/Software/Installers"]

[mime_aliases]
"application/x-dosexec" = "application/vnd.microsoft.portable-executable"
"application/x-msdownload" = "application/vnd.microsoft.portable-executable"

[rules.documents]
destination = "~/Downloads/Documents"
mimes = ["application/pdf", "text/plain", "text/markdown", "text/csv"]
extensions = [".md", ".csv", ".txt"]
```

> **Note on GC age:** Installer age is measured from file modification time (`mtime`). Files moved into `Software/Installers` preserve their original `mtime`. When `use_trash = true`, if your Trash directory is on a different filesystem or unavailable, Karasu logs an `ERROR` and refuses to permanently delete the file.

---

## Sample Audit Log

```log
[2026-12-03 10:15:00] [KARASU ] Daemon started. Watching /home/miguel/Downloads
[2026-12-03 10:15:04] [SORTED ] invoice_nov.pdf (application/pdf) -> Documents/invoice_nov.pdf
[2026-12-03 10:16:12] [RENAMED] invoice_nov.pdf (application/pdf) -> Documents/invoice_nov (1).pdf
[2026-12-03 16:30:00] [CLEANED] Software/Installers/discord-0.0.75.pkg.tar.zst (Age: 8d) -> Moved to Trash
```

---

## Development & Testing

Always test against a sandbox directory (never your real `~/Downloads`):

```bash
# Run full test suite with race detector
make race

# Run static analysis, formatting check, and race tests
make check

# Build static binaries for amd64 and arm64
make build
make build-arm64

# Run fuzz tests
go test -fuzz=FuzzSplitName -fuzztime=10s ./internal/router
```

---

## License

MIT — see [LICENSE](LICENSE).
