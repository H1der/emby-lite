package emby

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"emby-lite/internal/model"
	"emby-lite/internal/playback"
	"emby-lite/internal/progress"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// --- Emby 4.10.2.0 Home Sections & Section Feeds ---

// GetHomeSections implements Emby 4.10 GET /Users/:userId/HomeSections.
func (h *Handler) GetHomeSections(c *gin.Context) {
	_, ok := h.resolveScopedPrincipal(c, getPrincipal(c), c.Param("userId"))
	if !ok {
		return
	}
	sections := []map[string]any{
		{
			"Id":               "smalllibrarytiles",
			"Name":             "My Media",
			"Type":             "smalllibrarytiles",
			"EnableInMainMenu": true,
			"EnableInUserMenu": true,
		},
		{
			"Id":               "resume",
			"Name":             "Continue Watching",
			"Type":             "resume",
			"EnableInMainMenu": true,
			"EnableInUserMenu": true,
		},
		{
			"Id":               "nextup",
			"Name":             "Next Up",
			"Type":             "nextup",
			"EnableInMainMenu": true,
			"EnableInUserMenu": true,
		},
		{
			"Id":               "latestmedia",
			"Name":             "Latest Media",
			"Type":             "latestmedia",
			"EnableInMainMenu": true,
			"EnableInUserMenu": true,
		},
	}
	c.JSON(http.StatusOK, sections)
}

// GetSectionItems implements Emby 4.10 GET /Users/:userId/Sections/:sectionName/Items.
func (h *Handler) GetSectionItems(c *gin.Context) {
	p, ok := h.resolveScopedPrincipal(c, getPrincipal(c), c.Param("userId"))
	if !ok {
		return
	}
	section := strings.ToLower(strings.TrimSpace(c.Param("sectionName")))
	switch section {
	case "nextup":
		h.GetNextUp(c)
	case "resume", "continuewatching", "resumeaudio":
		h.GetResume(c)
	case "myviews", "smalllibrarytiles", "librarytiles", "views":
		h.UserViews(c)
	case "latest", "latestmedia":
		visibleIDs, vErr := h.auth.VisibleLibraryIDs(p)
		if vErr != nil {
			jsonErr(c, http.StatusInternalServerError, vErr.Error())
			return
		}
		parentID := queryCI(c, "ParentId")
		limit := queryIntCI(c, "Limit", 20)
		if limit <= 0 || limit > 100 {
			limit = 20
		}
		startIndex := queryIntCI(c, "StartIndex", 0)
		if startIndex < 0 {
			startIndex = 0
		}
		all, lerr := h.buildLatestDTOsWithMaskE(c.Request, p, visibleIDs, parentID, limit+startIndex, splitCSV(queryCI(c, "IncludeItemTypes")), queryCI(c, "IsPlayed"), parseDTOFields(queryAllCI(c, "Fields")))
		if lerr != nil {
			jsonErr(c, http.StatusInternalServerError, lerr.Error())
			return
		}
		total := len(all)
		if startIndex >= len(all) {
			all = []map[string]any{}
		} else {
			end := startIndex + limit
			if end > len(all) {
				end = len(all)
			}
			all = all[startIndex:end]
		}
		c.JSON(http.StatusOK, gin.H{"Items": all, "TotalRecordCount": total, "StartIndex": startIndex})
	case "favorites":
		p, ok := h.resolveScopedPrincipal(c, getPrincipal(c), c.Param("userId"))
		if !ok {
			return
		}
		visibleIDs, vErr := h.auth.VisibleLibraryIDs(p)
		if vErr != nil {
			jsonErr(c, http.StatusInternalServerError, vErr.Error())
			return
		}
		if p == nil || p.User == nil || len(visibleIDs) == 0 {
			c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
			return
		}
		limit := queryIntCI(c, "Limit", 20)
		if limit <= 0 || limit > 100 {
			limit = 20
		}
		startIndex := queryIntCI(c, "StartIndex", 0)
		if startIndex < 0 {
			startIndex = 0
		}
		q := h.db.Read().Model(&model.Item{}).
			Where("items.soft_deleted_at IS NULL AND items.library_id IN ?", visibleIDs).
			Where("EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.is_favorite = ?)", p.User.ID, true)
		var total int64
		_ = q.Count(&total).Error
		var rows []model.Item
		_ = q.Order(sortNameExprFor(h.db.Dialect) + " ASC, items.id ASC").Offset(startIndex).Limit(limit).Find(&rows).Error
		out := h.itemsToDTOsWithMask(c.Request, p, rows, parseDTOFields(queryAllCI(c, "Fields")))
		c.JSON(http.StatusOK, gin.H{"Items": out, "TotalRecordCount": total, "StartIndex": startIndex})
	default:
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
	}
}

