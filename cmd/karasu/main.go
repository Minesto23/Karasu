package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/minesto/karasu/internal/app"
	"github.com/minesto/karasu/internal/config"
	"github.com/minesto/karasu/internal/service"
)

// version is overridden at build time via -ldflags "-X main.version=...".
var version = "1.0.0"

func main() {
	cmd := newRootCmd()
	if err := cmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func resolveConfigPath(flagVal string) (string, error) {
	if flagVal != "" {
		return config.ExpandPath(flagVal)
	}
	return config.DefaultConfigPath()
}

func newRootCmd() *cobra.Command {
	var configFlag string
	var verbose bool

	root := &cobra.Command{
		Use:           "karasu",
		Short:         "Karasu (烏) — Smart MIME-Type Download Organizer for Linux",
		Long:          "Karasu watches ~/Downloads, identifies each file by its real binary magic header, sorts it into category folders without overwriting, logs every action, and periodically trashes stale installers.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().StringVarP(&configFlag, "config", "c", "", "path to config.toml (default ~/.config/karasu/config.toml)")
	root.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "enable debug diagnostics on stderr")

	makeDiagLogger := func(cmd *cobra.Command) *slog.Logger {
		lvl := slog.LevelInfo
		if verbose {
			lvl = slog.LevelDebug
		}
		return slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: lvl}))
	}

	// karasu run
	var runDryRun bool
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Start the Karasu daemon in the foreground",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath, err := resolveConfigPath(configFlag)
			if err != nil {
				return err
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			a, err := app.New(app.Options{
				Config:     cfg,
				ConfigPath: cfgPath,
				DryRun:     runDryRun,
				DiagLogger: makeDiagLogger(cmd),
			})
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			return a.Run(ctx)
		},
	}
	runCmd.Flags().BoolVar(&runDryRun, "dry-run", false, "log intended actions without moving or removing files")

	// karasu init
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Create default config, category directories, and audit log",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath, err := resolveConfigPath(configFlag)
			if err != nil {
				return err
			}
			_, _, err = app.Init(cfgPath, cmd.OutOrStdout())
			return err
		},
	}

	// karasu sort
	var sortDryRun bool
	sortCmd := &cobra.Command{
		Use:   "sort",
		Short: "Run a one-shot sort of existing files in watch_dir",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath, err := resolveConfigPath(configFlag)
			if err != nil {
				return err
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			a, err := app.New(app.Options{
				Config:     cfg,
				ConfigPath: cfgPath,
				DryRun:     sortDryRun,
				DiagLogger: makeDiagLogger(cmd),
			})
			if err != nil {
				return err
			}
			if err := a.SortOnce(); err != nil {
				return err
			}
			if sortDryRun {
				fmt.Fprintf(cmd.OutOrStdout(), "Dry-run sort complete. See %s for details.\n", cfg.General.LogFile)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "Sort complete. See %s for details.\n", cfg.General.LogFile)
			}
			return nil
		},
	}
	sortCmd.Flags().BoolVar(&sortDryRun, "dry-run", false, "log intended moves without moving files")

	// karasu gc
	var gcDryRun bool
	gcCmd := &cobra.Command{
		Use:   "gc",
		Short: "Run a one-shot installer garbage-collection pass",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath, err := resolveConfigPath(configFlag)
			if err != nil {
				return err
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			a, err := app.New(app.Options{
				Config:     cfg,
				ConfigPath: cfgPath,
				DryRun:     gcDryRun,
				DiagLogger: makeDiagLogger(cmd),
			})
			if err != nil {
				return err
			}
			res, err := a.GCOnce()
			if err != nil {
				return err
			}
			prefix := "GC"
			if gcDryRun {
				prefix = "GC (dry-run)"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s complete: scanned=%d cleaned=%d errors=%d\n",
				prefix, res.Scanned, res.Cleaned, res.Errors)
			return nil
		},
	}
	gcCmd.Flags().BoolVar(&gcDryRun, "dry-run", false, "log intended cleanups without trashing or deleting files")

	// karasu validate
	validateCmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate configuration file and exit with status code",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath, err := resolveConfigPath(configFlag)
			if err != nil {
				return err
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Config is valid: %s (watching %s, %d rules)\n",
				cfgPath, cfg.General.WatchDir, len(cfg.Rules))
			return nil
		},
	}

	// karasu install
	installCmd := &cobra.Command{
		Use:   "install",
		Short: "Initialize layout and install/enable the systemd user service",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath, err := resolveConfigPath(configFlag)
			if err != nil {
				return err
			}
			cfg, _, err := app.Init(cfgPath, cmd.OutOrStdout())
			if err != nil {
				return err
			}
			unitPath, err := service.Install(service.InstallOptions{
				ConfigPath: cfgPath,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Installed and started systemd user service: %s\n", unitPath)
			fmt.Fprintf(cmd.OutOrStdout(), "Config:    %s\n", cfgPath)
			fmt.Fprintf(cmd.OutOrStdout(), "Audit log: %s\n", cfg.General.LogFile)
			fmt.Fprintf(cmd.OutOrStdout(), "Status:    systemctl --user status %s\n", service.ServiceName)
			fmt.Fprintf(cmd.OutOrStdout(), "Journal:   journalctl --user -u %s -f\n", service.ServiceName)
			return nil
		},
	}

	// karasu uninstall
	uninstallCmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Disable and remove the systemd user service (keeps user files and logs)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			unitPath, err := service.DefaultUnitPath()
			if err != nil {
				return err
			}
			if err := service.Uninstall(unitPath, nil); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed systemd user service: %s\n", unitPath)
			fmt.Fprintln(cmd.OutOrStdout(), "Your Downloads folders, config, and audit log were left untouched.")
			return nil
		},
	}

	// karasu version
	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print the Karasu version",
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "karasu %s\n", version)
		},
	}

	root.AddCommand(runCmd, initCmd, sortCmd, gcCmd, validateCmd, installCmd, uninstallCmd, versionCmd)
	return root
}
