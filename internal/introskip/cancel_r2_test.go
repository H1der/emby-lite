package introskip

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestApplyEmbeddedChaptersCancellationAfterReadDoesNotWrite(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, t.TempDir(), "")
	enabled := true
	svc.SetEnabledGate(func() bool { return enabled })

	now := time.Now().UTC()
	item := model.Item{
		ID:           "ep-r2-cancel",
		LibraryID:    "lib-r2",
		SeriesID:     "ser-r2",
		Type:         "Episode",
		Name:         "E1",
		SeasonNum:    1,
		EpisodeNum:   1,
		RuntimeTicks: 1410 * 1e7,
		ScanKey:      "ep-r2-cancel",
		AddedAt:      now,
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatalf("create item: %v", err)
	}
	chapters := []model.ItemChapter{
		{ItemID: item.ID, IndexNum: 0, StartTicks: 30 * 1e7, Name: "OP"},
		{ItemID: item.ID, IndexNum: 1, StartTicks: 120 * 1e7, Name: "Part A"},
		{ItemID: item.ID, IndexNum: 2, StartTicks: 1320 * 1e7, Name: "片尾曲"},
	}
	if err := db.Gorm.Create(&chapters).Error; err != nil {
		t.Fatalf("create chapters: %v", err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	svc.testHookAfterChapterRead = func() {
		close(entered)
		<-release
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := svc.applyEmbeddedChaptersForItem(ctx, &item, nil)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("chapter read hook was not reached")
	}
	cancel()
	enabled = false
	close(release)

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled after cancel during chapter read, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("applyEmbeddedChaptersForItem did not return after cancellation")
	}
	var count int64
	db.Read().Model(&model.IntroMarker{}).Where("item_id = ?", item.ID).Count(&count)
	if count != 0 {
		t.Fatalf("canceled chapter mapping wrote %d marker rows", count)
	}

	// Manual marker editing must remain unaffected while the plugin gate is off.
	manual, err := svc.SetManualIntro(item.ID, 10*1e7, 90*1e7, 1200*1e7)
	if err != nil {
		t.Fatalf("manual SetManualIntro while disabled: %v", err)
	}
	if manual.IntroStartTicks != 10*1e7 || manual.IntroEndTicks != 90*1e7 {
		t.Fatalf("manual marker not persisted as expected: %+v", manual)
	}
}

func TestSubmitRecentMarkersCanceledBlockingPost(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, t.TempDir(), "")

	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	if _, err := svc.SavePublicConfig(PublicConfig{
		EnableTheIntroDB:  true,
		TheIntroDBBaseURL: srv.URL + "/v4",
		TheIntroDBAPIKey:  "tidb-secret",
		SubmitWindowDays:  7,
	}); err != nil {
		t.Fatalf("SavePublicConfig: %v", err)
	}

	now := time.Now().UTC()
	ser := model.Item{ID: "ser-r2-post", LibraryID: "lib-r2", Type: "Series", Name: "S", ProviderIDsJSON: `{"Tmdb":"1396"}`, ScanKey: "ser-r2-post", AddedAt: now}
	ep := model.Item{ID: "ep-r2-post", LibraryID: "lib-r2", SeriesID: ser.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7, ScanKey: "ep-r2-post", AddedAt: now}
	if err := db.Gorm.Create(&ser).Error; err != nil {
		t.Fatalf("create series: %v", err)
	}
	if err := db.Gorm.Create(&ep).Error; err != nil {
		t.Fatalf("create episode: %v", err)
	}
	mk := model.IntroMarker{
		ItemID:          ep.ID,
		SeriesID:        ser.ID,
		SeasonNum:       1,
		IntroStartTicks: 15 * 1e7,
		IntroEndTicks:   95 * 1e7,
		Source:          SourceManual,
		Confidence:      1,
		UpdatedAt:       now,
	}
	if err := db.Gorm.Create(&mk).Error; err != nil {
		t.Fatalf("create marker: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := svc.SubmitRecentMarkers(ctx, 7, nil, nil)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("blocking submit POST was not reached")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from canceled blocking submit, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SubmitRecentMarkers did not abort after cancellation")
	}
	var fresh model.IntroMarker
	if err := db.Read().Where("item_id = ?", ep.ID).First(&fresh).Error; err != nil {
		t.Fatalf("reload marker: %v", err)
	}
	if fresh.SubmittedTheIntroDBAt != nil || fresh.SubmittedIntroDBAt != nil {
		t.Fatalf("canceled submission must not be recorded as submitted: %+v", fresh)
	}
}

func TestSessionStartInterleavedWithDisableReenableIsDiscarded(t *testing.T) {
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

	now := time.Now().UTC()
	ep := model.Item{ID: "ep-r4", LibraryID: "lib-r4", SeriesID: "ser-r4", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 1e7, ScanKey: "ep-r4", AddedAt: now}
	if err := db.Gorm.Create(&ep).Error; err != nil {
		t.Fatalf("create episode: %v", err)
	}
	user := &model.User{ID: "u-r4", Username: "r4"}

	entered := make(chan struct{})
	release := make(chan struct{})
	svc.monitor.testHookAfterLoadExistingMarker = func() {
		close(entered)
		<-release
	}

	startDone := make(chan struct{})
	go func() {
		svc.OnPlaybackEvent("start", "", "sess-r4", user, &ep, 0, false)
		close(startDone)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("start did not park after loadExistingMarker")
	}

	// Disable, clear runtime state, and re-enable while the old start is parked.
	enabled = false
	svc.ClearRuntimeState()
	enabled = true
	close(release)
	select {
	case <-startDone:
	case <-time.After(2 * time.Second):
		t.Fatal("parked start did not return")
	}

	svc.monitor.mu.Lock()
	sessionCount := len(svc.monitor.sessions)
	svc.monitor.mu.Unlock()
	if sessionCount != 0 {
		t.Fatalf("stale start from old generation wrote %d session(s) into map", sessionCount)
	}

	// A subsequent stop for the stale session must not create a credits marker.
	svc.OnPlaybackEvent("stop", "", "sess-r4", user, &ep, 2350*1e7, false)
	var markers []model.IntroMarker
	db.Read().Where("item_id = ?", ep.ID).Find(&markers)
	if len(markers) != 0 {
		t.Fatalf("stop after stale start wrote markers: %+v", markers)
	}
}