// --- MediaSegments, Search Hints, Studios, Images List, User Avatar ---

// GetMediaSegments implements GET /MediaSegments/:itemId (intro/outro/credits skip segments).
func (h *Handler) GetMediaSegments(c *gin.Context) {
	p := getPrincipal(c)
	item := h.getItemByID(c.Param("itemId"))
	if item == nil || !h.auth.CanAccessLibrary(p, item.LibraryID) {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}

	segments := []map[string]any{}
	var mk model.IntroMarker
	err := h.db.Read().Where("item_id = ?", item.ID).First(&mk).Error
	if err != nil && item.SeriesID != "" {
		err = h.db.Read().Where("series_id = ? AND season_num = ? AND item_id = ''", item.SeriesID, item.SeasonNum).First(&mk).Error
	}
	if err == nil {
		if mk.IntroEndTicks > mk.IntroStartTicks {
			segments = append(segments, map[string]any{
				"Id":         item.ID + "-intro",
				"ItemId":     item.ID,
				"Type":       "Intro",
				"StartTicks": mk.IntroStartTicks,
				"EndTicks":   mk.IntroEndTicks,
			})
		}
		if mk.CreditsStartTicks > 0 {
			endTicks := item.RuntimeTicks
			if endTicks < mk.CreditsStartTicks {
				endTicks = mk.CreditsStartTicks
			}
			segments = append(segments, map[string]any{
				"Id":         item.ID + "-outro",
				"ItemId":     item.ID,
				"Type":       "Outro",
				"StartTicks": mk.CreditsStartTicks,
				"EndTicks":   endTicks,
			})
		}
	} else {
		var chapters []model.ItemChapter
		_ = h.db.Read().Where("item_id = ?", item.ID).Order("index_num ASC").Find(&chapters).Error
		var introStart int64 = -1
		for _, ch := range chapters {
			switch ch.MarkerType {
			case 1:
				introStart = ch.StartTicks
			case 2:
				if introStart >= 0 && ch.StartTicks > introStart {
					segments = append(segments, map[string]any{
						"Id":         item.ID + "-intro",
						"ItemId":     item.ID,
						"Type":       "Intro",
						"StartTicks": introStart,
						"EndTicks":   ch.StartTicks,
					})
					introStart = -1
				}
			case 3:
				endTicks := item.RuntimeTicks
				if endTicks < ch.StartTicks {
					endTicks = ch.StartTicks
				}
				segments = append(segments, map[string]any{
					"Id":         item.ID + "-outro",
					"ItemId":     item.ID,
					"Type":       "Outro",
					"StartTicks": ch.StartTicks,
					"EndTicks":   endTicks,
				})
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"Items": segments, "TotalRecordCount": len(segments), "StartIndex": 0})
}

// SearchHints implements Emby GET /Search/Hints.
func (h *Handler) SearchHints(c *gin.Context) {
	p := getPrincipal(c)
	uidScope := c.Param("userId")
	if uidScope == "" {
		uidScope = queryCI(c, "UserId")
	}
	resolvedP, ok := h.resolveScopedPrincipal(c, p, uidScope)
	if !ok {
		return
	}
	p = resolvedP
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil || len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"SearchHints": []any{}, "TotalRecordCount": 0})
		return
	}
	term := strings.TrimSpace(queryCI(c, "SearchTerm"))
	if term == "" {
		c.JSON(http.StatusOK, gin.H{"SearchHints": []any{}, "TotalRecordCount": 0})
		return
	}
	startIndex := queryIntCI(c, "StartIndex", 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := queryIntCI(c, "Limit", 20)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	parentID := queryCI(c, "ParentId")
	includeTypes := normalizeItemTypes(splitCSV(queryAllCI(c, "IncludeItemTypes")))
	excludeTypes := normalizeItemTypes(splitCSV(queryAllCI(c, "ExcludeItemTypes")))

	q := h.db.Read().Model(&model.Item{}).
		Where("items.soft_deleted_at IS NULL AND items.library_id IN ?", visibleIDs)
	if parentID != "" && parentID != "root" && !strings.HasPrefix(parentID, "vlib-") {
		q = q.Where("(items.library_id = ? OR items.parent_id = ? OR items.series_id = ? OR items.season_id = ?)",
			parentID, parentID, parentID, parentID)
	}
	enhCfg := h.enhanceConfig()
	if len(includeTypes) > 0 {
		q = q.Where("items.type IN ?", includeTypes)
	} else {
		scopeTypes := make([]string, 0, len(enhCfg.SearchScope))
		for _, t := range enhCfg.SearchScope {
			if t != "" && !strings.EqualFold(t, "Person") {
				scopeTypes = append(scopeTypes, t)
			}
		}
		if len(scopeTypes) == 0 {
			scopeTypes = []string{"Movie", "Series", "Episode", "BoxSet"}
		}
		q = q.Where("items.type IN ?", scopeTypes)
	}
	if len(excludeTypes) > 0 {
		q = q.Where("items.type NOT IN ?", excludeTypes)
	}
	q = h.applyItemSearch(q, term)

	var total int64
	_ = q.Count(&total).Error
	lowerTerm := strings.ToLower(term)
	prefixTerm := escapeSQLLike(lowerTerm) + "%"
	var rows []model.Item
	if enhCfg.ExcludeOriginalTitleFromSearch {
		_ = q.Order(gorm.Expr(
			"CASE WHEN LOWER(items.name) = ? THEN 0 WHEN LOWER(items.name) LIKE ? ESCAPE '\\' OR items.pinyin_initials = ? THEN 1 WHEN items.pinyin_initials LIKE ? ESCAPE '\\' THEN 2 ELSE 3 END ASC, "+sortNameExprFor(h.db.Dialect)+" ASC, items.id ASC",
			lowerTerm, prefixTerm, lowerTerm, prefixTerm,
		)).Offset(startIndex).Limit(limit).Find(&rows).Error
	} else {
		_ = q.Order(gorm.Expr(
			"CASE WHEN LOWER(items.name) = ? OR LOWER(items.original_name) = ? THEN 0 WHEN LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.original_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials = ? THEN 1 WHEN items.pinyin_initials LIKE ? ESCAPE '\\' THEN 2 ELSE 3 END ASC, "+sortNameExprFor(h.db.Dialect)+" ASC, items.id ASC",
			lowerTerm, lowerTerm, prefixTerm, prefixTerm, lowerTerm, prefixTerm,
		)).Offset(startIndex).Limit(limit).Find(&rows).Error
	}
	dtos := h.itemsToDTOs(c.Request, p, rows, false)
	hints := make([]map[string]any, 0, len(dtos))
	for _, d := range dtos {
		hint := map[string]any{
			"ItemId":      d["Id"],
			"Id":          d["Id"],
			"Name":        d["Name"],
			"Type":        d["Type"],
			"MatchedTerm": term,
		}
		if v, ok := d["ProductionYear"]; ok {
			hint["ProductionYear"] = v
		}
		if v, ok := d["RunTimeTicks"]; ok {
			hint["RunTimeTicks"] = v
		}
		if v, ok := d["MediaType"]; ok {
			hint["MediaType"] = v
		}
		if v, ok := d["SeriesName"]; ok {
			hint["Series"] = v
		}
		if v, ok := d["SeriesId"]; ok {
			hint["SeriesId"] = v
		}
		if v, ok := d["IndexNumber"]; ok {
			hint["IndexNumber"] = v
		}
		if v, ok := d["ParentIndexNumber"]; ok {
			hint["ParentIndexNumber"] = v
		}
		if tags, ok := d["ImageTags"].(map[string]string); ok {
			if pt := tags["Primary"]; pt != "" {
				hint["PrimaryImageTag"] = pt
			}
			if tt := tags["Thumb"]; tt != "" {
				hint["ThumbImageTag"] = tt
				hint["ThumbImageItemId"] = d["Id"]
			}
		}
		if bgs, ok := d["BackdropImageTags"].([]string); ok && len(bgs) > 0 {
			hint["BackdropImageTag"] = bgs[0]
			hint["BackdropImageItemId"] = d["Id"]
		}
		hints = append(hints, hint)
	}
	c.JSON(http.StatusOK, gin.H{"SearchHints": hints, "TotalRecordCount": total})
}

