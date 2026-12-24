package mediainfo

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"
	"emby-lite/internal/plugin"
)

func newPluginTestService(t *testing.T) *Service {
	t.Helper()
	db := openTestDB(t)
	dataDir := t.TempDir()
	svc := NewService(db, nativeprobe.New(nativeprobe.Options{EnableFFprobeFallback: false}), dataDir)
	t.Cleanup(svc.Close)
	return svc
}

// --- 1. plugin metadata -------------------------------------------------

func TestPluginMetaDeclaresSingleSourceOfTruth(t *testing.T) {
	svc := newPluginTestService(t)
	p := NewPlugin(svc)
	meta := p.Meta()
	if meta.ID != PluginID || PluginID != "mediainfo-keeper" {
		t.Fatalf("unexpected plugin id: %q", meta.ID)
	}
	if meta.Name != "MediaInfoKeeper" || !meta.BuiltIn {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.ConfigSettingKey != SettingConfigKey {
		t.Fatalf("plugin must share mediainfo.config as the single source of truth, got %q", meta.ConfigSettingKey)
	}
}

func TestPluginNilServiceIsUnavailable(t *testing.T) {
	p := NewPlugin(nil)
	if p.Enabled() {
		t.Fatal("nil service must report disabled")
	}
	if err := p.SetEnabled(true); err != plugin.ErrUnavailable {
		t.Fatalf("expected ErrUnavailable, got %v", err)
	}
}

// --- 2. legacy configuration migration ---------------------------------

func TestUnmarshalConfigMigratesLegacyDocument(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{
			name: "active legacy config stays enabled",
			raw:  `{"extract_mediainfo_on_item_detail":true,"mediainfo_json_root_folder":"/data/mediainfo"}`,
			want: true,
		},
		{
			name: "legacy config with all switches off and no root folder stays disabled",
			raw:  `{"enable_mediainfo_prefetch":false,"watch_strm_content_changes":false,"mediainfo_json_root_folder":""}`,
			want: false,
		},
		{
			name: "prefetch-only legacy config stays enabled",
			raw:  `{"enable_mediainfo_prefetch":true}`,
			want: true,
		},
		{
			name: "fully disabled legacy config stays disabled",
			raw:  `{"enable_mediainfo_prefetch":false,"extract_mediainfo_on_item_detail":false,"delete_mediainfo_json_on_remove":false,"watch_strm_content_changes":false,"mediainfo_json_root_folder":""}`,
			want: false,
		},
		{
			name: "explicit enabled=false wins over active sub-switches",
			raw:  `{"enabled":false,"extract_mediainfo_on_item_detail":true}`,
			want: false,
		},
		{
			name: "explicit enabled=false wins even with default sub-switches on",
			raw:  `{"enabled":false}`,
			want: false,
		},
		{
			name: "empty document uses defaults",
			raw:  ``,
			want: true,
		},
		{
			name: "legacy all switches off and no root folder stays disabled",
			raw:  `{"enable_mediainfo_prefetch":false,"extract_mediainfo_on_item_detail":false,"delete_mediainfo_json_on_remove":false,"watch_strm_content_changes":false}`,
			want: false,
		},
		{
			name: "empty object must not inherit default switches as operator intent",
			raw:  `{}`,
			want: false,
		},
		{
			name: "legacy root folder alone counts as operator configuration",
			raw:  `{"mediainfo_json_root_folder":"/data/mediainfo"}`,
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := unmarshalConfig(tc.raw, "/tmp/data")
			if cfg.Enabled != tc.want {
				t.Fatalf("Enabled = %v, want %v (raw=%s)", cfg.Enabled, tc.want, tc.raw)
			}
		})
	}
}

func TestConfigHasEnabledKey(t *testing.T) {
	if configHasEnabledKey(`{"enabled":true}`) != true {
		t.Fatal("expected enabled key detection")
	}
	if configHasEnabledKey(`{"extract_mediainfo_on_item_detail":true}`) {
		t.Fatal("legacy document must not report an enabled key")
	}
	if configHasEnabledKey("") || configHasEnabledKey("not-json") {
		t.Fatal("empty or invalid documents must not report an enabled key")
	}
}

// --- 3. master switch persistence --------------------------------------

