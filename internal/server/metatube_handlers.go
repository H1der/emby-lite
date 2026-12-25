package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"emby-lite/internal/metatube"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func (a *AdminHandler) SetMetaTube(svc *metatube.Service) {
	a.metatube = svc
}

// registerMetaTubeAdminRoutes registers the MetaTube admin API. Config reads,
// config writes and connection tests stay available while the plugin is
// disabled so operators can configure it before enabling.
func (a *AdminHandler) registerMetaTubeAdminRoutes(g *gin.RouterGroup) {
	g.GET("/metatube/config", a.GetMetaTubeConfig)
	g.PUT("/metatube/config", a.UpdateMetaTubeConfig)
	g.POST("/metatube/test", a.TestMetaTubeConnection)
	g.GET("/metatube/providers", a.ListMetaTubeProviders)
	g.POST("/metatube/organize", a.EnqueueMetaTubeOrganize)
	g.POST("/metatube/actors/refresh", a.EnqueueMetaTubeActorRefresh)
	g.POST("/metatube/actors/:personId/refresh", a.RefreshMetaTubeActor)
}

func (a *AdminHandler) GetMetaTubeConfig(c *gin.Context) {
	if a.metatube == nil {
		c.JSON(http.StatusOK, metatube.DefaultConfig().ToPublic())
		return
	}
	c.JSON(http.StatusOK, a.metatube.GetPublicConfig())
}

func (a *AdminHandler) UpdateMetaTubeConfig(c *gin.Context) {
	if a.metatube == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "metatube service unavailable"})
		return
	}
	rawBody, err := c.GetRawData()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	patch, enabled, err := decodeOptionalEnabledPatch(rawBody)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var body metatube.PublicConfig
	if err := json.Unmarshal(patch, &body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	before := a.metatube.Config()
	saved, err := a.metatube.SavePublicConfig(body, enabled)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	timingChanged := before.Enabled != saved.Enabled ||
		before.EnableOrganizeMetadata != saved.EnableOrganizeMetadata ||
		strings.TrimSpace(before.OrganizeMetadataSchedule) != strings.TrimSpace(saved.OrganizeMetadataSchedule) ||
		before.OrganizeMetadataIntervalHours != saved.OrganizeMetadataIntervalHours
	if a.scheduler != nil && timingChanged {
		_ = a.scheduler.SyncOrganizeMetadataTriggers()
	}
	a.recordAudit(c, "metatube.config.update", "settings", metatube.SettingConfigKey, map[string]any{
		"enabled":                      saved.Enabled,
		"server_url":                   saved.ServerURL,
		"enable_organize_metadata":     saved.EnableOrganizeMetadata,
		"organize_metadata_schedule":   saved.OrganizeMetadataSchedule,
		"organize_metadata_interval_h": saved.OrganizeMetadataIntervalHours,
	})
	c.JSON(http.StatusOK, saved)
}

func (a *AdminHandler) TestMetaTubeConnection(c *gin.Context) {
	if a.metatube == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "metatube service unavailable"})
		return
	}
	var body struct {
		ServerURL  string `json:"server_url"`
		Token      string `json:"token"`
		ClearToken bool   `json:"clear_token"`
	}
	if raw, err := c.GetRawData(); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}
	providers, err := a.metatube.TestConnection(c.Request.Context(), body.ServerURL, body.Token, body.ClearToken)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"ok": false, "error": err.Error()})
		return
	}
	if providers == nil {
		providers = []metatube.Provider{}
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":        true,
		"providers": providers,
		"message":   "MetaTube 连接成功",
	})
}

func (a *AdminHandler) ListMetaTubeProviders(c *gin.Context) {
	if a.metatube == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "metatube service unavailable"})
		return
	}
	providers, err := a.metatube.ListProviders(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	if providers == nil {
		providers = []metatube.Provider{}
	}
	c.JSON(http.StatusOK, gin.H{"providers": providers})
}

func (a *AdminHandler) requireMetaTubeEnabled(c *gin.Context) bool {
	if a.metatube == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "metatube service unavailable"})
		return false
	}
	if !a.metatube.Enabled() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error":     "MetaTube 插件未启用",
			"reason":    "plugin_disabled",
			"plugin_id": metatube.PluginID,
		})
		return false
	}
	return true
}

func (a *AdminHandler) EnqueueMetaTubeOrganize(c *gin.Context) {
	if !a.requireMetaTubeEnabled(c) {
		return
	}
	if a.tasks == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "task queue unavailable"})
		return
	}
	var opts metatube.OrganizeOptions
	if raw, err := c.GetRawData(); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &opts); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}
	taskObj, _, err := a.tasks.Enqueue(metatube.TaskTypeOrganizeMetadata, 4, opts, "MetaTube 本地整理元数据")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "metatube.organize.run", "task", taskObj.ID, map[string]any{
		"library_id": opts.LibraryID,
		"write_nfo":  opts.WriteNFO,
	})
	c.JSON(http.StatusAccepted, gin.H{"task_id": taskObj.ID, "task": taskObj})
}

func (a *AdminHandler) EnqueueMetaTubeActorRefresh(c *gin.Context) {
	if !a.requireMetaTubeEnabled(c) {
		return
	}
	if a.tasks == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "task queue unavailable"})
		return
	}
	var body struct {
		ItemID string `json:"item_id"`
	}
	if raw, err := c.GetRawData(); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}
	body.ItemID = strings.TrimSpace(body.ItemID)
	payload := map[string]any{"item_id": body.ItemID}
	taskObj, _, err := a.tasks.Enqueue(metatube.TaskTypeFillMissingActors, 4, payload, "MetaTube 批量补全缺失演员")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "metatube.actors.fill_missing", "task", taskObj.ID, payload)
	c.JSON(http.StatusAccepted, gin.H{"task_id": taskObj.ID, "task": taskObj})
}

func (a *AdminHandler) RefreshMetaTubeActor(c *gin.Context) {
	if !a.requireMetaTubeEnabled(c) {
		return
	}
	personID := strings.TrimSpace(c.Param("personId"))
	if personID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "personId is required"})
		return
	}
	var body struct {
		Force *bool `json:"force"`
	}
	if raw, err := c.GetRawData(); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}
	force := true
	if body.Force != nil {
		force = *body.Force
	}
	refreshed, err := a.metatube.RefreshActor(c.Request.Context(), personID, force)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, gorm.ErrRecordNotFound) || strings.Contains(err.Error(), "record not found") || strings.Contains(err.Error(), "不存在") {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"ok": false, "error": err.Error()})
		return
	}
	a.recordAudit(c, "metatube.actor.refresh", "person", personID, map[string]any{
		"force":     force,
		"refreshed": refreshed,
	})
	c.JSON(http.StatusOK, gin.H{
		"ok":        true,
		"person_id": personID,
		"refreshed": refreshed,
		"message":   fmt.Sprintf("演员 %s 刷新完成", personID),
	})
}