// GetStudios implements Emby GET /Studios.
func (h *Handler) GetStudios(c *gin.Context) {
	p := getPrincipal(c)
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	parentID := queryCI(c, "ParentId")
	searchTerm := strings.TrimSpace(queryCI(c, "SearchTerm"))
	nameStartsWith := strings.TrimSpace(queryCI(c, "NameStartsWith"))
	sortBy := queryAllCI(c, "SortBy")
	sortOrder := queryAllCI(c, "SortOrder")
	startIndex := queryIntCI(c, "StartIndex", 0)
	limit := queryIntCI(c, "Limit", 0)

	if searchTerm == "" && nameStartsWith == "" && sortBy == "" && sortOrder == "" && startIndex == 0 && limit == 0 {
		ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), p, "")
		if snapErr != nil {
			ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
		}
		cacheKey := ""
		kerr := snapErr
		if kerr == nil {
			if snap, ok := cacheSnapshotFromCtx(ctx); ok {
				cacheKey = dtoCacheVersion + ":studios:" + snap.LibraryRev + ":" + visibleIDsHash(visibleIDs) + ":" + parentID
			} else {
				kerr = fmt.Errorf("cache snapshot unavailable")
			}
		}
		h.handleCachedJSON(c, ctx, cacheKey, kerr, hotCacheTTL, nil, func(ctx context.Context) (any, error) {
			names, err := h.collectStudioNames(ctx, visibleIDs, parentID)
			if err != nil {
				return nil, err
			}
			items := h.buildNameEntityDTOsCtx(ctx, "studio", "Studio", names)
			return gin.H{"Items": items, "TotalRecordCount": len(items), "StartIndex": 0}, nil
		})
		return
	}
	allNames, serr := h.collectStudioNames(c.Request.Context(), visibleIDs, parentID)
	if serr != nil {
		jsonErr(c, http.StatusInternalServerError, serr.Error())
		return
	}
	names := filterSortSlice(allNames, searchTerm, nameStartsWith, sortBy, sortOrder)
	page, total, start := slicePage(names, startIndex, limit)
	items := h.buildNameEntityDTOs("studio", "Studio", page)
	c.JSON(http.StatusOK, gin.H{"Items": items, "TotalRecordCount": total, "StartIndex": start})
}

