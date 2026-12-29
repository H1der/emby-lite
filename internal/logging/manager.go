package logging

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/database"
)

const (
	SettingConfigKey    = "logging.config"
	defaultRingCapacity = 4000
	DefaultBlacklist    = "HttpClient;TheMovieDb;SessionsService-;PlaystateService-;MediaInfoService-"
)

// Config controls log source filtering, detailed network logging, and reverse log API display.
type Config struct {
	SystemLogNameBlacklist              string `json:"system_log_name_blacklist"`
	EnableDetailedNetworkRequestLogging bool   `json:"enable_detailed_network_request_logging"`
	EnableSystemLogReverse              bool   `json:"enable_system_log_reverse"`
}

func DefaultConfig() Config {
	return Config{
		SystemLogNameBlacklist:              DefaultBlacklist,
		EnableDetailedNetworkRequestLogging: true,
		EnableSystemLogReverse:              false,
	}
}

// Entry represents a single captured log record in the in-memory ring buffer.
type Entry struct {
	Timestamp string         `json:"timestamp"`
	Level     string         `json:"level"`
	Source    string         `json:"source,omitempty"`
	Message   string         `json:"message"`
	Attrs     map[string]any `json:"attrs,omitempty"`
}

// Manager holds the live logging configuration and an in-memory ring buffer slog.Handler.
type Manager struct {
	db *database.DB

	mu              sync.RWMutex
	cfg             Config
	blacklistTokens []string
	enabledGate     func() bool
	bufMu           sync.RWMutex
	entries         []Entry
	head            int
	count           int
	cap             int
}

func NewManager(db *database.DB) *Manager {
	m := &Manager{
		db:      db,
		cfg:     DefaultConfig(),
		entries: make([]Entry, defaultRingCapacity),
		cap:     defaultRingCapacity,
	}
	m.Reload()
	return m
}

func (m *Manager) Reload() {
	cfg := DefaultConfig()
	if m.db != nil {
		raw := strings.TrimSpace(m.db.GetSetting(SettingConfigKey, ""))
		if raw != "" {
			var parsed Config
			if json.Unmarshal([]byte(raw), &parsed) == nil {
				cfg = parsed
			}
		}
	}
	m.apply(cfg)
}

func (m *Manager) apply(cfg Config) {
	tokens := parseBlacklist(cfg.SystemLogNameBlacklist)
	m.mu.Lock()
	m.cfg = cfg
	m.blacklistTokens = tokens
	m.mu.Unlock()
}

// SetEnabledGate attaches the MediaInfoKeeper master switch.
func (m *Manager) SetEnabledGate(fn func() bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.enabledGate = fn
	m.mu.Unlock()
}

// Enabled reports whether the MediaInfoKeeper master switch is on.
func (m *Manager) Enabled() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	fn := m.enabledGate
	m.mu.RUnlock()
	return fn == nil || fn()
}

// NeutralConfig is the default neutral logging behavior applied while the
// MediaInfoKeeper plugin is disabled: no blacklisting, no detailed network
// logging, and chronological log display.
func NeutralConfig() Config {
	return Config{
		SystemLogNameBlacklist:              "",
		EnableDetailedNetworkRequestLogging: false,
		EnableSystemLogReverse:              false,
	}
}

// EffectiveConfig returns the persisted logging config while the plugin is
// enabled, or the neutral config while it is switched off.
func (m *Manager) EffectiveConfig() Config {
	if m == nil {
		return NeutralConfig()
	}
	if !m.Enabled() {
		return NeutralConfig()
	}
	return m.GetConfig()
}

func (m *Manager) GetConfig() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}
func (m *Manager) SaveConfig(in Config) (Config, error) {
	in.SystemLogNameBlacklist = strings.TrimSpace(in.SystemLogNameBlacklist)
	raw, err := json.Marshal(in)
	if err != nil {
		return Config{}, err
	}
	if m.db != nil {
		if err := m.db.SetSetting(SettingConfigKey, string(raw), false); err != nil {
			return Config{}, err
		}
	}
	m.apply(in)
	return in, nil
}

// ShouldSuppressSource reports whether a logger/component name matches the configured blacklist
// (exact match or prefix match when token ends with "-").
func (m *Manager) ShouldSuppressSource(source string) bool {
	source = strings.TrimSpace(source)
	if source == "" {
		return false
	}
	if !m.Enabled() {
		return false
	}
	m.mu.RLock()
	tokens := m.blacklistTokens
	m.mu.RUnlock()
	ls := strings.ToLower(source)
	for _, tok := range tokens {
		if strings.HasSuffix(tok, "-") {
			if strings.HasPrefix(ls, tok) {
				return true
			}
		} else if ls == tok {
			return true
		}
	}
	return false
}

