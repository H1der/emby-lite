package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	imgpipe "emby-lite/internal/image"
	"emby-lite/internal/model"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// --- Permission Groups CRUD ---

type permissionGroupPayload struct {
	Name                 string   `json:"name" binding:"required"`
	Description          string   `json:"description"`
	AllowPlayback        bool     `json:"allow_playback"`
	AllowDownload        bool     `json:"allow_download"`
	MaxDevices           int      `json:"max_devices"`
	MaxConcurrentStreams int      `json:"max_concurrent_streams"`
	CanViewHidden        bool     `json:"can_view_hidden"`
	LibraryIDs           []string `json:"library_ids"`
}

func (a *AdminHandler) ListPermissionGroupsFull(c *gin.Context) {
	var groups []model.PermissionGroup
	_ = a.db.Gorm.Order("created_at ASC").Find(&groups).Error
	out := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		var libIDs []string
		_ = a.db.Gorm.Model(&model.GroupLibrary{}).Where("group_id = ?", g.ID).Pluck("library_id", &libIDs).Error
		out = append(out, map[string]any{
			"id":                     g.ID,
			"name":                   g.Name,
			"description":            g.Description,
			"allow_playback":         g.AllowPlayback,
			"allow_download":         g.AllowDownload,
			"max_devices":            g.MaxDevices,
			"max_concurrent_streams": g.MaxConcurrentStreams,
			"can_view_hidden":        g.CanViewHidden,
			"library_ids":            libIDs,
			"created_at":             g.CreatedAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": out})
}

func (a *AdminHandler) CreatePermissionGroup(c *gin.Context) {
	var body permissionGroupPayload
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	g := model.PermissionGroup{
		ID:                   "group-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12],
		Name:                 strings.TrimSpace(body.Name),
		Description:          strings.TrimSpace(body.Description),
		AllowPlayback:        body.AllowPlayback,
		AllowDownload:        body.AllowDownload,
		MaxDevices:           body.MaxDevices,
		MaxConcurrentStreams: body.MaxConcurrentStreams,
		CanViewHidden:        body.CanViewHidden,
	}
	if err := a.db.Gorm.Create(&g).Error; err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	for _, lid := range body.LibraryIDs {
		_ = a.db.Gorm.Create(&model.GroupLibrary{GroupID: g.ID, LibraryID: lid}).Error
	}
	c.JSON(http.StatusCreated, g)
}

func (a *AdminHandler) UpdatePermissionGroup(c *gin.Context) {
	id := c.Param("id")
	var g model.PermissionGroup
	if err := a.db.Gorm.Where("id = ?", id).First(&g).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "permission group not found"})
		return
	}
	var body permissionGroupPayload
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	g.Name = strings.TrimSpace(body.Name)
	g.Description = strings.TrimSpace(body.Description)
	g.AllowPlayback = body.AllowPlayback
	g.AllowDownload = body.AllowDownload
	g.MaxDevices = body.MaxDevices
	g.MaxConcurrentStreams = body.MaxConcurrentStreams
	g.CanViewHidden = body.CanViewHidden
	if err := a.db.Gorm.Save(&g).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	_ = a.db.Gorm.Where("group_id = ?", g.ID).Delete(&model.GroupLibrary{}).Error
	for _, lid := range body.LibraryIDs {
		_ = a.db.Gorm.Create(&model.GroupLibrary{GroupID: g.ID, LibraryID: lid}).Error
	}
	_ = a.cache.DeletePrefix(c.Request.Context(), "tok:")
	c.JSON(http.StatusOK, g)
}

func (a *AdminHandler) DeletePermissionGroup(c *gin.Context) {
	id := c.Param("id")
	_ = a.db.Gorm.Model(&model.User{}).Where("permission_group_id = ?", id).Update("permission_group_id", "").Error
	_ = a.db.Gorm.Where("group_id = ?", id).Delete(&model.GroupLibrary{}).Error
	_ = a.db.Gorm.Where("id = ?", id).Delete(&model.PermissionGroup{}).Error
	_ = a.cache.DeletePrefix(c.Request.Context(), "tok:")
	c.Status(http.StatusNoContent)
}

// --- User Devices & Active Playback Leases ---

func (a *AdminHandler) ListDevices(c *gin.Context) {
	type deviceRow struct {
		model.UserDevice
		Username string `json:"username"`
	}
	var rows []deviceRow
	_ = a.db.Gorm.Table("user_devices").
		Select("user_devices.*, users.username").
		Joins("LEFT JOIN users ON users.id = user_devices.user_id").
		Order("user_devices.last_seen_at DESC").
		Limit(200).
		Scan(&rows).Error
	c.JSON(http.StatusOK, gin.H{"items": rows})
}