func (h *Handler) collectStudioNames(ctx context.Context, visibleIDs []string, parentID string) ([]string, error) {
	if len(visibleIDs) == 0 {
		return []string{}, nil
	}
	q := h.db.Read().WithContext(ctx).Model(&model.Item{}).
		Select("studios_json").
		Where("library_id IN ? AND soft_deleted_at IS NULL AND studios_json <> '' AND studios_json <> '[]'", visibleIDs)
	if parentID != "" && parentID != "root" && !strings.HasPrefix(parentID, "vlib-") {
		q = q.Where("library_id = ?", parentID)
	}
	var rawList []string
	if err := q.Pluck("studios_json", &rawList).Error; err != nil {
		return nil, err
	}
	seen := make(map[string]string)
	for _, raw := range rawList {
		var studios []string
		if json.Unmarshal([]byte(raw), &studios) != nil {
			continue
		}
		for _, s := range studios {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			key := strings.ToLower(s)
			if _, ok := seen[key]; !ok {
				seen[key] = s
			}
		}
	}
	names := make([]string, 0, len(seen))
	for _, s := range seen {
		names = append(names, s)
	}
	sort.Strings(names)
	return names, nil
}

// GetItemImagesList implements GET /Items/:itemId/Images returning Emby ImageInfo[].
func (h *Handler) GetItemImagesList(c *gin.Context) {
	p := getPrincipal(c)
	itemID := c.Param("itemId")
	item := h.getItemByID(itemID)
	if item == nil || !h.auth.CanAccessLibrary(p, item.LibraryID) {
		c.JSON(http.StatusOK, []any{})
		return
	}
	var imgs []model.ItemImage
	_ = h.db.Read().Where("item_id = ?", itemID).Order("kind ASC, index_num ASC").Find(&imgs).Error
	out := make([]map[string]any, 0, len(imgs))
	for _, img := range imgs {
		out = append(out, map[string]any{
			"ImageType":  img.Kind,
			"ImageIndex": img.IndexNum,
			"ImageTag":   h.signTag(p, itemID, img.Kind, img.Tag),
			"Width":      img.Width,
			"Height":     img.Height,
		})
	}
	c.JSON(http.StatusOK, out)
}

