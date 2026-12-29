package introskip

import (
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestPlaybackGateClearsSessionsAndPreventsStaleMarkers(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, t.TempDir(), "")
	enabled := true
	svc.SetEnabledGate(func() bool { return enabled })

	if _, err := svc.SavePublicConfig(PublicConfig{
		EnableIntroMarker:             true,
		IntroMarkerMode:               ModeFillMissing,
		EnableCreditsMarker:           true,
		CreditsMarkerMode:             ModeFillMissing,
		MinOpeningPlotDurationSeconds: 60,
		MaxIntroDurationSeconds:       180,
		MaxCreditsDurationSeconds:     300,
	}); err != nil {
		t.Fatalf("SavePublicConfig: %v", err)
	}

	clock := time.Now().UTC()
	svc.monitor.nowFunc = func() time.Time { return clock }
	user := &model.User{ID: "u-gate", Username: "gate"}
	ep1 := model.Item{ID: "gate-ep1", LibraryID: "lib-gate", SeriesID: "series-gate", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 1e7, ScanKey: "k-gate-1", AddedAt: clock}
	ep2 := model.Item{ID: "gate-ep2", LibraryID: "lib-gate", SeriesID: "series-gate", Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 2400 * 1e7, ScanKey: "k-gate-2", AddedAt: clock}
	db.Gorm.Create(&ep1)
	db.Gorm.Create(&ep2)

	// Scenario A: pause before disable, then stop/unpause arrives during a new enabled epoch.
	// The old session must have been dropped and must not create markers.
	svc.OnPlaybackEvent("start", "", "sess-a", user, &ep1, 0, false)
	clock = clock.Add(5 * time.Second)
	svc.OnPlaybackEvent("progress", "Pause", "sess-a", user, &ep1, 5*1e7, true)
	enabled = false
	svc.ClearRuntimeState()
	enabled = true
	svc.OnPlaybackEvent("progress", "Unpause", "sess-a", user, &ep1, 95*1e7, false)
	svc.OnPlaybackEvent("stop", "", "sess-a", user, &ep1, 2280*1e7, false)

	var markers []model.IntroMarker
	db.Read().Where("item_id IN ?", []string{ep1.ID, ep2.ID}).Find(&markers)
	if len(markers) != 0 {
		t.Fatalf("stale session wrote markers after disable/re-enable: %+v", markers)
	}

	// Scenario B: disable via the gate (plugin disable callback), then a stop event arrives.
	svc.OnPlaybackEvent("start", "", "sess-b", user, &ep1, 0, false)
	clock = clock.Add(30 * time.Second)
	svc.OnPlaybackEvent("progress", "Unpause", "sess-b", user, &ep1, 100*1e7, false)
	enabled = false
	svc.OnPlaybackEvent("stop", "", "sess-b", user, &ep1, 2280*1e7, false)
	svc.monitor.mu.Lock()
	sessionCount := len(svc.monitor.sessions)
	svc.monitor.mu.Unlock()
	if sessionCount != 0 {
		t.Fatalf("disabled stop left %d playback sessions", sessionCount)
	}
	db.Read().Where("item_id IN ?", []string{ep1.ID, ep2.ID}).Find(&markers)
	if len(markers) != 0 {
		t.Fatalf("disabled stop wrote markers: %+v", markers)
	}

	// Scenario C: a fresh enabled session works again and still propagates within the season.
	enabled = true
	svc.OnPlaybackEvent("start", "", "sess-c", user, &ep1, 0, false)
	clock = clock.Add(5 * time.Second)
	svc.OnPlaybackEvent("progress", "Pause", "sess-c", user, &ep1, 5*1e7, true)
	clock = clock.Add(1 * time.Second)
	svc.OnPlaybackEvent("progress", "Unpause", "sess-c", user, &ep1, 95*1e7, false)
	var mk model.IntroMarker
	if err := db.Read().Where("item_id = ?", ep1.ID).First(&mk).Error; err != nil {
		t.Fatalf("fresh enabled session did not write intro marker: %v", err)
	}
	if mk.IntroEndTicks != 95*1e7 {
		t.Fatalf("expected intro end 95s, got %+v", mk)
	}
}
