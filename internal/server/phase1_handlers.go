package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"emby-lite/internal/mediainfo"
	"emby-lite/internal/netproxy"

	"github.com/gin-gonic/gin"
)

func (a *AdminHandler) SetNetProxy(mgr *netproxy.Manager) {
	a.netProxy = mgr
}

func (a *AdminHandler) SetMediaInfo(svc *mediainfo.Service) {
	a.mediaInfo = svc
}

// --- Global Domain-Routed Proxy Admin APIs ---

func (a *AdminHandler) GetNetProxyConfig(c *gin.Context) {
	if a.netProxy == nil {
		c.JSON(http.StatusOK, netproxy.DefaultConfig())
		return
	}
	c.JSON(http.StatusOK, a.netProxy.GetPublicConfig())
}

func (a *AdminHandler) UpdateNetProxyConfig(c *gin.Context) {
	if a.netProxy == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "netproxy service unavailable"})
		return
	}
	var body netproxy.PublicConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	saved, err := a.netProxy.SavePublicConfig(body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "netproxy.update", "settings", netproxy.SettingConfigKey, map[string]any{
		"enable_proxy_server":            saved.EnableProxyServer,
		"has_proxy_server_url":           saved.HasProxyServerURL,
		"ignore_certificate_validation":  saved.IgnoreCertificateValidation,
		"enable_gzip":                    saved.EnableGzip,
		"custom_local_discovery_address": saved.CustomLocalDiscoveryAddress,
	})
	c.JSON(http.StatusOK, saved)
}

type netProxyTestRequest struct {
	ProxyServerURL              string `json:"proxy_server_url"`
	IgnoreCertificateValidation *bool  `json:"ignore_certificate_validation"`
}

func (a *AdminHandler) TestNetProxy(c *gin.Context) {
	if a.netProxy == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "netproxy service unavailable"})
		return
	}
	var body netProxyTestRequest
	_ = c.ShouldBindJSON(&body)
	res := a.netProxy.TestProxy(c.Request.Context(), body.ProxyServerURL, body.IgnoreCertificateValidation)
	c.JSON(http.StatusOK, res)
}

// --- MediaInfo Persistence & Scheduler Admin APIs ---

func (a *AdminHandler) GetMediaInfoConfig(c *gin.Context) {
	if a.mediaInfo == nil {
		c.JSON(http.StatusOK, mediainfo.DefaultConfig(a.cfg.Storage.DataDir))
		return
	}
	c.JSON(http.StatusOK, a.mediaInfo.GetConfig())
}

// bindOptionalJSON decodes a JSON body into dst, accepting an empty body (which
// leaves dst at its zero value) but rejecting a malformed one. Handlers that fall
// back to "all items" must never treat a broken payload as "no filter".
func bindOptionalJSON(c *gin.Context, dst any) error {
	if c.Request == nil || c.Request.Body == nil {
		return nil
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil
	}
	// Only a JSON object is a valid request document: top-level null, arrays or
	// scalars must be rejected instead of silently falling back to "all items".
	if trimmed[0] != '{' {
		return fmt.Errorf("invalid request body: expected a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	// Reject unknown/misspelled fields (e.g. library_id instead of library_ids)
	// so a typo cannot silently widen the batch to every library.
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("invalid request body: unexpected trailing data")
	}
	return nil
}

// UpdateMediaInfoConfig persists MediaInfo settings.
//
// The payload is merged onto the live configuration instead of replacing it, so a
// client that omits `enabled` (every pre-plugin-switch client) keeps the current
// master switch value and cannot silently disable the plugin by sending the doc
// it read before the field existed.
func (a *AdminHandler) UpdateMediaInfoConfig(c *gin.Context) {
	if a.mediaInfo == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "mediainfo service unavailable"})
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	trimmed := bytes.TrimSpace(body)
	var raw map[string]json.RawMessage
	if len(trimmed) > 0 {
		if trimmed[0] != '{' {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: expected a JSON object"})
			return
		}
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}

	var enabled *bool
	if hint, ok := raw["enabled"]; ok {
		// JSON null must be rejected rather than decoded into a silent false,
		// which would disable the plugin through a malformed document.
		value := bytes.TrimSpace(hint)
		if len(value) == 0 || bytes.Equal(value, []byte("null")) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "field 'enabled' must be true or false"})
			return
		}
		var v bool
		if err := json.Unmarshal(value, &v); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid `enabled` value"})
			return
		}
		enabled = &v
		delete(raw, "enabled")
	}

	// Validate the remaining keys against the Config shape before taking the
	// service lock, so a type error never mutates live state.
	var patch []byte
	if len(raw) > 0 {
		patch, err = json.Marshal(raw)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
			return
		}
		var probe mediainfo.Config
		if err := json.Unmarshal(patch, &probe); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
			return
		}
	}

	// Merge inside the service lock against the live config: a value read in
	// the handler before the lock could otherwise resurrect a concurrent
	// enable/disable toggle.
	saved, err := a.mediaInfo.UpdateConfig(func(cfg *mediainfo.Config) error {
		if enabled != nil {
			cfg.Enabled = *enabled
		}
		if len(patch) > 0 {
			if err := json.Unmarshal(patch, cfg); err != nil {
				return fmt.Errorf("invalid request body: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "mediainfo.config.update", "settings", mediainfo.SettingConfigKey, map[string]any{
		"enabled":               saved.Enabled,
		"enable_prefetch":       saved.EnableMediaInfoPrefetch,
		"extract_on_detail":     saved.ExtractMediaInfoOnItemDetail,
		"delete_json_on_remove": saved.DeleteMediaInfoJsonOnRemove,
		"max_concurrent_count":  saved.MaxConcurrentCount,
		"extract_attempt_count": saved.ExtractMediaInfoAttemptCount,
	})
	c.JSON(http.StatusOK, saved)
}
func (a *AdminHandler) GetMediaInfoStatus(c *gin.Context) {
	if a.mediaInfo == nil {
		c.JSON(http.StatusOK, mediainfo.QueueStats{})
		return
	}
	c.JSON(http.StatusOK, a.mediaInfo.QueueStats())
}

type mediaInfoBatchRequest struct {
	LibraryIDs []string `json:"library_ids"`
}

func (a *AdminHandler) ExportMediaInfo(c *gin.Context) {
	if a.mediaInfo == nil || a.tasks == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "mediainfo service unavailable"})
		return
	}
	var body mediaInfoBatchRequest
	if err := bindOptionalJSON(c, &body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	taskObj, _, err := a.tasks.Enqueue("export_mediainfo", 5, map[string]any{
		"library_ids": body.LibraryIDs,
	}, "备份媒体信息到 -mediainfo.json")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "mediainfo.export", "task", taskObj.ID, map[string]any{"library_ids": body.LibraryIDs})
	c.JSON(http.StatusAccepted, gin.H{"task_id": taskObj.ID, "task": taskObj})
}

