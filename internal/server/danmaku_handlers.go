package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"emby-lite/internal/danmaku"
	"emby-lite/internal/model"

	"github.com/gin-gonic/gin"
)

func (a *AdminHandler) SetDanmaku(svc *danmaku.Service) {
	a.danmaku = svc
}

func (a *AdminHandler) GetDanmakuConfig(c *gin.Context) {
	if a.danmaku == nil {
		c.JSON(http.StatusOK, danmaku.DefaultConfig().ToPublic())
		return
	}
	c.JSON(http.StatusOK, a.danmaku.GetPublicConfig())
}

func (a *AdminHandler) UpdateDanmakuConfig(c *gin.Context) {
	if a.danmaku == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "danmaku service unavailable"})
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
	var body danmaku.PublicConfig
	if err := json.Unmarshal(patch, &body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	saved, err := a.danmaku.SavePublicConfigWithEnabled(body, enabled)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "danmaku.config.update", "settings", danmaku.SettingConfigKey, map[string]any{
		"enabled":         saved.Enabled,
		"api_url":         saved.APIURL,
		"use_proxy":       saved.UseProxy,
		"ch_convert":      saved.ChConvert,
		"cache_ttl_hours": saved.CacheTTLHours,
		"max_comments":    saved.MaxComments,
	})
	c.JSON(http.StatusOK, saved)
}

func (a *AdminHandler) TestDanmakuConfig(c *gin.Context) {
	if a.danmaku == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "danmaku service unavailable"})
		return
	}
	var override danmaku.PublicConfig
	var ovPtr *danmaku.PublicConfig
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&override); err == nil {
			ovPtr = &override
		}
	}
	res := a.danmaku.TestConnection(c.Request.Context(), ovPtr)
	c.JSON(http.StatusOK, res)
}

func (a *AdminHandler) ClearDanmakuCache(c *gin.Context) {
	if a.danmaku == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "danmaku service unavailable"})
		return
	}
	removed, err := a.danmaku.ClearCache()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "danmaku.cache.clear", "cache", "danmaku", map[string]any{"removed": removed})
	c.JSON(http.StatusOK, gin.H{"removed": removed})
}

func (a *AdminHandler) GetItemDanmakuWeb(c *gin.Context) {
	p, err := a.auth.AuthenticateRequest(c.Request)
	if err != nil || p == nil || p.User == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	if a.danmaku == nil {
		c.JSON(http.StatusOK, danmaku.ItemDanmakuResult{Enabled: false, Comments: []danmaku.Comment{}})
		return
	}
	itemID := strings.TrimSpace(c.Param("itemId"))
	var item model.Item
	if err := a.db.Read().Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
		return
	}
	if !a.auth.CanAccessLibrary(p, item.LibraryID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
		return
	}
	var overrideEpID int64
	if raw := strings.TrimSpace(c.Query("episode_id")); raw != "" {
		overrideEpID, _ = strconv.ParseInt(raw, 10, 64)
	}
	refresh := strings.EqualFold(strings.TrimSpace(c.Query("refresh")), "true")
	res, err := a.danmaku.ResolveForItem(c.Request.Context(), &item, overrideEpID, refresh)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, res)
}

func (a *AdminHandler) SearchDanmakuWeb(c *gin.Context) {
	p, err := a.auth.AuthenticateRequest(c.Request)
	if err != nil || p == nil || p.User == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	if a.danmaku == nil || !a.danmaku.GetConfig().IsActive() {
		c.JSON(http.StatusOK, gin.H{"enabled": false, "animes": []any{}})
		return
	}
	keyword := strings.TrimSpace(c.Query("keyword"))
	if keyword == "" {
		keyword = strings.TrimSpace(c.Query("q"))
	}
	episode := strings.TrimSpace(c.Query("episode"))
	mediaType := strings.TrimSpace(c.Query("type"))
	animes, err := a.danmaku.SearchEpisodes(c.Request.Context(), keyword, episode, mediaType)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"enabled": true, "animes": animes})
}

func (a *AdminHandler) GetDanmakuBangumiWeb(c *gin.Context) {
	p, err := a.auth.AuthenticateRequest(c.Request)
	if err != nil || p == nil || p.User == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	if a.danmaku == nil || !a.danmaku.GetConfig().IsActive() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "danmaku service is disabled"})
		return
	}
	animeID, err := strconv.ParseInt(strings.TrimSpace(c.Param("animeId")), 10, 64)
	if err != nil || animeID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid animeId"})
		return
	}
	bangumi, err := a.danmaku.GetBangumiEpisodes(c.Request.Context(), animeID)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, bangumi)
}

func (a *AdminHandler) SaveDanmakuBindingWeb(c *gin.Context) {
	p, err := a.auth.AuthenticateRequest(c.Request)
	if err != nil || p == nil || p.User == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	if a.danmaku == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "danmaku service unavailable"})
		return
	}
	itemID := strings.TrimSpace(c.Param("itemId"))
	var item model.Item
	if err := a.db.Read().Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
		return
	}
	if !a.auth.CanAccessLibrary(p, item.LibraryID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
		return
	}
	var body danmaku.BindingInput
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	saved, err := a.danmaku.SaveBinding(&item, body, p.User.ID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, saved)
}

func (a *AdminHandler) DeleteDanmakuBindingWeb(c *gin.Context) {
	p, err := a.auth.AuthenticateRequest(c.Request)
	if err != nil || p == nil || p.User == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	if a.danmaku == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "danmaku service unavailable"})
		return
	}
	itemID := strings.TrimSpace(c.Param("itemId"))
	var item model.Item
	if err := a.db.Read().Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
		return
	}
	if !a.auth.CanAccessLibrary(p, item.LibraryID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
		return
	}
	clearSeason := !strings.EqualFold(strings.TrimSpace(c.Query("clear_season")), "false")
	if err := a.danmaku.DeleteBinding(&item, clearSeason); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
