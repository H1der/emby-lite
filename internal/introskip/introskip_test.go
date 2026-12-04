package introskip

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"
)

func openTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.Open(&config.Config{
		Database: config.DatabaseConfig{
			Type:       "sqlite",
			SQLitePath: filepath.Join(t.TempDir(), "test.db"),
		},
	})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestChapterMappingAndPlainChapterFilter(t *testing.T) {
	chapters := []nativeprobe.ChapterInfo{
		{StartSecs: 0, EndSecs: 30, Title: "Chapter 01"},
		{StartSecs: 30, EndSecs: 120, Title: "OP"},
		{StartSecs: 120, EndSecs: 1320, Title: "Part A"},
		{StartSecs: 1320, EndSecs: 1410, Title: "片尾曲"},
	}

	is, ie, cs, ok := ExtractMarkersFromChapters(chapters, 1410)
	if !ok {
		t.Fatalf("expected chapters to produce markers")
	}
	if is != 30*1e7 || ie != 120*1e7 || cs != 1320*1e7 {
		t.Fatalf("unexpected ticks: start=%d end=%d credits=%d", is, ie, cs)
	}

	if !IsPlainChapterName("Chapter 01") || !IsPlainChapterName("00:05:00.000") || !IsPlainChapterName("第1章") {
		t.Fatalf("expected plain chapter names to be detected")
	}
	if IsPlainChapterName("OP") || IsPlainChapterName("The Final Battle") {
		t.Fatalf("expected named chapters to be preserved")
	}

	filtered := FilterPlainChapterRows([]model.ItemChapter{
		{IndexNum: 0, Name: "Chapter 01"},
		{IndexNum: 1, Name: "Opening Theme"},
		{IndexNum: 2, Name: "00:12:34"},
		{IndexNum: 3, Name: "Chapter 04", MarkerType: 3}, // marker chapter must be kept
	})
	if len(filtered) != 2 || filtered[0].Name != "Opening Theme" || filtered[1].MarkerType != 3 {
		t.Fatalf("unexpected filtered chapters: %+v", filtered)
	}
}

func TestIntroDBAndTheIntroDBLookupAndSubmit(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, t.TempDir(), "")

	var introDBSubmits, theIntroDBSubmits atomic.Int32
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v4/media":
			if r.URL.Query().Get("tmdb_id") == "1396" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"intro":[{"start_ms":15000,"end_ms":95000}],"credits":[{"start_ms":2700000}]}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/v4/submit":
			if r.Header.Get("Authorization") != "Bearer tidb-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			theIntroDBSubmits.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"submissions":[{"id":1}]}`))
		case "/segments":
			if r.URL.Query().Get("imdb_id") == "tt0944947" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"intro":{"start_ms":5000,"end_ms":105000},"outro":{"start_ms":3200000}}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/submit":
			if r.Header.Get("X-API-Key") != "idb-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			introDBSubmits.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSrv.Close()

	_, err := svc.SavePublicConfig(PublicConfig{
		EnableIntroDB:     true,
		IntroDBBaseURL:    mockSrv.URL,
		IntroDBAPIKey:     "idb-secret",
		EnableTheIntroDB:  true,
		TheIntroDBBaseURL: mockSrv.URL + "/v4",
		TheIntroDBAPIKey:  "tidb-secret",
		SubmitWindowDays:  7,
	})
	if err != nil {
		t.Fatalf("SavePublicConfig: %v", err)
	}

	now := time.Now().UTC()
	ser1 := model.Item{ID: "ser1", LibraryID: "lib1", Type: "Series", Name: "BB", ProviderIDsJSON: `{"Tmdb":"1396","Imdb":"tt0903747"}`, ScanKey: "ser1", AddedAt: now}
	ep1 := model.Item{ID: "ep1", LibraryID: "lib1", SeriesID: "ser1", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7, ScanKey: "ep1", AddedAt: now}
	ser2 := model.Item{ID: "ser2", LibraryID: "lib1", Type: "Series", Name: "GoT", ProviderIDsJSON: `{"Imdb":"tt0944947"}`, ScanKey: "ser2", AddedAt: now}
	ep2 := model.Item{ID: "ep2", LibraryID: "lib1", SeriesID: "ser2", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3600 * 1e7, ScanKey: "ep2", AddedAt: now}
	db.Gorm.Create(&ser1)
	db.Gorm.Create(&ep1)
	db.Gorm.Create(&ser2)
	db.Gorm.Create(&ep2)

	// ep1 hits TheIntroDB
	res1, changed1 := svc.LookupOnlineMarkers(context.Background(), &ep1)
	if !changed1 || !res1.Found || res1.Source != SourceTheIntroDB {
		t.Fatalf("expected TheIntroDB hit for ep1, got %+v changed=%v", res1, changed1)
	}

	// ep2 misses TheIntroDB (404) and falls back to IntroDB
	res2, changed2 := svc.LookupOnlineMarkers(context.Background(), &ep2)
	if !changed2 || !res2.Found || res2.Source != SourceIntroDB {
		t.Fatalf("expected IntroDB fallback hit for ep2, got %+v changed=%v", res2, changed2)
	}

	// Submit recent markers -> both upstream providers receive submissions, second run skips (deduped)
	subStats, err := svc.SubmitRecentMarkers(context.Background(), 7, nil, nil)
	if err != nil || subStats.Submitted != 2 {
		t.Fatalf("SubmitRecentMarkers failed: stats=%+v err=%v", subStats, err)
	}
	if introDBSubmits.Load() == 0 || theIntroDBSubmits.Load() == 0 {
		t.Fatalf("expected both IntroDB (%d) and TheIntroDB (%d) submits", introDBSubmits.Load(), theIntroDBSubmits.Load())
	}

	subStats2, _ := svc.SubmitRecentMarkers(context.Background(), 7, nil, nil)
	if subStats2.Submitted != 0 {
		t.Fatalf("expected second submit run to skip already-submitted markers, got %+v", subStats2)
	}
}

