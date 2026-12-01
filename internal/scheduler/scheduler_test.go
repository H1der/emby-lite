package scheduler

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
	"emby-lite/internal/task"
)

func openSchedulerTestEnv(t *testing.T) (*database.DB, *task.Queue, *Scheduler) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = tmp
	cfg.Database.SQLitePath = filepath.Join(tmp, "sched.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	q := task.NewQueue(db)
	scanSvc := scanner.NewService(db, nil)
	sched := New(db, q, scanSvc)
	return db, q, sched
}

func TestScheduler_GlobalIntervalDailyAndPerLibrarySchedule(t *testing.T) {
	db, q, sched := openSchedulerTestEnv(t)

	root := t.TempDir()
	pj, _ := json.Marshal([]string{root})
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.Local)
	if err := db.Gorm.Create(&model.Library{
		ID:            "lib-1",
		Name:          "Movies",
		Kind:          "movies",
		PathsJSON:     string(pj),
		ScanSchedule:  "1h",
		LastScannedAt: &base,
		Status:        "idle",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Library{
		ID:            "lib-2",
		Name:          "TV",
		Kind:          "tvshows",
		PathsJSON:     string(pj),
		ScanSchedule:  "",
		LastScannedAt: &base,
		Status:        "idle",
	}).Error; err != nil {
		t.Fatal(err)
	}

	// Default global trigger must match Jellyfin's 12-hour IntervalTrigger.
	tasks := sched.ListTasks()
	if len(tasks) != 1 || tasks[0].Key != RefreshLibraryTaskKey {
		t.Fatalf("unexpected default tasks: %+v", tasks)
	}
	if len(tasks[0].Triggers) != 1 || tasks[0].Triggers[0].Type != TriggerInterval || *tasks[0].Triggers[0].IntervalTicks != 12*ticksPerHour {
		t.Fatalf("expected 12h default trigger, got %+v", tasks[0].Triggers)
	}

	// Pin scheduler baseline to base so we can tick deterministically.
	sched.startedAt = base
	sched.lastGlobalRun = base

	// +30m: neither per-library (1h) nor global (12h) should fire.
	sched.Tick(base.Add(30 * time.Minute))
	pending, _ := q.List(20)
	if len(pending) != 0 {
		t.Fatalf("expected 0 tasks at +30m, got %d", len(pending))
	}

	// +1h: only lib-1 (ScanSchedule="1h") should enqueue.
	sched.Tick(base.Add(60 * time.Minute))
	pending, _ = q.List(20)
	if len(pending) != 1 {
		t.Fatalf("expected 1 per-library task at +1h, got %d", len(pending))
	}

	// Clear queue and test DailyTrigger at 03:00.
	_ = db.Gorm.Where("1 = 1").Delete(&model.BackgroundTask{}).Error
	threeAM := int64(3) * ticksPerHour
	if err := sched.UpdateTriggers(RefreshLibraryTaskID, []TaskTriggerInfo{
		{Type: TriggerDaily, TimeOfDayTicks: &threeAM},
	}); err != nil {
		t.Fatalf("update triggers: %v", err)
	}

	// 02:59 -> global should not fire (lib-1 has lastLibFired at 01:00, update it so only global is tested).
	sched.lastLibFired["lib-1"] = base.Add(2*time.Hour + 50*time.Minute)
	sched.Tick(base.Add(2*time.Hour + 59*time.Minute))
	pending, _ = q.List(20)
	if len(pending) != 0 {
		t.Fatalf("expected 0 tasks at 02:59, got %d", len(pending))
	}

	// 03:00 -> DailyTrigger fires and queues both libraries.
	sched.Tick(base.Add(3 * time.Hour))
	pending, _ = q.List(20)
	if len(pending) != 2 {
		t.Fatalf("expected 2 global refresh tasks at 03:00, got %d", len(pending))
	}
}

func TestValidateSchedule(t *testing.T) {
	valid := []string{"", "off", "15m", "1h", "12h", "24h", "daily:03:00", "weekly:Sun:04:30"}
	for _, v := range valid {
		if err := ValidateSchedule(v); err != nil {
			t.Errorf("expected %q valid, got error: %v", v, err)
		}
	}
	invalid := []string{"1m", "every-hour", "daily:25:00", "weekly:Funday:03:00"}
	for _, v := range invalid {
		if err := ValidateSchedule(v); err == nil {
			t.Errorf("expected %q invalid, got nil error", v)
		}
	}
}
