package emby

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// PostAdminNotification implements Emby's POST /Notifications/Admin (external notification API).
// External scripts/plugins can call it with an API key or admin token using JSON body or query params.
func (h *Handler) PostAdminNotification(c *gin.Context) {
	p := getPrincipal(c)
	if p == nil || (!p.IsAPIKey && (p.User == nil || !p.User.IsAdmin)) {
		jsonErr(c, http.StatusForbidden, "admin or api key required")
		return
	}
	var body struct {
		Name        string `json:"Name"`
		Title       string `json:"Title"`
		Description string `json:"Description"`
		ImageUrl    string `json:"ImageUrl"`
		Url         string `json:"Url"`
		Level       string `json:"Level"`
	}
	if c.Request.Body != nil {
		if raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 256<<10)); err == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
	}
	title := strings.TrimSpace(body.Name)
	if title == "" {
		title = strings.TrimSpace(body.Title)
	}
	if title == "" {
		title = strings.TrimSpace(queryCI(c, "Name"))
	}
	if title == "" {
		title = strings.TrimSpace(queryCI(c, "Title"))
	}
	desc := strings.TrimSpace(body.Description)
	if desc == "" {
		desc = strings.TrimSpace(queryCI(c, "Description"))
	}
	level := strings.TrimSpace(body.Level)
	if level == "" {
		level = strings.TrimSpace(queryCI(c, "Level"))
	}

	if h.webhooks != nil {
		h.webhooks.EmitExternalNotification(title, desc, level)
	}
	c.Status(http.StatusNoContent)
}
