package server

import (
	"net/http"
	"strconv"
	"strings"

	"emby-lite/internal/model"
	"emby-lite/internal/scraper"

	"github.com/gin-gonic/gin"
)

// --- TMDB Config & Connection Test ---

func (a *AdminHandler) GetTMDBConfig(c *gin.Context) {
	c.JSON(http.StatusOK, a.scraper.GetPublicConfig())
}

func (a *AdminHandler) UpdateTMDBConfig(c *gin.Context) {
	var body scraper.TMDBConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := a.scraper.SaveConfig(body); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, a.scraper.GetPublicConfig())
}

func (a *AdminHandler) TestTMDBConnection(c *gin.Context) {
	if err := a.scraper.TestConnection(c.Request.Context()); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"ok": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": "TMDB 连接测试成功"})
}

// --- Scraping Triggers & Manual Match Queue ---

func (a *AdminHandler) ScrapeLibrary(c *gin.Context) {
	id := c.Param("id")
	var lib model.Library
	if err := a.db.Read().Select("id, name, kind, metadata_options_json").Where("id = ?", id).First(&lib).Error; err == nil {
		opts := lib.EffectiveMetadataOptions()
		if !opts.HasMetadataFetcher(model.FetcherTMDB) && !opts.HasImageFetcher(model.FetcherTMDB) &&
			!opts.HasMetadataFetcher(model.FetcherMetaTube) && !opts.HasImageFetcher(model.FetcherMetaTube) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "该媒体库未启用可用的元数据或图片获取源，请先在「编辑媒体库 → 元数据与图片获取源」中开启"})
			return
		}
	}
	force := strings.EqualFold(c.Query("force"), "true")
	if c.Query("sync") == "true" {
		stats, err := a.scraper.ScrapeLibrary(c.Request.Context(), id, force, nil)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "stats": stats})
			return
		}
		c.JSON(http.StatusOK, stats)
		return
	}
	msg := "等待 TMDB 刮削"
	if libName := a.libraryNameByID(id); libName != "" {
		msg = "等待 TMDB 刮削：" + libName
	}
	t, created, err := a.tasks.Enqueue("scrape", 8, map[string]any{
		"library_id": id,
		"force":      force,
	}, msg)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"started": created, "library_id": id, "task": a.enrichTask(*t)})
}

func (a *AdminHandler) ScrapeSingleItem(c *gin.Context) {
	itemID := c.Param("id")
	force := strings.EqualFold(c.Query("force"), "true")
	var body struct {
		Source         string `json:"source"`
		Provider       string `json:"provider"`
		ExternalID     string `json:"external_id"`
		ProviderItemID string `json:"provider_item_id"`
		MediaType      string `json:"media_type"`
		TMDBID         int    `json:"tmdb_id"`
	}
	if c.Request.Body != nil {
		_ = c.ShouldBindJSON(&body)
	}
	provider := strings.ToLower(strings.TrimSpace(firstNonEmptyString(
		body.Source, body.Provider, c.Query("source"), c.Query("provider"),
	)))
	if provider == "auto" || provider == "default" || provider == "library" {
		provider = ""
	}
	externalID := strings.TrimSpace(firstNonEmptyString(
		body.ExternalID, body.ProviderItemID, c.Query("external_id"), c.Query("provider_item_id"),
	))
	mediaType := strings.ToLower(strings.TrimSpace(firstNonEmptyString(body.MediaType, c.Query("media_type"))))
	tmdbID := body.TMDBID
	if tmdbID <= 0 {
		if raw := strings.TrimSpace(c.Query("tmdb_id")); raw != "" {
			if v, err := strconv.Atoi(raw); err == nil {
				tmdbID = v
			}
		}
	}
	if externalID != "" {
		if err := a.scraper.ResolveManualMatchByProvider(c.Request.Context(), itemID, provider, mediaType, externalID); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"item_id": itemID, "outcome": "matched"})
		return
	}
	if tmdbID > 0 {
		if err := a.scraper.ResolveManualMatch(c.Request.Context(), itemID, mediaType, tmdbID); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"item_id": itemID, "outcome": "matched"})
		return
	}
	var outcome string
	var err error
	if provider != "" {
		outcome, err = a.scraper.ScrapeItemWithSource(c.Request.Context(), itemID, force, provider)
	} else {
		outcome, err = a.scraper.ScrapeItem(c.Request.Context(), itemID, force)
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"item_id": itemID, "outcome": outcome})
}

