package server

import (
	"fmt"
	"net/http"
	"strings"

	"emby-lite/internal/introskip"
	"emby-lite/internal/model"

	"github.com/gin-gonic/gin"
)

func (a *AdminHandler) SetIntroSkip(svc *introskip.Service) {
	a.introSkip = svc
}

func (a *AdminHandler) GetIntroSkipConfig(c *gin.Context) {
	if a.introSkip == nil {
		c.JSON(http.StatusOK, introskip.DefaultConfig())
		return
	}
	cfg := a.introSkip.GetPublicConfig()
	c.JSON(http.StatusOK, gin.H{
		"config":     cfg,
		"has_ffmpeg": a.introSkip.HasFFmpeg(),
	})
}

func (a *AdminHandler) UpdateIntroSkipConfig(c *gin.Context) {
	if a.introSkip == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "introskip service unavailable"})
		return
	}
	var body introskip.PublicConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	saved, err := a.introSkip.SavePublicConfig(body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "introskip.config.update", "settings", introskip.SettingConfigKey, map[string]any{
		"enable_introdb":       saved.EnableIntroDB,
		"enable_theintrodb":    saved.EnableTheIntroDB,
		"enable_intro_marker":  saved.EnableIntroMarker,
		"enable_credits":       saved.EnableCreditsMarker,
		"filter_plain_chapter": saved.FilterPlainChapters,
		"fingerprint_minutes":  saved.IntroDetectionFingerprintMinutes,
	})
	c.JSON(http.StatusOK, gin.H{
		"config":     saved,
		"has_ffmpeg": a.introSkip.HasFFmpeg(),
	})
}

type introSkipScanRequest struct {
	ItemID       string `json:"item_id"`
	SeriesID     string `json:"series_id"`
	SeasonNum    *int   `json:"season_num"`
	LibraryID    string `json:"library_id"`
	AllLibraries bool   `json:"all_libraries"`
}

func (a *AdminHandler) ScanIntroSkip(c *gin.Context) {
	if a.introSkip == nil || a.tasks == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "introskip service unavailable"})
		return
	}
	var body introSkipScanRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	payload := map[string]any{}
	msg := "扫描片头片尾"
	switch {
	case strings.TrimSpace(body.ItemID) != "":
		payload["item_id"] = strings.TrimSpace(body.ItemID)
		msg = "扫描单条目片头片尾"
	case strings.TrimSpace(body.SeriesID) != "":
		payload["series_id"] = strings.TrimSpace(body.SeriesID)
		if body.SeasonNum != nil {
			payload["season_num"] = *body.SeasonNum
			msg = fmt.Sprintf("扫描季片头片尾（S%02d）", *body.SeasonNum)
		} else {
			msg = "扫描整剧片头片尾"
		}
	case strings.TrimSpace(body.LibraryID) != "":
		payload["library_id"] = strings.TrimSpace(body.LibraryID)
		msg = "扫描媒体库片头片尾"
	default:
		// "All TV libraries" is a real supported target: explicitly via
		// all_libraries=true, or implicitly when no scope was supplied (the panel's
		// default "scan" button). Validate that at least one scannable TV library
		// exists instead of queueing a task that can only no-op or fail later.
		if a.db == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "database unavailable"})
			return
		}
		var libIDs []string
		if err := a.db.Read().Model(&model.Library{}).
			Where("kind IN ?", []string{"tvshows", "mixed"}).
			Order("sort_order ASC, id ASC").
			Pluck("id", &libIDs).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if len(libIDs) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "没有可扫描的剧集媒体库（tvshows/mixed）"})
			return
		}
		payload["library_ids"] = libIDs
		msg = "扫描全部剧集库片头片尾"
	}

	taskObj, _, err := a.tasks.Enqueue("scan_intro", 4, payload, msg)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "introskip.scan", "task", taskObj.ID, payload)
	c.JSON(http.StatusAccepted, gin.H{"task_id": taskObj.ID, "task": taskObj})
}

type introSkipSubmitRequest struct {
	Days       *int     `json:"days"`
	LibraryIDs []string `json:"library_ids"`
}

func (a *AdminHandler) SubmitIntroSkipMarkers(c *gin.Context) {
	if a.introSkip == nil || a.tasks == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "introskip service unavailable"})
		return
	}
	var body introSkipSubmitRequest
	_ = c.ShouldBindJSON(&body)

	// Reads are anonymous, but sharing needs a key; reject early with a clear
	// message instead of queueing a task that can only fail.
	if !a.introSkip.HasSubmitAPIKey() {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "未配置 IntroDB / TheIntroDB API Key，无法共享上报（查询片头不需要 Key）",
			"code":  "missing_submit_api_key",
		})
		return
	}

	cfg := a.introSkip.GetConfig()
	days := cfg.SubmitWindowDays
	if body.Days != nil {
		days = *body.Days
	}
	libIDs := cfg.SubmitLibraryIDs
	if len(body.LibraryIDs) > 0 {
		libIDs = body.LibraryIDs
	}

	taskObj, _, err := a.tasks.Enqueue("submit_intro_markers", 4, map[string]any{
		"days":        days,
		"library_ids": libIDs,
	}, "共享片头片尾到 IntroDB / TheIntroDB")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "introskip.submit", "task", taskObj.ID, map[string]any{"days": days, "library_ids": libIDs})
	c.JSON(http.StatusAccepted, gin.H{"task_id": taskObj.ID, "task": taskObj})
}

type setItemIntroRequest struct {
	IntroStartTicks   int64 `json:"intro_start_ticks"`
	IntroEndTicks     int64 `json:"intro_end_ticks"`
	CreditsStartTicks int64 `json:"credits_start_ticks"`
}

func (a *AdminHandler) SetItemIntroManual(c *gin.Context) {
	if a.introSkip == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "introskip service unavailable"})
		return
	}
	itemID := strings.TrimSpace(c.Param("id"))
	var body setItemIntroRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	mk, err := a.introSkip.SetManualIntro(itemID, body.IntroStartTicks, body.IntroEndTicks, body.CreditsStartTicks)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "introskip.set_manual", "item", itemID, map[string]any{
		"intro_start_ticks":   body.IntroStartTicks,
		"intro_end_ticks":     body.IntroEndTicks,
		"credits_start_ticks": body.CreditsStartTicks,
	})
	c.JSON(http.StatusOK, mk)
}

func (a *AdminHandler) ClearItemIntro(c *gin.Context) {
	if a.introSkip == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "introskip service unavailable"})
		return
	}
	itemID := strings.TrimSpace(c.Param("id"))
	cleared, err := a.introSkip.ClearItemIntro(itemID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "introskip.clear", "item", itemID, map[string]any{"cleared": cleared})
	c.JSON(http.StatusOK, gin.H{"item_id": itemID, "cleared": cleared})
}
