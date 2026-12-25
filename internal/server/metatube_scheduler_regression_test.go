package server_test

import (
	"net/http"
	"testing"
	"time"

	"emby-lite/internal/scheduler"
)

func TestMetaTubeConfigSaveOnlySyncsTriggersOnTimingChanges(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	// Customize the OrganizeMetadata trigger through the ScheduledTasks API.
	customTicks := int64((4*3600 + 30*60) * 10_000_000)
	rec := doJSON(t, h, http.MethodPost, "/emby/ScheduledTasks/"+scheduler.OrganizeMetadataTaskID+"/Triggers", token, []map[string]any{
		{"Type": "DailyTrigger", "TimeOfDayTicks": customTicks},
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("update organize triggers: %d %s", rec.Code, rec.Body.String())
	}

	baseConfig := func() map[string]any {
		cfg := srv.MetaTube.Config()
		return map[string]any{
			"enabled":                          cfg.Enabled,
			"server_url":                       cfg.ServerURL,
			"timeout":                          30,
			"enable_organize_metadata":         cfg.EnableOrganizeMetadata,
			"organize_metadata_schedule":       cfg.OrganizeMetadataSchedule,
			"organize_metadata_interval_hours": cfg.OrganizeMetadataIntervalHours,
			"enable_collections":               cfg.EnableCollections,
		}
	}

	// Saving an unrelated MetaTube option must not overwrite user-customized triggers.
	body := baseConfig()
	body["enable_collections"] = true
	rec = doJSON(t, h, http.MethodPut, "/api/admin/metatube/config", token, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("save unrelated config: %d %s", rec.Code, rec.Body.String())
	}
	info, ok := srv.Scheduler.GetTask(scheduler.OrganizeMetadataTaskID)
	if !ok || len(info.Triggers) != 1 || info.Triggers[0].Type != scheduler.TriggerDaily ||
		info.Triggers[0].TimeOfDayTicks == nil || *info.Triggers[0].TimeOfDayTicks != customTicks {
		t.Fatalf("unrelated config save overwrote custom triggers: ok=%v info=%+v", ok, info)
	}

	// Changing a timing field resyncs triggers, using interval hours when schedule is empty.
	body = baseConfig()
	body["enabled"] = false
	body["enable_organize_metadata"] = false
	body["organize_metadata_schedule"] = ""
	body["organize_metadata_interval_hours"] = 2
	rec = doJSON(t, h, http.MethodPut, "/api/admin/metatube/config", token, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("save timing config: %d %s", rec.Code, rec.Body.String())
	}
	info, ok = srv.Scheduler.GetTask(scheduler.OrganizeMetadataTaskID)
	wantTicks := int64(2) * 3600 * 10_000_000
	if !ok || len(info.Triggers) != 1 || info.Triggers[0].Type != scheduler.TriggerInterval ||
		info.Triggers[0].IntervalTicks == nil || *info.Triggers[0].IntervalTicks != wantTicks {
		t.Fatalf("timing change did not sync interval fallback trigger: ok=%v info=%+v", ok, info)
	}
}

func TestOrganizeMetadataRouterWiringGateAndInterval(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	// Default config has an empty schedule, so the default 24h interval is persisted.
	info, ok := srv.Scheduler.GetTask(scheduler.OrganizeMetadataTaskID)
	wantDefault := int64(24) * 3600 * 10_000_000
	if !ok || len(info.Triggers) != 1 || info.Triggers[0].Type != scheduler.TriggerInterval ||
		info.Triggers[0].IntervalTicks == nil || *info.Triggers[0].IntervalTicks != wantDefault {
		t.Fatalf("default organize trigger should derive from interval hours: ok=%v info=%+v", ok, info)
	}

	saveConfig := func(enabled, organize bool, interval int) {
		t.Helper()
		rec := doJSON(t, h, http.MethodPut, "/api/admin/metatube/config", token, map[string]any{
			"enabled":                          enabled,
			"server_url":                       "",
			"timeout":                          30,
			"enable_organize_metadata":         organize,
			"organize_metadata_schedule":       "",
			"organize_metadata_interval_hours": interval,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("save metatube config: %d %s", rec.Code, rec.Body.String())
		}
	}
	hasOrganizeTask := func() bool {
		tasks, err := srv.Tasks.List(100)
		if err != nil {
			t.Fatalf("list tasks: %v", err)
		}
		for _, tk := range tasks {
			if tk.Type == "metatube_organize" {
				return true
			}
		}
		return false
	}

	// Plugin disabled (even with feature switch on): automatic trigger is gated.
	saveConfig(false, true, 2)
	info, _ = srv.Scheduler.GetTask(scheduler.OrganizeMetadataTaskID)
	if len(info.Triggers) != 1 || info.Triggers[0].IntervalTicks == nil ||
		*info.Triggers[0].IntervalTicks != int64(2)*3600*10_000_000 {
		t.Fatalf("interval hours fallback not wired from config: %+v", info.Triggers)
	}
	srv.Scheduler.Tick(time.Now().Add(3 * time.Hour))
	if hasOrganizeTask() {
		t.Fatalf("disabled plugin must not auto-trigger organize metadata")
	}

	// Plugin enabled but EnableOrganizeMetadata off: still gated.
	saveConfig(true, false, 2)
	srv.Scheduler.Tick(time.Now().Add(3 * time.Hour))
	if hasOrganizeTask() {
		t.Fatalf("EnableOrganizeMetadata=false must not auto-trigger organize metadata")
	}

	// Both switches on: due 2h fallback interval auto-triggers.
	saveConfig(true, true, 2)
	srv.Scheduler.Tick(time.Now().Add(3 * time.Hour))
	if !hasOrganizeTask() {
		t.Fatalf("enabled organize metadata schedule did not enqueue metatube_organize")
	}
}