func (a *AdminHandler) ListMatchQueue(c *gin.Context) {
	status := c.DefaultQuery("status", "pending")
	if status == "all" {
		status = ""
	}
	items, err := a.scraper.ListMatchQueue(status)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (a *AdminHandler) ManualTMDBSearch(c *gin.Context) {
	var body struct {
		Query          string `json:"query" binding:"required"`
		Year           int    `json:"year"`
		MediaType      string `json:"media_type"` // movie | tv
		Source         string `json:"source"`
		Provider       string `json:"provider"`
		ExternalID     string `json:"external_id"`
		ProviderItemID string `json:"provider_item_id"`
		LibraryID      string `json:"library_id"`
		ItemID         string `json:"item_id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	mediaType := strings.ToLower(strings.TrimSpace(body.MediaType))
	if mediaType != "tv" {
		mediaType = "movie"
	}
	source := strings.ToLower(strings.TrimSpace(firstNonEmptyString(body.Source, body.Provider)))
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(body.ExternalID)), "tmdb:") {
		source = "tmdb"
	}
	libraryID := strings.TrimSpace(body.LibraryID)
	var item model.Item
	if itemID := strings.TrimSpace(body.ItemID); itemID != "" {
		if err := a.db.Read().Select("id", "library_id", "type").Where("id = ?", itemID).First(&item).Error; err == nil {
			libraryID = item.LibraryID
			switch strings.ToLower(strings.TrimSpace(item.Type)) {
			case "movie":
				mediaType = "movie"
			case "series", "season", "episode":
				mediaType = "tv"
			}
		}
	}
	if source == model.FetcherMetaTube && item.ID != "" && !strings.EqualFold(strings.TrimSpace(item.Type), "Movie") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "MetaTube 仅支持 Movie 类型，不支持 " + strings.TrimSpace(item.Type)})
		return
	}
	candidates, err := a.scraper.SearchManualCandidates(c.Request.Context(), body.Query, body.Year, mediaType, source, libraryID, item.Type)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"candidates": candidates})
}

func (a *AdminHandler) ResolveManualMatch(c *gin.Context) {
	itemID := c.Param("itemId")
	var body struct {
		TMDBID         int    `json:"tmdb_id"`
		MediaType      string `json:"media_type"` // movie | tv
		Provider       string `json:"provider"`
		Source         string `json:"source"`
		ExternalID     string `json:"external_id"`
		ProviderItemID string `json:"provider_item_id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	provider := strings.ToLower(strings.TrimSpace(firstNonEmptyString(body.Provider, body.Source)))
	if provider == "auto" || provider == "default" || provider == "library" {
		provider = ""
	}
	externalID := strings.TrimSpace(firstNonEmptyString(body.ExternalID, body.ProviderItemID))
	var err error
	if externalID != "" || (provider != "" && provider != model.FetcherTMDB) {
		err = a.scraper.ResolveManualMatchByProvider(c.Request.Context(), itemID, provider, body.MediaType, externalID)
	} else {
		if body.TMDBID <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "tmdb_id is required"})
			return
		}
		err = a.scraper.ResolveManualMatch(c.Request.Context(), itemID, body.MediaType, body.TMDBID)
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (a *AdminHandler) IgnoreManualMatch(c *gin.Context) {
	itemID := c.Param("itemId")
	if err := a.scraper.IgnoreManualMatch(itemID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// --- Manual Metadata Editor & Field Locks ---

func (a *AdminHandler) GetItemMetadata(c *gin.Context) {
	meta, err := a.scraper.GetItemMetadata(c.Param("itemId"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, meta)
}

func (a *AdminHandler) UpdateItemMetadata(c *gin.Context) {
	var body scraper.MetadataUpdatePayload
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := a.scraper.UpdateItemMetadata(c.Param("itemId"), body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	meta, _ := a.scraper.GetItemMetadata(c.Param("itemId"))
	c.JSON(http.StatusOK, meta)
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
