package config

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

//go:embed default.toml
var DefaultTOML []byte

const (
	DefaultHeaderBytes   = 2048
	MinHeaderBytes       = 512
	MaxHeaderBytes       = 2048
	DefaultMaxLogSizeMB  = 5
	DefaultMaxLogBackups = 3
)

// DefaultIgnoredExtensions lists partial-download suffixes skipped by default.
var DefaultIgnoredExtensions = []string{".crdownload", ".part", ".tmp", ".download"}

// Config represents the complete Karasu configuration loaded from TOML.
type Config struct {
	General     General           `toml:"general"`
	GC          GC                `toml:"gc"`
	MimeAliases map[string]string `toml:"mime_aliases"`
	Rules       map[string]Rule   `toml:"rules"`
}

// General holds core daemon settings.
type General struct {
	WatchDir          string   `toml:"watch_dir"`
	LogFile           string   `toml:"log_file"`
	FallbackDir       string   `toml:"fallback_dir"`
	DebounceSeconds   float64  `toml:"debounce_seconds"`
	UseTrash          bool     `toml:"use_trash"`
	HeaderBytes       int      `toml:"header_bytes"`
	IgnoredExtensions []string `toml:"ignored_extensions"`
	ExtensionFallback bool     `toml:"extension_fallback"`
	MaxLogSizeMB      int      `toml:"max_log_size_mb"`
	MaxLogBackups     int      `toml:"max_log_backups"`
}

// GC holds installer garbage-collector settings.
type GC struct {
	Enabled            bool     `toml:"enabled"`
	CheckIntervalHours float64  `toml:"check_interval_hours"`
	MaxAgeDays         int      `toml:"max_age_days"`
	TargetDirs         []string `toml:"target_dirs"`
}

// Rule maps MIME types and optional fallback extensions to a destination directory.
type Rule struct {
	Destination string   `toml:"destination"`
	Mimes       []string `toml:"mimes"`
	Extensions  []string `toml:"extensions"`
}

// DefaultConfigPath returns ~/.config/karasu/config.toml (respecting XDG_CONFIG_HOME).
func DefaultConfigPath() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(filepath.Clean(xdg), "karasu", "config.toml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "karasu", "config.toml"), nil
}

// Load reads, expands, applies defaults, and validates a TOML config file.
func Load(path string) (*Config, error) {
	expanded, err := ExpandPath(path)
	if err != nil {
		return nil, fmt.Errorf("expand config path %q: %w", path, err)
	}
	data, err := os.ReadFile(expanded)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", expanded, err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parse config %q: %w", expanded, err)
	}
	return cfg, nil
}

// Parse decodes TOML bytes, applies defaults, expands paths, and validates the config.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return nil, fmt.Errorf("decode toml: %w", err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("unknown configuration keys: %s", strings.Join(keys, ", "))
	}

	cfg.applyDefaults()
	if err := cfg.resolvePaths(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.General.HeaderBytes == 0 {
		c.General.HeaderBytes = DefaultHeaderBytes
	}
	if c.General.IgnoredExtensions == nil {
		c.General.IgnoredExtensions = append([]string(nil), DefaultIgnoredExtensions...)
	}
	if c.General.MaxLogSizeMB == 0 {
		c.General.MaxLogSizeMB = DefaultMaxLogSizeMB
	}
	if c.General.MaxLogBackups == 0 {
		c.General.MaxLogBackups = DefaultMaxLogBackups
	}
	if c.MimeAliases == nil {
		c.MimeAliases = make(map[string]string)
	}
	// Normalize aliases to lowercase trimmed strings.
	normalizedAliases := make(map[string]string, len(c.MimeAliases))
	for k, v := range c.MimeAliases {
		nk := strings.ToLower(strings.TrimSpace(k))
		nv := strings.ToLower(strings.TrimSpace(v))
		if nk != "" && nv != "" {
			normalizedAliases[nk] = nv
		}
	}
	c.MimeAliases = normalizedAliases
}