func TestPlaybackBehaviorAutoMarkerAndPriorityProtection(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, t.TempDir(), "")

	var events []MarkerUpdateEvent
	svc.SetMarkerUpdateHook(func(ev MarkerUpdateEvent) {
		events = append(events, ev)
	})

	_, err := svc.SavePublicConfig(PublicConfig{
		EnableIntroMarker:             true,
		IntroMarkerMode:               ModeFillMissing,
		EnableCreditsMarker:           true,
		CreditsMarkerMode:             ModeFillMissing,
		MinOpeningPlotDurationSeconds: 60,
		MaxIntroDurationSeconds:       180,
		MaxCreditsDurationSeconds:     300,
	})
	if err != nil {
		t.Fatalf("SavePublicConfig: %v", err)
	}

	now := time.Now().UTC()
	clock := now
	svc.monitor.nowFunc = func() time.Time { return clock }

	user := &model.User{ID: "u1", Username: "alice"}
	ep1 := model.Item{ID: "ep1", LibraryID: "lib1", SeriesID: "s1", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 1e7, ScanKey: "e1", AddedAt: now}
	ep2 := model.Item{ID: "ep2", LibraryID: "lib1", SeriesID: "s1", Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 2500 * 1e7, ScanKey: "e2", AddedAt: now}
	ep3 := model.Item{ID: "ep3", LibraryID: "lib1", SeriesID: "s1", Type: "Episode", Name: "E3", SeasonNum: 1, EpisodeNum: 3, RuntimeTicks: 2450 * 1e7, ScanKey: "e3", AddedAt: now}
	db.Gorm.Create(&ep1)
	db.Gorm.Create(&ep2)
	db.Gorm.Create(&ep3)

	// ep3 already has a protected manual marker -> must NOT be overwritten!
	if _, err := svc.SetManualIntro("ep3", 10*1e7, 88*1e7, 2300*1e7); err != nil {
		t.Fatalf("SetManualIntro: %v", err)
	}

	// Simulate playback start -> pause at 5s -> unpause at 95s (1s later) -> should mark ep1 & ep2 intro [0, 95s], keep ep3 intact
	svc.OnPlaybackEvent("start", "", "sess1", user, &ep1, 0, false)
	clock = clock.Add(5 * time.Second)
	svc.OnPlaybackEvent("progress", "Pause", "sess1", user, &ep1, 5*1e7, true)
	clock = clock.Add(1 * time.Second)
	svc.OnPlaybackEvent("progress", "Unpause", "sess1", user, &ep1, 95*1e7, false)

	var mk1, mk2, mk3 model.IntroMarker
	db.Read().Where("item_id = ?", "ep1").First(&mk1)
	db.Read().Where("item_id = ?", "ep2").First(&mk2)
	db.Read().Where("item_id = ?", "ep3").First(&mk3)
	if mk1.IntroEndTicks != 95*1e7 || mk2.IntroEndTicks != 95*1e7 {
		t.Fatalf("expected ep1 & ep2 intro end 95s, got ep1=%d ep2=%d", mk1.IntroEndTicks, mk2.IntroEndTicks)
	}
	if mk3.IntroEndTicks != 88*1e7 || mk3.Source != SourceManual {
		t.Fatalf("manual marker on ep3 was overwritten! got %+v", mk3)
	}
	if len(events) != 1 || events[0].Kind != "intro" || events[0].AffectedEpisodes != 2 {
		t.Fatalf("expected 1 intro update event affecting 2 episodes, got %+v", events)
	}

	// Simulate playback stop at 2280s (120s before 2400s end) -> marks credits on ep1 (2280s) & ep2 (2380s)
	clock = clock.Add(20 * time.Second)
	svc.OnPlaybackEvent("stop", "", "sess1", user, &ep1, 2280*1e7, false)

	db.Read().Where("item_id = ?", "ep1").First(&mk1)
	db.Read().Where("item_id = ?", "ep2").First(&mk2)
	if mk1.CreditsStartTicks != 2280*1e7 || mk2.CreditsStartTicks != 2380*1e7 {
		t.Fatalf("expected credits 2280s/2380s, got ep1=%d ep2=%d", mk1.CreditsStartTicks, mk2.CreditsStartTicks)
	}
}

