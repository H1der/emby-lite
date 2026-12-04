package introskip

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/model"
)

const (
	minPauseResumeGap    = 200 * time.Millisecond
	maxPauseResumeGap    = 5000 * time.Millisecond
	rateChangeJitterGap  = 1500 * time.Millisecond
	perEpisodeThrottle   = 10 * time.Second
)

// MarkerUpdateEvent is emitted whenever intro/credits markers are automatically updated.
type MarkerUpdateEvent struct {
	User              *model.User
	Item              *model.Item
	Kind              string // intro | credits
	IntroStartTicks   int64
	IntroEndTicks     int64
	CreditsStartTicks int64
	AffectedEpisodes  int
	Source            string
}

type playSessionState struct {
	itemID                string
	lastPauseAt           time.Time
	hasPause              bool
	lastRateChangeAt      time.Time
	hasRateChange         bool
	lastPosTicks          int64
	existingIntroStart    int64
	existingIntroEnd      int64
	existingCreditsStart  int64
}

type sessionMonitor struct {
	svc *Service

	mu           sync.Mutex
	sessions     map[string]*playSessionState
	lastIntroUpd map[string]time.Time
	lastCredUpd  map[string]time.Time
	nowFunc      func() time.Time
}

func newSessionMonitor(svc *Service) *sessionMonitor {
	return &sessionMonitor{
		svc:          svc,
		sessions:     make(map[string]*playSessionState),
		lastIntroUpd: make(map[string]time.Time),
		lastCredUpd:  make(map[string]time.Time),
		nowFunc:      func() time.Time { return time.Now().UTC() },
	}
}

func (m *sessionMonitor) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc()
	}
	return time.Now().UTC()
}

