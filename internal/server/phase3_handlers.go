package server

import (
	"fmt"
	"net/http"
	"strings"

	"emby-lite/internal/model"
	"emby-lite/internal/scraper"

	"github.com/gin-gonic/gin"
)

func (a *AdminHandler) GetScraperEnhanceConfig(c *gin.Context) {
	if a.scraper == nil {
		c.JSON(http.StatusOK, scraper.DefaultEnhanceConfig())
		return
	}
	c.JSON(http.StatusOK, a.scraper.GetEnhanceConfig())
}

func (a *AdminHandler) UpdateScraperEnhanceConfig(c *gin.Context) {
	if a.scraper == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "scraper service unavailable"})
		return
	}
	var body scraper.EnhanceConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	saved, err := a.scraper.SaveEnhanceConfig(body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "scraper.enhance.update", "settings", scraper.SettingEnhanceConfigKey, map[string]any{
		"fallback_enabled":    saved.EnableAlternativeTitleFallback,
		"episode_group":       saved.EnableMovieDbEpisodeGroup,
		"local_episode_group": saved.EnableLocalEpisodeGroup,
		"missing_episodes":    saved.EnableMissingEpisodesEnhance,
		"douban_role":         saved.EnableDoubanRole,
		"original_poster":     saved.EnableOriginalPoster,
	})
	c.JSON(http.StatusOK, saved)
}

func (a *AdminHandler) GetRecentRefreshConfig(c *gin.Context) {
	if a.scraper == nil {
		c.JSON(http.StatusOK, scraper.DefaultRecentRefreshConfig())
		return
	}
	c.JSON(http.StatusOK, a.scraper.GetRecentRefreshConfig())
}

func (a *AdminHandler) UpdateRecentRefreshConfig(c *gin.Context) {
	if a.scraper == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "scraper service unavailable"})
		return
	}
	var body scraper.RecentRefreshConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	saved, err := a.scraper.SaveRecentRefreshConfig(body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "scraper.recent_refresh.update", "settings", scraper.SettingRecentRefreshConfigKey, map[string]any{
		"days": saved.Days,
		"mode": saved.Mode,
	})
	c.JSON(http.StatusOK, saved)
}

func (a *AdminHandler) RunRecentMetadataRefresh(c *gin.Context) {
	if a.scraper == nil || a.tasks == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "scraper service unavailable"})
		return
	}
	cfg := a.scraper.GetRecentRefreshConfig()
	var override scraper.RecentRefreshConfig
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&override); err == nil {
			cfg = override.Normalize()
		}
	}
	taskObj, _, err := a.tasks.Enqueue("refresh_recent_metadata", 5, cfg, fmt.Sprintf("刷新最近 %d 天入库元数据", cfg.Days))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "scraper.recent_refresh.run", "task", taskObj.ID, map[string]any{
		"days": cfg.Days,
		"mode": cfg.Mode,
	})
	c.JSON(http.StatusAccepted, gin.H{"task_id": taskObj.ID, "task": taskObj})
}

func (a *AdminHandler) ScrapeSeriesEpisodes(c *gin.Context) {
	if a.scraper == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "scraper service unavailable"})
		return
	}
	itemID := strings.TrimSpace(c.Param("id"))
	var item model.Item
	if err := a.db.Read().Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "series not found"})
		return
	}
	if item.Type != "Series" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "item is not a Series"})
		return
	}
	var body struct {
		ReplaceImages bool `json:"replace_images"`
	}
	_ = c.ShouldBindJSON(&body)
	updated, err := a.scraper.ScrapeSeriesEpisodes(c.Request.Context(), &item, body.ReplaceImages)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "scraper.scrape_episodes", "item", itemID, map[string]any{"updated": updated})
	c.JSON(http.StatusOK, gin.H{"item_id": itemID, "updated": updated})
}

func (a *AdminHandler) GetItemMissingEpisodesWeb(c *gin.Context) {
	if a.scraper == nil {
		c.JSON(http.StatusOK, gin.H{"items": []any{}, "total": 0})
		return
	}
	itemID := strings.TrimSpace(c.Param("itemId"))
	var item model.Item
	if err := a.db.Read().Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "series not found"})
		return
	}
	if item.Type != "Series" {
		c.JSON(http.StatusOK, gin.H{"items": []any{}, "total": 0})
		return
	}
	includeUnaired := strings.EqualFold(c.Query("include_unaired"), "true")
	items, err := a.scraper.FindMissingEpisodesForSeries(c.Request.Context(), &item, includeUnaired)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": len(items)})
}
