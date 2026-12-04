package server

import (
	"net/http"
	"strings"

	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
	"emby-lite/internal/strm302"

	"github.com/gin-gonic/gin"
)

func (a *AdminHandler) GetSTRM302Config(c *gin.Context) {
	if a.strm302 == nil {
		c.JSON(http.StatusOK, strm302.DefaultConfig())
		return
	}
	c.JSON(http.StatusOK, a.strm302.GetPublicConfig())
}

func (a *AdminHandler) UpdateSTRM302Config(c *gin.Context) {
	if a.strm302 == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "strm302 service unavailable"})
		return
	}
	var body strm302.PublicConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	saved, err := a.strm302.SavePublicConfig(c.Request.Context(), body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "strm302.update", "settings", "strm302.config", map[string]any{
		"enabled":     saved.Enabled,
		"rules_count": len(saved.Rules),
	})
	c.JSON(http.StatusOK, saved)
}

type strm302TestRequest struct {
	URL         string `json:"url"`
	ItemID      string `json:"item_id"`
	UserAgent   string `json:"user_agent"`
	BypassCache *bool  `json:"bypass_cache"`
}

func (a *AdminHandler) TestSTRM302(c *gin.Context) {
	if a.strm302 == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "strm302 service unavailable"})
		return
	}
	var body strm302TestRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	rawURL := strings.TrimSpace(body.URL)
	if rawURL == "" && strings.TrimSpace(body.ItemID) != "" {
		var src model.MediaSource
		if err := a.db.Read().Where("item_id = ? AND source_type = ?", strings.TrimSpace(body.ItemID), "strm").First(&src).Error; err == nil {
			rawURL = strings.TrimSpace(src.StrmURL)
			if rawURL == "" && src.Path != "" {
				rawURL = scanner.ReadSTRMTarget(src.Path)
			}
		}
	}
	if rawURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "url or strm item_id is required"})
		return
	}

	ua := strings.TrimSpace(body.UserAgent)
	if ua == "" {
		ua = c.Request.UserAgent()
	}
	bypass := true
	if body.BypassCache != nil {
		bypass = *body.BypassCache
	}

	res, err := a.strm302.TestResolve(c.Request.Context(), rawURL, ua, strm302.ClientIP(c.Request), bypass)
	out := gin.H{
		"input_url":  rawURL,
		"user_agent": ua,
		"resolution": res,
	}
	if err != nil {
		out["ok"] = false
		out["error"] = err.Error()
		c.JSON(http.StatusOK, out)
		return
	}
	out["ok"] = true
	c.JSON(http.StatusOK, out)
}

func (a *AdminHandler) ClearSTRM302Cache(c *gin.Context) {
	if a.strm302 == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "strm302 service unavailable"})
		return
	}
	if err := a.strm302.ClearCache(c.Request.Context()); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "strm302.cache.clear", "cache", "strm302", nil)
	c.JSON(http.StatusOK, gin.H{"cleared": true})
}
