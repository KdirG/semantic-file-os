package watcher

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/kadir/semantic-file-os/core/internal/parser"
	"github.com/kadir/semantic-file-os/core/internal/storage"
)

const (
	DefaultDebounce   = 1000 * time.Millisecond
	LockRetryCount    = 3
	LockRetryInterval = 200 * time.Millisecond
)

type EventType string

const (
	EventUpsert EventType = "upsert"
	EventRemove EventType = "remove"
)

type FileEvent struct {
	RootID int64
	Path   string
	Type   EventType
}

// Handler is invoked after debouncing and Windows file-lock checks succeed.
type Handler func(ctx context.Context, ev FileEvent)

// PollHandler is invoked periodically for network/NAS roots (is_network=1).
type PollHandler func(ctx context.Context, root storage.WatchedRoot)

// Watcher combines recursive fsnotify watching, 1000ms sliding debouncing,
// bounded serialized event queue (prevents goroutine/SQLite storms during bursts),
// Windows file-lock read verification, and periodic polling for network shares.
type Watcher struct {
	fsw        *fsnotify.Watcher
	debounce   time.Duration
	onEvent    Handler
	onPoll     PollHandler
	logFn      func(string)
	eventQueue chan FileEvent

	mu         sync.Mutex
	roots      map[string]storage.WatchedRoot // abs root path -> root
	timers     map[string]*time.Timer         // abs file path -> debounce timer
	pollCancel map[int64]context.CancelFunc
	closed     bool
}

func New(onEvent Handler, onPoll PollHandler, logFn func(string)) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}
	return &Watcher{
		fsw:        fsw,
		debounce:   DefaultDebounce,
		onEvent:    onEvent,
		onPoll:     onPoll,
		logFn:      logFn,
		eventQueue: make(chan FileEvent, 16384),
		roots:      make(map[string]storage.WatchedRoot),
		timers:     make(map[string]*time.Timer),
		pollCancel: make(map[int64]context.CancelFunc),
	}, nil
}

// AddRoot registers a directory (and all non-ignored subdirectories) with fsnotify.
// If root.IsNetwork is true, also starts a background polling loop as fallback.
func (w *Watcher) AddRoot(ctx context.Context, root storage.WatchedRoot) error {
	absPath, err := filepath.Abs(root.Path)
	if err != nil {
		return err
	}
	root.Path = absPath

	w.mu.Lock()
	w.roots[strings.ToLower(absPath)] = root
	w.mu.Unlock()

	// Add recursive directory watches (best-effort for network paths)
	_ = filepath.WalkDir(absPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || !d.IsDir() {
			return nil
		}
		if p != absPath && isIgnoredDirName(d.Name()) {
			return filepath.SkipDir
		}
		_ = w.fsw.Add(p)
		return nil
	})

	if root.IsNetwork && w.onPoll != nil {
		w.startPolling(ctx, root)
	}
	return nil
}

func (w *Watcher) startPolling(parentCtx context.Context, root storage.WatchedRoot) {
	interval := time.Duration(root.PollIntervalS) * time.Second
	if interval < 15*time.Second {
		interval = 300 * time.Second
	}

	w.mu.Lock()
	if cancel, exists := w.pollCancel[root.ID]; exists {
		cancel()
	}
	pollCtx, cancel := context.WithCancel(parentCtx)
	w.pollCancel[root.ID] = cancel
	w.mu.Unlock()

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				w.onPoll(pollCtx, root)
			}
		}
	}()
}

