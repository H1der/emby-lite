package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"emby-lite/internal/auth"
	"emby-lite/internal/enhance"
	"emby-lite/internal/featuregate"
	"emby-lite/internal/logging"
	"emby-lite/internal/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func (a *AdminHandler) SetEnhance(svc *enhance.Service) {
	a.enhance = svc
}

func (a *AdminHandler) SetLogging(mgr *logging.Manager) {
	a.logging = mgr
}

func (a *AdminHandler) GetEnhanceConfig(c *gin.Context) {
	if a.enhance == nil {
		c.JSON(http.StatusOK, enhance.DefaultConfig())
		return
	}
	c.JSON(http.StatusOK, a.enhance.GetConfig())
}

func (a *AdminHandler) UpdateEnhanceConfig(c *gin.Context) {
	if a.enhance == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "enhance service unavailable"})
		return
	}
	var body enhance.Config
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	saved, err := a.enhance.SaveConfig(body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "enhance.config.update", "settings", enhance.SettingConfigKey, map[string]any{
		"enable_deep_delete":      saved.EnableDeepDelete,
		"merge_multi_version":     saved.MergeMultiVersion,
		"merge_movies_scope":      saved.MergeMoviesScope,
		"merge_series_scope":      saved.MergeSeriesScope,
		"enable_pinyin_sort_name": saved.EnablePinyinSortName,
		"enforce_library_order":   saved.EnforceLibraryOrder,
		"take_over_library_new":   saved.TakeOverSystemLibraryNew,
	})
	c.JSON(http.StatusOK, saved)
}

// PatchEnhanceConfig applies a partial JSON update (only submitted fields change).
// DisplayEnhanceTab and AdminDeepDeleteCard both persist subsets of enhance.config;
// PATCH prevents one panel from clobbering the other's fields.
func (a *AdminHandler) PatchEnhanceConfig(c *gin.Context) {
	if a.enhance == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "enhance service unavailable"})
		return
	}
	var patch map[string]json.RawMessage
	if err := c.ShouldBindJSON(&patch); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if patch == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "JSON object body required"})
		return
	}
	saved, err := a.enhance.PatchConfig(patch)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "enhance.config.patch", "settings", enhance.SettingConfigKey, map[string]any{
		"fields": patchKeys(patch),
	})
	c.JSON(http.StatusOK, saved)
}

func patchKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (a *AdminHandler) GetLoggingConfig(c *gin.Context) {
	if a.logging == nil {
		c.JSON(http.StatusOK, logging.DefaultConfig())
		return
	}
	c.JSON(http.StatusOK, a.logging.GetConfig())
}

func (a *AdminHandler) UpdateLoggingConfig(c *gin.Context) {
	if a.logging == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "logging manager unavailable"})
		return
	}
	var body logging.Config
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	saved, err := a.logging.SaveConfig(body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "logging.config.update", "settings", logging.SettingConfigKey, map[string]any{
		"reverse":  saved.EnableSystemLogReverse,
		"detailed": saved.EnableDetailedNetworkRequestLogging,
	})
	c.JSON(http.StatusOK, saved)
}

func (a *AdminHandler) GetLoggingEntries(c *gin.Context) {
	if a.logging == nil {
		c.JSON(http.StatusOK, gin.H{"entries": []any{}, "reverse": false})
		return
	}
	var rev *bool
	if raw := strings.TrimSpace(c.Query("reverse")); raw != "" {
		b := strings.EqualFold(raw, "true") || raw == "1"
		rev = &b
	}
	limit := 500
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	entries := a.logging.Entries(rev, limit)
	effRev := a.logging.EffectiveConfig().EnableSystemLogReverse
	if rev != nil {
		effRev = *rev
	}
	c.JSON(http.StatusOK, gin.H{
		"entries": entries,
		"reverse": effRev,
		"total":   len(entries),
	})
}

func (a *AdminHandler) RunDatabaseMaintenance(c *gin.Context) {
	if a.enhance == nil || a.tasks == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "maintenance service unavailable"})
		return
	}
	taskObj, _, err := a.tasks.Enqueue("maintain_database", 8, map[string]any{}, "一键数据库维护")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "maintenance.run", "task", taskObj.ID, nil)
	c.JSON(http.StatusAccepted, taskObj)
}

func (a *AdminHandler) DeleteAdminItem(c *gin.Context) {
	if a.enhance == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "enhance service unavailable"})
		return
	}
	itemID := strings.TrimSpace(c.Param("id"))
	if itemID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "item id required"})
		return
	}
	deep := strings.EqualFold(strings.TrimSpace(c.Query("deep")), "true") || strings.TrimSpace(c.Query("deep")) == "1"
	if deep && !a.mediainfoActive() {
		a.writeMediaInfoDisabled(c)
		return
	}
	var itemSnap model.Item
	if err := a.db.Read().Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&itemSnap).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	report, err := a.enhance.DeepDeleteItem(c.Request.Context(), itemID, deep)
	if err != nil {
		if errors.Is(err, featuregate.ErrDisabled) {
			a.writeMediaInfoDisabled(c)
			return
		}
		if errors.Is(err, enhance.ErrDeepDeleteDisabled) {
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	action := "item.delete"
	if deep {
		action = "item.deep_delete"
	}
	a.recordAudit(c, action, "item", itemID, map[string]any{
		"item_name":          report.ItemName,
		"item_type":          report.ItemType,
		"deep":               deep,
		"soft_deleted_items": report.SoftDeletedItems,
		"deleted_files":      len(report.DeletedFiles),
		"deleted_dirs":       len(report.DeletedDirs),
		"rejected_paths":     len(report.RejectedPaths),
	})

	if deep && a.webhooks != nil {
		var adminUser *model.User
		if v, ok := c.Get("admin_principal"); ok {
			if p, ok := v.(*auth.Principal); ok && p != nil {
				adminUser = p.User
			}
		}
		a.webhooks.EmitDeepDelete(adminUser, &itemSnap, len(report.DeletedFiles), len(report.DeletedDirs), len(report.RejectedPaths))
	}

	c.JSON(http.StatusOK, report)
}