func (c *Config) resolvePaths() error {
	var errs []error
	expandField := func(name, val string) string {
		if strings.TrimSpace(val) == "" {
			return ""
		}
		out, err := ExpandPath(val)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			return val
		}
		return out
	}

	c.General.WatchDir = expandField("general.watch_dir", c.General.WatchDir)
	c.General.LogFile = expandField("general.log_file", c.General.LogFile)
	c.General.FallbackDir = expandField("general.fallback_dir", c.General.FallbackDir)

	for i, d := range c.GC.TargetDirs {
		c.GC.TargetDirs[i] = expandField(fmt.Sprintf("gc.target_dirs[%d]", i), d)
	}

	for name, rule := range c.Rules {
		rule.Destination = expandField(fmt.Sprintf("rules.%s.destination", name), rule.Destination)
		c.Rules[name] = rule
	}

	return errors.Join(errs...)
}

// Validate checks all configuration invariants (FR-CFG-4, NFR-S5).
func (c *Config) Validate() error {
	var errs []error

	if c.General.WatchDir == "" {
		errs = append(errs, errors.New("general.watch_dir is required"))
	}
	if c.General.LogFile == "" {
		errs = append(errs, errors.New("general.log_file is required"))
	}
	if c.General.FallbackDir == "" {
		errs = append(errs, errors.New("general.fallback_dir is required"))
	}
	if c.General.DebounceSeconds < 0 {
		errs = append(errs, fmt.Errorf("general.debounce_seconds must be >= 0 (got %v)", c.General.DebounceSeconds))
	}
	if c.General.HeaderBytes < MinHeaderBytes || c.General.HeaderBytes > MaxHeaderBytes {
		errs = append(errs, fmt.Errorf("general.header_bytes must be between %d and %d (got %d)",
			MinHeaderBytes, MaxHeaderBytes, c.General.HeaderBytes))
	}
	if c.General.MaxLogSizeMB < 0 {
		errs = append(errs, fmt.Errorf("general.max_log_size_mb must be >= 0 (got %d)", c.General.MaxLogSizeMB))
	}
	if c.General.MaxLogBackups < 0 {
		errs = append(errs, fmt.Errorf("general.max_log_backups must be >= 0 (got %d)", c.General.MaxLogBackups))
	}

	if c.General.WatchDir != "" && c.General.FallbackDir != "" {
		if err := ensureStrictSubdir(c.General.WatchDir, c.General.FallbackDir); err != nil {
			errs = append(errs, fmt.Errorf("general.fallback_dir: %w", err))
		}
	}

	if c.GC.Enabled {
		if c.GC.CheckIntervalHours <= 0 {
			errs = append(errs, fmt.Errorf("gc.check_interval_hours must be > 0 when gc is enabled (got %v)", c.GC.CheckIntervalHours))
		}
		if c.GC.MaxAgeDays <= 0 {
			errs = append(errs, fmt.Errorf("gc.max_age_days must be > 0 when gc is enabled (got %d)", c.GC.MaxAgeDays))
		}
		for i, dir := range c.GC.TargetDirs {
			if dir == "" {
				errs = append(errs, fmt.Errorf("gc.target_dirs[%d] must not be empty", i))
				continue
			}
			if c.General.WatchDir != "" {
				if err := ensureStrictSubdir(c.General.WatchDir, dir); err != nil {
					errs = append(errs, fmt.Errorf("gc.target_dirs[%d] (%q): %w", i, dir, err))
				}
			}
		}
	}

	// Sort rule names for deterministic error reporting.
	ruleNames := make([]string, 0, len(c.Rules))
	for name := range c.Rules {
		ruleNames = append(ruleNames, name)
	}
	sort.Strings(ruleNames)

	seenMimes := make(map[string]string)
	seenExts := make(map[string]string)

	for _, name := range ruleNames {
		rule := c.Rules[name]
		if rule.Destination == "" {
			errs = append(errs, fmt.Errorf("rules.%s.destination is required", name))
		} else if c.General.WatchDir != "" {
			if err := ensureStrictSubdir(c.General.WatchDir, rule.Destination); err != nil {
				errs = append(errs, fmt.Errorf("rules.%s.destination: %w", name, err))
			}
		}

		for _, rawMime := range rule.Mimes {
			m := strings.ToLower(strings.TrimSpace(rawMime))
			if m == "" {
				errs = append(errs, fmt.Errorf("rules.%s contains an empty MIME entry", name))
				continue
			}
			if prev, dup := seenMimes[m]; dup {
				errs = append(errs, fmt.Errorf("MIME %q is mapped in both rules.%s and rules.%s", m, prev, name))
			} else {
				seenMimes[m] = name
			}
		}

		for _, rawExt := range rule.Extensions {
			ext := normalizeExt(rawExt)
			if ext == "" || ext == "." {
				errs = append(errs, fmt.Errorf("rules.%s contains an invalid extension %q", name, rawExt))
				continue
			}
			if prev, dup := seenExts[ext]; dup {
				errs = append(errs, fmt.Errorf("extension %q is mapped in both rules.%s and rules.%s", ext, prev, name))
			} else {
				seenExts[ext] = name
			}
		}
	}

	return errors.Join(errs...)
}