// Record appends a log entry directly (if its source is not blacklisted).
func (m *Manager) Record(level, source, msg string, attrs map[string]any) {
	if m.ShouldSuppressSource(source) {
		return
	}
	entry := Entry{
		Timestamp: time.Now().UTC().Format("2006-01-02 15:04:05.000"),
		Level:     strings.ToUpper(strings.TrimSpace(level)),
		Source:    strings.TrimSpace(source),
		Message:   msg,
		Attrs:     attrs,
	}
	m.appendEntry(entry)
}

func (m *Manager) appendEntry(e Entry) {
	m.bufMu.Lock()
	defer m.bufMu.Unlock()
	idx := (m.head + m.count) % m.cap
	if m.count == m.cap {
		m.entries[m.head] = e
		m.head = (m.head + 1) % m.cap
		return
	}
	m.entries[idx] = e
	m.count++
}

// Entries returns captured log entries, optionally reversed (newest first).
func (m *Manager) Entries(reverse *bool, limit int) []Entry {
	rev := m.EffectiveConfig().EnableSystemLogReverse
	if reverse != nil {
		rev = *reverse
	}
	if limit <= 0 || limit > m.cap {
		limit = 500
	}

	m.bufMu.RLock()
	n := m.count
	if n == 0 {
		m.bufMu.RUnlock()
		return []Entry{}
	}
	ordered := make([]Entry, n)
	for i := 0; i < n; i++ {
		ordered[i] = m.entries[(m.head+i)%m.cap]
	}
	m.bufMu.RUnlock()

	if rev {
		for i, j := 0, len(ordered)-1; i < j; i, j = i+1, j-1 {
			ordered[i], ordered[j] = ordered[j], ordered[i]
		}
		if len(ordered) > limit {
			ordered = ordered[:limit]
		}
		return ordered
	}
	if len(ordered) > limit {
		ordered = ordered[len(ordered)-limit:]
	}
	return ordered
}

// RenderText formats captured logs as Emby-compatible plain text lines.
func (m *Manager) RenderText(reverse *bool, limit int) string {
	entries := m.Entries(reverse, limit)
	var b strings.Builder
	for _, e := range entries {
		src := e.Source
		if src == "" {
			src = "EmbyLite"
		}
		b.WriteString(fmt.Sprintf("%s %s %s: %s", e.Timestamp, e.Level, src, e.Message))
		if len(e.Attrs) > 0 {
			for k, v := range e.Attrs {
				b.WriteString(fmt.Sprintf(" %s=%v", k, v))
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// WrapHandler wraps an existing slog.Handler to enforce source blacklisting and mirror entries
// into this Manager's ring buffer.
func (m *Manager) WrapHandler(next slog.Handler) slog.Handler {
	return &ringSlogHandler{mgr: m, next: next}
}

type ringSlogHandler struct {
	mgr   *Manager
	next  slog.Handler
	attrs []slog.Attr
	group string
}

func (h *ringSlogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if h.next != nil {
		return h.next.Enabled(ctx, level)
	}
	return true
}

func (h *ringSlogHandler) Handle(ctx context.Context, r slog.Record) error {
	source := ""
	attrs := make(map[string]any)
	collect := func(a slog.Attr) bool {
		k := a.Key
		if h.group != "" {
			k = h.group + "." + k
		}
		v := a.Value.Any()
		if k == "source" || k == "component" || k == "logger" {
			if s, ok := v.(string); ok && source == "" {
				source = s
			}
		} else {
			attrs[k] = v
		}
		return true
	}
	for _, a := range h.attrs {
		collect(a)
	}
	r.Attrs(collect)

	if h.mgr.ShouldSuppressSource(source) {
		return nil
	}
	if !h.mgr.EffectiveConfig().EnableDetailedNetworkRequestLogging && strings.EqualFold(source, "httpclient") {
		return nil
	}

	h.mgr.appendEntry(Entry{
		Timestamp: r.Time.UTC().Format("2006-01-02 15:04:05.000"),
		Level:     r.Level.String(),
		Source:    source,
		Message:   r.Message,
		Attrs:     attrs,
	})
	if h.next != nil {
		return h.next.Handle(ctx, r)
	}
	return nil
}

func (h *ringSlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := &ringSlogHandler{
		mgr:   h.mgr,
		attrs: append(append([]slog.Attr{}, h.attrs...), attrs...),
		group: h.group,
	}
	if h.next != nil {
		cp.next = h.next.WithAttrs(attrs)
	}
	return cp
}

func (h *ringSlogHandler) WithGroup(name string) slog.Handler {
	cp := &ringSlogHandler{
		mgr:   h.mgr,
		attrs: append([]slog.Attr{}, h.attrs...),
		group: name,
	}
	if h.next != nil {
		cp.next = h.next.WithGroup(name)
	}
	return cp
}

func parseBlacklist(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', ';', '\n', '\r':
			return true
		default:
			return false
		}
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		t := strings.ToLower(strings.TrimSpace(f))
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}
