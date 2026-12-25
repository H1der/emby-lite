package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/model"
	"emby-lite/internal/task"
)

func waitOrganizeResult(t *testing.T, sched *Scheduler, wantStatus string) *TaskResult {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		info, ok := sched.GetTask(OrganizeMetadataTaskID)
		if ok && info.LastExecutionResult != nil && info.LastExecutionResult.Status == wantStatus {
			return info.LastExecutionResult
		}
		time.Sleep(10 * time.Millisecond)
	}
	info, _ := sched.GetTask(OrganizeMetadataTaskID)
	t.Fatalf("timed out waiting for organize result %q, got %+v", wantStatus, info)
	return nil
}

func TestScheduler_OrganizeMetadataGateAndIntervalFallback(t *testing.T) {
	db, q, sched := openSchedulerTestEnv(t)

	schedule := ""
	intervalHours := 2
	gate := false
	sched.SetOrganizeMetadataSource("metatube_organize", func() string { return schedule })
	sched.SetOrganizeMetadataGate(func() bool { return gate })
	sched.SetOrganizeMetadataIntervalHours(func() int { return intervalHours })
	if err := sched.SyncOrganizeMetadataTriggers(); err != nil {
		t.Fatalf("sync triggers: %v", err)
	}

	info, ok := sched.GetTask(OrganizeMetadataTaskID)
	if !ok {
		t.Fatalf("organize task not listed")
	}
	wantInterval := int64(2) * ticksPerHour
	if len(info.Triggers) != 1 || info.Triggers[0].Type != TriggerInterval ||
		info.Triggers[0].IntervalTicks == nil || *info.Triggers[0].IntervalTicks != wantInterval {
		t.Fatalf("expected empty schedule to fall back to 2h interval, got %+v", info.Triggers)
	}

	// Explicit schedule takes precedence over the hours fallback.
	schedule = "1h"
	intervalHours = 5
	if err := sched.SyncOrganizeMetadataTriggers(); err != nil {
		t.Fatalf("sync explicit schedule: %v", err)
	}
	info, _ = sched.GetTask(OrganizeMetadataTaskID)
	wantExplicit := int64(time.Hour / (100 * time.Nanosecond))
	if len(info.Triggers) != 1 || info.Triggers[0].IntervalTicks == nil || *info.Triggers[0].IntervalTicks != wantExplicit {
		t.Fatalf("explicit schedule should override interval hours, got %+v", info.Triggers)
	}

	schedule = ""
	intervalHours = 2
	if err := sched.SyncOrganizeMetadataTriggers(); err != nil {
		t.Fatalf("sync fallback schedule: %v", err)
	}

	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.Local)
	sched.startedAt = base
	sched.lastOrganizeRun = base

	// Feature gate closed: automatic trigger must not fire even when due.
	gate = false
	sched.Tick(base.Add(3 * time.Hour))
	pending, _ := q.List(20)
	if len(pending) != 0 {
		t.Fatalf("gated schedule must not enqueue, got %+v", pending)
	}

	// Feature gate open: the 2h fallback interval fires at +3h.
	gate = true
	sched.Tick(base.Add(3 * time.Hour))
	pending, _ = q.List(20)
	if len(pending) != 1 || pending[0].Type != "metatube_organize" {
		t.Fatalf("expected scheduled metatube_organize after gate open, got %+v", pending)
	}

	// A non-positive interval hours yields no derived triggers.
	sched.lastOrganizeRun = base
	if err := db.Gorm.Where("1 = 1").Delete(&model.BackgroundTask{}).Error; err != nil {
		t.Fatal(err)
	}
	_, _, sched2 := openSchedulerTestEnv(t)
	intervalHours = 0
	sched2.SetOrganizeMetadataSource("metatube_organize", func() string { return "" })
	sched2.SetOrganizeMetadataIntervalHours(func() int { return 0 })
	if err := sched2.SyncOrganizeMetadataTriggers(); err != nil {
		t.Fatalf("sync zero interval: %v", err)
	}
	info2, _ := sched2.GetTask(OrganizeMetadataTaskID)
	if len(info2.Triggers) != 0 {
		t.Fatalf("non-positive interval must not create triggers, got %+v", info2.Triggers)
	}
}

