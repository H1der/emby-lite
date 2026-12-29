package scanner

// SetEnhanceEnabledGate attaches the MediaInfoKeeper master switch for
// runtime enhancement behavior owned by this scanner instance (e.g. pinyin sort
// names and global merge scope fallback). Persisted settings and library options
// are never cleared. The gate lives on the Service instance so two independent
// scanners in the same process can never share or overwrite each other's state.
func (s *Service) SetEnhanceEnabledGate(fn func() bool) {
	if s == nil {
		return
	}
	s.gateMu.Lock()
	s.enhanceGate = fn
	s.gateMu.Unlock()
}

func (s *Service) enhanceEnabled() bool {
	if s == nil {
		return false
	}
	s.gateMu.RLock()
	fn := s.enhanceGate
	s.gateMu.RUnlock()
	return fn == nil || fn()
}

// consolidateLibrary runs consolidation with this instance's gate state.
func (s *Service) consolidateLibrary(libraryID string) (*ConsolidateStats, error) {
	return ConsolidateLibraryWithEnhance(s.db, libraryID, s.enhanceEnabled())
}
