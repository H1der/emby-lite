package webhook

import (
	"encoding/json"
	"strings"
	"time"

	"emby-lite/internal/model"
)

const (
	ContentTypeMultipart = "multipart/form-data"
	ContentTypeJSON      = "application/json"

	// Server events
	EventServerStartup   = "system.serverstartup"
	EventBackupCompleted = "backup.completed"
	EventBackupFailed    = "backup.failed"

	// Library events
	EventLibraryNew      = "library.new"
	EventLibraryDeleted  = "library.deleted"
	EventFavoritesUpdate = "favorites.update"
	EventDeepDelete      = "deep.delete"
	EventIntroSkipUpdate = "introskip.update"

	// Playback events
	EventPlaybackStart   = "playback.start"
	EventPlaybackPause   = "playback.pause"
	EventPlaybackUnpause = "playback.unpause"
	EventPlaybackStop    = "playback.stop"

	// User events
	EventFavoriteAdd         = "item.favorite.add"
	EventFavoriteRemove      = "item.favorite.remove"
	EventMarkPlayed          = "item.markplayed"
	EventMarkUnplayed        = "item.markunplayed"
	EventUserAuthenticated   = "user.authenticated"
	EventUserAuthFailed      = "user.authenticationfailed"
	EventUserLockedOut       = "user.lockedout"
	EventUserCreated         = "user.created"
	EventUserDeleted         = "user.deleted"
	EventUserPasswordChanged = "user.passwordchanged"
	EventUserPolicyUpdated   = "user.policyupdated"

	// Scheduled task events
	EventScheduledTaskCompleted = "scheduledtask.completed"
	EventScheduledTaskFailed    = "scheduledtask.failed"

	// External API event
	EventExternalNotification = "external.notification"

	// Wire-only events
	WireEventItemRate         = "item.rate"
	WireEventNotificationTest = "system.notificationtest"
)

// EventMeta describes a single selectable webhook event.
type EventMeta struct {
	Key       string `json:"key"`
	WireEvent string `json:"wire_event"`
	Label     string `json:"label"`
}

// EventCategory groups events in the admin UI tree.
type EventCategory struct {
	Key            string      `json:"key"`
	Label          string      `json:"label"`
	HasGroupOption bool        `json:"has_group_option,omitempty"`
	Events         []EventMeta `json:"events"`
}

// Catalog returns the supported Emby-compatible webhook event tree for emby-lite.
func Catalog() []EventCategory {
	return []EventCategory{
		{
			Key:   "server",
			Label: "服务器",
			Events: []EventMeta{
				{Key: EventServerStartup, WireEvent: EventServerStartup, Label: "服务器启动"},
				{Key: EventBackupCompleted, WireEvent: EventBackupCompleted, Label: "备份已完成"},
				{Key: EventBackupFailed, WireEvent: EventBackupFailed, Label: "备份失败"},
			},
		},
		{
			Key:            "library",
			Label:          "媒体库",
			HasGroupOption: true,
			Events: []EventMeta{
				{Key: EventLibraryNew, WireEvent: EventLibraryNew, Label: "已添加新媒体"},
				{Key: EventLibraryDeleted, WireEvent: EventLibraryDeleted, Label: "媒体已移除"},
				{Key: EventFavoritesUpdate, WireEvent: EventFavoritesUpdate, Label: "收藏剧集更新"},
				{Key: EventDeepDelete, WireEvent: EventDeepDelete, Label: "深度删除完成"},
				{Key: EventIntroSkipUpdate, WireEvent: EventIntroSkipUpdate, Label: "片头片尾打标更新"},
			},
		},
		{
			Key:   "playback",
			Label: "播放",
			Events: []EventMeta{
				{Key: EventPlaybackStart, WireEvent: EventPlaybackStart, Label: "开始"},
				{Key: EventPlaybackPause, WireEvent: EventPlaybackPause, Label: "暂停"},
				{Key: EventPlaybackUnpause, WireEvent: EventPlaybackUnpause, Label: "取消暂停"},
				{Key: EventPlaybackStop, WireEvent: EventPlaybackStop, Label: "停止"},
			},
		},
		{
			Key:   "user",
			Label: "用户",
			Events: []EventMeta{
				{Key: EventFavoriteAdd, WireEvent: WireEventItemRate, Label: "添加到“收藏”"},
				{Key: EventFavoriteRemove, WireEvent: WireEventItemRate, Label: "移出“收藏”"},
				{Key: EventMarkPlayed, WireEvent: EventMarkPlayed, Label: "标记为已播放"},
				{Key: EventMarkUnplayed, WireEvent: EventMarkUnplayed, Label: "标记为未播放"},
				{Key: EventUserAuthenticated, WireEvent: EventUserAuthenticated, Label: "已验证用户身份"},
				{Key: EventUserAuthFailed, WireEvent: EventUserAuthFailed, Label: "验证用户身份失败"},
				{Key: EventUserLockedOut, WireEvent: EventUserLockedOut, Label: "用户已被锁定"},
				{Key: EventUserCreated, WireEvent: EventUserCreated, Label: "用户已创建"},
				{Key: EventUserDeleted, WireEvent: EventUserDeleted, Label: "用户已删除"},
				{Key: EventUserPasswordChanged, WireEvent: EventUserPasswordChanged, Label: "密码已更改"},
				{Key: EventUserPolicyUpdated, WireEvent: EventUserPolicyUpdated, Label: "用户政策已更新"},
			},
		},
		{
			Key:   "scheduledtask",
			Label: "计划任务",
			Events: []EventMeta{
				{Key: EventScheduledTaskCompleted, WireEvent: EventScheduledTaskCompleted, Label: "已完成计划任务"},
				{Key: EventScheduledTaskFailed, WireEvent: EventScheduledTaskFailed, Label: "计划任务失败"},
			},
		},
		{
			Key:   "external",
			Label: "外部",
			Events: []EventMeta{
				{Key: EventExternalNotification, WireEvent: EventExternalNotification, Label: "通过 Emby Server API 的外部通知"},
			},
		},
	}
}

