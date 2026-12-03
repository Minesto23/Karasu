package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/fsnotify/fsnotify"

	"github.com/minesto/karasu/internal/auditlog"
	"github.com/minesto/karasu/internal/config"
	"github.com/minesto/karasu/internal/detect"
	"github.com/minesto/karasu/internal/gc"
	"github.com/minesto/karasu/internal/processor"
	"github.com/minesto/karasu/internal/router"
	"github.com/minesto/karasu/internal/trash"
	"github.com/minesto/karasu/internal/watcher"
)

const defaultWorkerCount = 4

// Options configures an App instance.
type Options struct {
	Config     *config.Config
	ConfigPath string
	DryRun     bool
	Workers    int
	DiagLogger *slog.Logger
	Trasher    trash.Trasher
}

// App coordinates the watcher, worker pool, processor, garbage collector, and audit log.
type App struct {
	cfgPath string
	dryRun  bool
	workers int
	diag    *slog.Logger
	trasher trash.Trasher

	mu   sync.RWMutex
	cfg  *config.Config
	proc *processor.Processor
	log  *auditlog.Logger
}

// New constructs an App from a validated configuration.
func New(opts Options) (*App, error) {
	if opts.Config == nil {
		return nil, errors.New("config is required")
	}
	workers := opts.Workers
	if workers <= 0 {
		workers = defaultWorkerCount
	}
	diag := opts.DiagLogger
	if diag == nil {
		diag = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}

	return &App{
		cfg:     opts.Config,
		cfgPath: opts.ConfigPath,
		dryRun:  opts.DryRun,
		workers: workers,
		diag:    diag,
		trasher: opts.Trasher,
	}, nil
}

// Init creates the default config (if missing), directory layout, and audit log file (FR-INIT-1..4).
func Init(configPath string, out io.Writer) (*config.Config, bool, error) {
	expanded, err := config.ExpandPath(configPath)
	if err != nil {
		return nil, false, fmt.Errorf("resolve config path: %w", err)
	}

	createdConfig := false
	if _, err := os.Stat(expanded); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(expanded), 0o755); err != nil {
			return nil, false, fmt.Errorf("create config directory: %w", err)
		}
		if err := os.WriteFile(expanded, config.DefaultTOML, 0o644); err != nil {
			return nil, false, fmt.Errorf("write default config: %w", err)
		}
		createdConfig = true
		if out != nil {
			fmt.Fprintf(out, "Created default config: %s\n", expanded)
		}
	} else if err != nil {
		return nil, false, fmt.Errorf("stat config %q: %w", expanded, err)
	} else if out != nil {
		fmt.Fprintf(out, "Config already exists: %s\n", expanded)
	}

	cfg, err := config.Load(expanded)
	if err != nil {
		return nil, createdConfig, err
	}
	if err := cfg.EnsureDirectories(); err != nil {
		return nil, createdConfig, err
	}

	al, err := openAuditLog(cfg)
	if err != nil {
		return nil, createdConfig, err
	}
	if err := al.Close(); err != nil {
		return nil, createdConfig, err
	}

	if out != nil {
		fmt.Fprintf(out, "Initialized directories under: %s\n", cfg.General.WatchDir)
		fmt.Fprintf(out, "Audit log ready: %s\n", cfg.General.LogFile)
	}
	return cfg, createdConfig, nil
}

func openAuditLog(cfg *config.Config) (*auditlog.Logger, error) {
	maxBytes := int64(cfg.General.MaxLogSizeMB) * 1024 * 1024
	return auditlog.New(
		cfg.General.LogFile,
		auditlog.WithRotation(maxBytes, cfg.General.MaxLogBackups),
	)
}

func (a *App) buildProcessor(cfg *config.Config, log *auditlog.Logger) *processor.Processor {
	det := detect.New(cfg.General.HeaderBytes, cfg.MimeAliases)
	rt := router.New(cfg.MimeMap(), cfg.General.FallbackDir, a.dryRun)
	return processor.New(processor.Options{
		WatchDir:          cfg.General.WatchDir,
		LogFile:           cfg.General.LogFile,
		IgnoredExtensions: cfg.IgnoredExtensionSet(),
		ExtensionFallback: cfg.General.ExtensionFallback,
		ExtMap:            cfg.ExtMap(),
		Detector:          det,
		Mover:             rt,
		Logger:            log,
	})
}

func (a *App) currentProcessor() *processor.Processor {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.proc
}

func (a *App) resolveTrasher() (trash.Trasher, error) {
	if a.trasher != nil {
		return a.trasher, nil
	}
	return trash.NewFreeDesktop()
}

// SortOnce ensures directories exist and sorts all existing files in watch_dir (FR-CLI-5).
func (a *App) SortOnce() error {
	if err := a.cfg.EnsureDirectories(); err != nil {
		return err
	}
	al, err := openAuditLog(a.cfg)
	if err != nil {
		return err
	}
	defer al.Close()

	proc := a.buildProcessor(a.cfg, al)
	return proc.SweepExisting()
}

// GCOnce runs a single garbage-collection pass on demand (FR-GC-8, FR-CLI-6).
func (a *App) GCOnce() (gc.Result, error) {
	if err := a.cfg.EnsureDirectories(); err != nil {
		return gc.Result{}, err
	}
	al, err := openAuditLog(a.cfg)
	if err != nil {
		return gc.Result{}, err
	}
	defer al.Close()

	var tr trash.Trasher
	if a.cfg.General.UseTrash {
		tr, err = a.resolveTrasher()
		if err != nil {
			return gc.Result{}, err
		}
	}

	collector := gc.New(gc.Options{
		WatchDir:   a.cfg.General.WatchDir,
		TargetDirs: a.cfg.GC.TargetDirs,
		MaxAge:     a.cfg.GCMaxAge(),
		Interval:   a.cfg.GCInterval(),
		UseTrash:   a.cfg.General.UseTrash,
		DryRun:     a.dryRun,
		Trasher:    tr,
		Logger:     al,
	})
	return collector.RunOnce(), nil
}

