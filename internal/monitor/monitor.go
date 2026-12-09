package monitor

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"

	"github.com/fsnotify/fsnotify"
)

const (
	SettingLibraryMonitorDelay = "library_monitor_delay"
	DefaultMonitorDelaySeconds = 60
	tempIgnoreReleaseDelay     = 45 * time.Second
)

// FlushFunc is invoked after the debounce window closes with the owning libraryID and coalesced paths.
type FlushFunc func(libraryID string, paths []string)

// Status summarizes the live state of the realtime library monitor.
type Status struct {
	Running      bool       `json:"running"`
	WatchedDirs  int        `json:"watched_dirs"`
	WatchedRoots []string   `json:"watched_roots"`
	PendingPaths int        `json:"pending_paths"`
	DelaySeconds int        `json:"delay_seconds"`
	LastEventAt  *time.Time `json:"last_event_at,omitempty"`
	LastFlushAt  *time.Time `json:"last_flush_at,omitempty"`
}

// LibraryMonitor mirrors Jellyfin's Emby.Server.Implementations.IO.LibraryMonitor:
//   - Watches all media libraries with EnableRealtimeMonitor enabled (recursively via fsnotify)
//   - Automatically adds newly created subdirectories to the watcher
//   - Supports temporary self-change suppression (ReportFileSystemChangeBeginning / Complete)
//   - Coalesces burst events via FileRefresher with configurable LibraryMonitorDelay
//   - Also serves as the unified entrypoint for external webhook notifications (/Library/Media/Updated)
type LibraryMonitor struct {
	db            *database.DB
	defaultDelay  time.Duration
	onFlush       FlushFunc
	onStrmChanged func(path string)

	mu               sync.Mutex
	reloadExecMu     sync.Mutex
	watcher          *fsnotify.Watcher
	watchedRoots     []string
	watchedDirs      map[string]struct{}
	refreshers       []*fileRefresher
	tempIgnoredPaths map[string]struct{}
	stopCh           chan struct{}
	doneCh           chan struct{}
	reloadRunning    bool
	reloadPending    bool
	reloadDoneCh     chan struct{}
	running          bool
	disposed         bool
	lastEventAt      *time.Time
	lastFlushAt      *time.Time
	// delayOverrideNS is intended for unit tests to keep debounce fast without touching DB settings.
	// Stored atomically so DelayDuration() is completely lock-free and safe to call under m.mu.
	delayOverrideNS atomic.Int64
}

// New creates a new LibraryMonitor. Call Start() to begin watching enabled library directories.
func New(db *database.DB, defaultDelaySeconds int, onFlush FlushFunc) *LibraryMonitor {
	if defaultDelaySeconds <= 0 {
		defaultDelaySeconds = DefaultMonitorDelaySeconds
	}
	return &LibraryMonitor{
		db:               db,
		defaultDelay:     time.Duration(defaultDelaySeconds) * time.Second,
		onFlush:          onFlush,
		watchedDirs:      make(map[string]struct{}),
		tempIgnoredPaths: make(map[string]struct{}),
	}
}

// SetDelayOverride overrides the debounce delay (primarily for tests).
func (m *LibraryMonitor) SetDelayOverride(d time.Duration) {
	m.delayOverrideNS.Store(int64(d))
}

// SetStrmChangeHook registers an optional callback invoked when an existing .strm file is modified on disk.
func (m *LibraryMonitor) SetStrmChangeHook(fn func(path string)) {
	m.mu.Lock()
	m.onStrmChanged = fn
	m.mu.Unlock()
}

// DelayDuration resolves the active debounce delay (DB setting > config default > 60s).
// Lock-free so fileRefresher callbacks can invoke it safely while LibraryMonitor holds m.mu.
func (m *LibraryMonitor) DelayDuration() time.Duration {
	if ov := time.Duration(m.delayOverrideNS.Load()); ov > 0 {
		return ov
	}
	if m.db != nil {
		raw := strings.TrimSpace(m.db.GetSetting(SettingLibraryMonitorDelay, ""))
		if raw != "" {
			if secs, err := strconv.Atoi(raw); err == nil && secs >= 1 && secs <= 3600 {
				return time.Duration(secs) * time.Second
			}
		}
	}
	if m.defaultDelay > 0 {
		return m.defaultDelay
	}
	return DefaultMonitorDelaySeconds * time.Second
}