func TestSetEnabledPersistsAndPreservesSubOptions(t *testing.T) {
	db := openTestDB(t)
	dataDir := t.TempDir()
	svc := NewService(db, nativeprobe.New(nativeprobe.Options{EnableFFprobeFallback: false}), dataDir)
	t.Cleanup(svc.Close)

	cfg := svc.GetConfig()
	cfg.Enabled = true
	cfg.EnableMediaInfoPrefetch = true
	cfg.ExtractMediaInfoOnItemDetail = true
	cfg.ExtractMediaInfoAttemptCount = 7
	cfg.MaxConcurrentCount = 4
	cfg.MediaInfoJsonRootFolder = filepath.Join(dataDir, "mediainfo-root")
	if _, err := svc.SaveConfig(cfg); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	if err := svc.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	got := svc.GetConfig()
	if got.Enabled {
		t.Fatal("disable must flip the enabled field")
	}
	if !got.EnableMediaInfoPrefetch || !got.ExtractMediaInfoOnItemDetail {
		t.Fatalf("sub-switches must be preserved, got %+v", got)
	}
	if got.ExtractMediaInfoAttemptCount != 7 || got.MaxConcurrentCount != 4 {
		t.Fatalf("limits must be preserved, got %+v", got)
	}
	if got.MediaInfoJsonRootFolder != filepath.Join(dataDir, "mediainfo-root") {
		t.Fatalf("root folder must be preserved, got %q", got.MediaInfoJsonRootFolder)
	}

	// Reload from the settings row: the switch survives a restart.
	fresh := NewService(db, nativeprobe.New(nativeprobe.Options{EnableFFprobeFallback: false}), dataDir)
	t.Cleanup(fresh.Close)
	if fresh.Enabled() {
		t.Fatal("reloaded service must observe the disabled state")
	}
	if fresh.GetConfig().ExtractMediaInfoAttemptCount != 7 {
		t.Fatalf("reloaded service must keep the sub-options, got %+v", fresh.GetConfig())
	}

	if err := svc.SetEnabled(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	if !svc.Enabled() {
		t.Fatal("re-enable must flip the switch back on")
	}
}

func TestSetEnabledIsIdempotent(t *testing.T) {
	svc := newPluginTestService(t)
	if !svc.Enabled() {
		t.Fatal("default mediainfo config should start enabled")
	}
	if err := svc.SetEnabled(true); err != nil {
		t.Fatalf("no-op enable: %v", err)
	}
}

// --- 4. hooks are short-circuited while disabled ------------------------

func TestDisabledPluginShortCircuitsHooks(t *testing.T) {
	svc := newPluginTestService(t)
	cfg := svc.GetConfig()
	cfg.Enabled = true
	cfg.ExtractMediaInfoOnItemDetail = true
	cfg.WatchStrmContentChanges = true
	cfg.DeleteMediaInfoJsonOnRemove = true
	if _, err := svc.SaveConfig(cfg); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	if err := svc.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}

	item := &model.Item{ID: "item-1", Type: "Movie", Name: "Movie"}
	if svc.EnqueueExtractItem("item-1", "test", false) {
		t.Fatal("disabled plugin must not enqueue extraction")
	}
	svc.OnItemDetailViewed(item)
	svc.OnPlaybackStarted("sess", item)
	svc.OnItemRemoved(item, nil)
	svc.OnStrmPathChanged("/media/a.strm")
	if svc.QueueStats().Waiting != 0 {
		t.Fatalf("disabled plugin must not queue work, got %+v", svc.QueueStats())
	}
	if _, _, ok := svc.TryRestoreFromJSON(PathInput{MediaPath: "/media/a.mkv", ItemType: "Movie"}); ok {
		t.Fatal("disabled plugin must not restore from JSON")
	}
	if _, err := svc.ExtractItem(context.Background(), "item-1", true); !errors.Is(err, ErrPluginDisabled) {
		t.Fatalf("ExtractItem must fail with ErrPluginDisabled, got %v", err)
	}
	if _, err := svc.ExportLibrary(context.Background(), nil, nil); !errors.Is(err, ErrPluginDisabled) {
		t.Fatalf("ExportLibrary must fail with ErrPluginDisabled, got %v", err)
	}
	if _, err := svc.RestoreLibrary(context.Background(), nil, nil); !errors.Is(err, ErrPluginDisabled) {
		t.Fatalf("RestoreLibrary must fail with ErrPluginDisabled, got %v", err)
	}
}

