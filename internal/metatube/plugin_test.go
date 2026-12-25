package metatube

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"emby-lite/internal/model"
	"emby-lite/internal/plugin"
)

type captureTaskRegistrar struct {
	types map[string]plugin.TaskHandler
}

func (c *captureTaskRegistrar) Register(taskType, description string, fn plugin.TaskHandler) {
	if c.types == nil {
		c.types = make(map[string]plugin.TaskHandler)
	}
	c.types[taskType] = fn
}

func TestMetaTubePluginRegistrationAndToggle(t *testing.T) {
	svc, _ := openMetaTubeTestEnv(t)
	p := NewPlugin(svc)

	var _ plugin.Plugin = p
	var _ plugin.TaskRegistrar = p

	meta := p.Meta()
	if meta.ID != PluginID {
		t.Fatalf("unexpected id: %q", meta.ID)
	}
	if meta.Name != "MetaTube" || !meta.BuiltIn {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.ConfigSettingKey != SettingConfigKey {
		t.Fatalf("ConfigSettingKey = %q, want %q", meta.ConfigSettingKey, SettingConfigKey)
	}
	if meta.Category != plugin.CategoryMetadata {
		t.Fatalf("category = %q, want metadata", meta.Category)
	}
	if p.Enabled() {
		t.Fatalf("metatube plugin must default to disabled")
	}

	if err := p.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if !p.Enabled() || !svc.Enabled() || !svc.Config().Enabled {
		t.Fatalf("enable state not synced to service")
	}
	if err := p.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if p.Enabled() || svc.Enabled() {
		t.Fatalf("disable state not synced to service")
	}
}

func TestMetaTubePluginRegistersTasks(t *testing.T) {
	svc, _ := openMetaTubeTestEnv(t)
	p := NewPlugin(svc)
	reg := &captureTaskRegistrar{}
	p.RegisterTasks(reg)
	if _, ok := reg.types[TaskTypeOrganizeMetadata]; !ok {
		t.Fatalf("missing %s task", TaskTypeOrganizeMetadata)
	}
	if _, ok := reg.types[TaskTypeFillMissingActors]; !ok {
		t.Fatalf("missing %s task", TaskTypeFillMissingActors)
	}

	// Empty payload is accepted by the organize task handler.
	if err := reg.types[TaskTypeOrganizeMetadata](context.Background(), nil, nil); err != nil {
		t.Fatalf("organize task with empty payload: %v", err)
	}
	// Malformed payload is rejected.
	if err := reg.types[TaskTypeOrganizeMetadata](context.Background(), []byte(`{"unknown":1}`), nil); err == nil {
		t.Fatalf("expected unknown field error for organize task")
	}
}

func TestMetaTubePluginOrganizeTaskReturnsFailureError(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "ABC-123=XYZ-999"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	lib := model.Library{
		ID: "lib-mt", Name: "MT", Kind: "movies", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"]}`, Status: "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	badDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(badDir, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "fail", LibraryID: "lib-mt", Type: "Movie", Name: "ABC-123 fail",
		OriginalName: "ABC-123", SortName: "ABC-123 fail", DirPath: badDir,
		ProviderIDsJSON: `{"MetaTube":"javdb:ABC-124"}`, ScanKey: "fail",
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	p := NewPlugin(svc)
	reg := &captureTaskRegistrar{}
	p.RegisterTasks(reg)
	err := reg.types[TaskTypeOrganizeMetadata](context.Background(), []byte(`{"write_nfo":true}`), nil)
	if err == nil || !strings.Contains(err.Error(), "本地整理 1 项失败") || !strings.Contains(err.Error(), "写入 NFO 失败") {
		t.Fatalf("organize task error = %v", err)
	}
}

func TestMetaTubePluginRegisteredInManager(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	mgr := plugin.NewManager(db)
	if err := mgr.Register(NewPlugin(svc)); err != nil {
		t.Fatalf("register plugin: %v", err)
	}
	info, ok := mgr.Get("metatube")
	if !ok {
		t.Fatalf("plugin not found in manager")
	}
	if info.Enabled {
		t.Fatalf("plugin should start disabled")
	}
	updated, err := mgr.SetEnabled("metatube", true)
	if err != nil {
		t.Fatalf("manager enable: %v", err)
	}
	if !updated.Enabled || !svc.Enabled() {
		t.Fatalf("manager enable did not sync service")
	}
	if !containsString(mgr.EnabledIDs(), "metatube") {
		t.Fatalf("EnabledIDs missing metatube: %v", mgr.EnabledIDs())
	}
}

func containsString(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