// DelaySeconds returns the effective debounce delay in whole seconds.
func (m *LibraryMonitor) DelaySeconds() int {
	return durationToSeconds(m.DelayDuration())
}

func durationToSeconds(d time.Duration) int {
	secs := int(d / time.Second)
	if secs <= 0 {
		return DefaultMonitorDelaySeconds
	}
	return secs
}

// Start initializes fsnotify watching for all enabled libraries and starts the event loop.
func (m *LibraryMonitor) Start() error {
	m.mu.Lock()
	if m.disposed || m.running {
		m.mu.Unlock()
		return nil
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	m.watcher = w
	m.stopCh = make(chan struct{})
	m.doneCh = make(chan struct{})
	m.running = true
	stopCh := m.stopCh
	doneCh := m.doneCh
	m.mu.Unlock()

	m.Reload()

	go m.eventLoop(w, stopCh, doneCh)
	return nil
}

// Stop halts directory watching and disposes all pending debounce refreshers.
func (m *LibraryMonitor) Stop() {
	m.mu.Lock()
	if m.disposed {
		m.mu.Unlock()
		return
	}
	m.disposed = true
	wasRunning := m.running
	m.running = false
	w := m.watcher
	m.watcher = nil
	stopCh := m.stopCh
	doneCh := m.doneCh
	reloadDoneCh := m.reloadDoneCh
	refreshers := m.refreshers
	m.refreshers = nil
	m.watchedDirs = make(map[string]struct{})
	m.watchedRoots = nil
	m.reloadPending = false
	m.mu.Unlock()

	for _, r := range refreshers {
		r.dispose()
	}
	if stopCh != nil {
		close(stopCh)
	}
	if w != nil {
		_ = w.Close()
	}
	if reloadDoneCh != nil {
		<-reloadDoneCh
	}
	if wasRunning && doneCh != nil {
		<-doneCh
	}
}

// Reload synchronizes watched directories with the current libraries table (called on Start and
// whenever a synchronous refresh is explicitly required).
func (m *LibraryMonitor) Reload() {
	m.mu.Lock()
	if m.watcher == nil || m.disposed {
		m.mu.Unlock()
		return
	}
	stopCh := m.stopCh
	m.mu.Unlock()

	m.reloadWithStop(stopCh)
}

// ReloadAsync schedules a background Reload so HTTP handlers (e.g. creating, updating, or deleting
// a library) do not block on recursive directory walks. Concurrent requests are coalesced so at
// most one reload runs at a time while guaranteeing the latest library state is applied.
func (m *LibraryMonitor) ReloadAsync() {
	m.mu.Lock()
	if m.watcher == nil || m.disposed {
		m.mu.Unlock()
		return
	}
	if m.reloadRunning {
		m.reloadPending = true
		m.mu.Unlock()
		return
	}
	m.reloadRunning = true
	doneCh := make(chan struct{})
	m.reloadDoneCh = doneCh
	stopCh := m.stopCh
	m.mu.Unlock()

	go func() {
		defer close(doneCh)
		for {
			m.reloadWithStop(stopCh)
			m.mu.Lock()
			if !m.reloadPending || m.watcher == nil || m.disposed {
				m.reloadRunning = false
				m.reloadPending = false
				m.reloadDoneCh = nil
				m.mu.Unlock()
				return
			}
			m.reloadPending = false
			m.mu.Unlock()
		}
	}()
}

// WaitReload blocks until any in-flight ReloadAsync pass completes.
func (m *LibraryMonitor) WaitReload() {
	for {
		m.mu.Lock()
		if !m.reloadRunning {
			m.mu.Unlock()
			return
		}
		doneCh := m.reloadDoneCh
		m.mu.Unlock()
		if doneCh != nil {
			<-doneCh
		}
	}
}

func (m *LibraryMonitor) reloadWithStop(stopCh <-chan struct{}) {
	m.reloadExecMu.Lock()
	defer m.reloadExecMu.Unlock()

	roots := m.collectEnabledRoots()

	// Build desired directory set by recursively walking each enabled root.
	desired := make(map[string]struct{}, 64)
	for _, root := range roots {
		select {
		case <-stopCh:
			return
		default:
		}
		if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
			slog.Info("skipping realtime monitor for inaccessible path", "path", root)
			continue
		}
		collectWatchDirs(root, root, desired, stopCh)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.watcher == nil || m.disposed {
		return
	}

	// Remove directories no longer watched.
	for oldDir := range m.watchedDirs {
		if _, keep := desired[oldDir]; !keep {
			_ = m.watcher.Remove(oldDir)
			delete(m.watchedDirs, oldDir)
		}
	}

	// Add new directories.
	added := 0
	for dir := range desired {
		if _, exists := m.watchedDirs[dir]; exists {
			continue
		}
		if err := m.watcher.Add(dir); err != nil {
			slog.Warn("failed to watch directory", "path", dir, "err", err)
			continue
		}
		m.watchedDirs[dir] = struct{}{}
		added++
	}
	m.watchedRoots = roots

	slog.Info("library realtime monitor synchronized",
		"roots", len(roots),
		"watched_dirs", len(m.watchedDirs),
		"newly_added", added,
		"delay_sec", m.DelaySeconds(),
	)
}

// Status returns a snapshot of the monitor's current state.
func (m *LibraryMonitor) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	pending := 0
	for _, r := range m.refreshers {
		pending += r.pendingCount()
	}
	roots := append([]string(nil), m.watchedRoots...)
	return Status{
		Running:      m.running && !m.disposed,
		WatchedDirs:  len(m.watchedDirs),
		WatchedRoots: roots,
		PendingPaths: pending,
		DelaySeconds: m.DelaySeconds(),
		LastEventAt:  m.lastEventAt,
		LastFlushAt:  m.lastFlushAt,
	}
}

