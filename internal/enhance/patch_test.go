package enhance

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
)

func openTestDB(t *testing.T) *database.DB {
	t.Helper()
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestPatchConfigConcurrentPanelsDoNotClobberEachOther(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db)

	displayPatch := map[string]json.RawMessage{
		"enable_pinyin_sort_name": json.RawMessage(`true`),
		"merge_multi_version":     json.RawMessage(`true`),
		"enforce_library_order":   json.RawMessage(`true`),
	}
	deletePatch := map[string]json.RawMessage{
		"enable_deep_delete":          json.RawMessage(`true`),
		"deep_delete_allowed_paths":   json.RawMessage(`["D:/media"]`),
		"enable_notification_enhance": json.RawMessage(`false`),
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	for i := 0; i < 30; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := svc.PatchConfig(displayPatch); err != nil {
				errCh <- err
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := svc.PatchConfig(deletePatch); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent PatchConfig failed: %v", err)
	}

	// Simulate a process restart reading persisted settings afresh.
	reloaded := NewService(db).GetConfig()
	if !reloaded.EnablePinyinSortName || !reloaded.MergeMultiVersion || !reloaded.EnforceLibraryOrder {
		t.Fatalf("display enhancement fields were overwritten by concurrent patch: %+v", reloaded)
	}
	if !reloaded.EnableDeepDelete || len(reloaded.DeepDeleteAllowedPaths) != 1 || reloaded.DeepDeleteAllowedPaths[0] != "D:/media" || reloaded.EnableNotificationEnhance {
		t.Fatalf("deep delete fields were overwritten by concurrent patch: %+v", reloaded)
	}
}

func TestPatchConfigPreservesOmittedFieldsAndFullPutStillWorks(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db)

	full := DefaultConfig()
	full.EnablePinyinSortName = true
	full.EnableDeepDelete = true
	if _, err := svc.SaveConfig(full); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	updated, err := svc.PatchConfig(map[string]json.RawMessage{
		"enable_deep_delete": json.RawMessage(`false`),
	})
	if err != nil {
		t.Fatalf("PatchConfig: %v", err)
	}
	if updated.EnableDeepDelete || !updated.EnablePinyinSortName {
		t.Fatalf("patch should update only submitted fields: %+v", updated)
	}
	full.EnablePinyinSortName = false
	if _, err := svc.SaveConfig(full); err != nil {
		t.Fatalf("full SaveConfig: %v", err)
	}
	if NewService(db).GetConfig().EnablePinyinSortName {
		t.Fatalf("full PUT compatibility path did not persist change")
	}
}

func TestPatchConfigInterleavedNotificationSettingsPreserveAllPanels(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db)

	patches := []map[string]json.RawMessage{
		{
			"enable_pinyin_sort_name": json.RawMessage(`true`),
			"merge_multi_version":     json.RawMessage(`true`),
		},
		{
			"enable_deep_delete":        json.RawMessage(`true`),
			"deep_delete_allowed_paths": json.RawMessage(`["D:/media"]`),
		},
		{
			"enable_notification_enhance":  json.RawMessage(`false`),
			"take_over_system_library_new": json.RawMessage(`true`),
		},
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 3)
	for i := 0; i < 20; i++ {
		for _, patch := range patches {
			wg.Add(1)
			go func(p map[string]json.RawMessage) {
				defer wg.Done()
				if _, err := svc.PatchConfig(p); err != nil {
					errCh <- err
				}
			}(patch)
		}
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent PatchConfig failed: %v", err)
	}

	reloaded := NewService(db).GetConfig()
	if !reloaded.EnablePinyinSortName || !reloaded.MergeMultiVersion ||
		!reloaded.EnableDeepDelete || len(reloaded.DeepDeleteAllowedPaths) != 1 ||
		reloaded.DeepDeleteAllowedPaths[0] != "D:/media" ||
		reloaded.EnableNotificationEnhance || !reloaded.TakeOverSystemLibraryNew {
		t.Fatalf("interleaved display/delete/notification patches clobbered fields: %+v", reloaded)
	}
}
