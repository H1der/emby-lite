package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"emby-lite/internal/model"
	"emby-lite/internal/webhook"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type webhookUpsertRequest struct {
	Name          string   `json:"name"`
	URL           string   `json:"url" binding:"required"`
	ContentType   string   `json:"content_type"`
	Enabled       *bool    `json:"enabled"`
	Events        []string `json:"events"`
	GroupBySeries *bool    `json:"group_by_series"`
	UserIDs       []string `json:"user_ids"`
	LibraryIDs    []string `json:"library_ids"`
	DeviceIDs     []string `json:"device_ids"`
}

func marshalStringSlice(items []string) string {
	if items == nil {
		items = []string{}
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func (a *AdminHandler) ListWebhooks(c *gin.Context) {
	var rows []model.NotificationWebhook
	if err := a.db.Read().Order("created_at ASC").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	items := make([]webhook.WebhookDTO, 0, len(rows))
	for _, r := range rows {
		items = append(items, webhook.ModelToDTO(r))
	}
	c.JSON(http.StatusOK, gin.H{
		"items":   items,
		"catalog": webhook.Catalog(),
	})
}

func (a *AdminHandler) CreateWebhook(c *gin.Context) {
	var body webhookUpsertRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := webhook.ValidateWebhookURL(body.URL); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = "Webhook 通知"
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	groupBySeries := true
	if body.GroupBySeries != nil {
		groupBySeries = *body.GroupBySeries
	}
	row := model.NotificationWebhook{
		ID:             strings.ReplaceAll(uuid.NewString(), "-", ""),
		Name:           name,
		URL:            strings.TrimSpace(body.URL),
		ContentType:    webhook.NormalizeContentType(body.ContentType),
		Enabled:        enabled,
		EventsJSON:     marshalStringSlice(webhook.SanitizeEvents(body.Events)),
		GroupBySeries:  groupBySeries,
		UserIDsJSON:    marshalStringSlice(webhook.SanitizeIDs(body.UserIDs)),
		LibraryIDsJSON: marshalStringSlice(webhook.SanitizeIDs(body.LibraryIDs)),
		DeviceIDsJSON:  marshalStringSlice(webhook.SanitizeIDs(body.DeviceIDs)),
	}
	if err := a.db.Gorm.Create(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if a.webhooks != nil {
		a.webhooks.Reload()
	}
	a.recordAudit(c, "webhook.create", "webhook", row.ID, map[string]any{"name": row.Name})
	c.JSON(http.StatusCreated, webhook.ModelToDTO(row))
}

func (a *AdminHandler) UpdateWebhook(c *gin.Context) {
	id := c.Param("id")
	var row model.NotificationWebhook
	if err := a.db.Gorm.Where("id = ?", id).First(&row).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "webhook not found"})
		return
	}
	var body webhookUpsertRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := webhook.ValidateWebhookURL(body.URL); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if name := strings.TrimSpace(body.Name); name != "" {
		row.Name = name
	}
	row.URL = strings.TrimSpace(body.URL)
	row.ContentType = webhook.NormalizeContentType(body.ContentType)
	if body.Enabled != nil {
		row.Enabled = *body.Enabled
	}
	if body.GroupBySeries != nil {
		row.GroupBySeries = *body.GroupBySeries
	}
	row.EventsJSON = marshalStringSlice(webhook.SanitizeEvents(body.Events))
	row.UserIDsJSON = marshalStringSlice(webhook.SanitizeIDs(body.UserIDs))
	row.LibraryIDsJSON = marshalStringSlice(webhook.SanitizeIDs(body.LibraryIDs))
	row.DeviceIDsJSON = marshalStringSlice(webhook.SanitizeIDs(body.DeviceIDs))

	if err := a.db.Gorm.Save(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if a.webhooks != nil {
		a.webhooks.Reload()
	}
	a.recordAudit(c, "webhook.update", "webhook", row.ID, map[string]any{"name": row.Name})
	c.JSON(http.StatusOK, webhook.ModelToDTO(row))
}

func (a *AdminHandler) DeleteWebhook(c *gin.Context) {
	id := c.Param("id")
	var row model.NotificationWebhook
	if err := a.db.Gorm.Where("id = ?", id).First(&row).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "webhook not found"})
		return
	}
	if err := a.db.Gorm.Where("id = ?", id).Delete(&model.NotificationWebhook{}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if a.webhooks != nil {
		a.webhooks.Reload()
	}
	a.recordAudit(c, "webhook.delete", "webhook", id, map[string]any{"name": row.Name})
	c.Status(http.StatusNoContent)
}

func (a *AdminHandler) TestWebhook(c *gin.Context) {
	var body struct {
		ID          string `json:"id"`
		URL         string `json:"url"`
		ContentType string `json:"content_type"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	targetURL := strings.TrimSpace(body.URL)
	contentType := body.ContentType
	if targetURL == "" && strings.TrimSpace(body.ID) != "" {
		var row model.NotificationWebhook
		if err := a.db.Read().Where("id = ?", strings.TrimSpace(body.ID)).First(&row).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "webhook not found"})
			return
		}
		targetURL = row.URL
		if strings.TrimSpace(contentType) == "" {
			contentType = row.ContentType
		}
	}
	if a.webhooks == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "webhook dispatcher unavailable"})
		return
	}
	res := a.webhooks.SendTest(c.Request.Context(), targetURL, contentType)
	c.JSON(http.StatusOK, res)
}

func (a *AdminHandler) WebhookSamples(c *gin.Context) {
	if a.webhooks == nil {
		c.JSON(http.StatusOK, gin.H{"items": []any{}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": a.webhooks.SamplePayloads()})
}
