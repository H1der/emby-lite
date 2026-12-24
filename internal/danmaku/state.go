package danmaku

// Enabled reports the plugin master switch stored in danmaku.config.
// It is the single source of truth shared with the admin configuration page.
func (s *Service) Enabled() bool {
	return s.GetConfig().Enabled
}

// SetEnabled flips the master switch while preserving every other persisted
// field (API base URL, app id, app secret, proxy, cache TTL, comment cap).
// Secrets are re-persisted with the same encrypted flag used by SavePublicConfig,
// so existing installations keep their ciphertext layout and DB row shape.
func (s *Service) SetEnabled(enabled bool) error {
	if s == nil {
		return nil
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	next := s.GetConfig()
	if next.Enabled == enabled {
		return nil
	}
	next.Enabled = enabled
	norm, err := next.Normalize()
	if err != nil {
		return err
	}
	return s.commitConfigLocked(norm)
}