// Run starts the daemon, sweeps pre-existing files, watches for new events, runs GC,
// listens for SIGHUP config reloads, and shuts down cleanly when ctx is cancelled.
func (a *App) Run(ctx context.Context) error {
	if err := a.cfg.EnsureDirectories(); err != nil {
		return err
	}

	al, err := openAuditLog(a.cfg)
	if err != nil {
		return err
	}
	defer func() {
		al.Log(auditlog.Karasu, "Daemon stopped.")
		_ = al.Close()
	}()

	a.mu.Lock()
	a.log = al
	a.proc = a.buildProcessor(a.cfg, al)
	a.mu.Unlock()

	modeNote := ""
	if a.dryRun {
		modeNote = " (dry-run)"
	}
	al.Log(auditlog.Karasu, "Daemon started%s. Watching %s", modeNote, a.cfg.General.WatchDir)
	a.diag.Info("karasu daemon started", "watch_dir", a.cfg.General.WatchDir, "dry_run", a.dryRun)

	// FR-WATCH-6: sort pre-existing regular files before/while watching.
	if err := a.currentProcessor().SweepExisting(); err != nil {
		al.Log(auditlog.Error, "startup sweep failed: %v", err)
		a.diag.Error("startup sweep failed", "err", err)
	}

	w, err := watcher.NewFSWatcher(watcher.FSOptions{
		WatchDir:          a.cfg.General.WatchDir,
		LogFile:           a.cfg.General.LogFile,
		DebounceDelay:     a.cfg.DebounceDuration(),
		IgnoredExtensions: a.cfg.IgnoredExtensionSet(),
	})
	if err != nil {
		al.Log(auditlog.Error, "watcher startup failed: %v", err)
		return err
	}

	var wg sync.WaitGroup

	// Worker pool
	for i := 0; i < a.workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for {
				select {
				case path, ok := <-w.Events():
					if !ok {
						return
					}
					a.safeProcess(workerID, path)
				case <-ctx.Done():
					return
				}
			}
		}(i)
	}

	// Watcher error monitor (FR-WATCH-7)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case err, ok := <-w.Errors():
				if !ok {
					return
				}
				a.diag.Warn("watcher error", "err", err)
				if errors.Is(err, fsnotify.ErrEventOverflow) {
					a.diag.Warn("inotify event overflow; running full sweep")
					if sweepErr := a.currentProcessor().SweepExisting(); sweepErr != nil {
						a.diag.Error("overflow sweep failed", "err", sweepErr)
					}
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	// Garbage collector (FR-GC-1..4)
	if a.cfg.GC.Enabled {
		var tr trash.Trasher
		if a.cfg.General.UseTrash {
			tr, err = a.resolveTrasher()
			if err != nil {
				a.diag.Error("failed to initialize trasher; GC will report errors", "err", err)
			}
		}
		collector := gc.New(gc.Options{
			WatchDir:   a.cfg.General.WatchDir,
			TargetDirs: a.cfg.GC.TargetDirs,
			MaxAge:     a.cfg.GCMaxAge(),
			Interval:   a.cfg.GCInterval(),
			UseTrash:   a.cfg.General.UseTrash,
			DryRun:     a.dryRun,
			Trasher:    tr,
			Logger:     al,
		})
		wg.Add(1)
		go func() {
			defer wg.Done()
			collector.Run(ctx)
		}()
	}

	// SIGHUP configuration reload (FR-CFG-5)
	if a.cfgPath != "" {
		sighup := make(chan os.Signal, 1)
		signal.Notify(sighup, syscall.SIGHUP)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer signal.Stop(sighup)
			for {
				select {
				case <-ctx.Done():
					return
				case <-sighup:
					a.reloadConfig()
				}
			}
		}()
	}

	<-ctx.Done()
	a.diag.Info("shutting down karasu daemon")

	_ = w.Close()
	wg.Wait()
	return nil
}

func (a *App) safeProcess(workerID int, path string) {
	defer func() {
		if r := recover(); r != nil {
			a.diag.Error("worker panic recovered", "worker", workerID, "path", path, "panic", r)
			if a.log != nil {
				a.log.Log(auditlog.Error, "internal panic while processing %s: %v", filepath.Base(path), r)
			}
		}
	}()
	a.currentProcessor().Process(path)
}

func (a *App) reloadConfig() {
	newCfg, err := config.Load(a.cfgPath)
	if err != nil {
		a.diag.Error("SIGHUP config reload failed; keeping active config", "err", err)
		a.log.Log(auditlog.Error, "config reload failed: %v", err)
		return
	}
	if err := newCfg.EnsureDirectories(); err != nil {
		a.diag.Error("SIGHUP directory creation failed; keeping active config", "err", err)
		a.log.Log(auditlog.Error, "config reload dir setup failed: %v", err)
		return
	}

	a.mu.Lock()
	a.cfg = newCfg
	a.proc = a.buildProcessor(newCfg, a.log)
	a.mu.Unlock()

	a.diag.Info("reloaded configuration", "config", a.cfgPath)
	a.log.Log(auditlog.Karasu, "Configuration reloaded from %s", a.cfgPath)
}