func TestAudioFingerprintDetectsSharedIntroInSyntheticPCM(t *testing.T) {
	// Build two 120-second 8kHz mono PCM tracks with different unique dialogue/noise,
	// sharing an identical 30-second musical intro placed at different offsets:
	// Episode A: intro at [20s .. 50s]
	// Episode B: intro at [35s .. 65s]
	totalSamples := 120 * fpSampleRate
	pcmA := make([]int16, totalSamples)
	pcmB := make([]int16, totalSamples)

	// Deterministic pseudo-random filler (different seeds for epA and epB)
	var seedA uint64 = 123456789
	var seedB uint64 = 987654321
	nextNoise := func(s *uint64) int16 {
		*s = *s*6364136223846793005 + 1442695040888963407
		return int16((*s >> 48) & 0x3FFF) - 8192
	}
	for i := 0; i < totalSamples; i++ {
		pcmA[i] = nextNoise(&seedA)
		pcmB[i] = nextNoise(&seedB)
	}

	// Generate a rich 30-second multi-harmonic musical intro with time-varying melody
	introLen := 30 * fpSampleRate
	intro := make([]int16, introLen)
	for i := 0; i < introLen; i++ {
		ts := float64(i) / float64(fpSampleRate)
		noteStep := int(ts * 2.0) // 2 notes/sec
		baseFreq := 350.0 + float64((noteStep*137)%700)
		sig := 0.4*math.Sin(2*math.Pi*baseFreq*ts) +
			0.3*math.Sin(2*math.Pi*(baseFreq*1.5)*ts) +
			0.2*math.Sin(2*math.Pi*(baseFreq*2.25+50*math.Sin(ts))*ts)
		intro[i] = int16(sig * 20000)
	}

	// Embed intro at 20s in epA, and at 35s in epB (with slight volume scaling on epB to prove gain invariance!)
	copy(pcmA[20*fpSampleRate:50*fpSampleRate], intro)
	for i := 0; i < introLen; i++ {
		pcmB[35*fpSampleRate+i] = int16(float64(intro[i]) * 0.7)
	}

	fpA := ExtractFingerprintFromPCM(pcmA)
	fpB := ExtractFingerprintFromPCM(pcmB)
	if len(fpA) < 500 || len(fpB) < 500 {
		t.Fatalf("unexpected fingerprint lengths: %d %d", len(fpA), len(fpB))
	}

	match, ok := FindCommonIntroSegment(fpA, fpB, 15, 180)
	if !ok {
		t.Fatalf("expected FindCommonIntroSegment to find the shared 30s intro")
	}
	if math.Abs(match.StartA-20.0) > 1.0 || math.Abs(match.EndA-50.0) > 1.0 {
		t.Fatalf("expected epA intro ~[20,50], got [%.2f, %.2f] (conf=%.2f)", match.StartA, match.EndA, match.Confidence)
	}
	if math.Abs(match.StartB-35.0) > 1.0 || math.Abs(match.EndB-65.0) > 1.0 {
		t.Fatalf("expected epB intro ~[35,65], got [%.2f, %.2f] (conf=%.2f)", match.StartB, match.EndB, match.Confidence)
	}

	// Verify fingerprint cache serialization round-trip
	cacheFile := filepath.Join(t.TempDir(), "test.fp")
	if err := writeFingerprintCache(cacheFile, fpA); err != nil {
		t.Fatalf("writeFingerprintCache: %v", err)
	}
	loaded, err := readFingerprintCache(cacheFile)
	if err != nil || len(loaded) != len(fpA) || loaded[10] != fpA[10] {
		t.Fatalf("readFingerprintCache mismatch: err=%v len=%d/%d", err, len(loaded), len(fpA))
	}
	_ = json.Marshal
}

