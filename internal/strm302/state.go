package strm302

import (
	"context"
)

// Enabled reports the plugin master switch stored in strm302.config.
// It is the single source of truth shared with the admin STRM 302 page, and it
// already gates ShouldInterceptURL / ShouldInterceptRequest / Resolve internally,
// so disabling the plugin short-circuits every playback hot path.
func (m *Manager) Enabled() bool {
	if m == nil {
		return false
	}
	snap := m.Snapshot(context.Background())
	return snap != nil && (snap.enabled || snap.failClosed)
}

// SetEnabled flips the master switch in place, keeping all rules (and their
// AES-encrypted OpenList credentials) untouched. The config row keeps the same
// key and the same encrypted=true storage flag.
func (m *Manager) SetEnabled(enabled bool) error {
	if m == nil {
		return nil
	}
	ctx := context.Background()
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.RLock()
	existing := m.cfg
	m.mu.RUnlock()
	if existing.Enabled == enabled {
		// A no-op toggle still retries a previously failed cache purge so an
		// operator can clear the pending warning without changing the config.
		if !m.CacheClearPending() {
			return nil
		}
		if err := m.ClearCache(ctx); err != nil {
			return &CacheInvalidationError{Err: err}
		}
		return nil
	}
	next := existing
	next.Enabled = enabled
	normalizeConfigDefaults(&next)
	return m.commitConfigLocked(ctx, next, m.secret())
}