// OnPlaybackEvent processes start / progress / stop playback reports to learn intro & credits
// markers from user seek-past-intro / stop-at-credits behavior (aligned with MediaInfoKeeper).
func (m *sessionMonitor) OnPlaybackEvent(kind, eventName, playSessionID string, user *model.User, item *model.Item, posTicks int64, isPaused bool) {
	if item == nil || item.Type != "Episode" {
		return
	}
	cfg := m.svc.GetConfig()
	if !cfg.EnableIntroMarker && !cfg.EnableCreditsMarker {
		return
	}
	if !m.inScope(cfg, user, item) {
		return
	}

	sessKey := strings.TrimSpace(playSessionID)
	if sessKey == "" {
		uid := ""
		if user != nil {
			uid = user.ID
		}
		sessKey = fmt.Sprintf("%s:%s", uid, item.ID)
	}
	now := m.now()

	switch kind {
	case "start":
		st := &playSessionState{
			itemID:       item.ID,
			lastPosTicks: posTicks,
		}
		m.loadExistingMarker(item.ID, st)
		m.mu.Lock()
		m.sessions[sessKey] = st
		m.mu.Unlock()
		return

	case "stop":
		m.mu.Lock()
		st := m.sessions[sessKey]
		delete(m.sessions, sessKey)
		m.mu.Unlock()
		if st == nil {
			st = &playSessionState{itemID: item.ID}
			m.loadExistingMarker(item.ID, st)
		}
		if cfg.EnableCreditsMarker && st.existingCreditsStart == 0 && item.RuntimeTicks > 0 && posTicks > 0 {
			maxCredTicks := int64(cfg.MaxCreditsDurationSeconds) * 1e7
			if posTicks > item.RuntimeTicks-maxCredTicks && posTicks < item.RuntimeTicks {
				credDuration := item.RuntimeTicks - posTicks
				m.applyCredits(cfg, user, item, credDuration, now)
			}
		}
		return

	case "progress":
		ev := strings.ToLower(strings.TrimSpace(eventName))
		if ev == "" {
			if isPaused {
				ev = "pause"
			} else {
				ev = "timeupdate"
			}
		}

		m.mu.Lock()
		st := m.sessions[sessKey]
		if st == nil || st.itemID != item.ID {
			st = &playSessionState{itemID: item.ID}
			m.loadExistingMarker(item.ID, st)
			m.sessions[sessKey] = st
		}

		if ev == "pause" {
			st.lastPauseAt = now
			st.hasPause = true
			st.lastPosTicks = posTicks
			m.mu.Unlock()
			return
		}
		if ev == "playbackratechange" {
			st.lastRateChangeAt = now
			st.hasRateChange = true
			st.lastPosTicks = posTicks
			m.mu.Unlock()
			return
		}

		if ev == "unpause" && st.hasPause && posTicks > 0 {
			gap := now.Sub(st.lastPauseAt)
			st.hasPause = false
			st.lastPosTicks = posTicks
			rateJitter := st.hasRateChange && now.Sub(st.lastRateChangeAt) < rateChangeJitterGap
			existingStart := st.existingIntroStart
			existingEnd := st.existingIntroEnd
			m.mu.Unlock()

			if gap < minPauseResumeGap || gap > maxPauseResumeGap || rateJitter {
				return
			}

			minOpeningTicks := int64(cfg.MinOpeningPlotDurationSeconds) * 1e7
			maxIntroTicks := int64(cfg.MaxIntroDurationSeconds) * 1e7
			upperIntro := maxIntroTicks
			if existingEnd > upperIntro {
				upperIntro = existingEnd
			}
			if cfg.EnableIntroMarker && posTicks >= minOpeningTicks && posTicks < upperIntro {
				startTicks := int64(0)
				if existingStart > 0 && existingStart < posTicks {
					startTicks = existingStart
				}
				m.applyIntro(cfg, user, item, startTicks, posTicks, now)
				m.mu.Lock()
				if cur := m.sessions[sessKey]; cur != nil {
					cur.existingIntroStart = startTicks
					cur.existingIntroEnd = posTicks
				}
				m.mu.Unlock()
			}

			if cfg.EnableCreditsMarker && item.RuntimeTicks > 0 {
				maxCredTicks := int64(cfg.MaxCreditsDurationSeconds) * 1e7
				if posTicks > item.RuntimeTicks-maxCredTicks && posTicks < item.RuntimeTicks {
					credDuration := item.RuntimeTicks - posTicks
					m.applyCredits(cfg, user, item, credDuration, now)
					m.mu.Lock()
					if cur := m.sessions[sessKey]; cur != nil {
						cur.existingCreditsStart = posTicks
					}
					m.mu.Unlock()
				}
			}
			return
		}

		st.lastPosTicks = posTicks
		m.mu.Unlock()
	}
}

