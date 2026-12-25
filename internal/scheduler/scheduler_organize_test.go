package scheduler

import (
	"context"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestScheduler_OrganizeMetadataScheduleAndTriggers(t *testing.T) {
	db, q, sched := openSchedulerTestEnv(t)
	schedule := "1h"
	sched.SetOrganizeMetadataSource("metatube_organize", func() string { return schedule })
	if err := sched.SyncOrganizeMetadataTriggers(); err != nil {
		t.Fatalf("sync triggers: %v", err)
	}

	tasks := sched.ListTasks()
	var organize *TaskInfo
	for i := range tasks {
		if tasks[i].Id == OrganizeMetadataTaskID {
			organize = &tasks[i]
			break
		}
	}
	if organize == nil {
		t.Fatalf("organize task not listed: %+v", tasks)
	}
	if organize.Key != OrganizeMetadataTaskKey || organize.Category != "Metadata" {
		t.Fatalf("unexpected organize task info: %+v", organize)
	}
	wantTicks := int64(time.Hour / (100 * time.Nanosecond))
	if len(organize.Triggers) != 1 || organize.Triggers[0].Type != TriggerInterval ||
		organize.Triggers[0].IntervalTicks == nil || *organize.Triggers[0].IntervalTicks != wantTicks {
		t.Fatalf("unexpected organize triggers: %+v", organize.Triggers)
	}

	if _, ok := sched.GetTask(OrganizeMetadataTaskID); !ok {
		t.Fatalf("GetTask by id failed")
	}
	if _, ok := sched.GetTask(OrganizeMetadataTaskKey); !ok {
		t.Fatalf("GetTask by key failed")
	}

	// Manual execution enqueues the organize task type.
	if !sched.StartTask(OrganizeMetadataTaskID) {
		t.Fatalf("StartTask organize failed")
	}
	pending, err := q.List(20)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Type != "metatube_organize" {
		t.Fatalf("expected one metatube_organize task, got %+v", pending)
	}
	if err := db.Gorm.Where("1 = 1").Delete(&model.BackgroundTask{}).Error; err != nil {
		t.Fatal(err)
	}

	// Tick scheduling: not due at +30m, due at +1h.
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.Local)
	sched.startedAt = base
	sched.lastOrganizeRun = base
	sched.Tick(base.Add(30 * time.Minute))
	pending, _ = q.List(20)
	if len(pending) != 0 {
		t.Fatalf("expected no task at +30m, got %d", len(pending))
	}
	sched.Tick(base.Add(time.Hour))
	pending, _ = q.List(20)
	if len(pending) != 1 || pending[0].Type != "metatube_organize" {
		t.Fatalf("expected scheduled metatube_organize at +1h, got %+v", pending)
	}
	if err := db.Gorm.Where("1 = 1").Delete(&model.BackgroundTask{}).Error; err != nil {
		t.Fatal(err)
	}

	// Empty schedule clears automatic triggers.
	schedule = ""
	if err := sched.SyncOrganizeMetadataTriggers(); err != nil {
		t.Fatalf("sync empty triggers: %v", err)
	}
	info, ok := sched.GetTask(OrganizeMetadataTaskID)
	if !ok {
		t.Fatalf("organize task missing after empty schedule")
	}
	if len(info.Triggers) != 0 {
		t.Fatalf("expected no triggers for empty schedule, got %+v", info.Triggers)
	}
	sched.Tick(base.Add(5 * time.Hour))
	pending, _ = q.List(20)
	if len(pending) != 0 {
		t.Fatalf("empty schedule must not enqueue, got %+v", pending)
	}

	// Trigger updates persist through the ScheduledTasks compatibility path.
	ticks := int64(2) * ticksPerHour
	if err := sched.UpdateTriggers(OrganizeMetadataTaskID, []TaskTriggerInfo{
		{Type: TriggerDaily, TimeOfDayTicks: &ticks},
	}); err != nil {
		t.Fatalf("update organize triggers: %v", err)
	}
	info, _ = sched.GetTask(OrganizeMetadataTaskID)
	if len(info.Triggers) != 1 || info.Triggers[0].Type != TriggerDaily {
		t.Fatalf("unexpected updated triggers: %+v", info.Triggers)
	}

	// StopTask is accepted for a configured organize task.
	if !sched.StopTask(OrganizeMetadataTaskID) {
		t.Fatalf("StopTask organize failed")
	}
}

func TestScheduler_OrganizeMetadataRunnerFallback(t *testing.T) {
	_, _, sched := openSchedulerTestEnv(t)
	// A scheduler without a task queue uses the direct runner.
	sched.tasks = nil
	ran := make(chan struct{}, 1)
	sched.SetOrganizeMetadataRunner(func(ctx context.Context, report func(progress, total int, message string)) error {
		ran <- struct{}{}
		return nil
	})
	sched.SetOrganizeMetadataSource("metatube_organize", func() string { return "" })
	if !sched.StartTask(OrganizeMetadataTaskID) {
		t.Fatalf("manual start with runner failed")
	}
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatalf("runner was not invoked")
	}
}