var validEventKeys = func() map[string]bool {
	m := make(map[string]bool)
	for _, cat := range Catalog() {
		for _, ev := range cat.Events {
			m[ev.Key] = true
		}
	}
	return m
}()

// NormalizeContentType returns a canonical webhook Content-Type.
func NormalizeContentType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ContentTypeJSON:
		return ContentTypeJSON
	default:
		return ContentTypeMultipart
	}
}

// SanitizeEvents filters unknown event keys and deduplicates preserving order.
func SanitizeEvents(events []string) []string {
	out := make([]string, 0, len(events))
	seen := make(map[string]bool, len(events))
	for _, ev := range events {
		ev = strings.TrimSpace(ev)
		if !validEventKeys[ev] || seen[ev] {
			continue
		}
		seen[ev] = true
		out = append(out, ev)
	}
	return out
}

// SanitizeIDs trims and deduplicates an ID slice.
func SanitizeIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// WebhookDTO is the JSON representation returned/accepted by Admin APIs.
type WebhookDTO struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	URL           string    `json:"url"`
	ContentType   string    `json:"content_type"`
	Enabled       bool      `json:"enabled"`
	Events        []string  `json:"events"`
	GroupBySeries bool      `json:"group_by_series"`
	UserIDs       []string  `json:"user_ids"`
	LibraryIDs    []string  `json:"library_ids"`
	DeviceIDs     []string  `json:"device_ids"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func ModelToDTO(row model.NotificationWebhook) WebhookDTO {
	var events, users, libs, devices []string
	_ = json.Unmarshal([]byte(row.EventsJSON), &events)
	_ = json.Unmarshal([]byte(row.UserIDsJSON), &users)
	_ = json.Unmarshal([]byte(row.LibraryIDsJSON), &libs)
	_ = json.Unmarshal([]byte(row.DeviceIDsJSON), &devices)
	if events == nil {
		events = []string{}
	}
	if users == nil {
		users = []string{}
	}
	if libs == nil {
		libs = []string{}
	}
	if devices == nil {
		devices = []string{}
	}
	return WebhookDTO{
		ID:            row.ID,
		Name:          row.Name,
		URL:           row.URL,
		ContentType:   NormalizeContentType(row.ContentType),
		Enabled:       row.Enabled,
		Events:        events,
		GroupBySeries: row.GroupBySeries,
		UserIDs:       users,
		LibraryIDs:    libs,
		DeviceIDs:     devices,
		CreatedAt:     row.CreatedAt,
		UpdatedAt:     row.UpdatedAt,
	}
}

// --- Emby 4.8+ Webhook Payload Structures ---

type Payload struct {
	Title        string        `json:"Title"`
	Description  string        `json:"Description,omitempty"`
	Date         string        `json:"Date"`
	Event        string        `json:"Event"`
	Severity     string        `json:"Severity,omitempty"`
	User         *UserInfo     `json:"User,omitempty"`
	Item         *ItemInfo     `json:"Item,omitempty"`
	Server       ServerInfo    `json:"Server"`
	Session      *SessionInfo  `json:"Session,omitempty"`
	PlaybackInfo *PlaybackInfo `json:"PlaybackInfo,omitempty"`
}

type ServerInfo struct {
	Name    string `json:"Name"`
	Id      string `json:"Id"`
	Version string `json:"Version"`
}

type UserInfo struct {
	Name     string `json:"Name"`
	Id       string `json:"Id"`
	ServerId string `json:"ServerId"`
}

type ItemInfo struct {
	Name              string            `json:"Name"`
	OriginalTitle     string            `json:"OriginalTitle,omitempty"`
	SortName          string            `json:"SortName,omitempty"`
	ServerId          string            `json:"ServerId"`
	Id                string            `json:"Id"`
	ParentId          string            `json:"ParentId,omitempty"`
	DateCreated       string            `json:"DateCreated,omitempty"`
	Container         string            `json:"Container,omitempty"`
	PremiereDate      string            `json:"PremiereDate,omitempty"`
	Overview          string            `json:"Overview,omitempty"`
	ProductionYear    int               `json:"ProductionYear,omitempty"`
	CommunityRating   float64           `json:"CommunityRating,omitempty"`
	OfficialRating    string            `json:"OfficialRating,omitempty"`
	Genres            []string          `json:"Genres,omitempty"`
	IndexNumber       int               `json:"IndexNumber,omitempty"`
	ParentIndexNumber int               `json:"ParentIndexNumber,omitempty"`
	ProviderIds       map[string]string `json:"ProviderIds,omitempty"`
	IsFolder          bool              `json:"IsFolder"`
	Type              string            `json:"Type"`
	SeriesName        string            `json:"SeriesName,omitempty"`
	SeriesId          string            `json:"SeriesId,omitempty"`
	SeasonId          string            `json:"SeasonId,omitempty"`
	SeasonName        string            `json:"SeasonName,omitempty"`
	Path              string            `json:"Path,omitempty"`
	FileName          string            `json:"FileName,omitempty"`
	RunTimeTicks      int64             `json:"RunTimeTicks,omitempty"`
	MediaType         string            `json:"MediaType,omitempty"`
	UserData          *UserDataInfo     `json:"UserData,omitempty"`
}

type UserDataInfo struct {
	PlaybackPositionTicks int64 `json:"PlaybackPositionTicks"`
	PlayCount             int   `json:"PlayCount"`
	IsFavorite            bool  `json:"IsFavorite"`
	Played                bool  `json:"Played"`
}

type SessionInfo struct {
	RemoteEndPoint     string `json:"RemoteEndPoint,omitempty"`
	Client             string `json:"Client,omitempty"`
	DeviceName         string `json:"DeviceName,omitempty"`
	DeviceId           string `json:"DeviceId,omitempty"`
	ApplicationVersion string `json:"ApplicationVersion,omitempty"`
	UserId             string `json:"UserId,omitempty"`
	UserName           string `json:"UserName,omitempty"`
}

type PlaybackInfo struct {
	PlayedToCompletion bool             `json:"PlayedToCompletion"`
	PositionTicks      int64            `json:"PositionTicks"`
	PlaySessionId      string           `json:"PlaySessionId,omitempty"`
	MediaSource        *MediaSourceInfo `json:"MediaSource,omitempty"`
}

type MediaSourceInfo struct {
	Id           string `json:"Id"`
	Name         string `json:"Name,omitempty"`
	Path         string `json:"Path,omitempty"`
	Container    string `json:"Container,omitempty"`
	RunTimeTicks int64  `json:"RunTimeTicks,omitempty"`
}

// SessionInput carries client/session metadata for webhook events.
type SessionInput struct {
	RemoteAddr string
	Client     string
	DeviceName string
	DeviceID   string
	Version    string
}

// PlaybackInput carries playback position and session details.
type PlaybackInput struct {
	PlaySessionID      string
	MediaSourceID      string
	PositionTicks      int64
	PlayedToCompletion bool
}

// DeletedItemSnapshot captures metadata of an item right before soft deletion.
type DeletedItemSnapshot struct {
	Item      model.Item
	Path      string
	Container string
}

// TestResult describes the synchronous test webhook delivery result.
type TestResult struct {
	Success      bool    `json:"success"`
	StatusCode   int     `json:"status_code"`
	Status       string  `json:"status"`
	LatencyMs    int64   `json:"latency_ms"`
	ResponseBody string  `json:"response_body,omitempty"`
	Error        string  `json:"error,omitempty"`
	Payload      Payload `json:"payload"`
}

// SampleItem is returned for the UI "查看示例 Webhook 负载" modal.
type SampleItem struct {
	Key     string  `json:"key"`
	Label   string  `json:"label"`
	Payload Payload `json:"payload"`
}