// ReportFileSystemChangeBeginning temporarily ignores filesystem events under path while the
// server itself writes NFO/images (mirrors Jellyfin ILibraryMonitor.ReportFileSystemChangeBeginning).
func (m *LibraryMonitor) ReportFileSystemChangeBeginning(path string) {
	p := normalizePath(path)
	if p == "" {
		return
	}
	m.mu.Lock()
	m.tempIgnoredPaths[p] = struct{}{}
	m.mu.Unlock()
}

// ReportFileSystemChangeComplete releases a previously suppressed path after Jellyfin's grace
// window and optionally triggers a refresh for that path.
func (m *LibraryMonitor) ReportFileSystemChangeComplete(path string, refreshPath bool) {
	p := normalizePath(path)
	if p == "" {
		return
	}
	time.AfterFunc(tempIgnoreReleaseDelay, func() {
		m.mu.Lock()
		delete(m.tempIgnoredPaths, p)
		disposed := m.disposed
		m.mu.Unlock()
		if !disposed && refreshPath {
			m.ReportFileSystemChanged(p)
		}
	})
}

// ReportFileSystemChanged notifies the monitor that a file or directory changed (called by
// Jellyfin/Emby webhook endpoints or the built-in admin file manager).
func (m *LibraryMonitor) ReportFileSystemChanged(path string) {
	m.reportChanged(path, false)
}

func (m *LibraryMonitor) reportChanged(path string, realtimeOnly bool) {
	p := normalizePath(path)
	if p == "" {
		return
	}

	m.mu.Lock()
	if m.disposed {
		m.mu.Unlock()
		return
	}
	if m.isTempIgnoredLocked(p) {
		m.mu.Unlock()
		slog.Debug("ignoring self-originated change", "path", p)
		return
	}
	m.mu.Unlock()

	if ShouldIgnorePath(p) {
		return
	}

	// Verify the path belongs to at least one configured library and isn't masked by .ignore.
	libs := m.findLibrariesForPath(p, realtimeOnly)
	if len(libs) == 0 {
		return
	}
	allDotIgnored := true
	for _, lib := range libs {
		for _, root := range libraryAbsRoots(lib) {
			if scanner.IsSubPath(root, p) && !HasDotIgnoreAncestor(p, root) {
				allDotIgnored = false
				break
			}
		}
		if !allDotIgnored {
			break
		}
	}
	if allDotIgnored {
		return
	}

	now := time.Now().UTC()
	m.mu.Lock()
	m.lastEventAt = &now
	m.mu.Unlock()

	m.createOrCoalesceRefresher(p, libs)
}

