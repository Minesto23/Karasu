package watcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Watcher emits stable, debounced absolute file paths ready for processing.
type Watcher interface {
	Events() <-chan string
	Errors() <-chan error
	Close() error
}

// Debouncer coalesces rapid events per path, firing only after a quiet period.
type Debouncer struct {
	mu     sync.Mutex
	delay  time.Duration
	timers map[string]*time.Timer
	out    chan string
	done   chan struct{}
	closed bool
}

// NewDebouncer creates a Debouncer that emits quiet paths onto the returned channel.
func NewDebouncer(delay time.Duration, bufSize int) *Debouncer {
	if bufSize <= 0 {
		bufSize = 64
	}
	return &Debouncer{
		delay:  delay,
		timers: make(map[string]*time.Timer),
		out:    make(chan string, bufSize),
		done:   make(chan struct{}),
	}
}

// Events returns the channel of debounced file paths.
func (d *Debouncer) Events() <-chan string {
	return d.out
}

// Push resets (or starts) the debounce timer for path.
func (d *Debouncer) Push(path string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return
	}
	if t, ok := d.timers[path]; ok {
		t.Stop()
	}

	delay := d.delay
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		d.mu.Lock()
		// Guard against a timer that was replaced just before firing.
		if d.closed || d.timers[path] != timer {
			d.mu.Unlock()
			return
		}
		delete(d.timers, path)
		d.mu.Unlock()

		select {
		case d.out <- path:
		case <-d.done:
		}
	})
	d.timers[path] = timer
}

// Cancel stops any pending timer for path.
func (d *Debouncer) Cancel(path string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if t, ok := d.timers[path]; ok {
		t.Stop()
		delete(d.timers, path)
	}
}

// Close cancels all pending timers and unblocks any firing callbacks.
func (d *Debouncer) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	close(d.done)
	for path, t := range d.timers {
		t.Stop()
		delete(d.timers, path)
	}
	d.mu.Unlock()
}

// FSWatcher watches a single directory non-recursively using fsnotify with
// per-file debouncing and size/mtime stability verification.
type FSWatcher struct {
	watchDir          string
	logFile           string
	ignored           map[string]struct{}
	stabilityInterval time.Duration

	fsw       *fsnotify.Watcher
	debouncer *Debouncer
	events    chan string
	errs      chan error

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	closeOnce sync.Once
	closeErr  error
}

// FSOptions configures an FSWatcher.
type FSOptions struct {
	WatchDir          string
	LogFile           string
	DebounceDelay     time.Duration
	StabilityInterval time.Duration // defaults to min(DebounceDelay/2, 150ms) when <= 0
	IgnoredExtensions map[string]struct{}
}

// NewFSWatcher starts watching opts.WatchDir non-recursively.
func NewFSWatcher(opts FSOptions) (*FSWatcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}

	watchDir := filepath.Clean(opts.WatchDir)
	if err := fsw.Add(watchDir); err != nil {
		_ = fsw.Close()
		return nil, fmt.Errorf("watch directory %q: %w", watchDir, err)
	}

	stab := opts.StabilityInterval
	if stab <= 0 {
		stab = opts.DebounceDelay / 2
		if stab > 150*time.Millisecond {
			stab = 150 * time.Millisecond
		}
		if stab < 20*time.Millisecond && opts.DebounceDelay > 0 {
			stab = 20 * time.Millisecond
		}
	}

	ignored := make(map[string]struct{}, len(opts.IgnoredExtensions))
	for k := range opts.IgnoredExtensions {
		ignored[strings.ToLower(k)] = struct{}{}
	}

	ctx, cancel := context.WithCancel(context.Background())
	w := &FSWatcher{
		watchDir:          watchDir,
		logFile:           filepath.Clean(opts.LogFile),
		ignored:           ignored,
		stabilityInterval: stab,
		fsw:               fsw,
		debouncer:         NewDebouncer(opts.DebounceDelay, 128),
		events:            make(chan string, 128),
		errs:              make(chan error, 32),
		ctx:               ctx,
		cancel:            cancel,
	}

	w.wg.Add(2)
	go w.readEvents()
	go w.verifyStability()

	return w, nil
}

// Events returns stable, debounced file paths ready to be processed.
func (w *FSWatcher) Events() <-chan string {
	return w.events
}

// Errors returns non-fatal watcher errors (including fsnotify.ErrEventOverflow).
func (w *FSWatcher) Errors() <-chan error {
	return w.errs
}

// Close shuts down the watcher and waits for its background goroutines to exit.
func (w *FSWatcher) Close() error {
	w.closeOnce.Do(func() {
		w.cancel()
		w.debouncer.Close()
		w.closeErr = w.fsw.Close()
		w.wg.Wait()
		close(w.events)
		close(w.errs)
	})
	return w.closeErr
}

func (w *FSWatcher) readEvents() {
	defer w.wg.Done()
	for {
		select {
		case <-w.ctx.Done():
			return
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			w.handleRawEvent(ev)
		case err, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			select {
			case w.errs <- err:
			case <-w.ctx.Done():
				return
			}
		}
	}
}

func (w *FSWatcher) handleRawEvent(ev fsnotify.Event) {
	path := filepath.Clean(ev.Name)

	if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
		w.debouncer.Cancel(path)
		return
	}

	if !ev.Has(fsnotify.Create) && !ev.Has(fsnotify.Write) {
		return
	}

	if w.earlyIgnore(path) {
		return
	}

	w.debouncer.Push(path)
}

func (w *FSWatcher) earlyIgnore(cleanPath string) bool {
	if filepath.Dir(cleanPath) != w.watchDir {
		return true
	}
	if cleanPath == w.logFile || strings.HasPrefix(cleanPath, w.logFile+".") {
		return true
	}
	base := filepath.Base(cleanPath)
	if strings.HasPrefix(base, ".") {
		return true
	}
	lower := strings.ToLower(base)
	for ext := range w.ignored {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func (w *FSWatcher) verifyStability() {
	defer w.wg.Done()
	for {
		select {
		case <-w.ctx.Done():
			return
		case path := <-w.debouncer.Events():
			if w.stabilityInterval <= 0 {
				w.emit(path)
				continue
			}
			// Check stability in its own short-lived goroutine so one slow file
			// doesn't delay other debounced events.
			w.wg.Add(1)
			go func(p string) {
				defer w.wg.Done()
				if w.isStable(p) {
					w.emit(p)
				}
			}(path)
		}
	}
}

func (w *FSWatcher) isStable(path string) bool {
	info1, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info1.IsDir() || info1.Mode()&os.ModeSymlink != 0 || !info1.Mode().IsRegular() {
		return false
	}

	timer := time.NewTimer(w.stabilityInterval)
	defer timer.Stop()
	select {
	case <-w.ctx.Done():
		return false
	case <-timer.C:
	}

	info2, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		return false
	}

	if info1.Size() != info2.Size() || !info1.ModTime().Equal(info2.ModTime()) {
		// File is still being modified; re-debounce it.
		w.debouncer.Push(path)
		return false
	}
	return true
}

func (w *FSWatcher) emit(path string) {
	select {
	case w.events <- path:
	case <-w.ctx.Done():
	}
}