func (a *AdminHandler) ToggleBlockDevice(c *gin.Context) {
	userID := c.Param("userId")
	deviceID := c.Param("deviceId")
	var body struct {
		Blocked bool `json:"blocked"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	_ = a.db.Gorm.Model(&model.UserDevice{}).
		Where("user_id = ? AND device_id = ?", userID, deviceID).
		Update("blocked", body.Blocked).Error
	if body.Blocked {
		_ = a.db.Gorm.Where("user_id = ? AND device_id = ?", userID, deviceID).Delete(&model.Token{}).Error
		_ = a.db.Gorm.Where("user_id = ? AND device_id = ?", userID, deviceID).Delete(&model.PlaybackLease{}).Error
		a.auth.InvalidateUserCache(c.Request.Context(), userID)
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "blocked": body.Blocked})
}

func (a *AdminHandler) DeleteDevice(c *gin.Context) {
	userID := c.Param("userId")
	deviceID := c.Param("deviceId")
	_ = a.db.Gorm.Where("user_id = ? AND device_id = ?", userID, deviceID).Delete(&model.Token{}).Error
	_ = a.db.Gorm.Where("user_id = ? AND device_id = ?", userID, deviceID).Delete(&model.PlaybackLease{}).Error
	_ = a.db.Gorm.Where("user_id = ? AND device_id = ?", userID, deviceID).Delete(&model.UserDevice{}).Error
	a.auth.InvalidateUserCache(c.Request.Context(), userID)
	c.Status(http.StatusNoContent)
}

func (a *AdminHandler) ListActiveSessions(c *gin.Context) {
	type leaseRow struct {
		model.PlaybackLease
		Username string `json:"username"`
		ItemName string `json:"item_name"`
	}
	var rows []leaseRow
	_ = a.db.Gorm.Table("playback_leases").
		Select("playback_leases.*, users.username, items.name AS item_name").
		Joins("LEFT JOIN users ON users.id = playback_leases.user_id").
		Joins("LEFT JOIN items ON items.id = playback_leases.item_id").
		Where("playback_leases.expires_at >= ?", time.Now().UTC()).
		Order("playback_leases.updated_at DESC").
		Scan(&rows).Error
	c.JSON(http.StatusOK, gin.H{"items": rows})
}

func (a *AdminHandler) TerminateSession(c *gin.Context) {
	sid := c.Param("sessionId")
	_ = a.db.Gorm.Where("play_session_id = ?", sid).Delete(&model.PlaybackLease{}).Error
	c.Status(http.StatusNoContent)
}

// --- Virtual / Composite Libraries ---

type VirtualLibraryRule struct {
	LibraryIDs []string `json:"library_ids,omitempty"`
	ItemTypes  []string `json:"item_types,omitempty"` // Movie | Series
	Genres     []string `json:"genres,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	MinRating  float64  `json:"min_rating,omitempty"`
	MinYear    int      `json:"min_year,omitempty"`
	MaxYear    int      `json:"max_year,omitempty"`
	SortBy     string   `json:"sort_by,omitempty"`
}

type virtualLibraryPayload struct {
	Name      string             `json:"name" binding:"required"`
	Rule      VirtualLibraryRule `json:"rule"`
	SortOrder int                `json:"sort_order"`
	Enabled   bool               `json:"enabled"`
}

func (a *AdminHandler) ListVirtualLibraries(c *gin.Context) {
	var vlibs []model.VirtualLibrary
	_ = a.db.Gorm.Order("sort_order ASC, name ASC").Find(&vlibs).Error
	out := make([]map[string]any, 0, len(vlibs))
	for _, vl := range vlibs {
		var rule VirtualLibraryRule
		_ = json.Unmarshal([]byte(vl.RuleJSON), &rule)
		out = append(out, map[string]any{
			"id":             vl.ID,
			"name":           vl.Name,
			"rule":           rule,
			"sort_order":     vl.SortOrder,
			"enabled":        vl.Enabled,
			"cover_revision": vl.CoverRevision,
			"created_at":     vl.CreatedAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": out})
}

func (a *AdminHandler) CreateVirtualLibrary(c *gin.Context) {
	var body virtualLibraryPayload
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ruleBytes, _ := json.Marshal(body.Rule)
	vl := model.VirtualLibrary{
		ID:        "vlib-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		Name:      strings.TrimSpace(body.Name),
		RuleJSON:  string(ruleBytes),
		SortOrder: body.SortOrder,
		Enabled:   body.Enabled,
	}
	if err := a.db.Gorm.Create(&vl).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.db.BumpLibraryRevision()
	c.JSON(http.StatusCreated, gin.H{"id": vl.ID, "name": vl.Name})
}

func (a *AdminHandler) UpdateVirtualLibrary(c *gin.Context) {
	id := c.Param("id")
	var vl model.VirtualLibrary
	if err := a.db.Gorm.Where("id = ?", id).First(&vl).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "virtual library not found"})
		return
	}
	var body virtualLibraryPayload
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ruleBytes, _ := json.Marshal(body.Rule)
	vl.Name = strings.TrimSpace(body.Name)
	vl.RuleJSON = string(ruleBytes)
	vl.SortOrder = body.SortOrder
	vl.Enabled = body.Enabled
	if err := a.db.Gorm.Save(&vl).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	a.db.BumpLibraryRevision()
	c.JSON(http.StatusOK, gin.H{"id": vl.ID, "name": vl.Name})
}

func (a *AdminHandler) DeleteVirtualLibrary(c *gin.Context) {
	id := c.Param("id")
	_ = a.db.Gorm.Where("library_id = ?", id).Delete(&model.LibraryCover{}).Error
	_ = a.db.Gorm.Where("id = ?", id).Delete(&model.VirtualLibrary{}).Error
	a.db.BumpLibraryRevision()
	c.Status(http.StatusNoContent)
}

// --- Library & Virtual Library Covers (Auto Collage & Custom Upload) ---

func (a *AdminHandler) GenerateLibraryCover(c *gin.Context) {
	libID := c.Param("id")
	var posterPaths []string

	// Collect up to 4 local Primary posters from physical or virtual library items.
	if strings.HasPrefix(libID, "vlib-") {
		var vl model.VirtualLibrary
		if err := a.db.Gorm.Where("id = ?", libID).First(&vl).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "virtual library not found"})
			return
		}
		var rule VirtualLibraryRule
		_ = json.Unmarshal([]byte(vl.RuleJSON), &rule)
		q := a.db.Gorm.Table("item_images").
			Select("item_images.source_ref").
			Joins("JOIN items ON items.id = item_images.item_id").
			Where("items.soft_deleted_at IS NULL AND item_images.kind = ? AND item_images.source_type IN ?", "Primary", []string{"local", "extracted", "upload"})
		if len(rule.LibraryIDs) > 0 {
			q = q.Where("items.library_id IN ?", rule.LibraryIDs)
		}
		if len(rule.ItemTypes) > 0 {
			q = q.Where("items.type IN ?", rule.ItemTypes)
		}
		if len(rule.Genres) > 0 {
			q = q.Where("items.id IN (SELECT item_id FROM item_genres WHERE genre IN ?)", rule.Genres)
		}
		_ = q.Order("items.community_rating DESC, items.added_at DESC").Limit(4).Pluck("source_ref", &posterPaths).Error
	} else {
		var lib model.Library
		if err := a.db.Gorm.Where("id = ?", libID).First(&lib).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "library not found"})
			return
		}
		_ = a.db.Gorm.Table("item_images").
			Select("item_images.source_ref").
			Joins("JOIN items ON items.id = item_images.item_id").
			Where("items.library_id = ? AND items.soft_deleted_at IS NULL AND item_images.kind = ? AND item_images.source_type IN ?", libID, "Primary", []string{"local", "extracted", "upload"}).
			Order("items.added_at DESC").
			Limit(4).
			Pluck("source_ref", &posterPaths).Error
	}

	jpegBytes, err := imgpipe.GenerateLibraryCollage(posterPaths)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rev := saveCoverBytes(a, libID, "collage", "image/jpeg", jpegBytes)
	c.JSON(http.StatusOK, gin.H{"ok": true, "library_id": libID, "revision": rev, "poster_count": len(posterPaths)})
}