func TestScheduler_OrganizeMetadataEnsurePreservesPersistedTriggers(t *testing.T) {
	db, _, sched := openSchedulerTestEnv(t)
	schedule := "1h"
	sched.SetOrganizeMetadataSource("metatube_organize", func() string { return schedule })

	// Missing persisted triggers are initialized with defaults.
	sched.EnsureOrganizeMetadataTriggers()
	info, ok := sched.GetTask(OrganizeMetadataTaskID)
	if !ok || len(info.Triggers) != 1 || info.Triggers[0].Type != TriggerInterval {
		t.Fatalf("expected initialized interval trigger, got ok=%v info=%+v", ok, info)
	}

	// A user-customized trigger must survive startup reconciliation.
	ticks := int64(2) * ticksPerHour
	if err := sched.UpdateTriggers(OrganizeMetadataTaskID, []TaskTriggerInfo{
		{Type: TriggerDaily, TimeOfDayTicks: &ticks},
	}); err != nil {
		t.Fatalf("update custom trigger: %v", err)
	}
	sched.EnsureOrganizeMetadataTriggers()
	info, _ = sched.GetTask(OrganizeMetadataTaskID)
	if len(info.Triggers) != 1 || info.Triggers[0].Type != TriggerDaily {
		t.Fatalf("startup must preserve custom triggers, got %+v", info.Triggers)
	}

	// An explicitly cleared trigger list is also persisted state and must be preserved.
	if err := sched.UpdateTriggers(OrganizeMetadataTaskID, []TaskTriggerInfo{}); err != nil {
		t.Fatalf("clear triggers: %v", err)
	}
	sched.EnsureOrganizeMetadataTriggers()
	info, _ = sched.GetTask(OrganizeMetadataTaskID)
	if len(info.Triggers) != 0 {
		t.Fatalf("startup must preserve cleared triggers, got %+v", info.Triggers)
	}

	// If persisted trigger JSON is missing/corrupt, Ensure reinitializes it.
	if err := db.SetSetting(settingOrganizeTriggersKey, "{broken", false); err != nil {
		t.Fatalf("set corrupt triggers: %v", err)
	}
	sched.EnsureOrganizeMetadataTriggers()
	info, _ = sched.GetTask(OrganizeMetadataTaskID)
	if len(info.Triggers) != 1 || info.Triggers[0].Type != TriggerInterval {
		t.Fatalf("corrupt persisted triggers should be reinitialized, got %+v", info.Triggers)
	}
}

