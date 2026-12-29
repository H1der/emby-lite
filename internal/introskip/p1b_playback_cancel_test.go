package introskip

import (
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestPlaybackMarkerWriteAbortsAfterDisableReset(t *testing.T) {

	t.Run("intro canceled after lookup before insert", func(t *testing.T) {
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
		ep := model.Item{ID: "ep-p1b-intro", LibraryID: "lib-p1b", SeriesID: "ser-p1b", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 1e7, ScanKey: "k-p1b-intro", AddedAt: clock}
		if err := db.Gorm.Create(&ep).Error; err != nil {
			t.Fatalf("create episode: %v", err)
		}
		user := &model.User{ID: "u-p1b", Username: "p1b"}
		var notifications int32
		svc.SetMarkerUpdateHook(func(MarkerUpdateEvent) { atomic.AddInt32(&notifications, 1) })
		var hookCalls int32
		testHookAfterMarkerLookup = func() {
			atomic.AddInt32(&hookCalls, 1)
			enabled = false
			svc.ClearRuntimeState()
			enabled = true
		}
		defer func() { testHookAfterMarkerLookup = nil }()

		svc.OnPlaybackEvent("start", "", "sess-p1b-intro", user, &ep, 0, false)
		clock = clock.Add(5 * time.Second)
		svc.OnPlaybackEvent("progress", "Pause", "sess-p1b-intro", user, &ep, 5*1e7, true)
		clock = clock.Add(1 * time.Second)
		svc.OnPlaybackEvent("progress", "Unpause", "sess-p1b-intro", user, &ep, 95*1e7, false)

		if atomic.LoadInt32(&hookCalls) == 0 {
			t.Fatal("marker lookup hook was not reached")
		}
		var markers []model.IntroMarker
		db.Read().Where("item_id = ?", ep.ID).Find(&markers)
		if len(markers) != 0 {
			t.Fatalf("canceled intro playback write created marker: %+v", markers)
		}
		if n := atomic.LoadInt32(&notifications); n != 0 {
			t.Fatalf("canceled intro playback write emitted %d notification(s)", n)
		}
	})

	t.Run("credits canceled after lookup before insert", func(t *testing.T) {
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
		ep := model.Item{ID: "ep-p1b-credits", LibraryID: "lib-p1b", SeriesID: "ser-p1b", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 1e7, ScanKey: "k-p1b-credits", AddedAt: clock}
		if err := db.Gorm.Create(&ep).Error; err != nil {
			t.Fatalf("create episode: %v", err)
		}
		user := &model.User{ID: "u-p1b", Username: "p1b"}
		var notifications int32
		svc.SetMarkerUpdateHook(func(MarkerUpdateEvent) { atomic.AddInt32(&notifications, 1) })
		var hookCalls int32
		testHookAfterMarkerLookup = func() {
			atomic.AddInt32(&hookCalls, 1)
			enabled = false
			svc.ClearRuntimeState()
			enabled = true
		}
		defer func() { testHookAfterMarkerLookup = nil }()

		svc.OnPlaybackEvent("start", "", "sess-p1b-credits", user, &ep, 0, false)
		svc.OnPlaybackEvent("stop", "", "sess-p1b-credits", user, &ep, 2350*1e7, false)

		if atomic.LoadInt32(&hookCalls) == 0 {
			t.Fatal("marker lookup hook was not reached")
		}
		var markers []model.IntroMarker
		db.Read().Where("item_id = ?", ep.ID).Find(&markers)
		if len(markers) != 0 {
			t.Fatalf("canceled credits playback write created marker: %+v", markers)
		}
		if n := atomic.LoadInt32(&notifications); n != 0 {
			t.Fatalf("canceled credits playback write emitted %d notification(s)", n)
		}
	})

	t.Run("disable after write suppresses notification", func(t *testing.T) {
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
		ep := model.Item{ID: "ep-p1b-notify", LibraryID: "lib-p1b", SeriesID: "ser-p1b", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 1e7, ScanKey: "k-p1b-notify", AddedAt: clock}
		if err := db.Gorm.Create(&ep).Error; err != nil {
			t.Fatalf("create episode: %v", err)
		}
		user := &model.User{ID: "u-p1b", Username: "p1b"}
		var notifications int32
		svc.SetMarkerUpdateHook(func(MarkerUpdateEvent) { atomic.AddInt32(&notifications, 1) })
		var hookCalls int32
		svc.monitor.testHookAfterMarkerWrite = func() {
			atomic.AddInt32(&hookCalls, 1)
			enabled = false
			svc.ClearRuntimeState()
			enabled = true
		}
		defer func() { svc.monitor.testHookAfterMarkerWrite = nil }()

		svc.OnPlaybackEvent("start", "", "sess-p1b-notify", user, &ep, 0, false)
		clock = clock.Add(5 * time.Second)
		svc.OnPlaybackEvent("progress", "Pause", "sess-p1b-notify", user, &ep, 5*1e7, true)
		clock = clock.Add(1 * time.Second)
		svc.OnPlaybackEvent("progress", "Unpause", "sess-p1b-notify", user, &ep, 95*1e7, false)

		if atomic.LoadInt32(&hookCalls) == 0 {
			t.Fatal("post-write hook was not reached")
		}
		var markers []model.IntroMarker
		db.Read().Where("item_id = ?", ep.ID).Find(&markers)
		if len(markers) != 1 {
			t.Fatalf("expected marker written before hook, got %+v", markers)
		}
		if n := atomic.LoadInt32(&notifications); n != 0 {
			t.Fatalf("write completed before disable still emitted %d notification(s)", n)
		}
	})
}