func (a *AdminHandler) UploadLibraryCover(c *gin.Context) {
	libID := c.Param("id")
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "missing file upload field"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 10<<20))
	if err != nil || len(data) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "empty or unreadable image"})
		return
	}
	mime := http.DetectContentType(data)
	if !strings.HasPrefix(mime, "image/") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "uploaded file must be an image (" + header.Filename + ")"})
		return
	}
	rev := saveCoverBytes(a, libID, "custom", mime, data)
	c.JSON(http.StatusOK, gin.H{"ok": true, "library_id": libID, "revision": rev})
}

func (a *AdminHandler) DeleteLibraryCover(c *gin.Context) {
	libID := c.Param("id")
	_ = a.db.Gorm.Where("library_id = ?", libID).Delete(&model.LibraryCover{}).Error
	if strings.HasPrefix(libID, "vlib-") {
		_ = a.db.Gorm.Model(&model.VirtualLibrary{}).Where("id = ?", libID).Update("cover_revision", "").Error
	} else {
		_ = a.db.Gorm.Model(&model.Library{}).Where("id = ?", libID).Update("cover_revision", "").Error
	}
	a.db.BumpLibraryRevision()
	c.Status(http.StatusNoContent)
}

func saveCoverBytes(a *AdminHandler, libID, kind, mime string, data []byte) string {
	sum := sha256.Sum256(data)
	rev := hex.EncodeToString(sum[:8])
	_ = a.db.Gorm.Save(&model.LibraryCover{
		LibraryID:  libID,
		Kind:       kind,
		Mime:       mime,
		Data:       data,
		Revision:   rev,
		SourceHash: rev,
		UpdatedAt:  time.Now().UTC(),
	}).Error
	if strings.HasPrefix(libID, "vlib-") {
		_ = a.db.Gorm.Model(&model.VirtualLibrary{}).Where("id = ?", libID).Update("cover_revision", rev).Error
	} else {
		_ = a.db.Gorm.Model(&model.Library{}).Where("id = ?", libID).Update("cover_revision", rev).Error
	}
	a.db.BumpLibraryRevision()
	return rev
}