// GetUserImage implements GET/HEAD /Users/:userId/Images/:type.
func (h *Handler) GetUserImage(c *gin.Context) {
	uid := c.Param("userId")
	var av model.UserAvatar
	if err := h.db.Read().Where("user_id = ?", uid).First(&av).Error; err != nil || len(av.Data) == 0 {
		c.Status(http.StatusNotFound)
		return
	}
	etag := `"` + av.Revision + `"`
	if av.Revision != "" && c.GetHeader("If-None-Match") == etag {
		c.Status(http.StatusNotModified)
		return
	}
	if av.Revision != "" {
		c.Header("ETag", etag)
	}
	c.Header("Cache-Control", "private, max-age=86400")
	c.Data(http.StatusOK, av.Mime, av.Data)
}

// --- Standard Emby Public / Compatibility Endpoints ---

func (h *Handler) SaveDisplayPreferences(c *gin.Context) {
	if p, err := h.auth.AuthenticateRequest(c.Request); err == nil && p != nil && p.User != nil {
		dpID := c.Param("id")
		uid := queryCI(c, "userId")
		if uid == "" || (!p.User.IsAdmin && uid != p.User.ID) {
			uid = p.User.ID
		}
		if raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20)); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			var payload map[string]any
			if json.Unmarshal(raw, &payload) == nil {
				if encoded, err := json.Marshal(payload); err == nil {
					_ = h.db.Gorm.Save(&model.UserSetting{
						UserID:    uid,
						Key:       "dp:" + strings.ToLower(dpID),
						Value:     string(encoded),
						UpdatedAt: time.Now().UTC(),
					}).Error
				}
			}
		}
	}
	c.Status(http.StatusNoContent)
}

func (h *Handler) NoContent(c *gin.Context) {
	c.Status(http.StatusNoContent)
}

func (h *Handler) EmptyItemsResult(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
}

func (h *Handler) GetThemeMedia(c *gin.Context) {
	empty := gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0, "OwnerId": c.Param("itemId")}
	c.JSON(http.StatusOK, gin.H{
		"ThemeVideosResult":     empty,
		"ThemeSongsResult":      empty,
		"SoundtrackSongsResult": empty,
	})
}

func (h *Handler) BrandingConfiguration(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"LoginDisclaimer": "",
		"CustomCss":       "",
	})
}

func (h *Handler) BrandingCSS(c *gin.Context) {
	c.Data(http.StatusOK, "text/css; charset=utf-8", []byte(""))
}

func (h *Handler) LocalizationOptions(c *gin.Context) {
	c.JSON(http.StatusOK, []gin.H{
		{"Name": "Chinese Simplified", "Value": "zh-cn"},
		{"Name": "English (United States)", "Value": "en-us"},
	})
}

func (h *Handler) LocalizationCultures(c *gin.Context) {
	c.JSON(http.StatusOK, []gin.H{
		{"Name": "Chinese", "DisplayName": "中文", "TwoLetterISOLanguageName": "zh", "ThreeLetterISOLanguageName": "zho", "ThreeLetterISOLanguageNames": []string{"zho", "chi"}},
		{"Name": "English", "DisplayName": "English", "TwoLetterISOLanguageName": "en", "ThreeLetterISOLanguageName": "eng", "ThreeLetterISOLanguageNames": []string{"eng"}},
		{"Name": "Japanese", "DisplayName": "日本語", "TwoLetterISOLanguageName": "ja", "ThreeLetterISOLanguageName": "jpn", "ThreeLetterISOLanguageNames": []string{"jpn"}},
	})
}