func (m *sessionMonitor) inScope(cfg Config, user *model.User, item *model.Item) bool {
	if len(cfg.LibraryScope) > 0 {
		matched := false
		for _, lid := range cfg.LibraryScope {
			if lid == item.LibraryID {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(cfg.UserScope) > 0 {
		if user == nil {
			return false
		}
		matched := false
		for _, uid := range cfg.UserScope {
			if uid == user.ID || strings.EqualFold(uid, user.Username) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func (m *sessionMonitor) loadExistingMarker(itemID string, st *playSessionState) {
	if m.svc.db == nil {
		return
	}
	var mk model.IntroMarker
	if err := m.svc.db.Read().Where("item_id = ?", itemID).First(&mk).Error; err == nil {
		st.existingIntroStart = mk.IntroStartTicks
		st.existingIntroEnd = mk.IntroEndTicks
		st.existingCreditsStart = mk.CreditsStartTicks
	}
}

func (m *sessionMonitor) applyIntro(cfg Config, user *model.User, ep *model.Item, introStart, introEnd int64, now time.Time) {
	m.mu.Lock()
	if prev, ok := m.lastIntroUpd[ep.ID]; ok && now.Sub(prev) < perEpisodeThrottle {
		m.mu.Unlock()
		return
	}
	m.lastIntroUpd[ep.ID] = now
	m.mu.Unlock()

	targets := m.collectSeasonTargets(ep, cfg.IntroMarkerMode)
	affected := 0
	for i := range targets {
		t := &targets[i]
		if t.RuntimeTicks > 0 && introEnd >= t.RuntimeTicks {
			continue
		}
		allowSame := t.ID == ep.ID || cfg.IntroMarkerMode == ModeOverwrite
		if t.ID != ep.ID && cfg.IntroMarkerMode == ModeFillMissing {
			var cur model.IntroMarker
			if m.svc.db.Read().Where("item_id = ?", t.ID).First(&cur).Error == nil && cur.IntroEndTicks > 0 {
				continue
			}
		}
		changed, err := UpsertItemMarker(m.svc.db, MarkerPatch{
			ItemID:            t.ID,
			SeriesID:          t.SeriesID,
			SeasonNum:         t.SeasonNum,
			IntroStartTicks:   &introStart,
			IntroEndTicks:     &introEnd,
			Source:            SourcePlayBehavior,
			Confidence:        0.65,
			AllowSamePriority: allowSame,
		})
		if err == nil && changed {
			affected++
		}
	}
	if affected > 0 {
		m.svc.db.BumpLibraryRevision()
		slog.Info("playback behavior marked intro", "episode", ep.Name, "start_s", introStart/1e7, "end_s", introEnd/1e7, "affected", affected)
		m.svc.emitMarkerUpdate(MarkerUpdateEvent{
			User:             user,
			Item:             ep,
			Kind:             "intro",
			IntroStartTicks:  introStart,
			IntroEndTicks:    introEnd,
			AffectedEpisodes: affected,
			Source:           SourcePlayBehavior,
		})
	}
}

func (m *sessionMonitor) applyCredits(cfg Config, user *model.User, ep *model.Item, creditsDurationTicks int64, now time.Time) {
	m.mu.Lock()
	if prev, ok := m.lastCredUpd[ep.ID]; ok && now.Sub(prev) < perEpisodeThrottle {
		m.mu.Unlock()
		return
	}
	m.lastCredUpd[ep.ID] = now
	m.mu.Unlock()

	targets := m.collectSeasonTargets(ep, cfg.CreditsMarkerMode)
	affected := 0
	for i := range targets {
		t := &targets[i]
		if t.RuntimeTicks <= creditsDurationTicks {
			continue
		}
		credStart := t.RuntimeTicks - creditsDurationTicks
		allowSame := t.ID == ep.ID || cfg.CreditsMarkerMode == ModeOverwrite
		if t.ID != ep.ID && cfg.CreditsMarkerMode == ModeFillMissing {
			var cur model.IntroMarker
			if m.svc.db.Read().Where("item_id = ?", t.ID).First(&cur).Error == nil && cur.CreditsStartTicks > 0 {
				continue
			}
		}
		changed, err := UpsertItemMarker(m.svc.db, MarkerPatch{
			ItemID:            t.ID,
			SeriesID:          t.SeriesID,
			SeasonNum:         t.SeasonNum,
			CreditsStartTicks: &credStart,
			Source:            SourcePlayBehavior,
			Confidence:        0.65,
			AllowSamePriority: allowSame,
		})
		if err == nil && changed {
			affected++
		}
	}
	if affected > 0 {
		m.svc.db.BumpLibraryRevision()
		slog.Info("playback behavior marked credits", "episode", ep.Name, "credits_dur_s", creditsDurationTicks/1e7, "affected", affected)
		m.svc.emitMarkerUpdate(MarkerUpdateEvent{
			User:              user,
			Item:              ep,
			Kind:              "credits",
			CreditsStartTicks: ep.RuntimeTicks - creditsDurationTicks,
			AffectedEpisodes:  affected,
			Source:            SourcePlayBehavior,
		})
	}
}

func (m *sessionMonitor) collectSeasonTargets(ep *model.Item, mode string) []model.Item {
	if mode == ModeCurrentOnly || ep.SeriesID == "" {
		return []model.Item{*ep}
	}
	var eps []model.Item
	_ = m.svc.db.Read().
		Where("series_id = ? AND season_num = ? AND type = 'Episode' AND soft_deleted_at IS NULL AND episode_num >= ?",
			ep.SeriesID, ep.SeasonNum, ep.EpisodeNum).
		Order("episode_num ASC").
		Find(&eps).Error
	if len(eps) == 0 {
		return []model.Item{*ep}
	}
	return eps
}