func (a *AdminHandler) RestoreMediaInfo(c *gin.Context) {
	if a.mediaInfo == nil || a.tasks == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "mediainfo service unavailable"})
		return
	}
	var body mediaInfoBatchRequest
	if err := bindOptionalJSON(c, &body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	taskObj, _, err := a.tasks.Enqueue("restore_mediainfo", 5, map[string]any{
		"library_ids": body.LibraryIDs,
	}, "从 -mediainfo.json 恢复媒体信息")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "mediainfo.restore", "task", taskObj.ID, map[string]any{"library_ids": body.LibraryIDs})
	c.JSON(http.StatusAccepted, gin.H{"task_id": taskObj.ID, "task": taskObj})
}

type extractItemMediaInfoRequest struct {
	Force bool `json:"force"`
	Async bool `json:"async"`
}

func (a *AdminHandler) ExtractItemMediaInfo(c *gin.Context) {
	if a.mediaInfo == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "mediainfo service unavailable"})
		return
	}
	itemID := strings.TrimSpace(c.Param("id"))
	if itemID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "item id is required"})
		return
	}
	var body extractItemMediaInfoRequest
	if err := bindOptionalJSON(c, &body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if body.Async {
		queued := a.mediaInfo.EnqueueExtractItem(itemID, "admin_manual", body.Force)
		c.JSON(http.StatusAccepted, gin.H{"queued": queued, "item_id": itemID})
		return
	}

	outcome, err := a.mediaInfo.ExtractItem(c.Request.Context(), itemID, body.Force)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error(), "outcome": outcome})
		return
	}
	a.recordAudit(c, "mediainfo.extract", "item", itemID, map[string]any{
		"force":         body.Force,
		"restored_json": outcome.RestoredJSON,
		"probed_fresh":  outcome.ProbedFresh,
		"written_json":  outcome.WrittenJSON,
	})
	c.JSON(http.StatusOK, outcome)
}

func (a *AdminHandler) DeleteItemMediaInfoJSON(c *gin.Context) {
	if a.mediaInfo == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "mediainfo service unavailable"})
		return
	}
	itemID := strings.TrimSpace(c.Param("id"))
	deleted, err := a.mediaInfo.DeleteItemPersistedJSON(itemID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	a.recordAudit(c, "mediainfo.delete_json", "item", itemID, map[string]any{"deleted": deleted})
	c.JSON(http.StatusOK, gin.H{
		"item_id": itemID,
		"deleted": deleted,
		"count":   len(deleted),
		"message": fmt.Sprintf("已删除 %d 个持久化 MediaInfo JSON 文件", len(deleted)),
	})
}

func (a *AdminHandler) DiagnoseItemMediaInfo(c *gin.Context) {
	if a.mediaInfo == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "mediainfo service unavailable"})
		return
	}
	itemID := strings.TrimSpace(c.Param("id"))
	report, err := a.mediaInfo.DiagnoseItem(itemID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, report)
}