func (h *Handler) LocalizationCountries(c *gin.Context) {
	c.JSON(http.StatusOK, []gin.H{
		{"Name": "China", "DisplayName": "China", "TwoLetterISORegionName": "CN", "ThreeLetterISORegionName": "CHN"},
		{"Name": "United States", "DisplayName": "United States", "TwoLetterISORegionName": "US", "ThreeLetterISORegionName": "USA"},
	})
}

func (h *Handler) QuickConnectEnabled(c *gin.Context) {
	c.JSON(http.StatusOK, false)
}

func (h *Handler) SystemConfigurationPublic(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"ServerName":             h.serverName(),
		"UICulture":              "zh-cn",
		"StartupWizardCompleted": true,
	})
}

func (h *Handler) SystemConfiguration(c *gin.Context) {
	rt := h.resumeThresholds()
	monitorDelay := h.cfg.Scanner.LibraryMonitorDelay
	if h.monitor != nil {
		monitorDelay = h.monitor.DelaySeconds()
	}
	c.JSON(http.StatusOK, gin.H{
		"ServerName":               h.serverName(),
		"UICulture":                "zh-cn",
		"StartupWizardCompleted":   true,
		"EnableHttps":              strings.HasPrefix(playback.PublicOrigin(c.Request, h.cfg.Server.PublicURL), "https://"),
		"MinResumePct":             rt.MinResumePct,
		"MaxResumePct":             rt.MaxResumePct,
		"MinResumeDurationSeconds": rt.MinResumeDurationSeconds,
		"LibraryMonitorDelay":      monitorDelay,
	})
}

func (h *Handler) WebManifest(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"name":       h.serverName(),
		"short_name": "Emby",
		"start_url":  "index.html",
		"display":    "standalone",
		"icons":      []any{},
	})
}

// --- Pure-stdlib RFC 6455 Emby WebSocket Keepalive Handler ---

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// EmbyWebSocket accepts GET/HEAD /embywebsocket so official and third-party Emby 4.10 clients
// can establish their expected keepalive socket without receiving 404 or SPA HTML.
func (h *Handler) EmbyWebSocket(c *gin.Context) {
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusNoContent)
		return
	}
	if !strings.EqualFold(c.GetHeader("Upgrade"), "websocket") {
		c.Status(http.StatusUpgradeRequired)
		return
	}
	key := strings.TrimSpace(c.GetHeader("Sec-WebSocket-Key"))
	if key == "" {
		c.Status(http.StatusBadRequest)
		return
	}
	hijacker, ok := c.Writer.(http.Hijacker)
	if !ok {
		c.Status(http.StatusNotImplemented)
		return
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()

	sum := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])

	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
	if err := rw.Flush(); err != nil {
		return
	}

	// Send initial ForceKeepAlive message per Emby WebSocket protocol.
	_ = writeWSFrame(conn, 0x1, []byte(`{"MessageType":"ForceKeepAlive","Data":60}`))

	reader := bufio.NewReader(conn)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
		opcode, payload, err := readWSFrame(reader)
		if err != nil {
			return
		}
		switch opcode {
		case 0x8: // Close
			_ = writeWSFrame(conn, 0x8, nil)
			return
		case 0x9: // Ping -> Pong
			_ = writeWSFrame(conn, 0xA, payload)
		case 0x1: // Text (e.g. KeepAlive)
			if strings.Contains(string(payload), "KeepAlive") {
				_ = writeWSFrame(conn, 0x1, []byte(`{"MessageType":"KeepAlive"}`))
			}
		}
	}
}

func readWSFrame(r *bufio.Reader) (byte, []byte, error) {
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		ext := make([]byte, 2)
		if _, err := io.ReadFull(r, ext); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext))
	case 127:
		ext := make([]byte, 8)
		if _, err := io.ReadFull(r, ext); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext)
	}
	if length > 1<<20 {
		return 0, nil, io.ErrShortBuffer
	}
	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(r, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return opcode, payload, nil
}