func (m *LibraryMonitor) isTempIgnoredLocked(p string) bool {
	for ignored := range m.tempIgnoredPaths {
		if samePathFold(ignored, p) || containsSubPathFold(ignored, p) {
			return true
		}
		parent := filepath.Dir(ignored)
		if parent != "" && parent != ignored && samePathFold(parent, p) {
			return true
		}
	}
	return false
}

// createOrCoalesceRefresher implements Jellyfin's LibraryMonitor.CreateRefresher coalescing rules:
//  1. Equal path -> restart timer
//  2. Child of an existing refresher -> add to existing refresher & restart timer
//  3. Parent of an existing refresher -> promote refresher root to parent & restart timer
//  4. Sibling of an existing refresher -> rebase to shared parent (unless parent is a library root,
//     in which case keep separate refreshers to avoid escalating two movies into a full-library scan)
func (m *LibraryMonitor) createOrCoalesceRefresher(path string, libs []model.Library) {
	parentPath := filepath.Dir(path)
	parentIsLibRoot := false
	for _, lib := range libs {
		for _, r := range libraryAbsRoots(lib) {
			if samePathFold(parentPath, r) {
				parentIsLibRoot = true
				break
			}
		}
		if parentIsLibRoot {
			break
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.disposed {
		return
	}

	for _, ref := range m.refreshers {
		refPath := ref.path()
		if samePathFold(path, refPath) {
			ref.restartTimer()
			return
		}
		if containsSubPathFold(refPath, path) {
			ref.addPath(path)
			return
		}
		if containsSubPathFold(path, refPath) {
			ref.resetPath(path, "")
			return
		}
		if !parentIsLibRoot && parentPath != "" && parentPath != path && samePathFold(filepath.Dir(refPath), parentPath) {
			ref.resetPath(parentPath, path)
			return
		}
	}

	ref := newFileRefresher(path, m.DelayDuration, m.onRefresherCompleted)
	m.refreshers = append(m.refreshers, ref)
}

func (m *LibraryMonitor) onRefresherCompleted(ref *fileRefresher, paths []string) {
	m.mu.Lock()
	for i, existing := range m.refreshers {
		if existing == ref {
			m.refreshers = append(m.refreshers[:i], m.refreshers[i+1:]...)
			break
		}
	}
	now := time.Now().UTC()
	m.lastFlushAt = &now
	disposed := m.disposed
	flush := m.onFlush
	m.mu.Unlock()

	if disposed || flush == nil || len(paths) == 0 {
		return
	}

	// Group affected paths by owning library ID.
	byLib := make(map[string][]string)
	for _, p := range paths {
		for _, lib := range m.FindLibrariesForPath(p) {
			byLib[lib.ID] = appendUniquePath(byLib[lib.ID], p)
		}
	}

	for libID, libPaths := range byLib {
		slog.Info("realtime monitor triggering partial refresh", "library_id", libID, "paths", len(libPaths))
		flush(libID, libPaths)
	}
}

func (m *LibraryMonitor) eventLoop(w *fsnotify.Watcher, stopCh <-chan struct{}, doneCh chan<- struct{}) {
	defer close(doneCh)
	for {
		select {
		case <-stopCh:
			return
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			m.handleFSNotifyEvent(ev)
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			slog.Warn("library monitor fsnotify error", "err", err)
		}
	}
}

func (m *LibraryMonitor) handleFSNotifyEvent(ev fsnotify.Event) {
	// Ignore pure Chmod noise.
	if ev.Op == fsnotify.Chmod {
		return
	}
	p := normalizePath(ev.Name)
	if p == "" || ShouldIgnorePath(p) {
		return
	}

	// When a new directory is created, register watchers recursively and report any files that
	// were already written inside it before fsnotify attached (handles fast `mkdir -p` + copy).
	if ev.Op&fsnotify.Create != 0 {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			m.watchNewSubtree(p)
		}
	}

	// When a directory is removed or renamed away, prune stale entries from watchedDirs.
	if ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
		m.pruneWatchedSubtree(p)
	}

	// When a .strm file is modified in place, notify the optional MediaInfo re-extract hook.
	if ev.Op&fsnotify.Write != 0 && strings.EqualFold(filepath.Ext(p), ".strm") {
		m.mu.Lock()
		hook := m.onStrmChanged
		m.mu.Unlock()
		if hook != nil {
			go hook(p)
		}
	}

	m.reportChanged(p, true)
}