// ExpandPath expands leading ~ and environment variables, returning a cleaned absolute path.
func ExpandPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("empty path")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		if p == "~" {
			p = home
		} else {
			p = filepath.Join(home, p[2:])
		}
	}
	p = os.ExpandEnv(p)
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path %q: %w", p, err)
	}
	return filepath.Clean(abs), nil
}

// ensureStrictSubdir verifies target is strictly inside base (not equal to base, not escaping).
func ensureStrictSubdir(base, target string) error {
	cleanBase := filepath.Clean(base)
	cleanTarget := filepath.Clean(target)
	if cleanBase == cleanTarget {
		return fmt.Errorf("destination %q must not equal watch_dir %q", cleanTarget, cleanBase)
	}
	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil {
		return fmt.Errorf("cannot relate %q to watch_dir %q: %w", cleanTarget, cleanBase, err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("destination %q must be inside watch_dir %q", cleanTarget, cleanBase)
	}
	return nil
}

func normalizeExt(ext string) string {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if ext == "" {
		return ""
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return ext
}

// MimeMap returns a flat map of normalized MIME type -> destination directory.
func (c *Config) MimeMap() map[string]string {
	m := make(map[string]string)
	for _, rule := range c.Rules {
		for _, raw := range rule.Mimes {
			k := strings.ToLower(strings.TrimSpace(raw))
			if k != "" {
				m[k] = rule.Destination
			}
		}
	}
	return m
}

// ExtMap returns a flat map of normalized lowercase extension (with leading dot) -> destination directory.
func (c *Config) ExtMap() map[string]string {
	m := make(map[string]string)
	for _, rule := range c.Rules {
		for _, raw := range rule.Extensions {
			k := normalizeExt(raw)
			if k != "" {
				m[k] = rule.Destination
			}
		}
	}
	return m
}

// IgnoredExtensionSet returns a set of lowercase ignored extensions (with leading dot).
func (c *Config) IgnoredExtensionSet() map[string]struct{} {
	s := make(map[string]struct{}, len(c.General.IgnoredExtensions))
	for _, raw := range c.General.IgnoredExtensions {
		if ext := normalizeExt(raw); ext != "" {
			s[ext] = struct{}{}
		}
	}
	return s
}

// AllDirectories returns all directories Karasu must ensure exist on startup.
func (c *Config) AllDirectories() []string {
	seen := make(map[string]struct{})
	add := func(d string) {
		if d != "" {
			seen[filepath.Clean(d)] = struct{}{}
		}
	}
	add(c.General.WatchDir)
	add(c.General.FallbackDir)
	for _, rule := range c.Rules {
		add(rule.Destination)
	}
	for _, d := range c.GC.TargetDirs {
		add(d)
	}
	if c.General.LogFile != "" {
		add(filepath.Dir(c.General.LogFile))
	}

	dirs := make([]string, 0, len(seen))
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs
}

// EnsureDirectories creates watch_dir, fallback_dir, rule destinations, GC target dirs, and log parent dir.
func (c *Config) EnsureDirectories() error {
	for _, dir := range c.AllDirectories() {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create directory %q: %w", dir, err)
		}
	}
	return nil
}

// DebounceDuration converts debounce_seconds into a time.Duration.
func (c *Config) DebounceDuration() time.Duration {
	return time.Duration(c.General.DebounceSeconds * float64(time.Second))
}

// GCInterval converts gc.check_interval_hours into a time.Duration.
func (c *Config) GCInterval() time.Duration {
	return time.Duration(c.GC.CheckIntervalHours * float64(time.Hour))
}

// GCMaxAge converts gc.max_age_days into a time.Duration.
func (c *Config) GCMaxAge() time.Duration {
	return time.Duration(c.GC.MaxAgeDays) * 24 * time.Hour
}