func writeWSFrame(conn net.Conn, opcode byte, payload []byte) error {
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	var hdr []byte
	hdr = append(hdr, 0x80|opcode)
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, byte(n))
	case n <= 65535:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		hdr = append(hdr, 127)
		hdr = append(hdr, b[:]...)
	}
	if _, err := conn.Write(hdr); err != nil {
		return err
	}
	if len(payload) > 0 {
		_, err := conn.Write(payload)
		return err
	}
	return nil
}

// --- Helpers for Emby 4.10 SystemInfo & Query Normalization ---

func originPorts(origin string) (httpPort, httpsPort int, isHTTPS bool) {
	parsed, err := url.Parse(origin)
	if err != nil {
		return 8096, 0, false
	}
	isHTTPS = strings.EqualFold(parsed.Scheme, "https")
	port := 80
	if isHTTPS {
		port = 443
	}
	if p := parsed.Port(); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n > 0 && n <= 65535 {
			port = n
		}
	}
	if isHTTPS {
		return 0, port, true
	}
	return port, 0, false
}

func normalizeItemTypes(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	canonical := []string{
		"Movie", "Series", "Season", "Episode", "Folder",
		"CollectionFolder", "UserView", "BoxSet", "Person",
		"Genre", "Tag", "Studio", "Video", "MusicVideo",
		"Audio", "MusicAlbum", "MusicArtist", "Playlist", "Photo",
	}
	out := make([]string, 0, len(raw))
	for _, t := range raw {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		matched := t
		for _, c := range canonical {
			if strings.EqualFold(t, c) {
				matched = c
				break
			}
		}
		out = append(out, matched)
	}
	return out
}

// formatEmbyTime formats timestamps using Emby/Jellyfin's .NET ISO-8601 UTC format
// with 7 fractional second digits (e.g. "2026-11-26T13:09:24.0000000Z").
// Clients such as Yamby expect fractional seconds when parsing DateCreated/DateModified.
func formatEmbyTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.0000000Z")
}

// dtoFieldMask specifies which optional DTO sub-queries and fields should be materialized.
// Keeping this granular prevents list endpoints (e.g. Yamby sending Fields=...,Path,Container)
// from accidentally loading People, full MediaSources/ProbeJSON, Chapters, and Tags.
type dtoFieldMask struct {
	Full         bool
	Overview     bool
	Genres       bool
	Tags         bool
	Studios      bool
	People       bool
	MediaSources bool
	Chapters     bool
	Path         bool
	Container    bool
	Counts       bool
	// Collections materializes BaseItemDto.Collections (the box sets an item belongs
	// to). Emby clients read it to render an item detail page's 合集 rail; without it
	// they fall back to asking for a global BoxSet list.
	Collections bool
}

func dtoFieldsFull() dtoFieldMask {
	return dtoFieldMask{
		Full:         true,
		Overview:     true,
		Genres:       true,
		Tags:         true,
		Studios:      true,
		People:       true,
		MediaSources: true,
		Chapters:     true,
		Path:         true,
		Container:    true,
		Counts:       true,
		Collections:  true,
	}
}

func dtoFieldsBasic() dtoFieldMask {
	return dtoFieldMask{
		Overview: true,
		Genres:   true,
	}
}

func parseDTOFields(fieldsRaw string) dtoFieldMask {
	raw := strings.TrimSpace(fieldsRaw)
	if raw == "" {
		return dtoFieldsBasic()
	}
	var m dtoFieldMask
	for _, tok := range splitCSV(raw) {
		switch strings.ToLower(strings.TrimSpace(tok)) {
		case "overview":
			m.Overview = true
		case "genres", "genreitems":
			m.Genres = true
		case "tags", "tagitems":
			m.Tags = true
		case "studios":
			m.Studios = true
		case "people":
			m.People = true
		case "mediasources", "mediastreams":
			m.MediaSources = true
		case "chapters":
			m.Chapters = true
		case "path":
			m.Path = true
		case "container":
			m.Container = true
		case "childcount", "recursiveitemcount", "itemcounts":
			m.Counts = true
		case "collections":
			m.Collections = true
		}
	}
	return m
}