func TestScheduler_OrganizeMetadataTerminalTracking(t *testing.T) {
	t.Run("dedupe and pending cancel do not mark completed early", func(t *testing.T) {
		_, q, sched := openSchedulerTestEnv(t)
		sched.SetOrganizeMetadataSource("metatube_organize", func() string { return "1h" })

		if !sched.StartTask(OrganizeMetadataTaskID) {
			t.Fatalf("first StartTask failed")
		}
		info, _ := sched.GetTask(OrganizeMetadataTaskID)
		if info.LastExecutionResult != nil {
			t.Fatalf("pending task must not have a result yet: %+v", info.LastExecutionResult)
		}
		if !sched.lastOrganizeRun.IsZero() {
			t.Fatalf("pending task must not advance lastOrganizeRun: %v", sched.lastOrganizeRun)
		}

		// Duplicate enqueue is rejected/deduplicated and must not finalize.
		if sched.StartTask(OrganizeMetadataTaskID) {
			t.Fatalf("duplicate StartTask should return false")
		}
		info, _ = sched.GetTask(OrganizeMetadataTaskID)
		if info.LastExecutionResult != nil {
			t.Fatalf("deduplicated start must not write Completed: %+v", info.LastExecutionResult)
		}
		if !sched.lastOrganizeRun.IsZero() {
			t.Fatalf("deduplicated start must not advance lastOrganizeRun: %v", sched.lastOrganizeRun)
		}

		pending, err := q.List(10)
		if err != nil || len(pending) != 1 {
			t.Fatalf("expected one pending task, got %+v err=%v", pending, err)
		}
		if err := q.Cancel(pending[0].ID); err != nil {
			t.Fatalf("cancel pending task: %v", err)
		}
		result := waitOrganizeResult(t, sched, "Cancelled")
		if result.Status != "Cancelled" || result.EndTimeUtc == "" {
			t.Fatalf("unexpected cancelled result: %+v", result)
		}
		if sched.lastOrganizeRun.IsZero() {
			t.Fatalf("cancelled task should update lastOrganizeRun")
		}
	})

	t.Run("no queue and no runner rejects trigger", func(t *testing.T) {
		_, _, sched := openSchedulerTestEnv(t)
		sched.tasks = nil
		sched.SetOrganizeMetadataSource("metatube_organize", func() string { return "1h" })
		if sched.StartTask(OrganizeMetadataTaskID) {
			t.Fatalf("StartTask without queue or runner should fail")
		}
		info, _ := sched.GetTask(OrganizeMetadataTaskID)
		if info.LastExecutionResult != nil || !sched.lastOrganizeRun.IsZero() {
			t.Fatalf("rejected start must not finalize task: result=%+v lastRun=%v", info.LastExecutionResult, sched.lastOrganizeRun)
		}
	})

	t.Run("queued task follows completed failed and cancelled terminal status", func(t *testing.T) {
		_, q, sched := openSchedulerTestEnv(t)
		sched.SetOrganizeMetadataSource("metatube_organize", func() string { return "1h" })

		behavior := make(chan string, 1)
		started := make(chan struct{}, 1)
		q.Register("metatube_organize", func(ctx context.Context, payload []byte, report task.ProgressReporter) error {
			started <- struct{}{}
			switch <-behavior {
			case "ok":
				return nil
			case "fail":
				return errors.New("organize boom")
			case "cancel":
				<-ctx.Done()
				return ctx.Err()
			default:
				return nil
			}
		})
		q.Start(1)
		t.Cleanup(q.Stop)

		// Completed.
		if !sched.StartTask(OrganizeMetadataTaskID) {
			t.Fatalf("StartTask failed")
		}
		waitStarted(t, started)
		info, _ := sched.GetTask(OrganizeMetadataTaskID)
		if info.LastExecutionResult != nil || !sched.lastOrganizeRun.IsZero() {
			t.Fatalf("task finalized before handler completed: result=%+v lastRun=%v", info.LastExecutionResult, sched.lastOrganizeRun)
		}
		behavior <- "ok"
		done := waitOrganizeResult(t, sched, "Completed")
		if done.Status != "Completed" || done.ErrorMessage != "" {
			t.Fatalf("unexpected completed result: %+v", done)
		}
		lastAfterCompleted := sched.lastOrganizeRun
		if lastAfterCompleted.IsZero() {
			t.Fatalf("completed task should update lastOrganizeRun")
		}

		// Failed.
		if !sched.StartTask(OrganizeMetadataTaskID) {
			t.Fatalf("second StartTask failed")
		}
		waitStarted(t, started)
		behavior <- "fail"
		failed := waitOrganizeResult(t, sched, "Failed")
		if !strings.Contains(failed.ErrorMessage, "organize boom") {
			t.Fatalf("unexpected failed result: %+v", failed)
		}
		if !sched.lastOrganizeRun.After(lastAfterCompleted) && !sched.lastOrganizeRun.Equal(lastAfterCompleted) {
			t.Fatalf("failed task should advance lastOrganizeRun: before=%v after=%v", lastAfterCompleted, sched.lastOrganizeRun)
		}

		// Cancelled while running.
		lastBeforeCancel := sched.lastOrganizeRun
		if !sched.StartTask(OrganizeMetadataTaskID) {
			t.Fatalf("third StartTask failed")
		}
		waitStarted(t, started)
		behavior <- "cancel"
		time.Sleep(10 * time.Millisecond)
		pending, _ := q.List(10)
		var activeID string
		for _, p := range pending {
			if p.Type == "metatube_organize" && p.Status == task.StatusRunning {
				activeID = p.ID
				break
			}
		}
		if activeID == "" {
			t.Fatalf("running organize task not found in %+v", pending)
		}
		if err := q.Cancel(activeID); err != nil {
			t.Fatalf("cancel running task: %v", err)
		}
		cancelled := waitOrganizeResult(t, sched, "Cancelled")
		if cancelled.Status != "Cancelled" {
			t.Fatalf("unexpected cancelled result: %+v", cancelled)
		}
		if sched.lastOrganizeRun.Before(lastBeforeCancel) {
			t.Fatalf("cancelled task should update lastOrganizeRun: before=%v after=%v", lastBeforeCancel, sched.lastOrganizeRun)
		}
	})
}

