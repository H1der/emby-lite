package monitor

import (
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// fileRefresher mirrors Jellyfin's Emby.Server.Implementations.IO.FileRefresher:
// it coalesces burst filesystem events within a subtree and fires after delay of inactivity.
type fileRefresher struct {
	mu            sync.Mutex
	rootPath      string
	affectedPaths []string
	timer         *time.Timer
	disposed      bool
	delayFn       func() time.Duration
	onComplete    func(r *fileRefresher, paths []string)
}

func newFileRefresher(path string, delayFn func() time.Duration, onComplete func(r *fileRefresher, paths []string)) *fileRefresher {
	r := &fileRefresher{
		rootPath:   path,
		delayFn:    delayFn,
		onComplete: onComplete,
	}
	r.addPath(path)
	return r
}

func (r *fileRefresher) path() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rootPath
}

func (r *fileRefresher) pendingCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.affectedPaths)
}

func (r *fileRefresher) addAffectedLocked(p string) {
	if p == "" {
		return
	}
	for _, existing := range r.affectedPaths {
		if samePathFold(existing, p) {
			return
		}
	}
	r.affectedPaths = append(r.affectedPaths, p)
}

func (r *fileRefresher) addPath(p string) {
	r.mu.Lock()
	if r.disposed {
		r.mu.Unlock()
		return
	}
	r.addAffectedLocked(p)
	r.restartTimerLocked()
	r.mu.Unlock()
}

func (r *fileRefresher) restartTimer() {
	r.mu.Lock()
	if !r.disposed {
		r.restartTimerLocked()
	}
	r.mu.Unlock()
}

func (r *fileRefresher) resetPath(newRoot string, affectedFile string) {
	r.mu.Lock()
	if r.disposed {
		r.mu.Unlock()
		return
	}
	r.rootPath = newRoot
	r.addAffectedLocked(newRoot)
	if affectedFile != "" {
		r.addAffectedLocked(affectedFile)
	}
	r.restartTimerLocked()
	r.mu.Unlock()
}

func (r *fileRefresher) restartTimerLocked() {
	d := r.delayFn()
	if d <= 0 {
		d = 60 * time.Second
	}
	if r.timer == nil {
		r.timer = time.AfterFunc(d, r.fire)
	} else {
		r.timer.Reset(d)
	}
}

func (r *fileRefresher) fire() {
	r.mu.Lock()
	if r.disposed {
		r.mu.Unlock()
		return
	}
	r.disposed = true
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	paths := append([]string(nil), r.affectedPaths...)
	r.mu.Unlock()

	if r.onComplete != nil {
		r.onComplete(r, paths)
	}
}

func (r *fileRefresher) dispose() {
	r.mu.Lock()
	if r.disposed {
		r.mu.Unlock()
		return
	}
	r.disposed = true
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.mu.Unlock()
}

func samePathFold(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func containsSubPathFold(parent, child string) bool {
	cp := filepath.Clean(parent)
	cc := filepath.Clean(child)
	if samePathFold(cp, cc) {
		return false
	}
	if runtime.GOOS == "windows" {
		lp := strings.ToLower(cp)
		lc := strings.ToLower(cc)
		rel, err := filepath.Rel(lp, lc)
		if err != nil {
			return false
		}
		return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	rel, err := filepath.Rel(cp, cc)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