func (m dtoFieldMask) cacheKey() string {
	var b [12]byte
	boolByte := func(v bool) byte {
		if v {
			return '1'
		}
		return '0'
	}
	b[0] = boolByte(m.Full)
	b[1] = boolByte(m.Overview)
	b[2] = boolByte(m.Genres)
	b[3] = boolByte(m.Tags)
	b[4] = boolByte(m.Studios)
	b[5] = boolByte(m.People)
	b[6] = boolByte(m.MediaSources)
	b[7] = boolByte(m.Chapters)
	b[8] = boolByte(m.Path)
	b[9] = boolByte(m.Container)
	b[10] = boolByte(m.Counts)
	b[11] = boolByte(m.Collections)
	return string(b[:])
}

func fieldsNeedDetail(fieldsRaw string) bool {
	m := parseDTOFields(fieldsRaw)
	return m.Full || m.MediaSources || m.People || m.Studios || m.Tags || m.Chapters || m.Counts || m.Path || m.Container
}

// flexInt64 accepts JSON integers, floats (e.g. 12345.0), or quoted numeric strings ("12345").
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		return nil
	}
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		s = strings.Trim(s, `"`)
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*f = flexInt64(n)
		return nil
	}
	if fl, err := strconv.ParseFloat(s, 64); err == nil {
		*f = flexInt64(fl)
		return nil
	}
	return nil
}

// GetMissingEpisodes implements Emby GET /Shows/Missing (supporting TMDB + Episode Group mapping).
func (h *Handler) GetMissingEpisodes(c *gin.Context) {
	p := getPrincipal(c)
	if h.scraper == nil {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0})
		return
	}
	visibleIDs, vErr := h.auth.VisibleLibraryIDs(p)
	if vErr != nil {
		jsonErr(c, http.StatusInternalServerError, vErr.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0})
		return
	}

	parentID := strings.TrimSpace(queryCI(c, "ParentId"))
	seriesID := strings.TrimSpace(queryCI(c, "SeriesId"))
	includeUnaired := strings.EqualFold(queryCI(c, "IncludeUnaired"), "true")
	startIndex := queryIntCI(c, "StartIndex", 0)
	limit := queryIntCI(c, "Limit", 100)
	if startIndex < 0 {
		startIndex = 0
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}

	q := h.db.Read().Where("type = 'Series' AND soft_deleted_at IS NULL AND library_id IN ?", visibleIDs)
	if seriesID != "" {
		q = q.Where("id = ?", seriesID)
	} else if parentID != "" {
		q = q.Where("id = ? OR library_id = ?", parentID, parentID)
	}
	var seriesList []model.Item
	_ = q.Order("added_at DESC").Limit(50).Find(&seriesList).Error

	allMissing := make([]map[string]any, 0)
	for i := range seriesList {
		ser := &seriesList[i]
		eps, err := h.scraper.FindMissingEpisodesForSeries(c.Request.Context(), ser, includeUnaired)
		if err != nil {
			continue
		}
		for _, ep := range eps {
			dto := map[string]any{
				"Id":                fmt.Sprintf("missing-%s-s%02de%02d", ep.SeriesID, ep.SeasonNumber, ep.EpisodeNumber),
				"ServerId":          h.serverID(),
				"Name":              ep.Name,
				"Type":              "Episode",
				"MediaType":         "Video",
				"LocationType":      "Virtual",
				"IsVirtualUnaired":  !ep.Aired,
				"SeriesId":          ep.SeriesID,
				"SeriesName":        ep.SeriesName,
				"ParentIndexNumber": ep.SeasonNumber,
				"IndexNumber":       ep.EpisodeNumber,
				"Overview":          ep.Overview,
			}
			if ep.PremiereDate != "" {
				dto["PremiereDate"] = ep.PremiereDate + "T00:00:00.0000000Z"
			}
			allMissing = append(allMissing, dto)
		}
	}

	total := len(allMissing)
	if startIndex >= total {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": total})
		return
	}
	end := startIndex + limit
	if end > total {
		end = total
	}
	c.JSON(http.StatusOK, gin.H{
		"Items":            allMissing[startIndex:end],
		"TotalRecordCount": total,
	})
}