// Run blocks processing fsnotify events until ctx is cancelled.
func (w *Watcher) Run(ctx context.Context) error {
	defer w.Close()

	// Single serialized consumer drains debounced events without starving SQLite or HTTP API
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case fe := <-w.eventQueue:
				if fe.Type == EventUpsert {
					if IsCloudPlaceholder(fe.Path) {
						if w.logFn != nil {
							w.logFn(fmt.Sprintf("bulut dosyasi (OneDrive) atlandi: %s", fe.Path))
						}
						continue
					}
					if !WaitUntilReadable(fe.Path, LockRetryCount, LockRetryInterval) {
						if _, err := os.Stat(fe.Path); os.IsNotExist(err) {
							fe.Type = EventRemove
						} else {
							if w.logFn != nil {
								w.logFn(fmt.Sprintf("dosya kilitli (atlandi): %s", fe.Path))
							}
							continue
						}
					}
				}
				if w.onEvent != nil {
					w.onEvent(ctx, fe)
				}
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case err, ok := <-w.fsw.Errors:
			if !ok {
				return nil
			}
			if w.logFn != nil {
				w.logFn(fmt.Sprintf("watcher error: %v", err))
			}

		case ev, ok := <-w.fsw.Events:
			if !ok {
				return nil
			}
			w.handleRawEvent(ctx, ev)
		}
	}
}

func (w *Watcher) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	for _, t := range w.timers {
		t.Stop()
	}
	for _, cancel := range w.pollCancel {
		cancel()
	}
	return w.fsw.Close()
}

func (w *Watcher) handleRawEvent(ctx context.Context, ev fsnotify.Event) {
	cleanPath := filepath.Clean(ev.Name)
	base := filepath.Base(cleanPath)

	if isNoiseFile(base) {
		return
	}

	// If a new directory was created, watch it recursively
	if ev.Has(fsnotify.Create) {
		if info, err := os.Stat(cleanPath); err == nil && info.IsDir() {
			if !isIgnoredDirName(base) {
				_ = w.fsw.Add(cleanPath)
			}
			return
		}
	}

	if !parser.IsSupported(cleanPath) {
		return
	}

	rootID := w.findRootID(cleanPath)
	if rootID == 0 {
		return
	}

	evType := EventUpsert
	if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
		if _, err := os.Stat(cleanPath); os.IsNotExist(err) {
			evType = EventRemove
		}
	}

	w.scheduleDebounced(ctx, FileEvent{
		RootID: rootID,
		Path:   cleanPath,
		Type:   evType,
	})
}

func (w *Watcher) scheduleDebounced(ctx context.Context, fe FileEvent) {
	key := strings.ToLower(fe.Path)

	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	if existing, ok := w.timers[key]; ok {
		existing.Stop()
	}
	w.timers[key] = time.AfterFunc(w.debounce, func() {
		w.mu.Lock()
		delete(w.timers, key)
		closed := w.closed
		w.mu.Unlock()

		if closed || ctx.Err() != nil {
			return
		}

		// Enqueue for serialized worker instead of spawning unbounded concurrent goroutines
		select {
		case w.eventQueue <- fe:
		case <-ctx.Done():
		}
	})
	w.mu.Unlock()
}

// WaitUntilReadable checks whether a file can be opened for reading (handles Windows write locks).
func WaitUntilReadable(path string, attempts int, delay time.Duration) bool {
	for i := 0; i < attempts; i++ {
		f, err := os.Open(path)
		if err == nil {
			_ = f.Close()
			return true
		}
		if os.IsNotExist(err) {
			return false
		}
		if i < attempts-1 {
			time.Sleep(delay)
		}
	}
	return false
}

func (w *Watcher) findRootID(path string) int64 {
	lower := strings.ToLower(path)
	w.mu.Lock()
	defer w.mu.Unlock()

	var bestID int64
	bestLen := 0
	for rootLower, r := range w.roots {
		if strings.HasPrefix(lower, rootLower) && len(rootLower) > bestLen {
			bestLen = len(rootLower)
			bestID = r.ID
		}
	}
	return bestID
}

func isIgnoredDirName(name string) bool {
	switch strings.ToLower(name) {
	case ".git", ".hg", ".svn", ".sfos", "node_modules", "__pycache__", "target", "bin", "obj", "$recycle.bin", "system volume information":
		return true
	}
	return false
}

func isNoiseFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "~$") ||
		strings.HasSuffix(lower, ".tmp") ||
		strings.HasSuffix(lower, ".part") ||
		strings.HasSuffix(lower, ".crdownload")
}