// TestOnlineLookupWorksWithoutAPIKey pins the contract both providers document:
// reads are anonymous, so a missing key must not disable lookups — it only
// blocks submissions.
func TestOnlineLookupWorksWithoutAPIKey(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, t.TempDir(), "")

	var readHits, submitHits atomic.Int32
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v4/media":
			// Anonymous reads must not be required to carry a bearer token.
			if r.Header.Get("Authorization") != "" {
				t.Errorf("anonymous read should not send Authorization, got %q", r.Header.Get("Authorization"))
			}
			readHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"intro":[{"start_ms":15000,"end_ms":95000}]}`))
		case "/v4/submit":
			submitHits.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSrv.Close()

	// No API keys configured at all.
	if _, err := svc.SavePublicConfig(PublicConfig{
		EnableTheIntroDB:  true,
		TheIntroDBBaseURL: mockSrv.URL + "/v4",
		EnableIntroDB:     false,
		SubmitWindowDays:  7,
	}); err != nil {
		t.Fatalf("SavePublicConfig: %v", err)
	}
	if svc.HasSubmitAPIKey() {
		t.Fatalf("HasSubmitAPIKey should be false with no keys configured")
	}

	now := time.Now().UTC()
	ser := model.Item{ID: "ser1", LibraryID: "lib1", Type: "Series", Name: "BB", ProviderIDsJSON: `{"Tmdb":"1396"}`, ScanKey: "ser1", AddedAt: now}
	ep := model.Item{ID: "ep1", LibraryID: "lib1", SeriesID: "ser1", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7, ScanKey: "ep1", AddedAt: now}
	db.Gorm.Create(&ser)
	db.Gorm.Create(&ep)

	res, changed := svc.LookupOnlineMarkers(context.Background(), &ep)
	if !res.Found || !changed {
		t.Fatalf("lookup without API key should still find markers, got %+v changed=%v", res, changed)
	}
	if readHits.Load() == 0 {
		t.Fatalf("expected the provider to be queried without a key")
	}

	// Sharing must refuse to run and must not hit /submit.
	stats, err := svc.SubmitRecentMarkers(context.Background(), 7, nil, nil)
	if err == nil {
		t.Fatalf("SubmitRecentMarkers should report a missing key, got stats=%+v", stats)
	}
	if submitHits.Load() != 0 {
		t.Fatalf("no submission should be attempted without a key, got %d", submitHits.Load())
	}
}