func TestScheduler_OrganizePendingRestoredAfterRestart(t *testing.T) {
	t.Run("terminal task in DB finalizes and clears persisted pending", func(t *testing.T) {
		db, _, _ := openSchedulerTestEnv(t)
		started := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
		finished := started.Add(30 * time.Second)
		bt := model.BackgroundTask{
			ID:          "restart-terminal",
			Type:        "metatube_organize",
			Status:      task.StatusCompleted,
			PayloadJSON: "{}",
			Message:     "done",
			CreatedAt:   started,
			FinishedAt:  &finished,
		}
		if err := db.Gorm.Create(&bt).Error; err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(organizePendingRecord{TaskID: bt.ID, StartedAt: started.Format(time.RFC3339)})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetSetting(settingOrganizePendingKey, string(raw), false); err != nil {
			t.Fatal(err)
		}

		q2 := task.NewQueue(db)
		sched2 := New(db, q2, nil)
		sched2.SetOrganizeMetadataSource("metatube_organize", func() string { return "1h" })
		info, ok := sched2.GetTask(OrganizeMetadataTaskID)
		if !ok || info.LastExecutionResult == nil {
			t.Fatalf("terminal restored task result missing: ok=%v info=%+v", ok, info)
		}
		if info.LastExecutionResult.Status != "Completed" {
			t.Fatalf("restored terminal status = %q", info.LastExecutionResult.Status)
		}
		if sched2.lastOrganizeRun.IsZero() || !sched2.lastOrganizeRun.Equal(finished) {
			t.Fatalf("lastOrganizeRun = %v, want %v", sched2.lastOrganizeRun, finished)
		}
		if got := strings.TrimSpace(db.GetSetting(settingOrganizePendingKey, "")); got != "" {
			t.Fatalf("persisted pending was not cleared: %q", got)
		}
	})

	t.Run("running task recovered by new queue finalizes on callback", func(t *testing.T) {
		db, _, _ := openSchedulerTestEnv(t)
		started := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
		bt := model.BackgroundTask{
			ID:          "restart-running",
			Type:        "metatube_organize",
			Status:      task.StatusRunning,
			PayloadJSON: "{}",
			CreatedAt:   started,
			StartedAt:   &started,
		}
		if err := db.Gorm.Create(&bt).Error; err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(organizePendingRecord{TaskID: bt.ID, StartedAt: started.Format(time.RFC3339)})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetSetting(settingOrganizePendingKey, string(raw), false); err != nil {
			t.Fatal(err)
		}

		q2 := task.NewQueue(db)
		startedCh := make(chan struct{}, 1)
		behavior := make(chan string, 1)
		q2.Register("metatube_organize", func(ctx context.Context, payload []byte, report task.ProgressReporter) error {
			startedCh <- struct{}{}
			switch <-behavior {
			case "ok":
				return nil
			default:
				return errors.New("重启后执行失败")
			}
		})
		sched2 := New(db, q2, nil)
		sched2.SetOrganizeMetadataSource("metatube_organize", func() string { return "1h" })
		if info, _ := sched2.GetTask(OrganizeMetadataTaskID); info.LastExecutionResult != nil {
			t.Fatalf("running restored task finalized before completion: %+v", info.LastExecutionResult)
		}
		if sched2.lastOrganizeRun.IsZero() == false {
			t.Fatalf("running restored task should not set lastOrganizeRun yet")
		}
		q2.Start(1)
		t.Cleanup(q2.Stop)
		waitStarted(t, startedCh)
		behavior <- "fail"
		result := waitOrganizeResult(t, sched2, "Failed")
		if !strings.Contains(result.ErrorMessage, "重启后执行失败") {
			t.Fatalf("unexpected failure result: %+v", result)
		}
		if sched2.lastOrganizeRun.IsZero() {
			t.Fatalf("resumed task completion should update lastOrganizeRun")
		}
		if got := strings.TrimSpace(db.GetSetting(settingOrganizePendingKey, "")); got != "" {
			t.Fatalf("persisted pending was not cleared after callback: %q", got)
		}
		var gotTask model.BackgroundTask
		if err := db.Gorm.Where("id = ?", bt.ID).First(&gotTask).Error; err != nil {
			t.Fatal(err)
		}
		if gotTask.Status != task.StatusFailed {
			t.Fatalf("resumed task DB status = %q, want failed", gotTask.Status)
		}
	})
}

func waitStarted(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for task handler to start")
	}
}