func (m *LibraryMonitor) watchNewSubtree(dir string) {
	m.mu.Lock()
	stopCh := m.stopCh
	m.mu.Unlock()

	newDirs := make(map[string]struct{})
	collectWatchDirs(dir, dir, newDirs, stopCh)

	m.mu.Lock()
	w := m.watcher
	disposed := m.disposed
	if w != nil && !disposed {
		for d := range newDirs {
			if _, ok := m.watchedDirs[d]; ok {
				continue
			}
			if err := w.Add(d); err == nil {
				m.watchedDirs[d] = struct{}{}
			}
		}
	}
	m.mu.Unlock()
}

func (m *LibraryMonitor) pruneWatchedSubtree(removedPath string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for d := range m.watchedDirs {
		if samePathFold(d, removedPath) || containsSubPathFold(removedPath, d) {
			if m.watcher != nil {
				_ = m.watcher.Remove(d)
			}
			delete(m.watchedDirs, d)
		}
	}
}

// FindLibrariesForPath returns all non-boxset libraries whose configured root paths contain p.
func (m *LibraryMonitor) FindLibrariesForPath(p string) []model.Library {
	return m.findLibrariesForPath(p, false)
}

func (m *LibraryMonitor) findLibrariesForPath(p string, realtimeOnly bool) []model.Library {
	if m.db == nil || p == "" {
		return nil
	}
	var libs []model.Library
	q := m.db.Read().Where("kind <> ?", "boxsets")
	if realtimeOnly {
		q = q.Where("enable_realtime_monitor = ?", true)
	}
	if err := q.Find(&libs).Error; err != nil {
		return nil
	}
	var matched []model.Library
	for _, lib := range libs {
		for _, root := range libraryAbsRoots(lib) {
			if samePathFold(root, p) || scanner.IsSubPath(root, p) {
				matched = append(matched, lib)
				break
			}
		}
	}
	return matched
}

func (m *LibraryMonitor) collectEnabledRoots() []string {
	if m.db == nil {
		return nil
	}
	var libs []model.Library
	if err := m.db.Read().Where("enable_realtime_monitor = ? AND kind <> ?", true, "boxsets").Find(&libs).Error; err != nil {
		return nil
	}
	var all []string
	seen := make(map[string]bool)
	for _, lib := range libs {
		for _, r := range libraryAbsRoots(lib) {
			key := r
			if os.PathSeparator == '\\' {
				key = strings.ToLower(r)
			}
			if !seen[key] {
				seen[key] = true
				all = append(all, r)
			}
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if len(all[i]) != len(all[j]) {
			return len(all[i]) < len(all[j])
		}
		return all[i] < all[j]
	})
	// Deduplicate nested paths (mirrors Jellyfin's ContainsParentFolder check).
	var deduped []string
	for _, p := range all {
		covered := false
		for _, parent := range deduped {
			if samePathFold(parent, p) || containsSubPathFold(parent, p) {
				covered = true
				break
			}
		}
		if !covered {
			deduped = append(deduped, p)
		}
	}
	return deduped
}

func libraryAbsRoots(lib model.Library) []string {
	var raw []string
	_ = json.Unmarshal([]byte(lib.PathsJSON), &raw)
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if abs, err := filepath.Abs(r); err == nil {
			out = append(out, filepath.Clean(abs))
		}
	}
	return out
}

func collectWatchDirs(root, cur string, out map[string]struct{}, stopCh <-chan struct{}) {
	if stopCh != nil {
		select {
		case <-stopCh:
			return
		default:
		}
	}
	entries, err := os.ReadDir(cur)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(e.Name(), ".ignore") {
			return
		}
	}
	out[cur] = struct{}{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if ShouldIgnoreDirName(e.Name()) {
			continue
		}
		collectWatchDirs(root, filepath.Join(cur, e.Name()), out, stopCh)
	}
}

func normalizePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

func appendUniquePath(list []string, p string) []string {
	for _, existing := range list {
		if samePathFold(existing, p) {
			return list
		}
	}
	return append(list, p)
}