// --- 5. export/restore tasks are refused by the manager guard ----------

type recordingRegistration struct {
	handlers map[string]plugin.TaskHandler
}

func (r *recordingRegistration) Register(taskType, description string, fn plugin.TaskHandler) {
	if r.handlers == nil {
		r.handlers = map[string]plugin.TaskHandler{}
	}
	r.handlers[taskType] = fn
}

func TestPluginTasksAreGuardedByMasterSwitch(t *testing.T) {
	svc := newPluginTestService(t)
	mgr := plugin.NewManager(nil)
	if err := mgr.Register(NewPlugin(svc)); err != nil {
		t.Fatalf("register plugin: %v", err)
	}

	rec := &recordingRegistration{}
	mgr.RegisterTasks(rec)
	for _, name := range []string{"export_mediainfo", "restore_mediainfo"} {
		if rec.handlers[name] == nil {
			t.Fatalf("task %q should be registered", name)
		}
	}

	if err := svc.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	for _, name := range []string{"export_mediainfo", "restore_mediainfo"} {
		err := rec.handlers[name](context.Background(), []byte(`{"library_ids":["lib1"]}`), func(progress, total int, message string) {})
		if err == nil {
			t.Fatalf("task %q must fail while the plugin is disabled", name)
		}
		if !strings.Contains(err.Error(), "插件未启用") {
			t.Fatalf("task %q error should name the disabled plugin, got %v", name, err)
		}
	}

	if err := svc.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// Enabled: the task runs (an empty library list is a valid no-op run).
	if err := rec.handlers["export_mediainfo"](context.Background(), nil, func(progress, total int, message string) {}); err != nil {
		t.Fatalf("enabled export task should run, got %v", err)
	}
}

// --- 6. admin routes stay reachable while disabled ---------------------

func TestPluginExposesLambdaCapabilities(t *testing.T) {
	svc := newPluginTestService(t)
	meta := NewPlugin(svc).Meta()
	want := map[string]bool{
		string(plugin.CapabilityAdminRoutes):  true,
		string(plugin.CapabilityTasks):        true,
		string(plugin.CapabilityScannerHook):  true,
		string(plugin.CapabilityPlaybackHook): true,
	}
	for _, c := range meta.Capabilities {
		delete(want, c)
	}
	if len(want) != 0 {
		t.Fatalf("missing capabilities %v in %v", want, meta.Capabilities)
	}

	var _ plugin.TaskRegistrar = NewPlugin(svc)
}

// TestConcurrentSaveConfigAndToggleKeepsPersistedState mirrors the danmaku/strm302
// concurrency guard: a SaveConfig racing with SetEnabled must never leave the
// published switch out of sync with the persisted row, and sub-options survive.
func TestConcurrentSaveConfigAndToggleKeepsPersistedState(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, nativeprobe.New(nativeprobe.Options{EnableFFprobeFallback: false}), t.TempDir())
	t.Cleanup(svc.Close)

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			cfg := svc.GetConfig()
			cfg.Enabled = n%2 == 0
			cfg.MaxConcurrentCount = 1 + n%3
			cfg.ExtractMediaInfoAttemptCount = 2
			cfg.MediaInfoJsonRootFolder = "/tmp/mediainfo-save"
			if _, err := svc.SaveConfig(cfg); err != nil {
				errCh <- err
			}
		}(i)
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if err := svc.SetEnabled(n%2 == 0); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent save/toggle failed: %v", err)
	}

	live := svc.GetConfig()
	fresh := NewService(db, nativeprobe.New(nativeprobe.Options{EnableFFprobeFallback: false}), t.TempDir())
	t.Cleanup(fresh.Close)
	persisted := fresh.GetConfig()
	if live.Enabled != persisted.Enabled {
		t.Fatalf("live enabled (%v) must equal persisted (%v)", live.Enabled, persisted.Enabled)
	}
	if persisted.MaxConcurrentCount < 1 || persisted.MaxConcurrentCount > 3 {
		t.Fatalf("max concurrent out of written range: %d", persisted.MaxConcurrentCount)
	}
	if persisted.ExtractMediaInfoAttemptCount != 2 || persisted.MediaInfoJsonRootFolder != "/tmp/mediainfo-save" {
		t.Fatalf("sub-options must survive concurrent writes: %+v", persisted)
	}
}