// --- Intro & Credits Skip Markers ---

type introMarkerPayload struct {
	SeriesID          string  `json:"series_id"`
	SeasonNum         int     `json:"season_num"`
	ItemID            string  `json:"item_id"`
	IntroStartSecs    float64 `json:"intro_start_secs"`
	IntroEndSecs      float64 `json:"intro_end_secs"`
	CreditsStartSecs  float64 `json:"credits_start_secs"`
}

// introMarkerRow is the enriched admin view of an IntroMarker: raw IDs are kept
// for the UI, but every row also carries the human-readable series/episode
// identity so an operator never has to decode a bare item ID.
type introMarkerRow struct {
	ID                string    `json:"id"`
	Scope             string    `json:"scope"` // season | episode | movie
	Title             string    `json:"title"`
	SeriesID          string    `json:"series_id"`
	SeriesName        string    `json:"series_name"`
	SeasonNum         int       `json:"season_num"`
	EpisodeNum        int       `json:"episode_num"`
	EpisodeName       string    `json:"episode_name"`
	ItemID            string    `json:"item_id"`
	ItemType          string    `json:"item_type"`
	LibraryID         string    `json:"library_id"`
	LibraryName       string    `json:"library_name"`
	IntroStartTicks   int64     `json:"intro_start_ticks"`
	IntroEndTicks     int64     `json:"intro_end_ticks"`
	CreditsStartTicks int64     `json:"credits_start_ticks"`
	Source            string    `json:"source"`
	Confidence        float64   `json:"confidence"`
	HasIntro          bool      `json:"has_intro"`
	HasCredits        bool      `json:"has_credits"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// escapeIntroLike neutralises LIKE wildcards so a user search for "100%" or "_"
// matches literally instead of scanning everything.
func escapeIntroLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// ListIntroMarkers lists intro/credits markers with real series/episode names
// plus server-side search, scope/source/library filters and pagination.
//
// Query params: q, scope(all|season|episode|movie), source, library_id,
// series_id, item_id, offset, limit.
func (a *AdminHandler) ListIntroMarkers(c *gin.Context) {
	db := a.db.Read()

	// A fresh query per call: Count() and Find() must not share one GORM
	// statement, or the count SELECT leaks into the row query.
	baseQuery := func() *gorm.DB {
		q := db.Model(&model.IntroMarker{})

		if sid := strings.TrimSpace(c.Query("series_id")); sid != "" {
			q = q.Where("intro_markers.series_id = ?", sid)
		}
		if iid := strings.TrimSpace(c.Query("item_id")); iid != "" {
			q = q.Where("intro_markers.item_id = ?", iid)
		}
		if src := strings.TrimSpace(c.Query("source")); src != "" && src != "all" {
			q = q.Where("intro_markers.source = ?", src)
		}

		// Scope: a "season" marker has no item_id; item-level markers are split
		// into episodes and movies by looking at the referenced item type.
		switch strings.TrimSpace(c.Query("scope")) {
		case "season":
			q = q.Where("intro_markers.item_id = ''")
		case "episode":
			q = q.Where("intro_markers.item_id <> '' AND intro_markers.item_id IN (SELECT id FROM items WHERE type = 'Episode')")
		case "movie":
			q = q.Where("intro_markers.item_id <> '' AND intro_markers.item_id IN (SELECT id FROM items WHERE type = 'Movie')")
		}

		if libID := strings.TrimSpace(c.Query("library_id")); libID != "" && libID != "all" {
			q = q.Where(
				"((intro_markers.item_id <> '' AND intro_markers.item_id IN (SELECT id FROM items WHERE library_id = ? AND soft_deleted_at IS NULL))"+
					" OR (intro_markers.item_id = '' AND intro_markers.series_id IN (SELECT id FROM items WHERE type = 'Series' AND library_id = ? AND soft_deleted_at IS NULL)))",
				libID, libID,
			)
		}

		// Free-text search across series name, episode/movie name, and raw IDs.
		// A season-scope rule matches when either its series or any episode of that
		// series matches; an item-scope rule matches on its own name or its series name.
		if term := strings.TrimSpace(c.Query("q")); term != "" {
			like := "%" + escapeIntroLike(strings.ToLower(term)) + "%"
			rawLike := "%" + escapeIntroLike(term) + "%"
			q = q.Where(
				"("+
					"(intro_markers.item_id = '' AND ("+
					"intro_markers.series_id IN (SELECT id FROM items WHERE type = 'Series' AND soft_deleted_at IS NULL AND (LOWER(name) LIKE ? ESCAPE '\\' OR LOWER(original_name) LIKE ? ESCAPE '\\'))"+
					" OR intro_markers.series_id IN (SELECT series_id FROM items WHERE type = 'Episode' AND soft_deleted_at IS NULL AND series_id <> '' AND (LOWER(name) LIKE ? ESCAPE '\\' OR LOWER(original_name) LIKE ? ESCAPE '\\'))"+
					"))"+
					" OR (intro_markers.item_id <> '' AND intro_markers.item_id IN ("+
					"SELECT id FROM items WHERE type IN ('Episode','Movie') AND soft_deleted_at IS NULL AND ("+
					"LOWER(name) LIKE ? ESCAPE '\\' OR LOWER(original_name) LIKE ? ESCAPE '\\'"+
					" OR series_id IN (SELECT id FROM items WHERE type = 'Series' AND soft_deleted_at IS NULL AND (LOWER(name) LIKE ? ESCAPE '\\' OR LOWER(original_name) LIKE ? ESCAPE '\\'))"+
					")))"+
					" OR intro_markers.id LIKE ? ESCAPE '\\' OR intro_markers.item_id LIKE ? ESCAPE '\\' OR intro_markers.series_id LIKE ? ESCAPE '\\'"+
					")",
				like, like, like, like, // season scope: series name, episode name
				like, like, like, like, // item scope: own name, series name
				rawLike, rawLike, rawLike,
			)
		}
		return q
	}

	var total int64
	if err := baseQuery().Count(&total).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	limit := 50
	if v, err := strconv.Atoi(c.Query("limit")); err == nil && v > 0 {
		limit = v
	}
	if limit > 200 {
		limit = 200
	}
	offset := 0
	if v, err := strconv.Atoi(c.Query("offset")); err == nil && v > 0 {
		offset = v
	}

	var markers []model.IntroMarker
	if err := baseQuery().Order("intro_markers.updated_at DESC").Limit(limit).Offset(offset).Find(&markers).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	rows := a.enrichIntroMarkers(db, markers)
	c.JSON(http.StatusOK, gin.H{
		"items":    rows,
		"total":    total,
		"offset":   offset,
		"limit":    limit,
		"has_more": int64(offset+len(rows)) < total,
	})
}

// enrichIntroMarkers resolves the names behind marker IDs in three batched
// queries (items, series, libraries) instead of one lookup per row.
func (a *AdminHandler) enrichIntroMarkers(db *gorm.DB, markers []model.IntroMarker) []introMarkerRow {
	rows := make([]introMarkerRow, 0, len(markers))
	if len(markers) == 0 {
		return rows
	}

	itemIDs := make([]string, 0, len(markers))
	seriesIDs := make([]string, 0, len(markers))
	for _, m := range markers {
		if m.ItemID != "" {
			itemIDs = append(itemIDs, m.ItemID)
		}
		if m.SeriesID != "" {
			seriesIDs = append(seriesIDs, m.SeriesID)
		}
	}

	itemByID := map[string]model.Item{}
	if len(itemIDs) > 0 {
		var items []model.Item
		if err := db.Where("id IN ?", itemIDs).Find(&items).Error; err == nil {
			for _, it := range items {
				itemByID[it.ID] = it
				// Episode rows may not have series_id stored; recover it from the item.
				if it.SeriesID != "" {
					seriesIDs = append(seriesIDs, it.SeriesID)
				}
			}
		}
	}

	seriesByID := map[string]model.Item{}
	if len(seriesIDs) > 0 {
		var series []model.Item
		if err := db.Where("id IN ?", seriesIDs).Find(&series).Error; err == nil {
			for _, s := range series {
				seriesByID[s.ID] = s
			}
		}
	}

	libraryByID := map[string]string{}
	var libs []model.Library
	if err := db.Find(&libs).Error; err == nil {
		for _, l := range libs {
			libraryByID[l.ID] = l.Name
		}
	}

	for _, m := range markers {
		row := introMarkerRow{
			ID:                m.ID,
			ItemID:            m.ItemID,
			SeriesID:          m.SeriesID,
			SeasonNum:         m.SeasonNum,
			IntroStartTicks:   m.IntroStartTicks,
			IntroEndTicks:     m.IntroEndTicks,
			CreditsStartTicks: m.CreditsStartTicks,
			Source:            m.Source,
			Confidence:        m.Confidence,
			UpdatedAt:         m.UpdatedAt,
		}
		row.HasIntro = m.IntroEndTicks > 0
		row.HasCredits = m.CreditsStartTicks > 0

		var item model.Item
		var hasItem bool
		if m.ItemID != "" {
			item, hasItem = itemByID[m.ItemID]
		}

		seriesID := m.SeriesID
		if seriesID == "" && hasItem {
			seriesID = item.SeriesID
		}
		row.SeriesID = seriesID

		var series model.Item
		var hasSeries bool
		if seriesID != "" {
			series, hasSeries = seriesByID[seriesID]
			if hasSeries {
				row.SeriesName = series.Name
			}
		}

		if hasItem {
			row.ItemType = item.Type
			row.LibraryID = item.LibraryID
			row.LibraryName = libraryByID[item.LibraryID]
			if row.SeasonNum == 0 && item.SeasonNum > 0 {
				row.SeasonNum = item.SeasonNum
			}
			switch item.Type {
			case "Movie":
				row.Scope = "movie"
				row.EpisodeName = item.Name
			default:
				row.Scope = "episode"
				row.EpisodeNum = item.EpisodeNum
				row.EpisodeName = item.Name
			}
		} else if m.ItemID == "" {
			row.Scope = "season"
			if hasSeries {
				row.ItemType = "Season"
				row.LibraryID = series.LibraryID
				row.LibraryName = libraryByID[series.LibraryID]
			}
		} else {
			// Marker points at an item that no longer exists (deleted/rescanned).
			row.Scope = "episode"
		}

		row.Title = introMarkerTitle(row)
		rows = append(rows, row)
	}
	return rows
}

// introMarkerTitle builds the label shown in the admin list, e.g.
// "斗罗大陆 · S01E05 觉醒" or "斗罗大陆 · 第 1 季（整季）".
func introMarkerTitle(row introMarkerRow) string {
	seriesName := row.SeriesName
	if row.Scope == "season" {
		name := seriesName
		if name == "" {
			name = row.SeriesID
		}
		return fmt.Sprintf("%s · 第 %d 季（整季）", name, row.SeasonNum)
	}
	if row.Scope == "movie" {
		if row.EpisodeName != "" {
			return row.EpisodeName
		}
		if seriesName != "" {
			return seriesName
		}
		return row.ItemID
	}
	code := fmt.Sprintf("S%02dE%02d", row.SeasonNum, row.EpisodeNum)
	if seriesName == "" {
		if row.EpisodeName != "" {
			return code + " " + row.EpisodeName
		}
		return code + " · " + row.ItemID
	}
	if row.EpisodeName != "" && row.EpisodeName != seriesName {
		return fmt.Sprintf("%s · %s %s", seriesName, code, row.EpisodeName)
	}
	return fmt.Sprintf("%s · %s", seriesName, code)
}

// introTargetRow is a searchable picker entry for the "add marker" dialog, so an
// operator can select a series/episode/movie by name instead of pasting an ID.
type introTargetRow struct {
	ID          string `json:"id"`
	Type        string `json:"type"` // Series | Season | Episode | Movie
	Name        string `json:"name"`
	SeriesID    string `json:"series_id"`
	SeriesName  string `json:"series_name"`
	SeasonNum   int    `json:"season_num"`
	EpisodeNum  int    `json:"episode_num"`
	Year        int    `json:"year"`
	LibraryID   string `json:"library_id"`
	LibraryName string `json:"library_name"`
	Label       string `json:"label"`
}

// SearchIntroMarkerTargets resolves a free-text query (or a raw ID) into
// selectable marker targets: series (season-scope rules), movies and episodes.
func (a *AdminHandler) SearchIntroMarkerTargets(c *gin.Context) {
	term := strings.TrimSpace(c.Query("q"))
	limit := 20
	if v, err := strconv.Atoi(c.Query("limit")); err == nil && v > 0 && v <= 50 {
		limit = v
	}
	if term == "" {
		c.JSON(http.StatusOK, gin.H{"items": []introTargetRow{}})
		return
	}

	db := a.db.Read()
	like := "%" + escapeIntroLike(strings.ToLower(term)) + "%"
	rawLike := "%" + escapeIntroLike(term) + "%"

	// Series and movies match on their own name; episodes match on their own name
	// or on the parent series name, so searching "斗罗大陆" lists its episodes too.
	var topLevel []model.Item
	if err := db.Where("soft_deleted_at IS NULL AND type IN ('Series','Movie')").
		Where("(LOWER(name) LIKE ? ESCAPE '\\' OR LOWER(original_name) LIKE ? ESCAPE '\\' OR id LIKE ? ESCAPE '\\')", like, like, rawLike).
		Order("CASE type WHEN 'Series' THEN 0 ELSE 1 END, sort_name ASC").
		Limit(limit).
		Find(&topLevel).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	var episodes []model.Item
	if err := db.Where("soft_deleted_at IS NULL AND type = 'Episode'").
		Where(
			"(LOWER(name) LIKE ? ESCAPE '\\' OR LOWER(original_name) LIKE ? ESCAPE '\\' OR id LIKE ? ESCAPE '\\'"+
				" OR series_id IN (SELECT id FROM items WHERE type = 'Series' AND soft_deleted_at IS NULL AND (LOWER(name) LIKE ? ESCAPE '\\' OR LOWER(original_name) LIKE ? ESCAPE '\\')))",
			like, like, rawLike, like, like,
		).
		Order("series_id ASC, season_num ASC, episode_num ASC").
		Limit(limit).
		Find(&episodes).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	seriesIDs := make([]string, 0, len(episodes)+len(topLevel))
	for _, it := range episodes {
		if it.SeriesID != "" {
			seriesIDs = append(seriesIDs, it.SeriesID)
		}
	}
	for _, it := range topLevel {
		if it.Type == "Series" {
			seriesIDs = append(seriesIDs, it.ID)
		}
	}
	seriesByID := map[string]model.Item{}
	if len(seriesIDs) > 0 {
		var series []model.Item
		if err := db.Where("id IN ?", seriesIDs).Find(&series).Error; err == nil {
			for _, s := range series {
				seriesByID[s.ID] = s
			}
		}
	}
	libraryByID := map[string]string{}
	var libs []model.Library
	if err := db.Find(&libs).Error; err == nil {
		for _, l := range libs {
			libraryByID[l.ID] = l.Name
		}
	}

	out := make([]introTargetRow, 0, limit)
	for _, it := range topLevel {
		if len(out) >= limit {
			break
		}
		row := introTargetRow{
			ID:          it.ID,
			Type:        it.Type,
			Name:        it.Name,
			SeriesID:    it.SeriesID,
			SeasonNum:   it.SeasonNum,
			EpisodeNum:  it.EpisodeNum,
			Year:        it.Year,
			LibraryID:   it.LibraryID,
			LibraryName: libraryByID[it.LibraryID],
		}
		if it.Type == "Series" {
			row.SeriesID = it.ID
			row.SeriesName = it.Name
			row.Label = fmt.Sprintf("%s（剧集）· 按季配置", it.Name)
		} else {
			row.Label = it.Name
			if it.Year > 0 {
				row.Label = fmt.Sprintf("%s (%d)", it.Name, it.Year)
			}
		}
		out = append(out, row)
	}
	for _, it := range episodes {
		if len(out) >= limit {
			break
		}
		row := introTargetRow{
			ID:          it.ID,
			Type:        it.Type,
			Name:        it.Name,
			SeriesID:    it.SeriesID,
			SeasonNum:   it.SeasonNum,
			EpisodeNum:  it.EpisodeNum,
			Year:        it.Year,
			LibraryID:   it.LibraryID,
			LibraryName: libraryByID[it.LibraryID],
		}
		if s, ok := seriesByID[it.SeriesID]; ok {
			row.SeriesName = s.Name
		}
		row.Label = fmt.Sprintf("%s · S%02dE%02d %s", row.SeriesName, it.SeasonNum, it.EpisodeNum, it.Name)
		out = append(out, row)
	}

	c.JSON(http.StatusOK, gin.H{"items": out})
}

// ListIntroMarkerSources exposes the marker sources actually present, so the
// admin filter offers only values that can match something.
func (a *AdminHandler) ListIntroMarkerSources(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"items": a.introMarkerSources()})
}

// ListIntroMarkerSeasons returns the seasons a series actually has, so the
// season-scope form can offer real season numbers instead of a bare spinner.
func (a *AdminHandler) ListIntroMarkerSeasons(c *gin.Context) {
	seriesID := strings.TrimSpace(c.Query("series_id"))
	if seriesID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "series_id is required"})
		return
	}

	type seasonRow struct {
		SeasonNum int `json:"season_num"`
		Episodes  int `json:"episodes"`
	}
	var rows []seasonRow
	err := a.db.Read().Model(&model.Item{}).
		Select("season_num, COUNT(*) AS episodes").
		Where("series_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL", seriesID).
		Group("season_num").
		Order("season_num ASC").
		Scan(&rows).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, map[string]any{
			"season_num": r.SeasonNum,
			"episodes":   r.Episodes,
			"label":      fmt.Sprintf("第 %d 季（%d 集）", r.SeasonNum, r.Episodes),
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": out})
}

// introMarkerSources returns the marker source values present in the database so
// the admin filter only offers values that can actually match something.
func (a *AdminHandler) introMarkerSources() []string {
	var sources []string
	_ = a.db.Read().Model(&model.IntroMarker{}).Distinct().Pluck("source", &sources).Error
	cleaned := make([]string, 0, len(sources))
	seen := map[string]bool{}
	for _, s := range sources {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		cleaned = append(cleaned, s)
	}
	sort.Strings(cleaned)
	return cleaned
}

func (a *AdminHandler) UpsertIntroMarker(c *gin.Context) {
	var body introMarkerPayload
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	body.ItemID = strings.TrimSpace(body.ItemID)
	body.SeriesID = strings.TrimSpace(body.SeriesID)
	if body.ItemID == "" && body.SeriesID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "item_id or series_id is required"})
		return
	}
	if body.IntroEndSecs > 0 && body.IntroEndSecs <= body.IntroStartSecs {
		c.JSON(http.StatusBadRequest, gin.H{"error": "intro_end_secs must be greater than intro_start_secs"})
		return
	}

	// Resolve and validate the target so a typo cannot create an orphan marker
	// that silently never applies to any episode.
	if body.ItemID != "" {
		var item model.Item
		if err := a.db.Gorm.Where("id = ? AND soft_deleted_at IS NULL", body.ItemID).First(&item).Error; err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "item not found: " + body.ItemID})
			return
		}
		switch item.Type {
		case "Episode", "Movie":
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "item must be an Episode or Movie"})
			return
		}
		// Backfill series/season so list rows and season propagation stay coherent.
		if body.SeriesID == "" {
			body.SeriesID = item.SeriesID
		}
		if body.SeasonNum == 0 {
			body.SeasonNum = item.SeasonNum
		}
	} else {
		var series model.Item
		if err := a.db.Gorm.Where("id = ? AND type = 'Series' AND soft_deleted_at IS NULL", body.SeriesID).First(&series).Error; err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "series not found: " + body.SeriesID})
			return
		}
	}

	var existing model.IntroMarker
	var err error
	if body.ItemID != "" {
		err = a.db.Gorm.Where("item_id = ?", body.ItemID).First(&existing).Error
	} else {
		err = a.db.Gorm.Where("series_id = ? AND season_num = ? AND item_id = ''", body.SeriesID, body.SeasonNum).First(&existing).Error
	}
	id := existing.ID
	if err != nil || id == "" {
		id = strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	m := model.IntroMarker{
		ID:                id,
		SeriesID:          body.SeriesID,
		SeasonNum:         body.SeasonNum,
		ItemID:            body.ItemID,
		IntroStartTicks:   int64(body.IntroStartSecs * 1e7),
		IntroEndTicks:     int64(body.IntroEndSecs * 1e7),
		CreditsStartTicks: int64(body.CreditsStartSecs * 1e7),
		Source:            "manual",
		Confidence:        1.0,
		UpdatedAt:         time.Now().UTC(),
	}
	if err := a.db.Gorm.Save(&m).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// Return the enriched row so the UI can render the new marker without a refetch guess.
	rows := a.enrichIntroMarkers(a.db.Gorm, []model.IntroMarker{m})
	c.JSON(http.StatusOK, rows[0])
}

func (a *AdminHandler) DeleteIntroMarker(c *gin.Context) {
	_ = a.db.Gorm.Where("id = ?", c.Param("id")).Delete(&model.IntroMarker{}).Error
	c.Status(http.StatusNoContent)
}

// GetItemIntroWeb returns resolved intro/credits marker (episode-specific > series+season fallback) for the Web player.
func (a *AdminHandler) GetItemIntroWeb(c *gin.Context) {
	p, err := a.auth.AuthenticateRequest(c.Request)
	if err != nil || p == nil || p.User == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	itemID := c.Param("itemId")
	var item model.Item
	if err := a.db.Gorm.Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
		return
	}
	if !a.auth.CanAccessLibrary(p, item.LibraryID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "item not found"})
		return
	}
	var marker model.IntroMarker
	err = a.db.Gorm.Where("item_id = ?", item.ID).First(&marker).Error
	if err != nil && item.SeriesID != "" {
		err = a.db.Gorm.Where("series_id = ? AND season_num = ? AND item_id = ''", item.SeriesID, item.SeasonNum).First(&marker).Error
	}
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"has_marker": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"has_marker":         true,
		"intro_start_secs":   float64(marker.IntroStartTicks) / 1e7,
		"intro_end_secs":     float64(marker.IntroEndTicks) / 1e7,
		"credits_start_secs": float64(marker.CreditsStartTicks) / 1e7,
		"source":             marker.Source,
	})
}
