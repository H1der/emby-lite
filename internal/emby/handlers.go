package emby

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"emby-lite/internal/auth"
	"emby-lite/internal/cache"
	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/enhance"
	imgpipe "emby-lite/internal/image"
	"emby-lite/internal/introskip"
	"emby-lite/internal/logging"
	"emby-lite/internal/mediainfo"
	"emby-lite/internal/model"
	"emby-lite/internal/monitor"
	"emby-lite/internal/netproxy"
	"emby-lite/internal/playback"
	"emby-lite/internal/progress"
	"emby-lite/internal/scanner"
	"emby-lite/internal/scheduler"
	"emby-lite/internal/scraper"
	"emby-lite/internal/task"
	"emby-lite/internal/webhook"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const principalCtxKey = "emby_principal"

type Handler struct {
	db        *database.DB
	cache     cache.Store
	cfg       *config.Config
	auth      *auth.Service
	scanner   *scanner.Service
	playback  *playback.Service
	images    *imgpipe.Pipeline
	scraper   *scraper.Service
	monitor   *monitor.LibraryMonitor
	scheduler *scheduler.Scheduler
	tasks     *task.Queue
	webhooks  *webhook.Dispatcher
	mediainfo *mediainfo.Service
	introskip *introskip.Service
	enhance   *enhance.Service
	logging   *logging.Manager
	netproxy  *netproxy.Manager

	cacheFlightMu   sync.Mutex
	cacheFlights    map[string]*jsonFlightCall
	cacheRefreshMu  sync.Mutex
	cacheRefresh    map[string]bool
	cacheBuildSem   chan struct{}
	credCache       *cache.MemoryStore
	credCacheClosed bool
	progress        *progress.Service

	personNoImgMu  sync.RWMutex
	personNoImgMem map[string]time.Time
	libNoCoverMu   sync.RWMutex
	libNoCover     map[string]time.Time
	libCoverMu     sync.RWMutex
	libCover       map[string]libraryCoverCacheEntry
}

func NewHandler(db *database.DB, cacheStore cache.Store, cfg *config.Config, authSvc *auth.Service, scanSvc *scanner.Service, pbSvc *playback.Service, imgPipeline *imgpipe.Pipeline, scraperSvc *scraper.Service) *Handler {
	return &Handler{
		db:             db,
		cache:          cacheStore,
		cfg:            cfg,
		auth:           authSvc,
		scanner:        scanSvc,
		playback:       pbSvc,
		images:         imgPipeline,
		scraper:        scraperSvc,
		cacheFlights:   make(map[string]*jsonFlightCall),
		cacheRefresh:   make(map[string]bool),
		cacheBuildSem:  make(chan struct{}, 8),
		progress:       progress.NewService(db),
		personNoImgMem: make(map[string]time.Time, 256),
		libNoCover:     make(map[string]time.Time, 64),
		libCover:       make(map[string]libraryCoverCacheEntry, 64),
	}
}

// SetAutomation injects realtime monitor, scheduler, and task queue dependencies.
func (h *Handler) SetAutomation(mon *monitor.LibraryMonitor, sched *scheduler.Scheduler, tasks *task.Queue) {
	h.monitor = mon
	h.scheduler = sched
	h.tasks = tasks
}

// SetWebhooks injects the outbound webhook dispatcher.
func (h *Handler) SetWebhooks(disp *webhook.Dispatcher) {
	h.webhooks = disp
}

// SetMediaInfo injects the MediaInfo persistence and prefetch service.
func (h *Handler) SetMediaInfo(svc *mediainfo.Service) {
	h.mediainfo = svc
}

// SetIntroSkip injects the intro/credits detection and playback-marking service.
func (h *Handler) SetIntroSkip(svc *introskip.Service) {
	h.introskip = svc
}

// SetEnhance injects the browsing/display/maintenance/deep-delete enhancement service.
func (h *Handler) SetEnhance(svc *enhance.Service) {
	h.enhance = svc
}

// SetLogging injects the in-memory ring-buffer log manager.
func (h *Handler) SetLogging(mgr *logging.Manager) {
	h.logging = mgr
}

// SetNetProxy injects the global domain proxy & discovery address manager.
func (h *Handler) SetNetProxy(mgr *netproxy.Manager) {
	h.netproxy = mgr
}

func (h *Handler) enhanceConfig() enhance.Config {
	if h == nil || h.enhance == nil {
		return enhance.DefaultConfig()
	}
	return h.enhance.EffectiveConfig()
}

func (h *Handler) effectiveLocalAddress(origin string) string {
	if h != nil && h.netproxy != nil {
		custom := strings.TrimRight(strings.TrimSpace(h.netproxy.CustomLocalDiscoveryAddress()), "/")
		if custom != "" && !strings.EqualFold(custom, "BLOCKED") {
			return custom
		}
	}
	return origin
}

func webhookSessionFromClientMeta(meta auth.ClientMeta) webhook.SessionInput {
	return webhook.SessionInput{
		RemoteAddr: meta.RemoteAddr,
		Client:     meta.Client,
		DeviceName: meta.Device,
		DeviceID:   meta.DeviceID,
		Version:    meta.Version,
	}
}

func webhookSessionFromPrincipal(c *gin.Context, p *auth.Principal) webhook.SessionInput {
	if p == nil {
		return webhook.SessionInput{RemoteAddr: c.ClientIP()}
	}
	sess := webhookSessionFromClientMeta(p.Client)
	if sess.RemoteAddr == "" {
		sess.RemoteAddr = c.ClientIP()
	}
	return sess
}

func (h *Handler) embyMetadataDir() string {
	return h.embyMetadataDirCtx(context.Background())
}

func (h *Handler) embyMetadataDirCtx(ctx context.Context) string {
	return strings.TrimSpace(h.db.GetSettingCtx(ctx, "emby_metadata_dir", h.cfg.Storage.EmbyMetadataDir))
}

func (h *Handler) embyMetadataWriteback() bool {
	def := "false"
	if h.cfg.Storage.EmbyMetadataWriteback {
		def = "true"
	}
	return strings.EqualFold(h.db.GetSetting("emby_metadata_writeback", def), "true")
}

// RequireAuth middleware verifies Emby token or API key and injects Principal into Gin context.
func (h *Handler) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, err := h.auth.AuthenticateRequest(c.Request)
		if err != nil {
			status := http.StatusUnauthorized
			if errors.Is(err, auth.ErrUserDisabled) {
				status = http.StatusForbidden
			}
			jsonErr(c, status, err.Error())
			c.Abort()
			return
		}
		c.Set(principalCtxKey, p)
		c.Next()
	}
}

func getPrincipal(c *gin.Context) *auth.Principal {
	if v, ok := c.Get(principalCtxKey); ok {
		if p, ok := v.(*auth.Principal); ok {
			return p
		}
	}
	return nil
}

func jsonErr(c *gin.Context, status int, msg string) {
	c.JSON(status, gin.H{"error": msg, "Message": msg})
}

// --- System & Auth ---

func (h *Handler) Health(c *gin.Context) {
	if err := h.db.Ping(c.Request.Context()); err != nil {
		jsonErr(c, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":   "ok",
		"database": h.db.Dialect,
		"cache":    h.cache.BackendName(),
	})
}

func (h *Handler) Ping(c *gin.Context) {
	c.String(http.StatusOK, "Emby Server")
}

func (h *Handler) SystemInfoPublic(c *gin.Context) {
	origin := playback.PublicOrigin(c.Request, h.cfg.Server.PublicURL)
	localAddr := h.effectiveLocalAddress(origin)
	httpPort, httpsPort, isHTTPS := originPorts(origin)
	c.JSON(http.StatusOK, gin.H{
		"LocalAddress":           localAddr,
		"LocalAddresses":         []string{localAddr},
		"WanAddress":             origin,
		"RemoteAddresses":        []string{origin},
		"ServerName":             h.serverName(),
		"ProductName":            "Emby Server",
		"Version":                ProtocolVersion,
		"Id":                     h.serverID(),
		"OperatingSystem":        "Linux",
		"HttpServerPortNumber":   httpPort,
		"HttpsPortNumber":        httpsPort,
		"SupportsHttps":          isHTTPS,
		"SupportsAutoDiscovery":  true,
		"StartupWizardCompleted": true,
	})
}

func (h *Handler) SystemInfo(c *gin.Context) {
	origin := playback.PublicOrigin(c.Request, h.cfg.Server.PublicURL)
	localAddr := h.effectiveLocalAddress(origin)
	httpPort, httpsPort, isHTTPS := originPorts(origin)
	wsPort := httpPort
	if isHTTPS {
		wsPort = httpsPort
	}
	c.JSON(http.StatusOK, gin.H{
		"LocalAddress":               localAddr,
		"LocalAddresses":             []string{localAddr},
		"WanAddress":                 origin,
		"RemoteAddresses":            []string{origin},
		"ServerName":                 h.serverName(),
		"ProductName":                "Emby Server",
		"Version":                    ProtocolVersion,
		"Id":                         h.serverID(),
		"OperatingSystem":            "Linux",
		"OperatingSystemDisplayName": "Linux",
		"SystemUpdateLevel":          "Release",
		"HasPendingRestart":          false,
		"IsShuttingDown":             false,
		"HasUpdateAvailable":         false,
		"HasImageEnhancers":          false,
		"SupportsLibraryMonitor":     false,
		"SupportsHttps":              isHTTPS,
		"SupportsAutoDiscovery":      true,
		"HttpServerPortNumber":       httpPort,
		"HttpsPortNumber":            httpsPort,
		"WebSocketPortNumber":        wsPort,
		"CompletedInstallations":     []any{},
		"CanSelfRestart":             false,
		"CanLaunchWebBrowser":        false,
		"SupportsTranscoding":        false,
		"StartupWizardCompleted":     true,
	})
}

func (h *Handler) SystemEndpoint(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"IsLocal":     true,
		"IsInNetwork": true,
	})
}

func (h *Handler) UsersPublic(c *gin.Context) {
	// Never enumerate user accounts publicly.
	c.JSON(http.StatusOK, []any{})
}

func (h *Handler) AuthenticateByName(c *gin.Context) {
	var body struct {
		Username string `json:"Username"`
		Pw       string `json:"Pw"`
		Password string `json:"Password"`
	}
	mediaType, _, _ := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if strings.EqualFold(mediaType, "application/x-www-form-urlencoded") {
		if err := c.Request.ParseForm(); err != nil {
			jsonErr(c, http.StatusBadRequest, "invalid login form payload")
			return
		}
		for k, vals := range c.Request.PostForm {
			if len(vals) == 0 {
				continue
			}
			switch {
			case strings.EqualFold(k, "Username"):
				body.Username = vals[0]
			case strings.EqualFold(k, "Pw"):
				body.Pw = vals[0]
			case strings.EqualFold(k, "Password"):
				body.Password = vals[0]
			}
		}
	} else {
		raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
		if err != nil {
			jsonErr(c, http.StatusBadRequest, "invalid login payload")
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				jsonErr(c, http.StatusBadRequest, "invalid login payload")
				return
			}
		}
	}
	if body.Username == "" {
		body.Username = queryCI(c, "Username")
	}
	pw := body.Pw
	if pw == "" {
		pw = body.Password
	}
	if pw == "" {
		pw = queryCI(c, "Pw")
	}
	meta := auth.ExtractClientMeta(c.Request)
	if meta.RemoteAddr == "" {
		meta.RemoteAddr = c.ClientIP()
	}
	user, token, err := h.auth.AuthenticateByName(c.Request.Context(), body.Username, pw, meta)
	if err != nil {
		if h.webhooks != nil {
			var knownUser *model.User
			if uname := strings.TrimSpace(body.Username); uname != "" {
				var u model.User
				if h.db.Read().Where("LOWER(username) = ?", strings.ToLower(uname)).First(&u).Error == nil {
					knownUser = &u
				}
			}
			sess := webhookSessionFromClientMeta(meta)
			switch {
			case errors.Is(err, auth.ErrRateLimited), errors.Is(err, auth.ErrUserDisabled):
				h.webhooks.EmitUserAuth(webhook.EventUserLockedOut, body.Username, knownUser, sess, err.Error())
			default:
				h.webhooks.EmitUserAuth(webhook.EventUserAuthFailed, body.Username, knownUser, sess, err.Error())
			}
		}
		switch {
		case errors.Is(err, auth.ErrRateLimited):
			jsonErr(c, http.StatusTooManyRequests, err.Error())
		case errors.Is(err, auth.ErrUserDisabled), errors.Is(err, auth.ErrDeviceLimitReached):
			jsonErr(c, http.StatusForbidden, err.Error())
		default:
			jsonErr(c, http.StatusUnauthorized, "invalid username or password")
		}
		return
	}

	if h.webhooks != nil {
		h.webhooks.EmitUserAuth(webhook.EventUserAuthenticated, user.Username, user, webhookSessionFromClientMeta(meta), "")
	}

	policy := h.auth.ResolvePolicy(user)
	now := formatEmbyTime(time.Now())
	sid := h.serverID()
	userView, userViewErr := h.userDTO(c.Request.Context(), user, policy)
	if userViewErr != nil {
		jsonErr(c, http.StatusInternalServerError, userViewErr.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"User":        userView,
		"AccessToken": token,
		"ServerId":    sid,
		"SessionInfo": gin.H{
			"Id":                       meta.DeviceID,
			"ServerId":                 sid,
			"UserId":                   user.ID,
			"UserName":                 user.Username,
			"Client":                   meta.Client,
			"DeviceId":                 meta.DeviceID,
			"DeviceName":               meta.Device,
			"ApplicationVersion":       meta.Version,
			"LastActivityDate":         now,
			"LastPlaybackCheckIn":      now,
			"IsActive":                 true,
			"SupportsRemoteControl":    false,
			"SupportsMediaControl":     false,
			"AdditionalUsers":          []any{},
			"PlayableMediaTypes":       []string{"Video"},
			"SupportedCommands":        []string{},
			"NowPlayingQueue":          []any{},
			"NowPlayingQueueFullItems": []any{},
			"PlayState": gin.H{
				"CanSeek":       false,
				"IsPaused":      false,
				"IsMuted":       false,
				"RepeatMode":    "RepeatNone",
				"PlaybackOrder": "Default",
			},
		},
	})
}

func (h *Handler) UserMe(c *gin.Context) {
	p := getPrincipal(c)
	if p == nil || p.IsAPIKey || p.User == nil {
		jsonErr(c, http.StatusUnauthorized, "user token required")
		return
	}
	userView, err := h.userDTO(c.Request.Context(), p.User, p.Policy)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, userView)
}

func (h *Handler) GetUser(c *gin.Context) {
	p := getPrincipal(c)
	targetID := c.Param("userId")
	if p.User != nil && !p.User.IsAdmin && p.User.ID != targetID {
		jsonErr(c, http.StatusForbidden, "cannot access another user's profile")
		return
	}
	var u model.User
	if err := h.db.Gorm.Where("id = ?", targetID).First(&u).Error; err != nil {
		jsonErr(c, http.StatusNotFound, "user not found")
		return
	}
	userView, err := h.userDTO(c.Request.Context(), &u, h.auth.ResolvePolicy(&u))
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, userView)
}

func (h *Handler) Logout(c *gin.Context) {
	p := getPrincipal(c)
	if p != nil && p.Token != "" && !p.IsAPIKey {
		_ = h.auth.Logout(c.Request.Context(), p.Token)
	}
	c.Status(http.StatusNoContent)
}

// --- Libraries & Views ---

func (h *Handler) UserViews(c *gin.Context) {
	p, ok := h.resolveScopedPrincipal(c, getPrincipal(c), c.Param("userId"))
	if !ok {
		return
	}
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	uid := "anon"
	if p != nil && p.User != nil {
		uid = p.User.ID
	}
	isMediaFolders := strings.EqualFold(c.Request.URL.Path, "/library/mediafolders")
	includeHidden := strings.EqualFold(queryCI(c, "IncludeHidden"), "true") || isMediaFolders
	// The web sidebar asks for /Users/{id}/Views?IncludeHidden=true and expects the
	// per-user "sidebar" section toggles to apply; /library/mediafolders must still
	// list every visible library.
	filterSidebar := includeHidden && !isMediaFolders
	start := time.Now()
	ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), p, uid)
	if snapErr != nil {
		ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
	}
	viewsSnap, viewsSnapErr := h.buildViewsConfigSnapshot(ctx, p, uid, visibleIDs)
	if viewsSnapErr != nil {
		jsonErr(c, http.StatusInternalServerError, viewsSnapErr.Error())
		return
	}
	cacheKey, kerr := h.viewsCacheKeyWithSnapshot(ctx, p, uid, visibleIDs, includeHidden, filterSidebar, viewsSnap)
	if snapErr != nil {
		kerr = snapErr
	}
	pSnap := freezePrincipal(p)
	h.handleCachedJSON(c, ctx, cacheKey, kerr, 5*time.Minute, func(raw []byte) {
		addServerTiming(c, "views", time.Since(start))
	}, func(ctx context.Context) (any, error) {
		return h.buildViewsPayloadWithSnapshot(ctx, pSnap, visibleIDs, includeHidden, filterSidebar, viewsSnap)
	})
}

// virtualFolderInfo builds an Emby VirtualFolderInfo for one library.
//
// Clients do not read Locations alone: Emby's own VirtualFolderInfo carries the
// LibraryOptions/PathInfos pair, and third-party clients (e.g. MoviePilot's Emby
// module) iterate PathInfos to resolve each library's physical paths. Omitting
// LibraryOptions makes them raise on a nil path list and silently treat the
// server as having no libraries, so the full shape is emitted here.
func (h *Handler) virtualFolderInfo(lib *model.Library, p *auth.Principal) map[string]any {
	var paths []string
	_ = json.Unmarshal([]byte(lib.PathsJSON), &paths)
	if paths == nil {
		paths = []string{}
	}
	pathInfos := make([]map[string]any, 0, len(paths))
	for _, pt := range paths {
		pathInfos = append(pathInfos, map[string]any{"Path": pt, "NetworkPath": nil})
	}
	info := map[string]any{
		"Name":            lib.Name,
		"ItemId":          lib.ID,
		"Id":              lib.ID,
		"Guid":            lib.ID,
		"CollectionType":  lib.Kind,
		"Locations":       paths,
		"LibraryOptions":  map[string]any{"PathInfos": pathInfos, "ContentType": lib.Kind},
		"RefreshStatus":   "Idle",
		"RefreshProgress": nil,
	}
	if lib.CoverRevision != "" {
		info["PrimaryImageItemId"] = lib.ID
		info["PrimaryImageTag"] = h.signTag(p, lib.ID, "Primary", lib.CoverRevision)
	}
	return info
}

func (h *Handler) VirtualFolders(c *gin.Context) {
	p := getPrincipal(c)
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	var libs []model.Library
	if len(visibleIDs) > 0 {
		_ = h.db.Gorm.Where("id IN ?", visibleIDs).Order("sort_order ASC, name ASC").Find(&libs).Error
	}
	out := make([]map[string]any, 0, len(libs))
	for i := range libs {
		out = append(out, h.virtualFolderInfo(&libs[i], p))
	}
	if strings.HasSuffix(strings.ToLower(c.Request.URL.Path), "/query") {
		c.JSON(http.StatusOK, gin.H{"Items": out, "TotalRecordCount": len(out)})
		return
	}
	c.JSON(http.StatusOK, out)
}

func (h *Handler) SelectableMediaFolders(c *gin.Context) {
	p := getPrincipal(c)
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	var libs []model.Library
	if len(visibleIDs) > 0 {
		_ = h.db.Gorm.Where("id IN ?", visibleIDs).Order("sort_order ASC, name ASC").Find(&libs).Error
	}
	out := make([]map[string]any, 0, len(libs))
	for _, l := range libs {
		var paths []string
		_ = json.Unmarshal([]byte(l.PathsJSON), &paths)
		subs := make([]map[string]any, 0, len(paths))
		for _, pt := range paths {
			// Emby's Library.SubFolder exposes Id, Name, Path and
			// IsUserAccessConfigurable; clients rely on Path to map a library to
			// the physical directory a media file belongs to.
			subs = append(subs, map[string]any{
				"Name":                     filepath.Base(pt),
				"Path":                     pt,
				"Id":                       l.ID,
				"IsUserAccessConfigurable": false,
			})
		}
		out = append(out, map[string]any{
			"Name":                     l.Name,
			"Id":                       l.ID,
			"Guid":                     l.ID,
			"SubFolders":               subs,
			"IsUserAccessConfigurable": false,
		})
	}
	c.JSON(http.StatusOK, out)
}

func (h *Handler) RootItem(c *gin.Context) {
	p := getPrincipal(c)
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"Name":                 "Media Folders",
		"SortName":             "media folders",
		"ServerId":             h.serverID(),
		"Id":                   "root",
		"Type":                 "UserRootFolder",
		"IsFolder":             true,
		"LocationType":         "Virtual",
		"DisplayPreferencesId": "root",
		"ChildCount":           len(visibleIDs),
		"ImageTags":            map[string]string{},
		"BackdropImageTags":    []string{},
		"ExternalUrls":         []any{},
		"ProviderIds":          map[string]string{},
		"UserData": map[string]any{
			"PlaybackPositionTicks": 0,
			"PlayCount":             0,
			"IsFavorite":            false,
			"Played":                false,
			"Key":                   "root",
			"ItemId":                "root",
		},
	})
}

// --- Items Browsing, Search, Detail ---

// isUnscopedBoxSetList reports whether the request is a bare global collection/playlist
// listing — IncludeItemTypes containing only BoxSet/Playlist (at least one BoxSet)
// without a parent, search term, explicit ids, or ListItemIds. Emby clients sometimes
// send it to render an item's 合集 rail without a parent or ListItemIds scope; returning
// all global box sets would make every detail page show the same unrelated 20 collections.
// The 合集 library itself keeps working via ParentId, and per-item membership queries
// work via ListItemIds.
func isUnscopedBoxSetList(includeTypes []string, parentID, searchTerm, idsParam, listItemIDsParam string) bool {
	if len(includeTypes) == 0 {
		return false
	}
	hasBoxSet := false
	for _, t := range includeTypes {
		switch {
		case strings.EqualFold(t, "BoxSet"):
			hasBoxSet = true
		case strings.EqualFold(t, "Playlist"):
			// Emby clients (e.g. Yamby) commonly query IncludeItemTypes=Playlist,BoxSet.
		default:
			return false
		}
	}
	if !hasBoxSet {
		return false
	}
	if strings.TrimSpace(searchTerm) != "" || strings.TrimSpace(idsParam) != "" || strings.TrimSpace(listItemIDsParam) != "" {
		return false
	}
	return parentID == "" || parentID == "root"
}

func (h *Handler) GetItems(c *gin.Context) {
	caller := getPrincipal(c)
	uidScope := c.Param("userId")
	if uidScope == "" {
		uidScope = queryCI(c, "UserId")
	}
	resolvedP, ok := h.resolveScopedPrincipal(c, caller, uidScope)
	if !ok {
		return
	}
	p := resolvedP
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}

	parentID := queryCI(c, "ParentId")
	if childParent := c.Param("itemId"); childParent != "" {
		parentID = childParent
	}
	if parentID == h.serverID() {
		parentID = "root"
	}
	recursive := strings.EqualFold(queryCI(c, "Recursive"), "true")
	idsParam := queryAllCI(c, "Ids")
	listItemIDsRaw := queryAllCI(c, "ListItemIds")
	listItemIDs := splitCSV(listItemIDsRaw)
	excludeIDs := splitCSV(queryAllCI(c, "ExcludeItemIds"))
	searchTerm := strings.TrimSpace(queryCI(c, "SearchTerm"))
	nameStartsWith := strings.TrimSpace(queryCI(c, "NameStartsWith"))
	nameStartsWithOrGreater := strings.TrimSpace(queryCI(c, "NameStartsWithOrGreater"))
	nameLessThan := strings.TrimSpace(queryCI(c, "NameLessThan"))
	includeTypesRaw := queryAllCI(c, "IncludeItemTypes")
	includeTypes := normalizeItemTypes(splitCSV(includeTypesRaw))
	excludeTypes := normalizeItemTypes(splitCSV(queryAllCI(c, "ExcludeItemTypes")))
	filtersRaw := queryAllCI(c, "Filters")
	filters := splitCSV(filtersRaw)
	genresRaw := queryAllCI(c, "Genres")
	genres := splitMulti(genresRaw)
	genreIDsRaw := queryAllCI(c, "GenreIds")
	genreIDs := splitMulti(genreIDsRaw)
	tagsRaw := queryAllCI(c, "Tags")
	tags := splitMulti(tagsRaw)
	tagIDsRaw := queryAllCI(c, "TagIds")
	tagIDs := splitMulti(tagIDsRaw)
	studiosRaw := queryAllCI(c, "Studios")
	studios := splitMulti(studiosRaw)
	studioIDsRaw := queryAllCI(c, "StudioIds")
	studioIDs := splitMulti(studioIDsRaw)
	officialRatings := splitMulti(queryAllCI(c, "OfficialRatings"))
	yearsRaw := queryAllCI(c, "Years")
	years := splitCSV(yearsRaw)
	personIDs := splitCSV(queryAllCI(c, "PersonIds"))
	personName := strings.TrimSpace(queryCI(c, "Person"))
	mediaTypes := splitCSV(queryAllCI(c, "MediaTypes"))
	isFavorite := queryCI(c, "IsFavorite")
	isPlayed := queryCI(c, "IsPlayed")
	isFolderParam := queryCI(c, "IsFolder")
	minRatingStr := strings.TrimSpace(queryCI(c, "MinCommunityRating"))
	sortByRaw := queryAllCI(c, "SortBy")
	sortOrderRaw := queryAllCI(c, "SortOrder")
	fieldsRaw := queryAllCI(c, "Fields")

	// Some Emby clients (e.g. Yamby) search People/Genres/Tags/Studios via /Items?IncludeItemTypes=Person|Genre|Tag|Studio.
	if len(includeTypes) == 1 && idsParam == "" {
		switch includeTypes[0] {
		case "Person":
			h.GetPersons(c)
			return
		case "Genre":
			h.GetGenres(c)
			return
		case "Tag":
			h.GetTags(c)
			return
		case "Studio":
			h.GetStudios(c)
			return
		}
	}

	// Clients like Yamby / Infuse may request top-level libraries via /Items?IncludeItemTypes=CollectionFolder,UserView
	// or non-recursive /Users/{id}/Items (ParentId="" or "root") without media filters.
	// Only trigger when browsing at the root level: a non-root ParentId (library or folder)
	// that happens to include CollectionFolder/UserView in IncludeItemTypes must stay scoped
	// to that parent so expandEmbyItemTypes can resolve subfolders.
	atRootParent := parentID == "" || parentID == "root"
	wantsViews := atRootParent && (containsCI(includeTypes, "CollectionFolder") || containsCI(includeTypes, "UserView"))
	if !wantsViews && !recursive && (parentID == "root") && len(includeTypes) == 0 && searchTerm == "" && idsParam == "" && len(filters) == 0 && len(genres) == 0 && len(genreIDs) == 0 && len(tags) == 0 && len(tagIDs) == 0 && len(studios) == 0 && len(studioIDs) == 0 && len(years) == 0 && len(personIDs) == 0 && personName == "" && isFavorite == "" && isPlayed == "" {
		wantsViews = true
	}
	if wantsViews && idsParam == "" && searchTerm == "" {
		includeHidden := strings.EqualFold(queryCI(c, "IncludeHidden"), "true")
		items, err := h.buildUserViewsItems(c.Request.Context(), p, visibleIDs, includeHidden, false)
		if err != nil {
			jsonErr(c, http.StatusInternalServerError, err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{"Items": items, "TotalRecordCount": len(items), "StartIndex": 0})
		return
	}

	// Guard: some Emby clients render an item detail page's 合集 rail by asking for a
	// GLOBAL box set list (ParentId omitted, IncludeItemTypes=BoxSet or Playlist,BoxSet,
	// Limit=20) without ListItemIds. Emby answers that with the item's own collections
	// via BaseItemDto.Collections or ListItemIds; a plain global list makes every detail
	// page show the same unrelated 20 collections.
	// The 合集 library itself is still browsable through ParentId=<boxsets library>.
	if isUnscopedBoxSetList(includeTypes, parentID, searchTerm, idsParam, listItemIDsRaw) {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0, "HasMore": false})
		return
	}

	startIndex := queryIntCI(c, "StartIndex", 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := queryIntCI(c, "Limit", 60)
	if limit <= 0 {
		limit = 60
	}
	if limit > 10000 {
		limit = 10000
	}

	uid := ""
	if p != nil && p.User != nil {
		uid = p.User.ID
	}
	ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), p, uid)
	if snapErr != nil {
		ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
	}
	scopeHash := cursorScopeHash(
		uid,
		parentID,
		searchTerm,
		includeTypesRaw,
		sortByRaw,
		sortOrderRaw,
		filtersRaw+genresRaw+genreIDsRaw+tagsRaw+tagIDsRaw+studiosRaw+studioIDsRaw+yearsRaw+listItemIDsRaw,
	)
	if cursorTok := strings.TrimSpace(queryCI(c, "Cursor")); cursorTok != "" {
		cp, err := verifyCursor(h.auth.ImageSecret(), cursorTok, scopeHash)
		if err != nil {
			jsonErr(c, http.StatusBadRequest, "invalid cursor: "+err.Error())
			return
		}
		startIndex = cp.Offset
		limit = cp.Limit
	}

	// Resolve numeric/prefixed GenreIds, TagIds, StudioIds into canonical names.
	if len(genreIDs) > 0 {
		resolved := h.resolveGenreIDs(visibleIDs, genreIDs)
		if len(resolved) == 0 && len(genres) == 0 {
			c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": startIndex, "HasMore": false})
			return
		}
		genres = append(genres, resolved...)
	}
	if len(tagIDs) > 0 {
		resolved := h.resolveTagIDs(visibleIDs, tagIDs)
		if len(resolved) == 0 && len(tags) == 0 {
			c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": startIndex, "HasMore": false})
			return
		}
		tags = append(tags, resolved...)
	}
	if len(studioIDs) > 0 {
		resolved := h.resolveStudioIDs(visibleIDs, studioIDs)
		if len(resolved) == 0 && len(studios) == 0 {
			c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": startIndex, "HasMore": false})
			return
		}
		studios = append(studios, resolved...)
	}

	parentIsLibrary := false
	if parentID != "" && parentID != "root" && !strings.HasPrefix(parentID, "vlib-") {
		for _, vid := range visibleIDs {
			if vid == parentID {
				parentIsLibrary = true
				break
			}
		}
	}
	q := h.db.Read().Model(&model.Item{})
	if parentIsLibrary {
		q = q.Where("items.soft_deleted_at IS NULL AND items.library_id = ?", parentID)
	} else {
		q = q.Where("items.soft_deleted_at IS NULL AND items.library_id IN ?", visibleIDs)
	}

	if idsParam != "" {
		q = q.Where("items.id IN ?", splitCSV(idsParam))
	}
	// Emby ListItemIds filters container items (BoxSet/Playlist) that contain at least
	// one of the supplied member item IDs (e.g. Yamby movie detail page queries
	// IncludeItemTypes=Playlist,BoxSet&ListItemIds=<movieId>&Limit=20).
	if len(listItemIDs) > 0 {
		var matchedBoxSetIDs []string
		_ = h.db.Read().Model(&model.BoxSetItem{}).
			Where("item_id IN ?", listItemIDs).
			Distinct("box_set_id").
			Pluck("box_set_id", &matchedBoxSetIDs).Error
		if len(matchedBoxSetIDs) == 0 {
			c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": startIndex, "HasMore": false})
			return
		}
		q = q.Where("items.id IN ?", matchedBoxSetIDs)
	}
	if len(excludeIDs) > 0 {
		q = q.Where("items.id NOT IN ?", excludeIDs)
	}
	defaultVirtualSort := ""
	// Emby's folder tab: a library with several physical roots lists only those root
	// folders and ignores the requested item types, so the decision has to survive
	// down to the shared filter chain below.
	ignoreTypeFilters := false
	// directFolderBrowse marks non-recursive browsing of a library or Folder container
	// so nested subfolders stay visible and sorted ahead of media (matching the web UI)
	// even when a client omits Folder from IncludeItemTypes or IsFolder from SortBy.
	directFolderBrowse := false
	if strings.HasPrefix(parentID, "vlib-") {
		var vl model.VirtualLibrary
		if err := h.db.Gorm.Where("id = ? AND enabled = ?", parentID, true).First(&vl).Error; err != nil {
			c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": startIndex, "HasMore": false})
			return
		}
		var rule struct {
			LibraryIDs []string `json:"library_ids"`
			ItemTypes  []string `json:"item_types"`
			Genres     []string `json:"genres"`
			Tags       []string `json:"tags"`
			MinRating  float64  `json:"min_rating"`
			MinYear    int      `json:"min_year"`
			MaxYear    int      `json:"max_year"`
			SortBy     string   `json:"sort_by"`
		}
		_ = json.Unmarshal([]byte(vl.RuleJSON), &rule)
		if len(rule.LibraryIDs) > 0 {
			// Intersect with user's visible libraries so virtual libraries never leak restricted libraries!
			q = q.Where("items.library_id IN ?", rule.LibraryIDs)
		}
		if len(rule.ItemTypes) > 0 && len(includeTypes) == 0 {
			q = q.Where("items.type IN ?", rule.ItemTypes)
		} else if len(includeTypes) == 0 {
			q = q.Where("items.type IN ?", []string{"Movie", "Series"})
		}
		if len(rule.Genres) > 0 {
			q = q.Where("items.id IN (SELECT item_id FROM item_genres WHERE genre IN ?)", rule.Genres)
		}
		if len(rule.Tags) > 0 {
			q = q.Where("items.id IN (SELECT item_id FROM item_tags WHERE tag IN ?)", rule.Tags)
		}
		if rule.MinRating > 0 {
			q = q.Where("items.community_rating >= ?", rule.MinRating)
		}
		if rule.MinYear > 0 {
			q = q.Where("items.year >= ?", rule.MinYear)
		}
		if rule.MaxYear > 0 {
			q = q.Where("items.year <= ?", rule.MaxYear)
		}
		defaultVirtualSort = rule.SortBy
	} else if parentIsLibrary {
		// Fast path: parentID is a known Library ID -> pure equality on library_id so Postgres/SQLite
		// uses idx_items_browse_* directly instead of a 4-column OR scan!
		if recursive || searchTerm != "" {
			q = q.Where("items.library_id = ?", parentID)
		} else {
			// Emby treats a library as a virtual container over its physical root
			// directories: when a library has several roots the folder tab lists exactly
			// those roots and ignores the requested item types; a single-root library
			// lists the root's own children instead and keeps filtering by type.
			if roots := h.libraryRootFolders(parentID); len(roots) > 1 {
				rootIDs := make([]string, len(roots))
				for i, r := range roots {
					rootIDs[i] = r.ID
				}
				q = q.Where("items.library_id = ? AND items.id IN ?", parentID, rootIDs)
				ignoreTypeFilters = true
				directFolderBrowse = true
			} else if len(roots) == 1 {
				directFolderBrowse = true
				if roots[0].DirPath != "" {
					childPref := escapeSQLLike(dirChildPrefix(roots[0].DirPath))
					q = q.Where(
						"items.library_id = ? AND items.id <> ? AND (items.parent_id = ? OR items.parent_id = ? OR (items.dir_path = ? AND items.type IN ?) OR (items.type = 'Folder' AND items.dir_path LIKE ? ESCAPE '\\' AND items.dir_path NOT LIKE ? ESCAPE '\\' AND items.dir_path NOT LIKE ? ESCAPE '\\'))",
						parentID, roots[0].ID, roots[0].ID, parentID, roots[0].DirPath, []string{"Movie", "Episode"},
						childPref+"%", childPref+"%/%", childPref+"%\\\\%",
					)
				} else {
					q = q.Where("items.library_id = ? AND items.id <> ? AND (items.parent_id = ? OR items.parent_id = ?)",
						parentID, roots[0].ID, roots[0].ID, parentID)
				}
			} else {
				// Direct children of the library: folders (Emby Folder items), movies,
				// series and box sets all hang off the library id. Legacy rows written
				// before parent ids were tracked keep parent_id = '' and are matched too.
				directFolderBrowse = true
				q = q.Where("items.library_id = ? AND (items.parent_id = ? OR items.parent_id = '')",
					parentID, parentID)
			}
		}
	} else if parentID != "" && parentID != "root" {
		// BoxSet members are linked through box_set_items instead of parent_id (both recursive and direct).
		var memberIDs []string
		if err := h.db.Read().Model(&model.BoxSetItem{}).
			Where("box_set_id = ?", parentID).
			Order("sort_idx ASC").
			Pluck("item_id", &memberIDs).Error; err == nil && len(memberIDs) > 0 {
			if recursive {
				q = q.Where("(items.id IN ? OR items.series_id IN ?)", memberIDs, memberIDs)
			} else {
				q = q.Where("items.id IN ?", memberIDs)
			}
		} else if pItem := h.getItemByID(parentID); pItem != nil {
			// Narrow by actual parent type so Postgres/SQLite uses idx_items_series_season_ep / idx_items_season_ep.
			switch pItem.Type {
			case "Series":
				if recursive || searchTerm != "" || containsCI(includeTypes, "Episode") {
					q = q.Where("items.series_id = ?", parentID)
				} else {
					q = q.Where("items.parent_id = ?", parentID)
				}
			case "Season":
				q = q.Where("items.season_id = ?", parentID)
			case "Folder":
				// Browsing a folder returns that folder's own children (sub folders,
				// movies, series...). Recursive/search requests walk the whole subtree,
				// which is expressed through the directory prefix we keep on every item.
				if recursive || searchTerm != "" {
					if pItem.DirPath != "" {
						q = q.Where("items.library_id = ? AND items.id <> ? AND (items.parent_id = ? OR items.dir_path = ? OR items.dir_path LIKE ? ESCAPE '\\')",
							pItem.LibraryID, parentID, parentID, pItem.DirPath, escapeSQLLike(dirChildPrefix(pItem.DirPath))+"%")
					} else {
						q = q.Where("items.library_id = ? AND items.parent_id = ?", pItem.LibraryID, parentID)
					}
				} else {
					// Direct children only: nested Folder items (matched by parent_id or
					// direct child dir_path), plus the media files whose directory is this
					// folder (an item can live in more than one place, so its parent id
					// alone is not enough).
					directFolderBrowse = true
					if pItem.DirPath != "" {
						childPref := escapeSQLLike(dirChildPrefix(pItem.DirPath))
						q = q.Where(
							"items.library_id = ? AND items.id <> ? AND (items.parent_id = ? OR (items.dir_path = ? AND items.type IN ?) OR (items.type = 'Folder' AND items.dir_path LIKE ? ESCAPE '\\' AND items.dir_path NOT LIKE ? ESCAPE '\\' AND items.dir_path NOT LIKE ? ESCAPE '\\'))",
							pItem.LibraryID, parentID, parentID, pItem.DirPath, []string{"Movie", "Episode"},
							childPref+"%", childPref+"%/%", childPref+"%\\\\%",
						)
					} else {
						q = q.Where("items.library_id = ? AND items.parent_id = ?", pItem.LibraryID, parentID)
					}
				}
			default:
				q = q.Where("items.parent_id = ?", parentID)
			}
		} else if recursive || searchTerm != "" || containsCI(includeTypes, "Episode") || containsCI(includeTypes, "Season") {
			q = q.Where("(items.library_id = ? OR items.parent_id = ? OR items.series_id = ? OR items.season_id = ?)",
				parentID, parentID, parentID, parentID)
		} else {
			q = q.Where("(items.parent_id = ? OR (items.library_id = ? AND items.parent_id = '' AND items.type IN ?))",
				parentID, parentID, []string{"Movie", "Series", "BoxSet"})
		}
	} else if !recursive && len(includeTypes) == 0 && searchTerm == "" && idsParam == "" {
		q = q.Where("items.type IN ?", []string{"Movie", "Series"})
	}

	wantFolder := !ignoreTypeFilters && (strings.EqualFold(isFolderParam, "true") || containsCI(filters, "IsFolder"))
	wantNotFolder := !ignoreTypeFilters && (strings.EqualFold(isFolderParam, "false") || containsCI(filters, "IsNotFolder"))
	preserveFoldersInBrowse := directFolderBrowse && !ignoreTypeFilters &&
		idsParam == "" && len(listItemIDs) == 0 &&
		!wantNotFolder && !containsCI(excludeTypes, "Folder")

	var deferredLibTypes []string
	if len(includeTypes) > 0 && !ignoreTypeFilters {
		expandedTypes := expandEmbyItemTypes(includeTypes)
		if preserveFoldersInBrowse && !containsCI(expandedTypes, "Folder") {
			expandedTypes = append(expandedTypes, "Folder")
		}
		if len(expandedTypes) == 1 {
			q = q.Where("items.type = ?", expandedTypes[0])
		} else if parentIsLibrary && !strings.EqualFold(queryCI(c, "CollapseBoxSetItems"), "true") && len(expandedTypes) <= 6 {
			// Deferred into buildItemsResp (cache misses only): narrows multi-type
			// library queries like Movie,Series to the type(s) present in parentID
			// via O(log N) EXISTS seeks so SQLite uses idx_items_browse_* instead
			// of scanning episodes through idx_items_lib_added_pick.
			deferredLibTypes = expandedTypes
		} else {
			q = q.Where("items.type IN ?", expandedTypes)
		}
	}
	if len(excludeTypes) > 0 && !ignoreTypeFilters {
		q = q.Where("items.type NOT IN ?", excludeTypes)
	}
	if len(mediaTypes) > 0 && !ignoreTypeFilters {
		if !containsCI(mediaTypes, "Video") {
			c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": startIndex, "HasMore": false})
			return
		}
		if preserveFoldersInBrowse {
			q = q.Where("items.type IN ?", []string{"Folder", "Movie", "Episode"})
		} else {
			q = q.Where("items.type IN ?", []string{"Movie", "Episode"})
		}
	}
	if wantFolder && !wantNotFolder {
		q = q.Where("items.type IN ?", []string{"Series", "Season", "BoxSet", "Folder"})
	} else if wantNotFolder && !wantFolder {
		q = q.Where("items.type NOT IN ?", []string{"Series", "Season", "BoxSet", "Folder"})
	}

	if searchTerm != "" {
		q = h.applyItemSearch(q, searchTerm)
	}
	if nameStartsWith != "" {
		prefix := escapeSQLLike(strings.ToLower(nameStartsWith)) + "%"
		q = q.Where("(LOWER(items.sort_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials LIKE ? ESCAPE '\\')", prefix, prefix)
	}
	if nameStartsWithOrGreater != "" {
		q = q.Where(sortNameExprFor(h.db.Dialect)+" >= ?", strings.ToLower(nameStartsWithOrGreater))
	}
	if nameLessThan != "" {
		q = q.Where(sortNameExprFor(h.db.Dialect)+" < ?", strings.ToLower(nameLessThan))
	}
	if len(years) > 0 {
		var yi []int
		for _, ys := range years {
			if n, err := strconv.Atoi(ys); err == nil {
				yi = append(yi, n)
			}
		}
		if len(yi) > 0 {
			q = q.Where("items.year IN ?", yi)
		}
	}
	if minRatingStr != "" {
		if mr, err := strconv.ParseFloat(minRatingStr, 64); err == nil && mr > 0 {
			q = q.Where("items.community_rating >= ?", mr)
		}
	}
	if len(officialRatings) > 0 {
		q = q.Where("items.official_rating IN ?", officialRatings)
	}
	if len(genres) > 0 {
		q = q.Where("items.id IN (SELECT item_id FROM item_genres WHERE genre IN ?)", genres)
	}
	if len(tags) > 0 {
		q = q.Where("items.id IN (SELECT item_id FROM item_tags WHERE tag IN ?)", tags)
	}
	if len(studios) > 0 {
		conds := make([]string, 0, len(studios))
		args := make([]any, 0, len(studios))
		for _, st := range studios {
			conds = append(conds, "LOWER(items.studios_json) LIKE ?")
			args = append(args, `%"`+strings.ToLower(st)+`"%`)
		}
		q = q.Where("("+strings.Join(conds, " OR ")+")", args...)
	}
	if len(personIDs) > 0 {
		q = q.Where("items.id IN (SELECT item_id FROM item_people WHERE person_id IN ?)", personIDs)
	}
	if personName != "" {
		q = q.Where("items.id IN (SELECT ip.item_id FROM item_people ip JOIN people pe ON pe.id = ip.person_id WHERE LOWER(pe.name) = ?)", strings.ToLower(personName))
	}

	// UserData filters.
	wantFav := strings.EqualFold(isFavorite, "true") || containsCI(filters, "IsFavorite")
	wantPlayed := strings.EqualFold(isPlayed, "true") || containsCI(filters, "IsPlayed")
	wantUnplayed := strings.EqualFold(isPlayed, "false") || containsCI(filters, "IsUnplayed")
	wantResumable := containsCI(filters, "IsResumable")

	// When a client queries Continue Watching via /Items?Filters=IsResumable without extra catalog
	// filters, reuse the same per-series deduplicated Resume query and ordering as /Items/Resume.
	if wantResumable && uid != "" &&
		!wantFav && !wantPlayed && !wantUnplayed &&
		idsParam == "" && len(excludeIDs) == 0 && searchTerm == "" &&
		nameStartsWith == "" && nameStartsWithOrGreater == "" && nameLessThan == "" &&
		len(genres) == 0 && len(tags) == 0 && len(studios) == 0 &&
		len(years) == 0 && len(officialRatings) == 0 && minRatingStr == "" &&
		len(personIDs) == 0 && personName == "" && isFolderParam == "" &&
		!strings.HasPrefix(parentID, "vlib-") {
		mask := parseDTOFields(fieldsRaw)
		out, total := h.buildResumeDTOsWithOpts(c.Request, p, visibleIDs, resumeQueryOpts{
			ParentID:     parentID,
			IncludeTypes: includeTypes,
			ExcludeTypes: excludeTypes,
			MediaTypes:   splitCSV(queryCI(c, "MediaTypes")),
			StartIndex:   startIndex,
			Limit:        limit,
			Mask:         mask,
			HasMask:      true,
			SkipNextUp:   strings.EqualFold(strings.TrimSpace(queryCI(c, "IncludeNextUp")), "false"),
		})
		if isFilmlyRequest(c, p) {
			applyFilmlyResumeCompatibility(out)
		}
		hasMore := int64(startIndex+len(out)) < total
		nextCursor := ""
		if hasMore {
			nextCursor = signCursor(h.auth.ImageSecret(), cursorPayload{
				Offset:    startIndex + len(out),
				Limit:     limit,
				ScopeHash: scopeHash,
				Exp:       time.Now().Add(15 * time.Minute).Unix(),
			})
			c.Header("X-Next-Cursor", nextCursor)
		}
		c.JSON(http.StatusOK, gin.H{
			"Items":            out,
			"TotalRecordCount": total,
			"StartIndex":       startIndex,
			"NextCursor":       nextCursor,
			"HasMore":          hasMore,
		})
		return
	}

	if uid != "" {
		if wantFav {
			q = q.Where("EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.is_favorite = ?)", uid, true)
		}
		if wantPlayed {
			q = q.Where("EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.played = ?)", uid, true)
		}
		if wantUnplayed {
			q = q.Where("NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.played = ?)", uid, true)
		}
		if wantResumable {
			if parentID == "" || parentID == "root" {
				resumeLibIDs, rlErr := h.filterLibraryIDsForSection(p, visibleIDs, "resume")
				if rlErr != nil {
					jsonErr(c, http.StatusInternalServerError, rlErr.Error())
					return
				}
				if len(resumeLibIDs) == 0 {
					q = q.Where("1 = 0")
				} else {
					q = q.Where("items.library_id IN ?", resumeLibIDs)
				}
			}
			rt := h.resumeThresholdsCtx(ctx)
			minDurTicks := int64(rt.MinResumeDurationSeconds) * ticksPerSecond
			minUnknownTicks := int64(rt.MinResumeUnknownSeconds) * ticksPerSecond
			q = q.Where(
				`EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.position_ticks > 0 AND ud.played = ? AND ud.hide_from_resume = ? AND ((items.runtime_ticks > 0 AND items.runtime_ticks >= ? AND ud.position_ticks * 100 >= items.runtime_ticks * ? AND ud.position_ticks * 100 < items.runtime_ticks * ?) OR (items.runtime_ticks <= 0 AND ud.position_ticks >= ?)))`,
				uid, false, false, minDurTicks, rt.MinResumePct, rt.MaxResumePct, minUnknownTicks,
			)
		}
	}

	// CollapseBoxSetItems (Jellyfin/Emby): hide movies/series that belong to a visible
	// collection and surface the collection itself instead.
	if strings.EqualFold(queryCI(c, "CollapseBoxSetItems"), "true") && searchTerm == "" && idsParam == "" &&
		!wantResumable && !wantFav && !wantPlayed && !wantUnplayed && !strings.HasPrefix(parentID, "vlib-") {
		var parentBoxSets int64
		if parentID != "" && parentID != "root" {
			_ = h.db.Read().Model(&model.BoxSet{}).Where("id = ?", parentID).Count(&parentBoxSets).Error
		}
		if parentBoxSets == 0 {
			memberQ := q.Session(&gorm.Session{}).Select("items.id")
			q = h.db.Read().Model(&model.Item{}).
				Where("items.soft_deleted_at IS NULL AND items.library_id IN ?", visibleIDs).
				Where("((items.id IN (?) AND NOT EXISTS (SELECT 1 FROM box_set_items bsi JOIN items bs ON bs.id = bsi.box_set_id AND bs.soft_deleted_at IS NULL AND bs.library_id IN ? WHERE bsi.item_id = items.id)) OR items.id IN (SELECT bsi2.box_set_id FROM box_set_items bsi2 WHERE bsi2.item_id IN (?)))",
					memberQ, visibleIDs, memberQ)
		}
	}

	sortByParam := sortByRaw
	sortOrderParam := sortOrderRaw
	if sortByParam == "" && defaultVirtualSort != "" {
		sortByParam = defaultVirtualSort
	}
	sortFields := splitCSV(sortByParam)
	mask := parseDTOFields(fieldsRaw)
	isRandomSort := containsCI(sortFields, "Random")
	if preserveFoldersInBrowse && searchTerm == "" && !wantResumable && !isRandomSort {
		if len(sortFields) == 0 {
			sortByParam = "IsFolder,SortName"
			sortFields = splitCSV(sortByParam)
		} else if !hasAnyCI(sortFields, "IsFolder") {
			sortByParam = "IsFolder," + sortByParam
			if len(splitCSV(sortOrderParam)) > 1 {
				sortOrderParam = "Ascending," + sortOrderParam
			}
			sortFields = splitCSV(sortByParam)
		}
	}
	hasCursor := strings.TrimSpace(queryCI(c, "Cursor")) != ""
	enableTotalCount := !strings.EqualFold(queryCI(c, "EnableTotalRecordCount"), "false")

	// Cache standard deterministic browse pages (non-Random, non-Search, non-Cursor) in CacheStore
	// keyed by library_revision + user_rev (+ credential hash when MediaSources are included)
	// so repeated library browsing is sub-millisecond across Web and Emby clients.
	delegated := caller == nil || p == nil || caller.User == nil || p.User == nil || caller.User.ID != p.User.ID
	strmScope := ""
	if mask.MediaSources || mask.Path {
		ctx, strmScope = h.captureSTRMCacheScope(ctx, c.Request)
	}
	credSuffix, credBypass := credentialCacheScope(caller, p, mask, delegated, strmScope)
	canCacheList := !isRandomSort && searchTerm == "" && !hasCursor && !wantResumable && !credBypass
	reqSnap := freezeRequest(c.Request)
	pSnap := freezePrincipal(p)
	buildItemsResp := func(ctx context.Context) (any, error) {
		req := reqSnap.WithContext(ctx)
		baseQ := q.Session(&gorm.Session{}).WithContext(ctx)
		if len(deferredLibTypes) > 0 {
			narrowed, nerr := h.filterPresentTypesForLibrary(ctx, parentID, deferredLibTypes)
			if nerr != nil {
				return nil, nerr
			}
			if len(narrowed) == 0 {
				return gin.H{
					"Items":            []any{},
					"TotalRecordCount": int64(0),
					"StartIndex":       startIndex,
					"NextCursor":       "",
					"HasMore":          false,
				}, nil
			}
			if len(narrowed) == 1 {
				baseQ = baseQ.Where("items.type = ?", narrowed[0])
			} else {
				baseQ = baseQ.Where("items.type IN ?", narrowed)
			}
		}
		var total int64
		if enableTotalCount {
			if err := baseQ.Session(&gorm.Session{}).Count(&total).Error; err != nil {
				return nil, err
			}
		}

		useUserDataSort := uid != "" && hasAnyCI(sortFields, "DatePlayed", "SeriesDatePlayed", "PlayCount", "IsPlayed", "IsUnplayed", "IsFavoriteOrLiked")
		useLatestEpisodeSort := hasAnyCI(sortFields, "DateLastContentAdded", "SeriesDateLastContentAdded", "DateLastEpisodeAdded")
		listQ := baseQ.Session(&gorm.Session{}).WithContext(ctx)
		if useUserDataSort || useLatestEpisodeSort {
			listQ = listQ.Select("items.*")
		}
		if useUserDataSort {
			listQ = listQ.Joins("LEFT JOIN user_data AS ud_sort ON ud_sort.item_id = items.id AND ud_sort.user_id = ?", uid)
		}
		if useLatestEpisodeSort {
			// Scope episode aggregation to the queried library/visible libraries so Postgres uses idx_items_ep_lib_series_added.
			if parentIsLibrary {
				listQ = listQ.Joins("LEFT JOIN (SELECT series_id, MAX(added_at) AS max_added_at FROM items WHERE library_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL GROUP BY series_id) AS ep_latest ON ep_latest.series_id = items.id", parentID)
			} else {
				listQ = listQ.Joins("LEFT JOIN (SELECT series_id, MAX(added_at) AS max_added_at FROM items WHERE library_id IN ? AND type = 'Episode' AND soft_deleted_at IS NULL GROUP BY series_id) AS ep_latest ON ep_latest.series_id = items.id", visibleIDs)
			}
		}
		var rows []model.Item
		if sortByParam == "" && searchTerm != "" {
			lowerTerm := strings.ToLower(searchTerm)
			prefixTerm := escapeSQLLike(lowerTerm) + "%"
			listQ = listQ.Order(gorm.Expr(
				"CASE WHEN LOWER(items.name) = ? OR LOWER(items.original_name) = ? THEN 0 WHEN LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.original_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials = ? THEN 1 WHEN items.pinyin_initials LIKE ? ESCAPE '\\' THEN 2 ELSE 3 END ASC, "+sortNameExprFor(h.db.Dialect)+" ASC, items.id ASC",
				lowerTerm, lowerTerm, prefixTerm, prefixTerm, lowerTerm, prefixTerm,
			))
		} else {
			orderClause := buildOrderClauseWithOpts(sortByParam, sortOrderParam, orderBuildOpts{
				Dialect:              h.db.Dialect,
				HasUserDataJoin:      useUserDataSort,
				HasLatestEpisodeJoin: useLatestEpisodeSort,
			})
			listQ = listQ.Order(orderClause)
		}
		if err := listQ.Offset(startIndex).Limit(limit).Find(&rows).Error; err != nil {
			return nil, err
		}

		out, derr := h.itemsToDTOsWithMaskErr(req, pSnap, rows, mask)
		if derr != nil {
			return nil, derr
		}
		if wantResumable {
			attachResumeSeriesArtwork(out)
			if isFilmlyRequestFor(req, pSnap) {
				applyFilmlyResumeCompatibility(out)
			}
		}
		if total == 0 && len(out) > 0 {
			total = int64(startIndex + len(out))
		}

		hasMore := int64(startIndex+len(out)) < total
		nextCursor := ""
		if hasMore {
			nextCursor = signCursor(h.auth.ImageSecretCtx(ctx), cursorPayload{
				Offset:    startIndex + len(out),
				Limit:     limit,
				ScopeHash: scopeHash,
				Exp:       time.Now().Add(15 * time.Minute).Unix(),
			})
			if !canCacheList {
				_ = nextCursor
			}
		}

		return gin.H{
			"Items":            out,
			"TotalRecordCount": total,
			"StartIndex":       startIndex,
			"NextCursor":       nextCursor,
			"HasMore":          hasMore,
		}, nil
	}

	if canCacheList {
		originSuffix := ""
		if mask.MediaSources {
			originSuffix = ":" + playback.PublicOrigin(c.Request, h.cfg.Server.PublicURL)
		}
		rawSig := strings.Join([]string{
			c.Request.URL.RawQuery,
			parentID,
			mask.cacheKey(),
			strconv.Itoa(startIndex),
			strconv.Itoa(limit),
			originSuffix,
		}, "|")
		sum := sha256.Sum256([]byte(rawSig))
		cacheUID := uid
		if cacheUID == "" {
			cacheUID = "anon"
		}
		snap, snapKeyErr := h.snapshotForKeys(ctx, p, cacheUID)
		if snapErr != nil {
			snapKeyErr = snapErr
		}
		cacheKey := ""
		if snapKeyErr == nil {
			cacheKey = dtoCacheVersion + ":items2:" + snap.LibraryRev + ":" + snap.UserRev + ":" + cacheUID + ":" + visibleIDsHash(visibleIDs) + ":" + snap.PolicyFP + ":" + snap.RuleVer + ":" + hex.EncodeToString(sum[:12]) + credSuffix
		}
		hook := func(raw []byte) {
			if nc := extractNextCursorFast(raw); nc != "" {
				c.Header("X-Next-Cursor", nc)
			}
		}
		h.handleCachedJSONStore(c, ctx, h.cacheStoreFor(mask.MediaSources || mask.Path), cacheKey, snapKeyErr, hotCacheTTL, hook, buildItemsResp)
		return
	}

	resp, err := buildItemsResp(ctx)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if hmap, ok := resp.(gin.H); ok {
		if nc, ok := hmap["NextCursor"].(string); ok && nc != "" {
			c.Header("X-Next-Cursor", nc)
		}
	}
	c.JSON(http.StatusOK, resp)
}

func (h *Handler) resolveGenreIDs(visibleIDs, ids []string) []string {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[strings.TrimSpace(id)] = true
	}
	var all []string
	_ = h.db.Read().Table("item_genres").
		Select("DISTINCT item_genres.genre").
		Joins("JOIN items ON items.id = item_genres.item_id").
		Where("items.library_id IN ? AND items.soft_deleted_at IS NULL", visibleIDs).
		Pluck("genre", &all).Error
	var out []string
	for _, g := range all {
		numStr := strconv.FormatInt(stableNumericID("genre", g), 10)
		if wanted[numStr] || wanted["genre-"+g] || wanted[g] {
			out = append(out, g)
		}
	}
	return out
}

func (h *Handler) resolveTagIDs(visibleIDs, ids []string) []string {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[strings.TrimSpace(id)] = true
	}
	var all []string
	_ = h.db.Read().Table("item_tags").
		Select("DISTINCT item_tags.tag").
		Joins("JOIN items ON items.id = item_tags.item_id").
		Where("items.library_id IN ? AND items.soft_deleted_at IS NULL", visibleIDs).
		Pluck("tag", &all).Error
	var out []string
	for _, t := range all {
		numStr := strconv.FormatInt(stableNumericID("tag", t), 10)
		if wanted[numStr] || wanted["tag-"+t] || wanted[t] {
			out = append(out, t)
		}
	}
	return out
}

func (h *Handler) resolveStudioIDs(visibleIDs, ids []string) []string {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[strings.TrimSpace(id)] = true
	}
	all, _ := h.collectStudioNames(context.Background(), visibleIDs, "")
	var out []string
	for _, st := range all {
		numStr := strconv.FormatInt(stableNumericID("studio", st), 10)
		if wanted[numStr] || wanted["studio-"+st] || wanted[st] {
			out = append(out, st)
		}
	}
	return out
}

func (h *Handler) GetItemDetail(c *gin.Context) {
	p := getPrincipal(c)
	uidParam := c.Param("userId")
	if uidParam == "" {
		uidParam = queryCI(c, "UserId")
	}
	resolvedP, ok := h.resolveScopedPrincipal(c, p, uidParam)
	if !ok {
		return
	}
	p = resolvedP
	itemID := c.Param("itemId")

	// Check if itemID is a VirtualLibrary ID.
	if strings.HasPrefix(itemID, "vlib-") {
		var vl model.VirtualLibrary
		if err := h.db.Gorm.Where("id = ? AND enabled = ?", itemID, true).First(&vl).Error; err == nil {
			c.JSON(http.StatusOK, h.virtualLibraryViewDTO(&vl, p))
			return
		}
	}

	// Check if itemID is a Library ID (some clients request /Items/{libraryId}).
	var lib model.Library
	if err := h.db.Gorm.Where("id = ?", itemID).First(&lib).Error; err == nil {
		if !h.auth.CanAccessLibrary(p, lib.ID) {
			jsonErr(c, http.StatusNotFound, "library not found")
			return
		}
		c.JSON(http.StatusOK, h.libraryViewDTO(&lib, p))
		return
	}

	var item model.Item
	if err := h.db.Gorm.Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		// Standard Emby clients (Yamby, Emby Official, Infuse, etc.) also fetch Person details via /Users/:userId/Items/:personId.
		var pr model.Person
		if pErr := h.db.Gorm.Where("id = ?", itemID).First(&pr).Error; pErr == nil {
			if !h.canAccessPerson(p, pr.ID) {
				jsonErr(c, http.StatusNotFound, "item not found")
				return
			}
			c.JSON(http.StatusOK, h.personDTO(c.Request.Context(), p, &pr, h.embyMetadataDir(), h.canLookupTMDBPortraits(), nil))
			return
		}
		jsonErr(c, http.StatusNotFound, "item not found")
		return
	}
	if !h.auth.CanAccessLibrary(p, item.LibraryID) {
		jsonErr(c, http.StatusNotFound, "item not found")
		return
	}
	if h.mediainfo != nil {
		h.mediainfo.OnItemDetailViewed(&item)
	}
	dto, dtoErr := h.itemDTOErr(c.Request, p, &item, true)
	if dtoErr != nil {
		jsonErr(c, http.StatusInternalServerError, dtoErr.Error())
		return
	}
	if selectedSourceID := strings.TrimSpace(queryCI(c, "MediaSourceId")); selectedSourceID != "" {
		applySelectedMediaSourceToItemDTO(dto, item.ID, selectedSourceID)
	}
	c.JSON(http.StatusOK, dto)
}

func (h *Handler) GetLatest(c *gin.Context) {
	caller := getPrincipal(c)
	uidScope := c.Param("userId")
	if uidScope == "" {
		uidScope = queryCI(c, "UserId")
	}
	resolvedP, ok := h.resolveScopedPrincipal(c, caller, uidScope)
	if !ok {
		return
	}
	p := resolvedP
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, []any{})
		return
	}
	parentID := queryCI(c, "ParentId")
	limit := queryIntCI(c, "Limit", 20)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	includeTypesRaw := queryCI(c, "IncludeItemTypes")
	isPlayed := queryCI(c, "IsPlayed")
	mask := parseDTOFields(queryAllCI(c, "Fields"))

	uid := "anon"
	if p != nil && p.User != nil {
		uid = p.User.ID
	}
	originSuffix := ""
	if mask.MediaSources {
		originSuffix = ":" + playback.PublicOrigin(c.Request, h.cfg.Server.PublicURL)
	}
	start := time.Now()
	ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), p, uid)
	if snapErr != nil {
		ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
	}
	cacheKey, kerr := h.latestCacheKey(ctx, p, uid, visibleIDs, parentID, limit, includeTypesRaw, isPlayed, mask, originSuffix)
	if snapErr != nil {
		kerr = snapErr
	}
	pSnap := freezePrincipal(p)
	reqSnap := freezeRequest(c.Request)
	hook := func(raw []byte) {
		addServerTiming(c, "latest", time.Since(start))
	}
	build := func(ctx context.Context) (any, error) {
		// Per Emby spec, /Items/Latest returns a plain JSON array.
		return h.buildLatestPayload(reqSnap.WithContext(ctx), pSnap, visibleIDs, parentID, limit, includeTypesRaw, isPlayed, mask)
	}
	delegated := caller == nil || p == nil || caller.User == nil || p.User == nil || caller.User.ID != p.User.ID
	strmScope := ""
	if mask.MediaSources || mask.Path {
		ctx, strmScope = h.captureSTRMCacheScope(ctx, c.Request)
	}
	credSuffix, credBypass := credentialCacheScope(caller, p, mask, delegated, strmScope)
	if credBypass {
		h.writeDirectJSON(c, ctx, hook, build)
		return
	}
	if cacheKey != "" {
		cacheKey += credSuffix
	}
	h.handleCachedJSONStore(c, ctx, h.cacheStoreFor(mask.MediaSources || mask.Path), cacheKey, kerr, hotCacheTTL, hook, build)
}

func (h *Handler) GetResume(c *gin.Context) {
	caller := getPrincipal(c)
	uidScope := c.Param("userId")
	if uidScope == "" {
		uidScope = queryCI(c, "UserId")
	}
	resolvedP, ok := h.resolveScopedPrincipal(c, caller, uidScope)
	if !ok {
		return
	}
	p := resolvedP
	// Continue Watching is per-user state; API-key callers must still resolve the
	// scoped user or every resume entry disappears for them.
	if p == nil || p.User == nil {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	parentID := queryCI(c, "ParentId")
	startIndex := queryIntCI(c, "StartIndex", 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := queryIntCI(c, "Limit", 20)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	includeTypesRaw := queryCI(c, "IncludeItemTypes")
	excludeTypesRaw := queryCI(c, "ExcludeItemTypes")
	mediaTypesRaw := queryCI(c, "MediaTypes")
	includeNextUpRaw := queryCI(c, "IncludeNextUp")
	skipNextUp := strings.EqualFold(strings.TrimSpace(includeNextUpRaw), "false")
	mask := parseDTOFields(queryAllCI(c, "Fields"))
	filmlyMode := isFilmlyRequest(c, p)

	originSuffix := ""
	if mask.MediaSources {
		originSuffix = ":" + playback.PublicOrigin(c.Request, h.cfg.Server.PublicURL)
	}
	start := time.Now()
	opts := resumeQueryOpts{
		ParentID:     parentID,
		IncludeTypes: splitCSV(includeTypesRaw),
		ExcludeTypes: splitCSV(excludeTypesRaw),
		MediaTypes:   splitCSV(mediaTypesRaw),
		StartIndex:   startIndex,
		Limit:        limit,
		Mask:         mask,
		HasMask:      true,
		SkipNextUp:   skipNextUp,
	}
	ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), p, p.User.ID)
	if snapErr != nil {
		ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
	}
	cacheKey, kerr := h.resumeCacheKey(ctx, p, p.User.ID, visibleIDs, parentID, startIndex, limit, includeTypesRaw, excludeTypesRaw, mediaTypesRaw, includeNextUpRaw, mask, filmlyMode, originSuffix)
	if snapErr != nil {
		kerr = snapErr
	}
	pSnap := freezePrincipal(p)
	reqSnap := freezeRequest(c.Request)
	hook := func(raw []byte) {
		addServerTiming(c, "resume", time.Since(start))
	}
	build := func(ctx context.Context) (any, error) {
		return h.buildResumePayload(reqSnap.WithContext(ctx), pSnap, visibleIDs, opts, filmlyMode)
	}
	delegated := caller == nil || p == nil || caller.User == nil || p.User == nil || caller.User.ID != p.User.ID
	strmScope := ""
	if mask.MediaSources || mask.Path {
		ctx, strmScope = h.captureSTRMCacheScope(ctx, c.Request)
	}
	credSuffix, credBypass := credentialCacheScope(caller, p, mask, delegated, strmScope)
	if credBypass {
		h.writeDirectJSON(c, ctx, hook, build)
		return
	}
	if cacheKey != "" {
		cacheKey += credSuffix
	}
	h.handleCachedJSONStore(c, ctx, h.cacheStoreFor(mask.MediaSources || mask.Path), cacheKey, kerr, hotCacheTTL, hook, build)
}

func (h *Handler) GetSeasons(c *gin.Context) {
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
	seriesID := c.Param("seriesId")
	series := h.getItemByID(seriesID)
	if series == nil || !h.auth.CanAccessLibrary(p, series.LibraryID) {
		jsonErr(c, http.StatusNotFound, "series not found")
		return
	}
	visibleIDs, verr := h.auth.VisibleLibraryIDs(p)
	if verr != nil {
		jsonErr(c, http.StatusInternalServerError, verr.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	startIndex := queryIntCI(c, "StartIndex", 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := queryIntCI(c, "Limit", 500)
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	q := h.db.Read().Model(&model.Item{}).
		Where("series_id = ? AND type = ? AND soft_deleted_at IS NULL AND library_id IN ?", seriesID, "Season", visibleIDs)
	var total int64
	if err := q.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	var seasons []model.Item
	if err := q.Session(&gorm.Session{}).Order("season_num ASC").Offset(startIndex).Limit(limit).Find(&seasons).Error; err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	out, derr := h.itemsToDTOsWithMaskErr(c.Request, p, seasons, parseDTOFields(queryAllCI(c, "Fields")))
	if derr != nil {
		jsonErr(c, http.StatusInternalServerError, derr.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"Items": out, "TotalRecordCount": total, "StartIndex": startIndex})
}

func (h *Handler) GetEpisodes(c *gin.Context) {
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
	visibleIDs, verr := h.auth.VisibleLibraryIDs(p)
	if verr != nil {
		jsonErr(c, http.StatusInternalServerError, verr.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}

	// Emby / Jellyfin compatibility: clients like Yamby open an Episode detail page and call
	// GET /Shows/{seasonId}/Episodes?SeasonId={seasonId}. Prioritize SeasonId (matching Jellyfin
	// TvShowsController.GetEpisodes & MediaStationGo), and also allow path :seriesId to be a Season
	// or Episode ID directly instead of strictly requiring series_id = :seriesId.
	seasonIDParam := strings.TrimSpace(queryCI(c, "SeasonId"))
	pathID := strings.TrimSpace(c.Param("seriesId"))

	var q *gorm.DB
	if seasonIDParam != "" {
		seasonItem := h.getItemByID(seasonIDParam)
		if seasonItem == nil || !h.auth.CanAccessLibrary(p, seasonItem.LibraryID) {
			jsonErr(c, http.StatusNotFound, "season not found")
			return
		}
		q = h.db.Read().Model(&model.Item{}).Where("season_id = ? AND type = ? AND soft_deleted_at IS NULL AND library_id IN ?", seasonItem.ID, "Episode", visibleIDs)
	} else {
		target := h.getItemByID(pathID)
		if target == nil || !h.auth.CanAccessLibrary(p, target.LibraryID) {
			jsonErr(c, http.StatusNotFound, "series not found")
			return
		}
		switch target.Type {
		case "Season":
			q = h.db.Read().Model(&model.Item{}).Where("season_id = ? AND type = ? AND soft_deleted_at IS NULL AND library_id IN ?", target.ID, "Episode", visibleIDs)
		case "Episode":
			if target.SeasonID != "" {
				q = h.db.Read().Model(&model.Item{}).Where("season_id = ? AND type = ? AND soft_deleted_at IS NULL AND library_id IN ?", target.SeasonID, "Episode", visibleIDs)
			} else if target.SeriesID != "" {
				q = h.db.Read().Model(&model.Item{}).Where("series_id = ? AND type = ? AND soft_deleted_at IS NULL AND library_id IN ?", target.SeriesID, "Episode", visibleIDs)
			} else {
				q = h.db.Read().Model(&model.Item{}).Where("id = ? AND soft_deleted_at IS NULL AND library_id IN ?", target.ID, visibleIDs)
			}
		default:
			q = h.db.Read().Model(&model.Item{}).Where("series_id = ? AND type = ? AND soft_deleted_at IS NULL AND library_id IN ?", target.ID, "Episode", visibleIDs)
			if snum := queryCI(c, "Season"); snum != "" {
				if n, err := strconv.Atoi(snum); err == nil {
					q = q.Where("season_num = ?", n)
				}
			}
		}
	}
	startIndex := queryIntCI(c, "StartIndex", 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := queryIntCI(c, "Limit", 2000)
	if limit <= 0 || limit > 10000 {
		limit = 2000
	}
	var total int64
	if err := q.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	var eps []model.Item
	epOrder := "season_num ASC, episode_num ASC, LOWER(sort_name) ASC, id ASC"
	if containsCI(splitCSV(queryAllCI(c, "SortBy")), "Random") {
		epOrder = "RANDOM()"
	}
	if err := q.Session(&gorm.Session{}).Order(epOrder).Offset(startIndex).Limit(limit).Find(&eps).Error; err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	out, derr := h.itemsToDTOsWithMaskErr(c.Request, p, eps, parseDTOFields(queryAllCI(c, "Fields")))
	if derr != nil {
		jsonErr(c, http.StatusInternalServerError, derr.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"Items": out, "TotalRecordCount": total, "StartIndex": startIndex})
}

func (h *Handler) GetNextUp(c *gin.Context) {
	caller := getPrincipal(c)
	uidScope := c.Param("userId")
	if uidScope == "" {
		uidScope = queryCI(c, "UserId")
	}
	resolvedP, ok := h.resolveScopedPrincipal(c, caller, uidScope)
	if !ok {
		return
	}
	p := resolvedP
	// Next Up is per-user state; resolve the scoped user for API-key principals
	// the same way GetResume does, otherwise integrations see an empty rail.
	if p == nil || p.User == nil {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	parentID := queryCI(c, "ParentId")
	seriesID := queryCI(c, "SeriesId")
	startIndex := queryIntCI(c, "StartIndex", 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := queryIntCI(c, "Limit", 20)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	mask := parseDTOFields(queryAllCI(c, "Fields"))

	originSuffix := ""
	if mask.MediaSources {
		originSuffix = ":" + playback.PublicOrigin(c.Request, h.cfg.Server.PublicURL)
	}
	start := time.Now()
	ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), p, p.User.ID)
	if snapErr != nil {
		ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
	}
	cacheKey, kerr := h.nextUpCacheKey(ctx, p, p.User.ID, visibleIDs, parentID, seriesID, startIndex, limit, mask, originSuffix)
	if snapErr != nil {
		kerr = snapErr
	}
	pSnap := freezePrincipal(p)
	reqSnap := freezeRequest(c.Request)
	hook := func(raw []byte) {
		addServerTiming(c, "nextup", time.Since(start))
	}
	build := func(ctx context.Context) (any, error) {
		return h.buildNextUpPayload(reqSnap.WithContext(ctx), pSnap, visibleIDs, parentID, seriesID, startIndex, limit, mask)
	}
	delegated := caller == nil || p == nil || caller.User == nil || p.User == nil || caller.User.ID != p.User.ID
	strmScope := ""
	if mask.MediaSources || mask.Path {
		ctx, strmScope = h.captureSTRMCacheScope(ctx, c.Request)
	}
	credSuffix, credBypass := credentialCacheScope(caller, p, mask, delegated, strmScope)
	if credBypass {
		h.writeDirectJSON(c, ctx, hook, build)
		return
	}
	if cacheKey != "" {
		cacheKey += credSuffix
	}
	h.handleCachedJSONStore(c, ctx, h.cacheStoreFor(mask.MediaSources || mask.Path), cacheKey, kerr, hotCacheTTL, hook, build)
}

func (h *Handler) GetSimilar(c *gin.Context) {
	caller := getPrincipal(c)
	uidScope := c.Param("userId")
	if uidScope == "" {
		uidScope = queryCI(c, "UserId")
	}
	p, ok := h.resolveScopedPrincipal(c, caller, uidScope)
	if !ok {
		return
	}
	itemID := c.Param("itemId")
	if itemID == "" {
		itemID = c.Param("seriesId")
	}
	item := h.getItemByID(itemID)
	if item == nil || !h.auth.CanAccessLibrary(p, item.LibraryID) {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}

	limit := queryIntCI(c, "Limit", 12)
	if limit <= 0 {
		limit = 12
	}
	if limit > 100 {
		limit = 100
	}

	mask := parseDTOFields(queryAllCI(c, "Fields"))
	uid := "anon"
	if p != nil && p.User != nil {
		uid = p.User.ID
	}
	excludeParam := queryAllCI(c, "ExcludeItemIds")
	ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), p, uid)
	if snapErr != nil {
		ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
	}
	snap, snapKeyErr := h.snapshotForKeys(ctx, p, uid)
	if snapErr != nil {
		snapKeyErr = snapErr
	}
	originSuffix := ""
	if mask.MediaSources {
		originSuffix = ":" + playback.PublicOrigin(c.Request, h.cfg.Server.PublicURL)
	}
	delegated := caller == nil || p == nil || caller.User == nil || p.User == nil || caller.User.ID != p.User.ID
	strmScope := ""
	if mask.MediaSources || mask.Path {
		ctx, strmScope = h.captureSTRMCacheScope(ctx, c.Request)
	}
	credSuffix, credBypass := credentialCacheScope(caller, p, mask, delegated, strmScope)
	simCacheKey := ""
	if snapKeyErr == nil {
		simCacheKey = dtoCacheVersion + ":similar:" + snap.LibraryRev + ":" + snap.UserRev + ":" + uid + ":" + visibleIDsHash(visibleIDs) + ":" + snap.PolicyFP + ":" + snap.RuleVer + ":" + item.ID + ":" + strconv.Itoa(limit) + ":" + excludeParam + ":" + mask.cacheKey() + originSuffix + credSuffix
	}
	pSnap := freezePrincipal(p)
	reqSnap := freezeRequest(c.Request)
	build := func(bctx context.Context) (any, error) {
		return h.buildSimilarResponseE(reqSnap.WithContext(bctx), pSnap, item, visibleIDs, limit, splitCSV(excludeParam), mask)
	}
	if credBypass {
		h.writeDirectJSON(c, ctx, nil, build)
		return
	}
	h.handleCachedJSONStore(c, ctx, h.cacheStoreFor(mask.MediaSources || mask.Path), simCacheKey, snapKeyErr, hotCacheTTL, nil, build)
}

func (h *Handler) buildSimilarResponse(r *http.Request, p *auth.Principal, item *model.Item, visibleIDs []string, limit int, extraExclude []string, mask dtoFieldMask) gin.H {
	out, _ := h.buildSimilarResponseE(r, p, item, visibleIDs, limit, extraExclude, mask)
	if out == nil {
		return gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0}
	}
	return out
}

func (h *Handler) buildSimilarResponseE(r *http.Request, p *auth.Principal, item *model.Item, visibleIDs []string, limit int, extraExclude []string, mask dtoFieldMask) (gin.H, error) {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	// Emby official behavior: Episode and Season detail pages recommend similar Series (never Episodes/Seasons),
	// and always exclude the episode's/season's own parent Series.
	targetItem := item
	targetType := item.Type
	if item.Type == "Episode" || item.Type == "Season" {
		targetType = "Series"
		if series := h.resolveParentSeriesCtx(ctx, item); series != nil {
			targetItem = series
		}
	}
	rdb := h.db.Read().WithContext(ctx)

	preferLibID := item.LibraryID
	if targetItem != nil && targetItem.LibraryID != "" {
		preferLibID = targetItem.LibraryID
	}

	// Isolate hidden / excluded libraries:
	// - When viewing an item in a normal library, never leak items from Hidden, !ShowInMyMedia, or MyMediaExcludes libraries.
	// - When viewing an item inside a hidden/excluded library, keep recommendations strictly within that same library.
	var userCfg UserConfiguration
	if p != nil && p.User != nil {
		cfg, cfgErr := h.loadUserConfigCtx(ctx, p.User.ID)
		if cfgErr != nil {
			return nil, cfgErr
		}
		userCfg = cfg
	}
	myMediaExc := idSliceToSet(userCfg.MyMediaExcludes)
	var visibleLibs []model.Library
	if err := rdb.Select("id, hidden, show_in_my_media").Where("id IN ?", visibleIDs).Find(&visibleLibs).Error; err != nil {
		return nil, err
	}
	isLibHidden := func(l model.Library) bool {
		return l.Hidden || !l.ShowInMyMedia || myMediaExc[l.ID]
	}
	targetIsHidden := myMediaExc[preferLibID]
	for _, l := range visibleLibs {
		if l.ID == preferLibID {
			targetIsHidden = isLibHidden(l)
			break
		}
	}
	var candidateLibIDs []string
	if targetIsHidden {
		candidateLibIDs = []string{preferLibID}
	} else {
		for _, l := range visibleLibs {
			if !isLibHidden(l) {
				candidateLibIDs = append(candidateLibIDs, l.ID)
			}
		}
		if len(candidateLibIDs) == 0 && preferLibID != "" {
			candidateLibIDs = []string{preferLibID}
		}
	}

	excludeSet := map[string]bool{item.ID: true}
	if targetItem != nil && targetItem.ID != "" {
		excludeSet[targetItem.ID] = true
	}
	for _, eid := range extraExclude {
		excludeSet[eid] = true
	}
	excludeIDs := make([]string, 0, len(excludeSet))
	for eid := range excludeSet {
		excludeIDs = append(excludeIDs, eid)
	}
	hidePlayed := p != nil && p.User != nil && userCfg.HidePlayedInMoreLikeThis
	playedSet := map[string]bool{}
	if hidePlayed {
		var playedIDs []string
		if err := rdb.Model(&model.UserData{}).
			Where("user_id = ? AND played = ?", p.User.ID, true).
			Pluck("item_id", &playedIDs).Error; err != nil {
			return nil, err
		}
		for _, pid := range playedIDs {
			playedSet[pid] = true
		}
	}

	scores := make(map[string]int, 128)
	genreMatchCounts := make(map[string]int, 128)
	addScore := func(id string, delta int) {
		if id == "" || excludeSet[id] || playedSet[id] {
			return
		}
		scores[id] += delta
	}

	var targetGenres []string
	if targetItem != nil {
		// 1. Same BoxSet / Collection siblings (+120).
		var boxIDs []string
		if err := rdb.Model(&model.BoxSetItem{}).Where("item_id = ?", targetItem.ID).Pluck("box_set_id", &boxIDs).Error; err != nil {
			return nil, err
		}
		if len(boxIDs) > 0 {
			var siblingIDs []string
			if err := rdb.Table("box_set_items bs").
				Select("DISTINCT bs.item_id").
				Joins("JOIN items i ON i.id = bs.item_id").
				Where("bs.box_set_id IN ? AND i.library_id IN ? AND i.type = ? AND i.id NOT IN ? AND i.soft_deleted_at IS NULL",
					boxIDs, candidateLibIDs, targetType, excludeIDs).
				Pluck("bs.item_id", &siblingIDs).Error; err != nil {
				return nil, err
			}
			for _, sid := range siblingIDs {
				addScore(sid, 120)
			}
		}

		// 2. Shared Directors (+50), Writers (+25), and top-billed Cast (+18).
		type targetPersonRow struct {
			PersonID string
			RoleType string
		}
		var tPeople []targetPersonRow
		if err := rdb.Table("item_people").
			Select("person_id, role_type").
			Where("item_id = ? AND role_type IN ?", targetItem.ID, []string{"Director", "Writer", "Actor", "GuestStar"}).
			Order("sort_idx ASC, person_id ASC").
			Scan(&tPeople).Error; err != nil {
			return nil, err
		}
		var directorIDs, writerIDs, actorIDs []string
		seenP := map[string]bool{}
		for _, tp := range tPeople {
			key := tp.RoleType + ":" + tp.PersonID
			if tp.PersonID == "" || seenP[key] {
				continue
			}
			seenP[key] = true
			switch tp.RoleType {
			case "Director":
				if len(directorIDs) < 3 {
					directorIDs = append(directorIDs, tp.PersonID)
				}
			case "Writer":
				if len(writerIDs) < 3 {
					writerIDs = append(writerIDs, tp.PersonID)
				}
			case "Actor", "GuestStar":
				if len(actorIDs) < 10 {
					actorIDs = append(actorIDs, tp.PersonID)
				}
			}
		}
		type itemCntRow struct {
			ItemID string
			Cnt    int
		}
		scoreByPeople := func(personIDs []string, roles []string, weight int) error {
			if len(personIDs) == 0 {
				return nil
			}
			var hits []itemCntRow
			if err := rdb.Table("item_people ip").
				Select("ip.item_id AS item_id, COUNT(DISTINCT ip.person_id) AS cnt").
				Joins("JOIN items i ON i.id = ip.item_id").
				Where("ip.person_id IN ? AND ip.role_type IN ? AND i.library_id IN ? AND i.type = ? AND i.id NOT IN ? AND i.soft_deleted_at IS NULL",
					personIDs, roles, candidateLibIDs, targetType, excludeIDs).
				Group("ip.item_id").
				Order("cnt DESC").
				Limit(200).
				Scan(&hits).Error; err != nil {
				return err
			}
			for _, h := range hits {
				addScore(h.ItemID, h.Cnt*weight)
			}
			return nil
		}
		if err := scoreByPeople(directorIDs, []string{"Director"}, 50); err != nil {
			return nil, err
		}
		if err := scoreByPeople(writerIDs, []string{"Writer"}, 25); err != nil {
			return nil, err
		}
		if err := scoreByPeople(actorIDs, []string{"Actor", "GuestStar"}, 18); err != nil {
			return nil, err
		}

		// 3. Shared Tags (+20 each).
		var targetTags []string
		if err := rdb.Model(&model.ItemTag{}).Where("item_id = ?", targetItem.ID).Pluck("tag", &targetTags).Error; err != nil {
			return nil, err
		}
		if len(targetTags) > 0 {
			var hits []itemCntRow
			if err := rdb.Table("item_tags it").
				Select("it.item_id AS item_id, COUNT(DISTINCT it.tag) AS cnt").
				Joins("JOIN items i ON i.id = it.item_id").
				Where("it.tag IN ? AND i.library_id IN ? AND i.type = ? AND i.id NOT IN ? AND i.soft_deleted_at IS NULL",
					targetTags, candidateLibIDs, targetType, excludeIDs).
				Group("it.item_id").
				Order("cnt DESC").
				Limit(300).
				Scan(&hits).Error; err != nil {
				return nil, err
			}
			for _, h := range hits {
				addScore(h.ItemID, h.Cnt*20)
			}
		}

		// 4. Shared Genres (+15 each, plus +10 exact-set bonus when >= 2 genres all match).
		if err := rdb.Model(&model.ItemGenre{}).Where("item_id = ?", targetItem.ID).Pluck("genre", &targetGenres).Error; err != nil {
			return nil, err
		}
		if len(targetGenres) > 0 {
			var hits []itemCntRow
			if err := rdb.Table("item_genres ig").
				Select("ig.item_id AS item_id, COUNT(DISTINCT ig.genre) AS cnt").
				Joins("JOIN items i ON i.id = ig.item_id").
				Where("ig.genre IN ? AND i.library_id IN ? AND i.type = ? AND i.id NOT IN ? AND i.soft_deleted_at IS NULL",
					targetGenres, candidateLibIDs, targetType, excludeIDs).
				Group("ig.item_id").
				Order(gorm.Expr("cnt DESC, CASE WHEN i.library_id = ? THEN 0 ELSE 1 END ASC, i.community_rating DESC", preferLibID)).
				Limit(300).
				Scan(&hits).Error; err != nil {
				return nil, err
			}
			for _, h := range hits {
				genreMatchCounts[h.ItemID] = h.Cnt
				bonus := h.Cnt * 15
				if len(targetGenres) >= 2 && h.Cnt == len(targetGenres) {
					bonus += 10
				}
				addScore(h.ItemID, bonus)
			}
		}
	}

	// Pick top scored candidate IDs and refine with library/studio/country/year similarity.
	type scoredID struct {
		id    string
		score int
	}
	rankedIDs := make([]scoredID, 0, len(scores))
	for id, sc := range scores {
		if sc > 0 {
			rankedIDs = append(rankedIDs, scoredID{id: id, score: sc})
		}
	}
	sort.Slice(rankedIDs, func(i, j int) bool {
		if rankedIDs[i].score != rankedIDs[j].score {
			return rankedIDs[i].score > rankedIDs[j].score
		}
		return rankedIDs[i].id < rankedIDs[j].id
	})
	poolSize := limit * 4
	if poolSize < 80 {
		poolSize = 80
	}
	if len(rankedIDs) > poolSize {
		rankedIDs = rankedIDs[:poolSize]
	}

	var rows []model.Item
	if len(rankedIDs) > 0 {
		poolIDs := make([]string, len(rankedIDs))
		for i, r := range rankedIDs {
			poolIDs[i] = r.id
		}
		var candidates []model.Item
		if err := rdb.Model(&model.Item{}).
			Where("id IN ? AND library_id IN ? AND type = ? AND soft_deleted_at IS NULL", poolIDs, candidateLibIDs, targetType).
			Find(&candidates).Error; err != nil {
			return nil, err
		}

		targetStudios := stringSetFromJSON(targetItem.StudiosJSON)
		targetCountries := stringSetFromJSON(targetItem.ProductionLocationsJSON)

		type scoredItem struct {
			item  model.Item
			score int
		}
		scored := make([]scoredItem, 0, len(candidates))
		for _, cand := range candidates {
			if excludeSet[cand.ID] || playedSet[cand.ID] {
				continue
			}
			sc := scores[cand.ID]
			if cand.LibraryID == preferLibID {
				sc += 12
			}
			if len(targetStudios) > 0 && cand.StudiosJSON != "" {
				matched := overlapCountJSON(cand.StudiosJSON, targetStudios)
				if matched > 2 {
					matched = 2
				}
				sc += matched * 10
			}
			if len(targetCountries) > 0 && cand.ProductionLocationsJSON != "" {
				matched := overlapCountJSON(cand.ProductionLocationsJSON, targetCountries)
				if matched > 2 {
					matched = 2
				}
				sc += matched * 8
			}
			if targetItem != nil && targetItem.Year > 0 && cand.Year > 0 {
				diff := targetItem.Year - cand.Year
				if diff < 0 {
					diff = -diff
				}
				if diff <= 3 {
					sc += 6
				} else if diff <= 8 {
					sc += 3
				}
			}
			scored = append(scored, scoredItem{item: cand, score: sc})
		}
		sort.Slice(scored, func(i, j int) bool {
			if scored[i].score != scored[j].score {
				return scored[i].score > scored[j].score
			}
			if genreMatchCounts[scored[i].item.ID] != genreMatchCounts[scored[j].item.ID] {
				return genreMatchCounts[scored[i].item.ID] > genreMatchCounts[scored[j].item.ID]
			}
			if scored[i].item.CommunityRating != scored[j].item.CommunityRating {
				return scored[i].item.CommunityRating > scored[j].item.CommunityRating
			}
			if !scored[i].item.AddedAt.Equal(scored[j].item.AddedAt) {
				return scored[i].item.AddedAt.After(scored[j].item.AddedAt)
			}
			return scored[i].item.ID < scored[j].item.ID
		})
		for _, s := range scored {
			rows = append(rows, s.item)
			excludeSet[s.item.ID] = true
			if len(rows) >= limit {
				break
			}
		}
	}

	// Only backfill from the SAME library when genuinely similar matches are fewer than limit
	// (never pad with unrelated items from other or hidden libraries).
	if len(rows) < limit && preferLibID != "" {
		rem := limit - len(rows)
		backfillExclude := make([]string, 0, len(excludeSet))
		for eid := range excludeSet {
			backfillExclude = append(backfillExclude, eid)
		}
		var fallback []model.Item
		fbQ := rdb.Model(&model.Item{}).
			Where("items.library_id = ? AND items.type = ? AND items.id NOT IN ? AND items.soft_deleted_at IS NULL",
				preferLibID, targetType, backfillExclude)
		if hidePlayed {
			fbQ = fbQ.Where("NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.played = ?)", p.User.ID, true)
		}
		if err := fbQ.Order("items.community_rating DESC, items.added_at DESC, items.id ASC").
			Limit(rem).
			Find(&fallback).Error; err != nil {
			return nil, err
		}
		rows = append(rows, fallback...)
	}

	out, derr := h.itemsToDTOsWithMaskErr(r, p, rows, mask)
	if derr != nil {
		return nil, derr
	}
	return gin.H{"Items": out, "TotalRecordCount": len(out), "StartIndex": 0}, nil
}

func stringSetFromJSON(raw string) map[string]bool {
	if strings.TrimSpace(raw) == "" || raw == "[]" {
		return nil
	}
	var list []string
	if json.Unmarshal([]byte(raw), &list) != nil || len(list) == 0 {
		return nil
	}
	set := make(map[string]bool, len(list))
	for _, s := range list {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" {
			set[k] = true
		}
	}
	return set
}

func overlapCountJSON(raw string, target map[string]bool) int {
	if len(target) == 0 || strings.TrimSpace(raw) == "" || raw == "[]" {
		return 0
	}
	var list []string
	if json.Unmarshal([]byte(raw), &list) != nil || len(list) == 0 {
		return 0
	}
	seen := map[string]bool{}
	cnt := 0
	for _, s := range list {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" && target[k] && !seen[k] {
			seen[k] = true
			cnt++
		}
	}
	return cnt
}

func (h *Handler) resolveParentSeries(item *model.Item) *model.Item {
	return h.resolveParentSeriesCtx(context.Background(), item)
}

func (h *Handler) resolveParentSeriesCtx(ctx context.Context, item *model.Item) *model.Item {
	if item == nil {
		return nil
	}
	if item.Type == "Series" {
		return item
	}
	if item.SeriesID != "" {
		if s := h.getItemByIDCtx(ctx, item.SeriesID); s != nil {
			return s
		}
	}
	if item.SeasonID != "" {
		if season := h.getItemByIDCtx(ctx, item.SeasonID); season != nil {
			if season.SeriesID != "" {
				if s := h.getItemByIDCtx(ctx, season.SeriesID); s != nil {
					return s
				}
			}
			if season.ParentID != "" {
				if p := h.getItemByIDCtx(ctx, season.ParentID); p != nil && p.Type == "Series" {
					return p
				}
			}
		}
	}
	if item.ParentID != "" {
		if p := h.getItemByIDCtx(ctx, item.ParentID); p != nil {
			if p.Type == "Series" {
				return p
			}
			if p.SeriesID != "" {
				if s := h.getItemByIDCtx(ctx, p.SeriesID); s != nil {
					return s
				}
			}
		}
	}
	return nil
}

// GetInstantMix implements Emby GET /Items/:itemId/InstantMix (and /Shows|Movies/:itemId/InstantMix)
// returning a fresh randomized list of playable items for shuffle/mix actions.
func (h *Handler) GetInstantMix(c *gin.Context) {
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
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	limit := queryIntCI(c, "Limit", 50)
	if limit <= 0 {
		limit = 50
	}
	if limit > 300 {
		limit = 300
	}

	itemID := c.Param("itemId")
	if itemID == "" {
		itemID = c.Param("seriesId")
	}
	q := h.db.Read().Model(&model.Item{}).
		Where("items.soft_deleted_at IS NULL AND items.library_id IN ? AND items.type IN ?", visibleIDs, []string{"Movie", "Episode"})

	var lib model.Library
	if err := h.db.Read().Where("id = ?", itemID).First(&lib).Error; err == nil {
		if !h.auth.CanAccessLibrary(p, lib.ID) {
			c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
			return
		}
		q = q.Where("items.library_id = ?", lib.ID)
	} else if item := h.getItemByID(itemID); item != nil {
		if !h.auth.CanAccessLibrary(p, item.LibraryID) {
			c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
			return
		}
		switch item.Type {
		case "Series":
			q = q.Where("items.series_id = ? AND items.type = ?", item.ID, "Episode")
		case "Season":
			q = q.Where("items.season_id = ? AND items.type = ?", item.ID, "Episode")
		case "BoxSet":
			var memberIDs []string
			_ = h.db.Read().Model(&model.BoxSetItem{}).Where("box_set_id = ?", item.ID).Pluck("item_id", &memberIDs).Error
			if len(memberIDs) == 0 {
				c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
				return
			}
			q = q.Where("(items.id IN ? OR items.series_id IN ?)", memberIDs, memberIDs)
		case "Episode":
			if s := h.resolveParentSeries(item); s != nil {
				q = q.Where("items.series_id = ? AND items.type = ?", s.ID, "Episode")
			} else {
				q = q.Where("items.library_id = ? AND items.type = ?", item.LibraryID, "Episode")
			}
		default:
			q = q.Where("items.library_id = ? AND items.type = ?", item.LibraryID, "Movie")
		}
	}
	var rows []model.Item
	_ = q.Order("RANDOM()").Limit(limit).Find(&rows).Error
	out := h.itemsToDTOsWithMask(c.Request, p, rows, parseDTOFields(queryAllCI(c, "Fields")))
	c.JSON(http.StatusOK, gin.H{"Items": out, "TotalRecordCount": len(out), "StartIndex": 0})
}

func (h *Handler) GetCounts(c *gin.Context) {
	p := getPrincipal(c)
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), p, "")
	if snapErr != nil {
		ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
	}
	start := time.Now()
	cacheKey, kerr := h.countsCacheKey(ctx, visibleIDs)
	if snapErr != nil {
		kerr = snapErr
	}
	h.handleCachedJSON(c, ctx, cacheKey, kerr, hotCacheTTL, func(raw []byte) {
		addServerTiming(c, "counts", time.Since(start))
	}, func(ctx context.Context) (any, error) {
		return h.buildCounts(ctx, visibleIDs)
	})
}

func (h *Handler) GetGenres(c *gin.Context) {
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
		start := time.Now()
		cacheKey, kerr := h.genresCacheKey(ctx, visibleIDs, parentID)
		if snapErr != nil {
			kerr = snapErr
		}
		h.handleCachedJSON(c, ctx, cacheKey, kerr, hotCacheTTL, func(raw []byte) {
			addServerTiming(c, "genres", time.Since(start))
		}, func(ctx context.Context) (any, error) {
			names, err := h.collectGenreNames(ctx, visibleIDs, parentID)
			if err != nil {
				return nil, err
			}
			items := h.buildNameEntityDTOsCtx(ctx, "genre", "Genre", names)
			return gin.H{"Items": items, "TotalRecordCount": len(items), "StartIndex": 0}, nil
		})
		return
	}
	allNames, gerr := h.collectGenreNames(c.Request.Context(), visibleIDs, parentID)
	if gerr != nil {
		jsonErr(c, http.StatusInternalServerError, gerr.Error())
		return
	}
	names := filterSortSlice(allNames, searchTerm, nameStartsWith, sortBy, sortOrder)
	page, total, start := slicePage(names, startIndex, limit)
	items := h.buildNameEntityDTOs("genre", "Genre", page)
	c.JSON(http.StatusOK, gin.H{"Items": items, "TotalRecordCount": total, "StartIndex": start})
}

// expandEmbyItemTypes maps Emby's aggregate item type names onto the concrete
// item types emby-lite stores. Emby clients commonly ask for
// `IncludeItemTypes=Movie,Series,Video,Folder` when browsing a folder; "Video"
// is not a stored type but means "movie or episode".
func expandEmbyItemTypes(types []string) []string {
	out := make([]string, 0, len(types)+1)
	seen := make(map[string]bool, len(types)+1)
	add := func(t string) {
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	for _, t := range types {
		switch {
		case strings.EqualFold(t, "Video"):
			add("Movie")
			add("Episode")
		case strings.EqualFold(t, "Folder"), strings.EqualFold(t, "CollectionFolder"), strings.EqualFold(t, "UserView"):
			add("Folder")
		default:
			add(t)
		}
	}
	return out
}

type libraryRootFolder struct {
	ID      string
	DirPath string
}

func normDirKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	if len(s) > 1 && !(len(s) == 3 && s[1] == ':' && s[2] == '/') {
		s = strings.TrimRight(s, "/")
	}
	return strings.ToLower(s)
}

func dirChildPrefix(dir string) string {
	sep := "/"
	if strings.Contains(dir, "\\") && !strings.Contains(dir, "/") {
		sep = "\\"
	}
	trimmed := strings.TrimRight(dir, "/\\")
	if trimmed == "" {
		return dir
	}
	return trimmed + sep
}

// libraryRootFolders returns the physical root folders materialized for a
// library, validated against the library's configured PathsJSON when present.
// Emby models a library as a virtual container over those directories, so the
// folder tab lists them instead of every child.
func (h *Handler) libraryRootFolders(libraryID string) []libraryRootFolder {
	if libraryID == "" {
		return nil
	}
	var lib model.Library
	configured := map[string]bool{}
	if err := h.db.Read().Select("paths_json").Where("id = ?", libraryID).First(&lib).Error; err == nil && lib.PathsJSON != "" {
		var rawPaths []string
		if json.Unmarshal([]byte(lib.PathsJSON), &rawPaths) == nil {
			for _, p := range rawPaths {
				if nk := normDirKey(p); nk != "" {
					configured[nk] = true
				}
			}
		}
	}
	var rows []libraryRootFolder
	_ = h.db.Read().Model(&model.Item{}).
		Select("id, dir_path").
		Where("library_id = ? AND type = ? AND parent_id = '' AND soft_deleted_at IS NULL", libraryID, "Folder").
		Order("LOWER(dir_path) ASC, id ASC").
		Scan(&rows).Error
	if len(configured) == 0 || len(rows) == 0 {
		return rows
	}
	filtered := make([]libraryRootFolder, 0, len(rows))
	for _, r := range rows {
		if configured[normDirKey(r.DirPath)] {
			filtered = append(filtered, r)
		}
	}
	if len(filtered) > 0 {
		return filtered
	}
	return rows
}

// parentLibraryID resolves the library a ParentId belongs to so filters (genres,
// tags, years) can be scoped correctly. A ParentId may be a library id, an item
// id (series, folder...) or something unknown; only visible libraries count.
func (h *Handler) parentLibraryID(visibleIDs []string, parentID string) string {
	if parentID == "" || parentID == "root" || strings.HasPrefix(parentID, "vlib-") {
		return ""
	}
	for _, vid := range visibleIDs {
		if vid == parentID {
			return parentID
		}
	}
	item := h.getItemByID(parentID)
	if item == nil || item.LibraryID == "" {
		return ""
	}
	for _, vid := range visibleIDs {
		if vid == item.LibraryID {
			return item.LibraryID
		}
	}
	return ""
}

func (h *Handler) collectGenreNames(ctx context.Context, visibleIDs []string, parentID string) ([]string, error) {
	var names []string
	if len(visibleIDs) > 0 {
		gq := h.db.Read().WithContext(ctx).Table("item_genres").
			Select("DISTINCT item_genres.genre").
			Joins("JOIN items ON items.id = item_genres.item_id").
			Where("items.library_id IN ? AND items.soft_deleted_at IS NULL", visibleIDs)
		if libID := h.parentLibraryID(visibleIDs, parentID); libID != "" {
			gq = gq.Where("items.library_id = ?", libID)
		}
		if err := gq.Order("item_genres.genre ASC").Pluck("genre", &names).Error; err != nil {
			return nil, err
		}
	}
	return names, nil
}

func (h *Handler) GetTags(c *gin.Context) {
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
				cacheKey = dtoCacheVersion + ":tags:" + snap.LibraryRev + ":" + visibleIDsHash(visibleIDs) + ":" + parentID
			} else {
				kerr = fmt.Errorf("cache snapshot unavailable")
			}
		}
		h.handleCachedJSON(c, ctx, cacheKey, kerr, hotCacheTTL, nil, func(ctx context.Context) (any, error) {
			names, err := h.collectTagNames(ctx, visibleIDs, parentID)
			if err != nil {
				return nil, err
			}
			items := h.buildNameEntityDTOsCtx(ctx, "tag", "Tag", names)
			return gin.H{"Items": items, "TotalRecordCount": len(items), "StartIndex": 0}, nil
		})
		return
	}
	allNames, terr := h.collectTagNames(c.Request.Context(), visibleIDs, parentID)
	if terr != nil {
		jsonErr(c, http.StatusInternalServerError, terr.Error())
		return
	}
	names := filterSortSlice(allNames, searchTerm, nameStartsWith, sortBy, sortOrder)
	page, total, start := slicePage(names, startIndex, limit)
	items := h.buildNameEntityDTOs("tag", "Tag", page)
	c.JSON(http.StatusOK, gin.H{"Items": items, "TotalRecordCount": total, "StartIndex": start})
}

func (h *Handler) collectTagNames(ctx context.Context, visibleIDs []string, parentID string) ([]string, error) {
	var names []string
	if len(visibleIDs) > 0 {
		tq := h.db.Read().WithContext(ctx).Table("item_tags").
			Select("DISTINCT item_tags.tag").
			Joins("JOIN items ON items.id = item_tags.item_id").
			Where("items.library_id IN ? AND items.soft_deleted_at IS NULL", visibleIDs)
		if libID := h.parentLibraryID(visibleIDs, parentID); libID != "" {
			tq = tq.Where("items.library_id = ?", libID)
		}
		if err := tq.Order("item_tags.tag ASC").Pluck("tag", &names).Error; err != nil {
			return nil, err
		}
	}
	return names, nil
}

func (h *Handler) buildNameEntityDTOs(prefix, itemType string, names []string) []map[string]any {
	return h.buildNameEntityDTOsCtx(context.Background(), prefix, itemType, names)
}

func (h *Handler) buildNameEntityDTOsCtx(ctx context.Context, prefix, itemType string, names []string) []map[string]any {
	sid := h.serverIDCtx(ctx)
	items := make([]map[string]any, 0, len(names))
	for _, n := range names {
		items = append(items, map[string]any{
			"Name":      n,
			"Id":        strconv.FormatInt(stableNumericID(prefix, n), 10),
			"ServerId":  sid,
			"Type":      itemType,
			"IsFolder":  false,
			"ImageTags": map[string]string{},
		})
	}
	return items
}

func filterSortSlice(names []string, searchTerm, nameStartsWith, sortBy, sortOrder string) []string {
	tokens := strings.Fields(strings.ToLower(strings.TrimSpace(searchTerm)))
	prefix := strings.ToLower(strings.TrimSpace(nameStartsWith))
	out := make([]string, 0, len(names))
	for _, n := range names {
		ln := strings.ToLower(n)
		if prefix != "" && !strings.HasPrefix(ln, prefix) {
			continue
		}
		matched := true
		for _, tok := range tokens {
			if !strings.Contains(ln, tok) {
				matched = false
				break
			}
		}
		if matched {
			out = append(out, n)
		}
	}
	if containsCI(splitCSV(sortBy), "Random") {
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
		return out
	}
	desc := isDescendingOrder(sortOrder)
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i]), strings.ToLower(out[j])
		if li == lj {
			if desc {
				return out[i] > out[j]
			}
			return out[i] < out[j]
		}
		if desc {
			return li > lj
		}
		return li < lj
	})
	return out
}

func slicePage(list []string, startIndex, limit int) ([]string, int, int) {
	if startIndex < 0 {
		startIndex = 0
	}
	total := len(list)
	if startIndex >= total {
		return []string{}, total, startIndex
	}
	if limit <= 0 || startIndex+limit > total {
		return list[startIndex:], total, startIndex
	}
	return list[startIndex : startIndex+limit], total, startIndex
}

func (h *Handler) GetFilters(c *gin.Context) {
	p := getPrincipal(c)
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	parentID := queryCI(c, "ParentId")
	isV2 := strings.HasSuffix(strings.ToLower(c.Request.URL.Path), "filters2")
	ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), p, "")
	if snapErr != nil {
		ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
	}
	start := time.Now()
	cacheKey, kerr := h.filtersCacheKey(ctx, visibleIDs, parentID, isV2)
	if snapErr != nil {
		kerr = snapErr
	}
	h.handleCachedJSON(c, ctx, cacheKey, kerr, hotCacheTTL, func(raw []byte) {
		addServerTiming(c, "filters", time.Since(start))
	}, func(ctx context.Context) (any, error) {
		var genres []string
		var tags []string
		var ratings []string
		var years []int
		if len(visibleIDs) > 0 {
			gq := h.db.Read().WithContext(ctx).Table("item_genres").
				Select("DISTINCT item_genres.genre").
				Joins("JOIN items ON items.id = item_genres.item_id").
				Where("items.library_id IN ? AND items.soft_deleted_at IS NULL", visibleIDs)
			tq := h.db.Read().WithContext(ctx).Table("item_tags").
				Select("DISTINCT item_tags.tag").
				Joins("JOIN items ON items.id = item_tags.item_id").
				Where("items.library_id IN ? AND items.soft_deleted_at IS NULL", visibleIDs)
			yq := h.db.Read().WithContext(ctx).Model(&model.Item{}).
				Select("DISTINCT year").
				Where("library_id IN ? AND soft_deleted_at IS NULL AND year > 0", visibleIDs)
			rq := h.db.Read().WithContext(ctx).Model(&model.Item{}).
				Select("DISTINCT official_rating").
				Where("library_id IN ? AND soft_deleted_at IS NULL AND official_rating <> ''", visibleIDs)
			if libID := h.parentLibraryID(visibleIDs, parentID); libID != "" {
				gq = gq.Where("items.library_id = ?", libID)
				tq = tq.Where("items.library_id = ?", libID)
				yq = yq.Where("library_id = ?", libID)
				rq = rq.Where("library_id = ?", libID)
			}
			if err := gq.Order("item_genres.genre ASC").Pluck("genre", &genres).Error; err != nil {
				return nil, err
			}
			if err := tq.Order("item_tags.tag ASC").Pluck("tag", &tags).Error; err != nil {
				return nil, err
			}
			if err := yq.Order("year DESC").Pluck("year", &years).Error; err != nil {
				return nil, err
			}
			if err := rq.Order("official_rating ASC").Pluck("official_rating", &ratings).Error; err != nil {
				return nil, err
			}
		}
		if genres == nil {
			genres = []string{}
		}
		if tags == nil {
			tags = []string{}
		}
		if ratings == nil {
			ratings = []string{}
		}
		if years == nil {
			years = []int{}
		}
		if isV2 {
			// Emby OpenAPI QueryFilters: Genres, Tags, Studios are NameLongIdPair[] (int64 Id).
			gObjs := make([]map[string]any, 0, len(genres))
			for _, g := range genres {
				gObjs = append(gObjs, map[string]any{"Name": g, "Id": stableNumericID("genre", g)})
			}
			tObjs := make([]map[string]any, 0, len(tags))
			for _, t := range tags {
				tObjs = append(tObjs, map[string]any{"Name": t, "Id": stableNumericID("tag", t)})
			}
			studioNames, sErr := h.collectStudioNames(ctx, visibleIDs, parentID)
			if sErr != nil {
				return nil, sErr
			}
			sObjs := make([]map[string]any, 0, len(studioNames))
			for _, st := range studioNames {
				sObjs = append(sObjs, map[string]any{"Name": st, "Id": stableNumericID("studio", st)})
			}
			return gin.H{
				"Genres":          gObjs,
				"Tags":            tObjs,
				"Studios":         sObjs,
				"Years":           years,
				"OfficialRatings": ratings,
			}, nil
		}
		return gin.H{"Genres": genres, "Tags": tags, "Years": years, "OfficialRatings": ratings}, nil
	})
}

func (h *Handler) DisplayPreferences(c *gin.Context) {
	dpID := c.Param("id")
	resp := map[string]any{
		"Id":          dpID,
		"SortBy":      "SortName",
		"SortOrder":   "Ascending",
		"CustomPrefs": map[string]any{},
		"Client":      queryCI(c, "client"),
	}
	if p, err := h.auth.AuthenticateRequest(c.Request); err == nil && p != nil && p.User != nil {
		uid := queryCI(c, "userId")
		if uid == "" || (!p.User.IsAdmin && uid != p.User.ID) {
			uid = p.User.ID
		}
		var row model.UserSetting
		if err := h.db.Read().Where("user_id = ? AND key = ?", uid, "dp:"+strings.ToLower(dpID)).First(&row).Error; err == nil && row.Value != "" {
			var saved map[string]any
			if json.Unmarshal([]byte(row.Value), &saved) == nil {
				for k, v := range saved {
					resp[k] = v
				}
				resp["Id"] = dpID
			}
		} else if strings.EqualFold(dpID, "usersettings") {
			if err := h.db.Read().Where("user_id = ? AND key = ?", uid, "usersettings").First(&row).Error; err == nil && row.Value != "" {
				var custom map[string]any
				if json.Unmarshal([]byte(row.Value), &custom) == nil {
					resp["CustomPrefs"] = custom
				}
			}
		}
	}
	c.JSON(http.StatusOK, resp)
}

func (h *Handler) EmptyArray(c *gin.Context) {
	c.JSON(http.StatusOK, []any{})
}

// --- Images & Subtitles ---

func (h *Handler) GetItemImage(c *gin.Context) {
	itemID := c.Param("itemId")
	imgType := normalizeImageKind(c.Param("type"))
	idx, _ := strconv.Atoi(c.Param("index"))

	// Authenticate either via normal Emby token or signed tag (query or path-embedded).
	p, _ := h.auth.AuthenticateRequest(c.Request)
	tagParam := queryCI(c, "tag")
	if tagParam == "" {
		tagParam = c.Param("tag")
	}
	maxWidth := queryIntCI(c, "maxWidth", queryIntCI(c, "width", 0))
	maxHeight := queryIntCI(c, "maxHeight", queryIntCI(c, "height", 0))
	quality := queryIntCI(c, "quality", 85)

	// Check VirtualLibrary cover first.
	if strings.HasPrefix(itemID, "vlib-") {
		var cover model.LibraryCover
		if err := h.db.Read().Where("library_id = ?", itemID).First(&cover).Error; err == nil {
			if h.images != nil {
				_ = h.images.ServeBytes(c.Writer, c.Request, cover.Data, cover.Mime, cover.Revision, maxWidth, maxHeight, quality)
				return
			}
			etag := `"` + cover.Revision + `"`
			if c.GetHeader("If-None-Match") == etag {
				c.Status(http.StatusNotModified)
				return
			}
			c.Header("ETag", etag)
			c.Header("Cache-Control", "private, max-age=86400")
			c.Data(http.StatusOK, cover.Mime, cover.Data)
			return
		}
		c.Status(http.StatusNotFound)
		return
	}

	// Check Library cover only when itemID is a known Library ID (skips a wasted DB query on 99.9% of item images).
	if h.auth.IsKnownLibraryID(itemID) {
		var lib model.Library
		if err := h.db.Read().Where("id = ?", itemID).First(&lib).Error; err == nil {
			if p != nil && !h.auth.CanAccessLibrary(p, lib.ID) {
				c.Status(http.StatusNotFound)
				return
			}
			var cover model.LibraryCover
			if err := h.db.Read().Where("library_id = ?", lib.ID).First(&cover).Error; err == nil {
				if h.images != nil {
					_ = h.images.ServeBytes(c.Writer, c.Request, cover.Data, cover.Mime, cover.Revision, maxWidth, maxHeight, quality)
					return
				}
				c.Header("ETag", `"`+cover.Revision+`"`)
				c.Header("Cache-Control", "private, max-age=86400")
				c.Data(http.StatusOK, cover.Mime, cover.Data)
				return
			}
			// Fallback to latest item's Primary image in that library.
			firstImg, ferr := h.firstPrimaryImageForLibrary(lib.ID)
			err := ferr
			if err == nil && (firstImg.SourceType == "local" || firstImg.SourceType == "extracted" || firstImg.SourceType == "upload") {
				h.serveLocalImage(c, firstImg.SourceRef, firstImg.Tag, maxWidth, maxHeight, quality)
				return
			}
			c.Status(http.StatusNotFound)
			return
		}
	}

	item := h.getItemByID(itemID)
	if item == nil {
		// Standard Emby clients fetch actor/director portraits via /Items/:personId/Images/Primary.
		var pr model.Person
		if err := h.db.Gorm.Where("id = ?", itemID).First(&pr).Error; err == nil {
			h.servePersonImage(c, &pr)
			return
		}
		c.Status(http.StatusNotFound)
		return
	}
	if p != nil {
		if !h.auth.CanAccessLibrary(p, item.LibraryID) {
			c.Status(http.StatusNotFound)
			return
		}
	} else if tagParam == "" {
		c.Status(http.StatusUnauthorized)
		return
	}

	var img model.ItemImage
	err := h.db.Gorm.Where("item_id = ? AND kind = ? AND index_num = ?", itemID, imgType, idx).First(&img).Error
	if err != nil && imgType == "Primary" && item.Type == "Episode" {
		fallbackSeriesID := item.SeriesID
		if fallbackSeriesID == "" && item.SeasonID != "" {
			if season := h.getItemByID(item.SeasonID); season != nil && season.SeriesID != "" {
				fallbackSeriesID = season.SeriesID
			}
		}
		if fallbackSeriesID != "" {
			if h.enhanceConfig().EnableEpisodeBackdropFallback {
				err = h.db.Gorm.Where("item_id = ? AND kind = ? AND index_num = ?", fallbackSeriesID, "Backdrop", 0).First(&img).Error
			}
			if err != nil {
				// Fallback to Series poster when episode lacks a thumb (and backdrop unavailable).
				err = h.db.Gorm.Where("item_id = ? AND kind = ? AND index_num = ?", fallbackSeriesID, "Primary", 0).First(&img).Error
			}
		}
	} else if err != nil && imgType == "Primary" && item.Type == "Folder" {
		// Fallback to a child/descendant item's Primary poster when a Folder has no own artwork.
		err = h.db.Read().Table("item_images").
			Joins("JOIN items ON items.id = item_images.item_id").
			Where("items.parent_id = ? AND items.soft_deleted_at IS NULL AND item_images.kind IN ? AND item_images.index_num = 0",
				item.ID, []string{"Primary", "primary"}).
			Order("items.sort_name ASC, items.id ASC").
			First(&img).Error
		if err != nil && strings.TrimSpace(item.DirPath) != "" {
			prefix := escapeSQLLike(dirChildPrefix(item.DirPath)) + "%"
			err = h.db.Read().Table("item_images").
				Joins("JOIN items ON items.id = item_images.item_id").
				Where("items.library_id = ? AND items.id <> ? AND items.soft_deleted_at IS NULL AND (items.dir_path = ? OR items.dir_path LIKE ? ESCAPE '\\') AND item_images.kind IN ? AND item_images.index_num = 0",
					item.LibraryID, item.ID, item.DirPath, prefix, []string{"Primary", "primary"}).
				Order("items.sort_name ASC, items.id ASC").
				First(&img).Error
		}
	}
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	if img.SourceType == "local" || img.SourceType == "extracted" || img.SourceType == "upload" {
		h.serveLocalImage(c, img.SourceRef, img.Tag, maxWidth, maxHeight, quality)
		return
	}
	if img.SourceType == "remote" && h.images != nil {
		remoteURL := img.SourceRef
		var hc *http.Client
		if h.scraper != nil {
			remoteURL, hc = h.scraper.ResolveRemoteImage(remoteURL)
		}
		if err := h.images.ServeRemoteURLWithClient(c.Request.Context(), c.Writer, c.Request, remoteURL, img.Tag, maxWidth, maxHeight, quality, hc); err != nil {
			c.Status(http.StatusNotFound)
		}
		return
	}
	c.Status(http.StatusNotFound)
}

func (h *Handler) GetPersons(c *gin.Context) {
	p := getPrincipal(c)
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(visibleIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	limit := queryIntCI(c, "Limit", 60)
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	startIndex := queryIntCI(c, "StartIndex", 0)
	if startIndex < 0 {
		startIndex = 0
	}
	search := strings.TrimSpace(queryCI(c, "SearchTerm"))
	nameStartsWith := strings.TrimSpace(queryCI(c, "NameStartsWith"))
	parentID := queryCI(c, "ParentId")
	sortBy := queryAllCI(c, "SortBy")
	sortOrder := queryAllCI(c, "SortOrder")

	base := h.db.Read().Table("people").
		Joins("JOIN item_people ON item_people.person_id = people.id").
		Joins("JOIN items ON items.id = item_people.item_id").
		Where("items.library_id IN ? AND items.soft_deleted_at IS NULL", visibleIDs)
	if parentID != "" && parentID != "root" && !strings.HasPrefix(parentID, "vlib-") {
		base = base.Where("(items.library_id = ? OR items.id = ? OR items.series_id = ?)", parentID, parentID, parentID)
	}
	if search != "" {
		for _, tok := range strings.Fields(strings.ToLower(search)) {
			base = base.Where("LOWER(people.name) LIKE ? ESCAPE '\\'", "%"+escapeSQLLike(tok)+"%")
		}
	}
	if nameStartsWith != "" {
		base = base.Where("LOWER(people.name) LIKE ? ESCAPE '\\'", escapeSQLLike(strings.ToLower(nameStartsWith))+"%")
	}

	var total int64
	_ = base.Session(&gorm.Session{}).Select("COUNT(DISTINCT people.id)").Scan(&total).Error

	orderClause := "LOWER(people.name) ASC, people.id ASC"
	if containsCI(splitCSV(sortBy), "Random") {
		orderClause = "RANDOM()"
	} else if isDescendingOrder(sortOrder) {
		orderClause = "LOWER(people.name) DESC, people.id DESC"
	}

	var rows []model.Person
	listQ := base.Session(&gorm.Session{}).Select("people.*").Group("people.id")
	if search != "" && sortBy == "" {
		lowerSearch := strings.ToLower(search)
		prefixSearch := escapeSQLLike(lowerSearch) + "%"
		listQ = listQ.Order(gorm.Expr(
			"CASE WHEN LOWER(people.name) = ? THEN 0 WHEN LOWER(people.name) LIKE ? ESCAPE '\\' THEN 1 ELSE 2 END ASC, LOWER(people.name) ASC, people.id ASC",
			lowerSearch, prefixSearch,
		))
	} else {
		listQ = listQ.Order(orderClause)
	}
	_ = listQ.Offset(startIndex).Limit(limit).Find(&rows).Error
	metaDir := h.embyMetadataDir()
	canTMDB := h.canLookupTMDBPortraits()
	embyPersonImgCache := make(map[string]bool)
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		items = append(items, h.personDTO(c.Request.Context(), p, &rows[i], metaDir, canTMDB, embyPersonImgCache))
	}
	c.JSON(http.StatusOK, gin.H{"Items": items, "TotalRecordCount": total, "StartIndex": startIndex})
}

func (h *Handler) canAccessPerson(p *auth.Principal, personID string) bool {
	if h == nil || h.db == nil || h.auth == nil {
		return false
	}
	personID = strings.TrimSpace(personID)
	if personID == "" {
		return false
	}
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil || len(visibleIDs) == 0 {
		return false
	}
	var count int64
	err = h.db.Read().Table("people").
		Joins("JOIN item_people ON item_people.person_id = people.id").
		Joins("JOIN items ON items.id = item_people.item_id").
		Where("people.id = ? AND items.library_id IN ? AND items.soft_deleted_at IS NULL", personID, visibleIDs).
		Count(&count).Error
	return err == nil && count > 0
}

func (h *Handler) GetPersonDetail(c *gin.Context) {
	p := getPrincipal(c)
	key := c.Param("personId")
	var pr model.Person
	if err := h.db.Gorm.Where("id = ? OR LOWER(name) = ?", key, strings.ToLower(key)).First(&pr).Error; err != nil {
		jsonErr(c, http.StatusNotFound, "person not found")
		return
	}
	if !h.canAccessPerson(p, pr.ID) {
		jsonErr(c, http.StatusNotFound, "person not found")
		return
	}
	c.JSON(http.StatusOK, h.personDTO(c.Request.Context(), p, &pr, h.embyMetadataDir(), h.canLookupTMDBPortraits(), nil))
}

func (h *Handler) personDTO(ctx context.Context, p *auth.Principal, pr *model.Person, metaDir string, canTMDB bool, embyCache map[string]bool) map[string]any {
	imgTags := map[string]string{}
	if h.personHasPrimaryImage(ctx, metaDir, canTMDB, pr.ID, pr.Name, pr.TMDBID, pr.ThumbPath, embyCache) {
		imgTags["Primary"] = h.signTag(p, pr.ID, "Primary", "person")
	}
	providerIDs := map[string]string{}
	if raw := strings.TrimSpace(pr.ProviderIDsJSON); raw != "" {
		var stored map[string]string
		if json.Unmarshal([]byte(raw), &stored) == nil {
			for k, v := range stored {
				k = strings.TrimSpace(k)
				v = strings.TrimSpace(v)
				if k != "" && v != "" {
					providerIDs[k] = v
				}
			}
		}
	}
	if pr.TMDBID != "" {
		providerIDs["Tmdb"] = pr.TMDBID
	}
	dto := map[string]any{
		"Id":          pr.ID,
		"Name":        pr.Name,
		"ServerId":    h.serverID(),
		"Type":        "Person",
		"ImageTags":   imgTags,
		"ProviderIds": providerIDs,
	}
	if pr.Overview != "" {
		dto["Overview"] = pr.Overview
	}
	if pr.PremiereDate != "" {
		if len(pr.PremiereDate) == 10 {
			dto["PremiereDate"] = pr.PremiereDate + "T00:00:00.0000000Z"
		} else {
			dto["PremiereDate"] = pr.PremiereDate
		}
	}
	if raw := strings.TrimSpace(pr.ProductionLocationsJSON); raw != "" {
		var places []string
		if json.Unmarshal([]byte(raw), &places) == nil && len(places) > 0 {
			dto["ProductionLocations"] = places
		}
	}
	return dto
}

func isHTTPURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func (h *Handler) canLookupTMDBPortraits() bool {
	return h.scraper != nil && h.scraper.HasCredentials()
}

func personNoImgCacheKey(personID string) string {
	return "person:noimg:" + personID
}

func (h *Handler) isPersonPortraitMissing(ctx context.Context, personID string) bool {
	if personID == "" {
		return false
	}
	now := time.Now()
	h.personNoImgMu.RLock()
	if exp, ok := h.personNoImgMem[personID]; ok {
		h.personNoImgMu.RUnlock()
		if now.Before(exp) {
			return true
		}
	} else {
		h.personNoImgMu.RUnlock()
	}
	if h.cache == nil {
		return false
	}
	_, ok := h.cache.Get(ctx, personNoImgCacheKey(personID))
	if ok {
		h.personNoImgMu.Lock()
		if h.personNoImgMem == nil || len(h.personNoImgMem) > 16384 {
			h.personNoImgMem = make(map[string]time.Time, 256)
		}
		h.personNoImgMem[personID] = now.Add(15 * time.Minute)
		h.personNoImgMu.Unlock()
	}
	return ok
}

func (h *Handler) markPersonPortraitMissing(ctx context.Context, personID string) {
	if personID == "" {
		return
	}
	h.personNoImgMu.Lock()
	if h.personNoImgMem == nil || len(h.personNoImgMem) > 16384 {
		h.personNoImgMem = make(map[string]time.Time, 256)
	}
	h.personNoImgMem[personID] = time.Now().Add(15 * time.Minute)
	h.personNoImgMu.Unlock()
	if h.cache == nil {
		return
	}
	_ = h.cache.Set(ctx, personNoImgCacheKey(personID), []byte("1"), 24*time.Hour)
}

func (h *Handler) personHasPrimaryImage(ctx context.Context, metaDir string, canTMDB bool, personID, name, tmdbID, thumbPath string, embyCache map[string]bool) bool {
	thumbPath = strings.TrimSpace(thumbPath)
	if thumbPath != "" {
		if isHTTPURL(thumbPath) {
			return true
		}
		if fi, err := os.Stat(thumbPath); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			return true
		}
	}
	if metaDir != "" {
		if embyCache != nil {
			if cached, ok := embyCache[personID]; ok {
				if cached {
					return true
				}
			} else {
				found := imgpipe.FindEmbyPersonImage(metaDir, name, tmdbID) != ""
				embyCache[personID] = found
				if found {
					return true
				}
			}
		} else if imgpipe.FindEmbyPersonImage(metaDir, name, tmdbID) != "" {
			return true
		}
	}
	if canTMDB && !h.isPersonPortraitMissing(ctx, personID) {
		return true
	}
	return false
}

func (h *Handler) GetPersonImage(c *gin.Context) {
	key := c.Param("personId")
	var pr model.Person
	if err := h.db.Gorm.Where("id = ? OR LOWER(name) = ?", key, strings.ToLower(key)).First(&pr).Error; err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	h.servePersonImage(c, &pr)
}

func (h *Handler) servePersonImage(c *gin.Context, pr *model.Person) {
	maxW := queryIntCI(c, "maxWidth", queryIntCI(c, "width", 0))
	maxH := queryIntCI(c, "maxHeight", queryIntCI(c, "height", 0))
	quality := queryIntCI(c, "quality", 85)

	// 1. Local .actors/ or local absolute file path on Person record.
	if pr.ThumbPath != "" && !isHTTPURL(pr.ThumbPath) {
		if fi, err := os.Stat(pr.ThumbPath); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			h.serveLocalImage(c, pr.ThumbPath, pr.ID, maxW, maxH, quality)
			return
		}
	}

	// 2. Mounted Emby metadata/people/ directory (zero-copy direct hit!).
	metaDir := h.embyMetadataDir()
	if metaDir != "" {
		if localEmbyImg := imgpipe.FindEmbyPersonImage(metaDir, pr.Name, pr.TMDBID); localEmbyImg != "" {
			h.serveLocalImage(c, localEmbyImg, pr.ID, maxW, maxH, quality)
			return
		}
	}

	// 3. Remote URL (from NFO/TMDB scrape) or on-demand TMDB person lookup (prefers TMDBID, falls back to name).
	remoteURL := ""
	if isHTTPURL(pr.ThumbPath) {
		remoteURL = strings.TrimSpace(pr.ThumbPath)
	}
	if remoteURL == "" && h.scraper != nil && h.scraper.HasCredentials() && !h.isPersonPortraitMissing(c.Request.Context(), pr.ID) {
		if tid, u := h.scraper.LookupPersonPortrait(c.Request.Context(), pr.Name, pr.TMDBID); u != "" {
			remoteURL = u
			updates := map[string]any{"thumb_path": u, "updated_at": time.Now().UTC()}
			if tid != "" && pr.TMDBID == "" {
				updates["tmdb_id"] = tid
				pr.TMDBID = tid
			}
			_ = h.db.Gorm.Model(pr).Updates(updates).Error
		} else {
			h.markPersonPortraitMissing(c.Request.Context(), pr.ID)
		}
	}

	if isHTTPURL(remoteURL) {
		if h.images == nil {
			c.Status(http.StatusNotFound)
			return
		}
		var hc *http.Client
		if h.scraper != nil {
			remoteURL, hc = h.scraper.ResolveRemoteImage(remoteURL)
		}
		rawPath, fetchedBytes, err := h.images.FetchRemoteCached(c.Request.Context(), remoteURL, hc)
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		// Optional fill-missing-only writeback into writable Emby metadata/people/ directory!
		if metaDir != "" && h.embyMetadataWriteback() {
			data := fetchedBytes
			if len(data) == 0 {
				data, _ = os.ReadFile(rawPath)
			}
			if writtenPath, wrote := imgpipe.WriteEmbyPersonImageIfMissing(metaDir, pr.Name, pr.TMDBID, data); wrote && writtenPath != "" {
				rawPath = writtenPath
			}
		}
		h.serveLocalImage(c, rawPath, pr.ID, maxW, maxH, quality)
		return
	}

	c.Status(http.StatusNotFound)
}

func (h *Handler) serveLocalImage(c *gin.Context, path, tag string, maxW, maxH, quality int) {
	if h.images != nil {
		if err := h.images.ServeFile(c.Writer, c.Request, path, tag, maxW, maxH, quality); err != nil {
			c.Status(http.StatusNotFound)
		}
		return
	}
	serveImageFile(c, path, tag)
}

func serveImageFile(c *gin.Context, path, tag string) {
	etag := `"` + tag + `"`
	if c.GetHeader("If-None-Match") == etag {
		c.Status(http.StatusNotModified)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("ETag", etag)
	c.Header("Cache-Control", "private, max-age=86400")
	http.ServeContent(c.Writer, c.Request, fi.Name(), fi.ModTime(), f)
}

func (h *Handler) GetSubtitleStream(c *gin.Context) {
	p := getPrincipal(c)
	itemID := c.Param("itemId")
	sourceID := c.Param("sourceId")
	idx, err := strconv.Atoi(c.Param("index"))
	if err != nil {
		jsonErr(c, http.StatusBadRequest, "invalid subtitle index")
		return
	}
	item := h.getItemByID(itemID)
	if item == nil || !h.auth.CanAccessLibrary(p, item.LibraryID) {
		jsonErr(c, http.StatusNotFound, "subtitle not found")
		return
	}
	if !p.Policy.AllowPlayback {
		jsonErr(c, http.StatusForbidden, "playback not permitted")
		return
	}
	var sub model.MediaSubtitle
	if err := h.db.Gorm.Where("item_id = ? AND media_source_id = ? AND stream_index = ?", itemID, sourceID, idx).First(&sub).Error; err != nil {
		jsonErr(c, http.StatusNotFound, "subtitle not found")
		return
	}
	reqExt := strings.ToLower(strings.TrimPrefix(c.Param("ext"), "."))
	if reqExt == "" {
		if sp := strings.Trim(c.Param("subpath"), "/"); sp != "" {
			parts := strings.Split(sp, "/")
			last := strings.ToLower(parts[len(parts)-1])
			if dot := strings.LastIndex(last, "."); dot >= 0 && dot < len(last)-1 {
				reqExt = last[dot+1:]
			}
		}
	}
	if reqExt != "" && reqExt != strings.ToLower(sub.Codec) {
		jsonErr(c, http.StatusNotFound, "subtitle format conversion is not supported")
		return
	}
	f, err := os.Open(sub.Path)
	if err != nil {
		jsonErr(c, http.StatusNotFound, "subtitle file missing")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		jsonErr(c, http.StatusNotFound, "subtitle file invalid")
		return
	}
	ct := "text/plain; charset=utf-8"
	if sub.Codec == "vtt" {
		ct = "text/vtt; charset=utf-8"
	}
	c.Header("Content-Type", ct)
	c.Header("Cache-Control", "private, max-age=3600")
	http.ServeContent(c.Writer, c.Request, fi.Name(), fi.ModTime(), f)
}

// --- Playback & Progress ---

func (h *Handler) PlaybackInfo(c *gin.Context) {
	caller := getPrincipal(c)
	uidScope := c.Param("userId")
	if uidScope == "" {
		uidScope = queryCI(c, "UserId")
	}
	p, ok := h.resolveScopedPrincipal(c, caller, uidScope)
	if !ok {
		return
	}
	if caller == nil || p == nil {
		jsonErr(c, http.StatusUnauthorized, "user token required")
		return
	}
	// An authenticated server API key with no explicit UserId scope keeps its
	// own API-key authorization: p == caller and p.User legitimately stays
	// nil. Any other caller must resolve to a concrete target user;
	// resolveScopedPrincipal above already turns an unknown explicit UserId
	// into 404 and an unauthorized cross-user scope into 403 before we get
	// here, so it never falls back to the global/admin principal.
	apiKeyNoUserScope := p.IsAPIKey && p.User == nil && strings.TrimSpace(uidScope) == ""
	if !apiKeyNoUserScope && p.User == nil {
		jsonErr(c, http.StatusUnauthorized, "user token required")
		return
	}
	if !caller.IsAPIKey && caller.User == nil {
		jsonErr(c, http.StatusUnauthorized, "user token required")
		return
	}
	// Independently constrain the caller credential and the resolved target
	// policy: a delegated request must be playback-permitted for both.
	if !p.Policy.AllowPlayback || (!caller.IsAPIKey && !caller.Policy.AllowPlayback) {
		jsonErr(c, http.StatusForbidden, "playback not permitted")
		return
	}
	itemID := c.Param("itemId")
	if itemID == "" {
		itemID = c.Param("seriesId")
	}
	item := h.getItemByID(itemID)
	if item == nil || !h.auth.CanAccessLibrary(p, item.LibraryID) {
		jsonErr(c, http.StatusNotFound, "item not found")
		return
	}
	selectedSourceID := queryCI(c, "MediaSourceId")
	isPlayback := strings.EqualFold(queryCI(c, "IsPlayback"), "true")
	if c.Request.Body != nil {
		// Tolerate arbitrary Emby 4.8-4.10 client DeviceProfile payloads (e.g. string/int MinSegments or MaxAudioChannels).
		var raw map[string]any
		if b, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20)); err == nil && len(b) > 0 {
			if json.Unmarshal(b, &raw) == nil {
				for k, v := range raw {
					if selectedSourceID == "" && strings.EqualFold(k, "MediaSourceId") {
						if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
							selectedSourceID = strings.TrimSpace(s)
						}
					}
					if strings.EqualFold(k, "IsPlayback") {
						if bv, ok := v.(bool); ok {
							isPlayback = bv
						}
					}
				}
			}
		}
	}

	if isPlayback && h.mediainfo != nil {
		h.mediainfo.EnsurePlaybackMediaInfo(item, "playback_info")
	}

	enhCfg := h.enhanceConfig()
	resp, pbErr := h.playback.BuildPlaybackInfoWithSourceE(c.Request.Context(), c.Request, p, item, "")
	if pbErr != nil {
		jsonErr(c, http.StatusInternalServerError, pbErr.Error())
		return
	}
	sources, _ := resp["MediaSources"].([]map[string]any)
	// Non-destructive cross-library virtual multi-version aggregation (strictly bounded by visibleIDs).
	wantCrossLib := enhCfg.MergeMultiVersion &&
		((item.Type == "Movie" && enhCfg.MergeMoviesScope == "global") ||
			(item.Type == "Episode" && enhCfg.MergeSeriesScope == "global"))
	if wantCrossLib {
		if visibleIDs, vErr := h.auth.VisibleLibraryIDs(p); vErr == nil && len(visibleIDs) > 1 {
			peerIDs := enhance.FindCrossLibraryPeerIDs(h.db, visibleIDs, item)
			if len(peerIDs) > 0 {
				var peerItems []model.Item
				if err := h.db.Read().WithContext(c.Request.Context()).Where("id IN ? AND soft_deleted_at IS NULL", peerIDs).Find(&peerItems).Error; err != nil {
					jsonErr(c, http.StatusInternalServerError, err.Error())
					return
				}
				seenSrc := make(map[string]bool, len(sources))
				for _, ms := range sources {
					if sid, ok := ms["Id"].(string); ok && sid != "" {
						seenSrc[sid] = true
					}
				}
				for i := range peerItems {
					pmsList, pmsErr := h.playback.BuildMediaSourcesE(c.Request.Context(), c.Request, p, &peerItems[i])
					if pmsErr != nil {
						jsonErr(c, http.StatusInternalServerError, pmsErr.Error())
						return
					}
					for _, pms := range pmsList {
						sid, _ := pms["Id"].(string)
						if sid != "" && seenSrc[sid] {
							continue
						}
						if sid != "" {
							seenSrc[sid] = true
						}
						sources = append(sources, pms)
					}
				}
			}
		}
	}

	if strings.TrimSpace(selectedSourceID) != "" {
		sources = playback.FilterMediaSources(sources, item.ID, selectedSourceID)
	}

	if enhCfg.EnablePlaybackMediaSourceName {
		for _, ms := range sources {
			if name := enhance.FormatBeautifiedMediaSourceName(ms); name != "" {
				ms["Name"] = name
			}
		}
	}

	if enhCfg.EnableIntroMarkerCards && !isPlayback && item.Type == "Episode" {
		var mk model.IntroMarker
		err := h.db.Read().Where("item_id = ?", item.ID).First(&mk).Error
		if err != nil && item.SeriesID != "" {
			err = h.db.Read().Where("series_id = ? AND season_num = ? AND item_id = ''", item.SeriesID, item.SeasonNum).First(&mk).Error
		}
		if err == nil {
			for _, ms := range sources {
				enhance.AppendIntroMarkerCards(ms, &mk, item.RuntimeTicks)
			}
		}
	}

	resp["MediaSources"] = sources
	c.JSON(http.StatusOK, resp)
}

func (h *Handler) StreamVideo(c *gin.Context) {
	p := getPrincipal(c)
	itemID := c.Param("itemId")
	if itemID == "" {
		itemID = c.Param("seriesId")
	}
	item := h.getItemByID(itemID)
	if item == nil {
		jsonErr(c, http.StatusNotFound, "item not found")
		return
	}
	sourceID := queryCI(c, "MediaSourceId")
	h.playback.Stream(c.Writer, c.Request, p, item, sourceID, false)
}

func (h *Handler) DownloadVideo(c *gin.Context) {
	p := getPrincipal(c)
	itemID := c.Param("itemId")
	if itemID == "" {
		itemID = c.Param("seriesId")
	}
	item := h.getItemByID(itemID)
	if item == nil {
		jsonErr(c, http.StatusNotFound, "item not found")
		return
	}
	sourceID := queryCI(c, "MediaSourceId")
	h.playback.Stream(c.Writer, c.Request, p, item, sourceID, true)
}

func (h *Handler) RejectTranscode(c *gin.Context) {
	jsonErr(c, http.StatusBadRequest, "server-side transcoding and HLS are not supported; use direct play")
}

type playbackEventBody struct {
	ItemID        string     `json:"ItemId"`
	MediaSourceID string     `json:"MediaSourceId"`
	PlaySessionID string     `json:"PlaySessionId"`
	PositionTicks *flexInt64 `json:"PositionTicks"`
	RunTimeTicks  *flexInt64 `json:"RunTimeTicks"`
	IsPaused      bool       `json:"IsPaused"`
	Failed        bool       `json:"Failed"`
	EventName     string     `json:"EventName"`
}

func (h *Handler) backfillRuntimeTicks(itemID string, rt int64) error {
	if h == nil || h.db == nil || itemID == "" || rt <= 0 {
		return nil
	}
	affected := false
	txErr := h.db.Gorm.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.Item{}).Where("id = ? AND runtime_ticks = 0", itemID).Update("runtime_ticks", rt)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		affected = true
		// Record the pending invalidation in the SAME transaction as the
		// runtime_ticks write: if the immediate invalidation attempt below
		// fails, this durable row survives for a later flush to retry --
		// unlike relying on runtime_ticks still being 0, which it no longer is.
		return progress.RecordPendingInvalidation(tx, itemID, "runtime")
	})
	if txErr != nil {
		return txErr
	}
	if !affected {
		return nil
	}
	return progress.FlushPendingInvalidations(h.db)
}

func (h *Handler) resolvePlaybackRuntimeTicks(item *model.Item, body playbackEventBody) (int64, error) {
	if body.RunTimeTicks != nil && int64(*body.RunTimeTicks) > 0 {
		rt := int64(*body.RunTimeTicks)
		if item != nil && item.RuntimeTicks <= 0 {
			item.RuntimeTicks = rt
			if err := h.backfillRuntimeTicks(item.ID, rt); err != nil {
				return rt, err
			}
		}
		return rt, nil
	}
	if item == nil {
		return 0, nil
	}
	if item.RuntimeTicks > 0 {
		return item.RuntimeTicks, nil
	}
	// Fallback to probed media_sources.duration_secs (matching playback.BuildMediaSourcesBatch)
	// and backfill items.runtime_ticks so future completion checks have the duration immediately.
	var durSecs float64
	if msID := strings.TrimSpace(body.MediaSourceID); msID != "" {
		var src model.MediaSource
		if err := h.db.Read().Select("duration_secs").Where("id = ? AND item_id = ?", msID, item.ID).First(&src).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, err
		} else if err == nil && src.DurationSecs > 0 {
			durSecs = src.DurationSecs
		}
	}
	if durSecs <= 0 {
		var src model.MediaSource
		if err := h.db.Read().Select("duration_secs").Where("item_id = ? AND duration_secs > 0", item.ID).Order("duration_secs DESC").First(&src).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, err
		} else if err == nil && src.DurationSecs > 0 {
			durSecs = src.DurationSecs
		}
	}
	if durSecs > 0 {
		rt := int64(durSecs * 1e7)
		item.RuntimeTicks = rt
		if err := h.backfillRuntimeTicks(item.ID, rt); err != nil {
			return rt, err
		}
		return rt, nil
	}
	return 0, nil
}

func (h *Handler) ReportPlaying(c *gin.Context) {
	h.handlePlaybackEvent(c, "start")
}

func (h *Handler) ReportProgress(c *gin.Context) {
	h.handlePlaybackEvent(c, "progress")
}

func (h *Handler) ReportStopped(c *gin.Context) {
	h.handlePlaybackEvent(c, "stop")
}

func (h *Handler) handlePlaybackEvent(c *gin.Context, kind string) {
	p := getPrincipal(c)
	if p == nil || p.IsAPIKey || p.User == nil {
		jsonErr(c, http.StatusUnauthorized, "user token required")
		return
	}
	var body playbackEventBody
	if c.Request.Body != nil {
		if raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20)); err == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
	}
	if body.ItemID == "" {
		body.ItemID = queryCI(c, "ItemId")
	}
	if body.MediaSourceID == "" {
		body.MediaSourceID = queryCI(c, "MediaSourceId")
	}
	if body.PlaySessionID == "" {
		body.PlaySessionID = queryCI(c, "PlaySessionId")
	}
	if body.PositionTicks == nil {
		if rawPos := queryCI(c, "PositionTicks"); rawPos != "" {
			if n, err := strconv.ParseInt(rawPos, 10, 64); err == nil {
				v := flexInt64(n)
				body.PositionTicks = &v
			}
		}
	}
	if body.ItemID == "" {
		c.Status(http.StatusNoContent)
		return
	}

	var pos int64
	hasPos := body.PositionTicks != nil && int64(*body.PositionTicks) >= 0
	if hasPos {
		pos = int64(*body.PositionTicks)
	}

	// Capture previous lease pause state before updating so progress heartbeats can
	// accurately detect pause / unpause transitions.
	var prevPaused bool
	var hadLease bool
	if kind == "progress" && h.webhooks != nil {
		var prevLease model.PlaybackLease
		q := h.db.Read().Where("user_id = ? AND item_id = ?", p.User.ID, body.ItemID)
		if body.PlaySessionID != "" {
			q = q.Where("play_session_id = ?", body.PlaySessionID)
		} else if p.Client.DeviceID != "" {
			q = q.Where("device_id = ?", p.Client.DeviceID)
		}
		if q.Order("updated_at DESC").First(&prevLease).Error == nil {
			prevPaused = prevLease.IsPaused
			hadLease = true
		}
	}

	if kind == "stop" {
		h.auth.ReleaseLease(p.User.ID, body.PlaySessionID, p.Client.DeviceID, body.ItemID)
	} else if body.PositionTicks == nil || int64(*body.PositionTicks) >= 0 {
		_ = h.auth.AcquireOrRenewLease(p, body.PlaySessionID, body.ItemID, body.MediaSourceID, pos, body.IsPaused)
	}

	// Persist UserData progress with Jellyfin/Emby/MediaStationGo-aligned thresholds so
	// brief accidental opens (e.g. 1-59s on unprobed STRM or <5% on known-runtime items)
	// do not pollute Continue Watching.
	var ud model.UserData
	err := h.db.Gorm.Where("user_id = ? AND item_id = ?", p.User.ID, body.ItemID).First(&ud).Error
	isNewRecord := errors.Is(err, gorm.ErrRecordNotFound)
	if isNewRecord {
		ud = model.UserData{UserID: p.User.ID, ItemID: body.ItemID}
	}
	now := time.Now().UTC()
	shouldPersist := false
	playedToCompletion := false
	var loadedItem *model.Item
	getItem := func() *model.Item {
		if loadedItem == nil {
			loadedItem = h.getItemByID(body.ItemID)
		}
		return loadedItem
	}

	if kind == "stop" && body.Failed {
		// Align with Jellyfin SessionManager.OnPlaybackStopped: ignore failed playback so
		// it neither marks the item completed nor overwrites existing resume progress.
	} else if hasPos && pos > 0 {
		item := getItem()
		runtime, rtErr := h.resolvePlaybackRuntimeTicks(item, body)
		if rtErr != nil {
			jsonErr(c, http.StatusInternalServerError, rtErr.Error())
			return
		}
		if runtime <= 0 && h.mediainfo != nil && item != nil {
			h.mediainfo.EnsurePlaybackMediaInfo(item, "playback_"+kind)
		}
		decision := classifyPlaybackPosition(pos, runtime, h.resumeThresholdsCtx(progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))))
		switch decision {
		case playbackDecisionCompleted:
			playedToCompletion = true
			ud.Played = true
			ud.PositionTicks = 0
			if ud.PlayCount == 0 {
				ud.PlayCount = 1
			}
			ud.LastPlayedAt = &now
			ud.UpdatedAt = now
			shouldPersist = true
		case playbackDecisionResumable:
			ud.PositionTicks = pos
			ud.HideFromResume = false
			ud.Played = false
			if ud.PlayCount == 0 {
				ud.PlayCount = 1
			}
			ud.LastPlayedAt = &now
			ud.UpdatedAt = now
			shouldPersist = true
		case playbackDecisionIgnoreTooEarly, playbackDecisionShortClip:
			// Below resume threshold (e.g. opened for 1s) or too short for resume:
			// never add a new Resume entry, and if an existing resumable entry was scrubbed
			// back near the start, clear its PositionTicks so it exits Continue Watching.
			if !isNewRecord && ud.PositionTicks > 0 {
				ud.PositionTicks = 0
				ud.UpdatedAt = now
				shouldPersist = true
			}
		}
	} else if kind == "stop" && body.PositionTicks == nil {
		// Align with Jellyfin SessionManager.OnPlaybackStopped: when a client stops
		// playback cleanly without reporting PositionTicks, assume playback completed.
		playedToCompletion = true
		ud.Played = true
		ud.PositionTicks = 0
		ud.PlayCount++
		ud.LastPlayedAt = &now
		ud.UpdatedAt = now
		shouldPersist = true
	} else if hasPos && pos == 0 && kind != "start" && !isNewRecord && ud.PositionTicks > 0 {
		ud.PositionTicks = 0
		ud.UpdatedAt = now
		shouldPersist = true
	}

	if shouldPersist {
		err := h.db.Gorm.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
			if err := progress.AcquireBarrier(tx); err != nil {
				return err
			}
			if err := tx.Save(&ud).Error; err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			jsonErr(c, http.StatusInternalServerError, err.Error())
			return
		}
		// Periodic playback heartbeats (kind=="progress") while still in-progress
		// already mark the single series dirty inside the transaction above; skip
		// the synchronous full-series reload + second write transaction so active
		// playback never stalls the SQLite single writer every 5-10 seconds.
		if kind != "progress" || playedToCompletion || ud.Played {
			h.refreshProgressForItem(c.Request.Context(), p.User.ID, body.ItemID)
		}
	}
	if h.webhooks != nil {
		var whEvent string
		switch kind {
		case "start":
			whEvent = webhook.EventPlaybackStart
		case "stop":
			whEvent = webhook.EventPlaybackStop
		case "progress":
			evName := strings.ToLower(strings.TrimSpace(body.EventName))
			switch {
			case evName == "pause" || (hadLease && !prevPaused && body.IsPaused):
				whEvent = webhook.EventPlaybackPause
			case evName == "unpause" || (hadLease && prevPaused && !body.IsPaused):
				whEvent = webhook.EventPlaybackUnpause
			}
		}
		if whEvent != "" {
			if item := getItem(); item != nil {
				h.webhooks.EmitPlayback(whEvent, p.User, item, webhookSessionFromPrincipal(c, p), webhook.PlaybackInput{
					PlaySessionID:      body.PlaySessionID,
					MediaSourceID:      body.MediaSourceID,
					PositionTicks:      pos,
					PlayedToCompletion: playedToCompletion,
				})
			}
		}
	}
	if h.mediainfo != nil {
		switch kind {
		case "start":
			if item := getItem(); item != nil {
				h.mediainfo.OnPlaybackStarted(body.PlaySessionID, item)
			}
		case "stop":
			h.mediainfo.OnPlaybackStopped(body.PlaySessionID)
		}
	}
	if h.introskip != nil {
		if item := getItem(); item != nil {
			h.introskip.OnPlaybackEvent(kind, body.EventName, body.PlaySessionID, p.User, item, pos, body.IsPaused)
		}
	}
	c.Status(http.StatusNoContent)
}

func (h *Handler) Capabilities(c *gin.Context) {
	c.Status(http.StatusNoContent)
}

// --- UserData, Played, Favorite, Resume ---

// refreshProgressForItem incrementally repairs the materialized series state for
// one item after a user_data write. Non-episode items are read live and no-op.
func (h *Handler) refreshProgressForItem(ctx context.Context, userID, itemID string) {
	if h == nil || h.progress == nil || userID == "" || itemID == "" {
		return
	}
	_ = h.progress.RecomputeForItem(ctx, userID, itemID)
}

// progressItemSeriesKey resolves the series progress key for an item id at the handler layer.
func progressItemSeriesKey(db *database.DB, itemID string) (string, error) {
	if db == nil || itemID == "" {
		return "", nil
	}
	var it model.Item
	if err := db.Read().Select("id, type, series_id, season_id").Where("id = ?", itemID).First(&it).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", nil
		}
		return "", err
	}
	if it.Type == "Episode" {
		if it.SeriesID != "" {
			return it.SeriesID, nil
		}
		if it.SeasonID != "" {
			var season model.Item
			if err := db.Read().Select("id, series_id").Where("id = ?", it.SeasonID).First(&season).Error; err == nil && season.SeriesID != "" {
				return season.SeriesID, nil
			}
			return "season:" + it.SeasonID, nil
		}
	}
	if it.Type == "Series" {
		return it.ID, nil
	}
	return "", nil
}
func (h *Handler) GetUserData(c *gin.Context) {
	p := getPrincipal(c)
	if !h.checkUserScope(c, p, c.Param("userId")) {
		return
	}
	uid := c.Param("userId")
	if uid == "" && p.User != nil {
		uid = p.User.ID
	}
	itemID := c.Param("itemId")
	var ud model.UserData
	_ = h.db.Gorm.Where("user_id = ? AND item_id = ?", uid, itemID).First(&ud).Error
	c.JSON(http.StatusOK, userDataResponse(itemID, &ud))
}

func (h *Handler) UpdateUserData(c *gin.Context) {
	p := getPrincipal(c)
	targetUser, ok := h.resolveUserWriteTarget(c, p, c.Param("userId"))
	if !ok {
		return
	}
	itemID := c.Param("itemId")
	var body struct {
		PlaybackPositionTicks *int64  `json:"PlaybackPositionTicks"`
		Played                *bool   `json:"Played"`
		IsFavorite            *bool   `json:"IsFavorite"`
		PlayCount             *int    `json:"PlayCount"`
		LastPlayedDate        *string `json:"LastPlayedDate"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		jsonErr(c, http.StatusBadRequest, "invalid userdata payload")
		return
	}
	ud := h.loadOrInitUserData(targetUser.ID, itemID)
	prevPlayed := ud.Played
	prevFav := ud.IsFavorite
	if body.PlaybackPositionTicks != nil {
		if *body.PlaybackPositionTicks < 0 {
			jsonErr(c, http.StatusBadRequest, "negative position is not allowed")
			return
		}
		ud.PositionTicks = *body.PlaybackPositionTicks
		if *body.PlaybackPositionTicks > 0 {
			ud.HideFromResume = false
		}
	}
	if body.Played != nil {
		ud.Played = *body.Played
		if ud.Played && (body.PlaybackPositionTicks == nil || *body.PlaybackPositionTicks == 0) {
			ud.PositionTicks = 0
		}
	}
	if body.IsFavorite != nil {
		ud.IsFavorite = *body.IsFavorite
	}
	if body.PlayCount != nil {
		if *body.PlayCount < 0 {
			jsonErr(c, http.StatusBadRequest, "negative play count is not allowed")
			return
		}
		ud.PlayCount = *body.PlayCount
	}
	now := time.Now().UTC()
	if body.LastPlayedDate != nil {
		if parsed, ok := parseEmbyTime(*body.LastPlayedDate); ok {
			tUTC := parsed.UTC()
			ud.LastPlayedAt = &tUTC
		}
	} else if (body.PlaybackPositionTicks != nil && *body.PlaybackPositionTicks > 0) || (body.Played != nil && *body.Played && ud.LastPlayedAt == nil) {
		ud.LastPlayedAt = &now
	}
	ud.UpdatedAt = now
	err := h.db.Gorm.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if err := progress.AcquireBarrier(tx); err != nil {
			return err
		}
		if err := tx.Save(ud).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	h.refreshProgressForItem(c.Request.Context(), targetUser.ID, itemID)
	if h.webhooks != nil {
		playedChanged := body.Played != nil && *body.Played != prevPlayed
		favChanged := body.IsFavorite != nil && *body.IsFavorite != prevFav
		if playedChanged || favChanged {
			if item := h.getItemByID(itemID); item != nil {
				sess := webhookSessionFromPrincipal(c, p)
				if playedChanged {
					h.webhooks.EmitPlayedStatus(ud.Played, targetUser, item, ud, sess)
				}
				if favChanged {
					h.webhooks.EmitFavorite(ud.IsFavorite, targetUser, item, ud, sess)
				}
			}
		}
	}
	c.JSON(http.StatusOK, userDataResponse(itemID, ud))
}

func (h *Handler) SetPlayed(played bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		p := getPrincipal(c)
		targetUser, ok := h.resolveUserWriteTarget(c, p, c.Param("userId"))
		if !ok {
			return
		}
		itemID := c.Param("itemId")
		ud := h.loadOrInitUserData(targetUser.ID, itemID)
		prevPlayed := ud.Played
		ud.Played = played
		if played {
			ud.PositionTicks = 0
			if ud.PlayCount == 0 {
				ud.PlayCount = 1
			}
			now := time.Now().UTC()
			ud.LastPlayedAt = &now
		}
		ud.UpdatedAt = time.Now().UTC()
		err := h.db.Gorm.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
			if err := progress.AcquireBarrier(tx); err != nil {
				return err
			}
			if err := tx.Save(ud).Error; err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			jsonErr(c, http.StatusInternalServerError, err.Error())
			return
		}
		h.refreshProgressForItem(c.Request.Context(), targetUser.ID, itemID)
		if h.webhooks != nil && prevPlayed != played {
			if item := h.getItemByID(itemID); item != nil {
				h.webhooks.EmitPlayedStatus(played, targetUser, item, ud, webhookSessionFromPrincipal(c, p))
			}
		}
		c.JSON(http.StatusOK, userDataResponse(itemID, ud))
	}
}

func (h *Handler) SetFavorite(fav bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		p := getPrincipal(c)
		targetUser, ok := h.resolveUserWriteTarget(c, p, c.Param("userId"))
		if !ok {
			return
		}
		itemID := c.Param("itemId")
		ud := h.loadOrInitUserData(targetUser.ID, itemID)
		prevFav := ud.IsFavorite
		ud.IsFavorite = fav
		ud.UpdatedAt = time.Now().UTC()
		err := h.db.Gorm.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
			if err := progress.AcquireBarrier(tx); err != nil {
				return err
			}
			if err := tx.Save(ud).Error; err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			jsonErr(c, http.StatusInternalServerError, err.Error())
			return
		}
		h.refreshProgressForItem(c.Request.Context(), targetUser.ID, itemID)
		if h.webhooks != nil && prevFav != fav {
			if item := h.getItemByID(itemID); item != nil {
				h.webhooks.EmitFavorite(fav, targetUser, item, ud, webhookSessionFromPrincipal(c, p))
			}
		}
		if fav && !prevFav && h.introskip != nil && h.introskip.Enabled() && h.introskip.GetConfig().ScanIntroOnFavorite {
			if item := h.getItemByID(itemID); item != nil {
				if h.tasks != nil {
					switch item.Type {
					case "Series":
						_, _, _ = h.tasks.Enqueue("scan_intro", 4, map[string]any{"series_id": item.ID}, "收藏剧集扫描片头："+item.Name)
					case "Season":
						_, _, _ = h.tasks.Enqueue("scan_intro", 4, map[string]any{"series_id": item.SeriesID, "season_num": item.SeasonNum}, "收藏季扫描片头："+item.Name)
					case "Episode":
						_, _, _ = h.tasks.Enqueue("scan_intro", 4, map[string]any{"series_id": item.SeriesID, "season_num": item.SeasonNum}, "收藏剧集扫描片头："+item.Name)
						if h.mediainfo != nil && h.mediainfo.Enabled() && !h.mediainfo.HasValidMediaInfo(item.ID) {
							h.mediainfo.EnqueueExtractItem(item.ID, "favorite", false)
						}
					}
				}
			}
		}
		c.JSON(http.StatusOK, userDataResponse(itemID, ud))
	}
}

func (h *Handler) HideFromResume(c *gin.Context) {
	p := getPrincipal(c)
	targetUser, ok := h.resolveUserWriteTarget(c, p, c.Param("userId"))
	if !ok {
		return
	}
	itemID := c.Param("itemId")
	hide := true
	if raw := queryCI(c, "Hide"); raw != "" {
		hide = strings.EqualFold(raw, "true")
	} else {
		var body struct {
			Hide *bool `json:"Hide"`
		}
		if c.ShouldBindJSON(&body) == nil && body.Hide != nil {
			hide = *body.Hide
		}
	}
	ud := h.loadOrInitUserData(targetUser.ID, itemID)
	ud.HideFromResume = hide
	ud.UpdatedAt = time.Now().UTC()
	err := h.db.Gorm.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if err := progress.AcquireBarrier(tx); err != nil {
			return err
		}
		if err := tx.Save(ud).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	h.refreshProgressForItem(c.Request.Context(), targetUser.ID, itemID)
	c.JSON(http.StatusOK, userDataResponse(itemID, ud))
}

func (h *Handler) ClearResume(c *gin.Context) {
	p := getPrincipal(c)
	if p == nil || p.IsAPIKey || p.User == nil {
		jsonErr(c, http.StatusUnauthorized, "user token required")
		return
	}
	ctx := c.Request.Context()
	if itemID := c.Param("itemId"); itemID != "" {
		seriesKey, serr := progressItemSeriesKey(h.db, itemID)
		if serr != nil {
			jsonErr(c, http.StatusInternalServerError, serr.Error())
			return
		}
		err := h.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := progress.AcquireBarrier(tx); err != nil {
				return err
			}
			now := time.Now().UTC()
			res := tx.Model(&model.UserData{}).
				Where("user_id = ? AND item_id = ?", p.User.ID, itemID).
				Updates(map[string]any{
					"position_ticks":   0,
					"hide_from_resume": false,
					"updated_at":       now,
					"last_activity_at": gorm.Expr("COALESCE(last_played_at, ?)", now),
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return nil
			}
			if seriesKey != "" {
				return model.BumpUserGenerationDirtySeries(tx, p.User.ID, seriesKey)
			}
			// Movies/non-series rows still need a user data_revision bump so
			// prewarmed Resume/WebHome/list caches are immediately invalidated.
			return model.BumpUserGenerationDirtyItem(tx, p.User.ID, itemID)
		})
		if err != nil {
			jsonErr(c, http.StatusInternalServerError, err.Error())
			return
		}
		if seriesKey != "" {
			h.refreshProgressForItem(ctx, p.User.ID, itemID)
		}
	} else {
		err := h.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := progress.AcquireBarrier(tx); err != nil {
				return err
			}
			now := time.Now().UTC()
			res := tx.Model(&model.UserData{}).
				Where("user_id = ?", p.User.ID).
				Updates(map[string]any{
					"position_ticks":   0,
					"hide_from_resume": false,
					"updated_at":       now,
					"last_activity_at": gorm.Expr("COALESCE(last_played_at, ?)", now),
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return nil
			}
			return model.BumpUserGenerationDirty(tx, p.User.ID)
		})
		if err != nil {
			jsonErr(c, http.StatusInternalServerError, err.Error())
			return
		}
	}
	c.Status(http.StatusNoContent)
}

// --- Standard Emby Management Compat ---

func (h *Handler) ListUsersCompat(c *gin.Context) {
	p := getPrincipal(c)
	if p == nil || (!p.IsAPIKey && (p.User == nil || !p.User.IsAdmin)) {
		jsonErr(c, http.StatusForbidden, "admin required")
		return
	}
	var users []model.User
	_ = h.db.Gorm.Order("created_at ASC").Find(&users).Error
	out := make([]map[string]any, 0, len(users))
	for i := range users {
		view, err := h.userDTO(c.Request.Context(), &users[i], h.auth.ResolvePolicy(&users[i]))
		if err != nil {
			jsonErr(c, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, view)
	}
	if strings.HasSuffix(strings.ToLower(c.Request.URL.Path), "/query") {
		c.JSON(http.StatusOK, gin.H{"Items": out, "TotalRecordCount": len(out)})
		return
	}
	c.JSON(http.StatusOK, out)
}

func (h *Handler) ListSessionsCompat(c *gin.Context) {
	p := getPrincipal(c)
	if p == nil || (!p.IsAPIKey && (p.User == nil || !p.User.IsAdmin)) {
		jsonErr(c, http.StatusForbidden, "admin required")
		return
	}
	var leases []model.PlaybackLease
	_ = h.db.Gorm.Where("expires_at >= ?", time.Now().UTC()).Find(&leases).Error
	out := make([]map[string]any, 0, len(leases))
	for _, l := range leases {
		out = append(out, map[string]any{
			"Id":               l.PlaySessionID,
			"UserId":           l.UserID,
			"DeviceId":         l.DeviceID,
			"DeviceName":       l.DeviceName,
			"Client":           l.Client,
			"LastActivityDate": formatEmbyTime(l.UpdatedAt),
			"PlayState": map[string]any{
				"PositionTicks": l.PositionTicks,
				"IsPaused":      l.IsPaused,
			},
		})
	}
	c.JSON(http.StatusOK, out)
}

// RemoteImagesCompat implements Emby's GET /Items/:itemId/RemoteImages.
//
// MoviePilot's Emby module reads Images from this endpoint before falling back to
// a local image; emby-lite performs no remote image search, so the Emby-shaped
// "no remote candidates" envelope is the truthful answer and keeps clients on
// their documented fallback. (A 404 happens to be tolerated by MoviePilot's HTTP
// helper, which only returns nil on transport errors, but other Emby clients
// treat a missing endpoint as a protocol error, so the real shape is served.)
func (h *Handler) RemoteImagesCompat(c *gin.Context) {
	itemID := c.Param("itemId")
	// An unknown identifier is not an error here: emby-lite never searches remote
	// providers, so "no candidates" is the truthful answer for any identifier and
	// keeps clients on their documented local-image fallback.
	if item := h.getItemByID(itemID); item != nil {
		if p := getPrincipal(c); !h.auth.CanAccessLibrary(p, item.LibraryID) {
			jsonErr(c, http.StatusNotFound, "item not found")
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"Images":           []any{},
		"TotalRecordCount": 0,
	})
}

// RemoteImageProvidersCompat implements GET /Items/:itemId/RemoteImages/Providers.
func (h *Handler) RemoteImageProvidersCompat(c *gin.Context) {
	c.JSON(http.StatusOK, []any{})
}

// MergeVersionsCompat implements Emby's POST /Videos/MergeVersions?Ids=a,b.
func (h *Handler) MergeVersionsCompat(c *gin.Context) {
	p := getPrincipal(c)
	if p == nil || (!p.IsAPIKey && (p.User == nil || !p.User.IsAdmin)) {
		jsonErr(c, http.StatusForbidden, "admin required")
		return
	}
	ids := splitCSV(queryCI(c, "Ids"))
	if len(ids) == 0 {
		var body struct {
			Ids []string `json:"Ids"`
		}
		if c.ShouldBindJSON(&body) == nil {
			ids = body.Ids
		}
	}
	primaryID, err := scanner.MergeItemsManual(h.db, ids)
	if err != nil {
		jsonErr(c, http.StatusBadRequest, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"Id": primaryID})
}

// SplitVersionsCompat implements Emby's DELETE /Videos/:itemId/AlternateSources.
func (h *Handler) SplitVersionsCompat(c *gin.Context) {
	p := getPrincipal(c)
	if p == nil || (!p.IsAPIKey && (p.User == nil || !p.User.IsAdmin)) {
		jsonErr(c, http.StatusForbidden, "admin required")
		return
	}
	itemID := c.Param("itemId")
	ids, err := scanner.SplitItemVersions(h.db, itemID)
	if err != nil {
		jsonErr(c, http.StatusBadRequest, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"Ids": ids})
}

// --- Helpers ---

// principalWithScopedUser returns a principal carrying the user identified by
// the request scope, so per-user endpoints behave identically for API-key and
// token callers.
//
// API-key principals have no user of their own. Endpoints such as Continue
// Watching, Next Up and Favorites are nevertheless scoped to an explicit
// :userId path segment or UserId query parameter, and MoviePilot-style
// integrations authenticate with an API key only. Without this, those endpoints
// returned an empty result for every API-key caller even though the scoped
// user's state existed.
// resolveScopedPrincipal resolves an explicit per-user scope (":userId" path
// segment or UserId query parameter) into a concrete (principal, error) pair.
// API-key callers keep their APIKeyID, admin callers may target any existing
// user, regular users may only target themselves, missing users map to 404 and
// DB failures map to 500. It never silently falls back to the higher-privilege
// caller or to the global branch.
func (h *Handler) resolveScopedPrincipal(c *gin.Context, p *auth.Principal, targetUserID string) (*auth.Principal, bool) {
	targetUserID = strings.TrimSpace(targetUserID)
	if p == nil {
		jsonErr(c, http.StatusUnauthorized, "user token required")
		return nil, false
	}
	if targetUserID == "" {
		return p, true
	}
	if p.User != nil && p.User.ID == targetUserID {
		return p, true
	}
	if !p.IsAPIKey && (p.User == nil || !p.User.IsAdmin) {
		jsonErr(c, http.StatusForbidden, "cannot access another user's scope")
		return nil, false
	}
	var u model.User
	if err := h.db.Read().WithContext(c.Request.Context()).Where("id = ?", targetUserID).First(&u).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			jsonErr(c, http.StatusNotFound, "user not found")
			return nil, false
		}
		jsonErr(c, http.StatusInternalServerError, "failed to load user")
		return nil, false
	}
	return &auth.Principal{
		User:     &u,
		Token:    p.Token,
		TokenID:  p.TokenID,
		IsAPIKey: p.IsAPIKey,
		APIKeyID: p.APIKeyID,
		Client:   p.Client,
		Policy:   h.auth.ResolvePolicy(&u),
	}, true
}

// principalWithScopedUser is kept for legacy call sites; new code should use
// resolveScopedPrincipal so errors are never silently swallowed.
func (h *Handler) principalWithScopedUser(p *auth.Principal, scopedUserID string) *auth.Principal {
	scopedUserID = strings.TrimSpace(scopedUserID)
	if p == nil || scopedUserID == "" {
		return p
	}
	if p.User != nil {
		if p.User.ID == scopedUserID || !p.User.IsAdmin {
			return p
		}
	}
	u := h.userByID(scopedUserID)
	if u == nil {
		return p
	}
	return &auth.Principal{IsAPIKey: p.IsAPIKey, APIKeyID: p.APIKeyID, User: u, Policy: h.auth.ResolvePolicy(u)}
}

// userByID loads a user record by identifier, returning nil when absent.
func (h *Handler) userByID(userID string) *model.User {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil
	}
	var u model.User
	if err := h.db.Gorm.Where("id = ?", userID).First(&u).Error; err != nil {
		return nil
	}
	return &u
}

// checkUserScope legacy helper: delegates to resolveScopedPrincipal.
func (h *Handler) checkUserScope(c *gin.Context, p *auth.Principal, targetUserID string) bool {
	_, ok := h.resolveScopedPrincipal(c, p, targetUserID)
	return ok
}

// resolveUserWriteTarget authorizes a write against user-scoped playback state
// (UserData, PlayedItems, FavoriteItems, HideFromResume) and resolves the
// target user record.
//
// Regular user tokens can only modify their own user data. API-key callers
// (e.g. MoviePilot / watchsync) and admin user tokens may modify any existing
// user's state, matching official Emby server behavior.
func (h *Handler) resolveUserWriteTarget(c *gin.Context, p *auth.Principal, targetUserID string) (*model.User, bool) {
	if p == nil {
		jsonErr(c, http.StatusUnauthorized, "user token required")
		return nil, false
	}
	targetUserID = strings.TrimSpace(targetUserID)
	if targetUserID == "" {
		targetUserID = strings.TrimSpace(queryCI(c, "UserId"))
	}
	if p.IsAPIKey {
		if targetUserID == "" {
			jsonErr(c, http.StatusBadRequest, "userId is required")
			return nil, false
		}
		u := h.userByID(targetUserID)
		if u == nil {
			jsonErr(c, http.StatusNotFound, "user not found")
			return nil, false
		}
		return u, true
	}
	if p.User == nil {
		jsonErr(c, http.StatusUnauthorized, "user token required")
		return nil, false
	}
	if targetUserID == "" || targetUserID == p.User.ID {
		return p.User, true
	}
	if !p.User.IsAdmin {
		jsonErr(c, http.StatusForbidden, "can only modify your own user data")
		return nil, false
	}
	u := h.userByID(targetUserID)
	if u == nil {
		jsonErr(c, http.StatusNotFound, "user not found")
		return nil, false
	}
	return u, true
}

func parseEmbyTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func (h *Handler) loadOrInitUserData(userID, itemID string) *model.UserData {
	var ud model.UserData
	if err := h.db.Gorm.Where("user_id = ? AND item_id = ?", userID, itemID).First(&ud).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return &model.UserData{UserID: userID, ItemID: itemID}
	}
	return &ud
}

func userDataResponse(itemID string, ud *model.UserData) map[string]any {
	m := map[string]any{
		"PlaybackPositionTicks": ud.PositionTicks,
		"PlayCount":             ud.PlayCount,
		"IsFavorite":            ud.IsFavorite,
		"Played":                ud.Played,
		"Key":                   itemID,
		"ItemId":                itemID,
	}
	if ud.LastPlayedAt != nil {
		m["LastPlayedDate"] = formatEmbyTime(*ud.LastPlayedAt)
	}
	return m
}

func queryCI(c *gin.Context, key string) string {
	if v := c.Query(key); v != "" {
		return v
	}
	for k, vals := range c.Request.URL.Query() {
		if strings.EqualFold(k, key) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

// queryAllCI collects all values for a query key case-insensitively (supporting both
// comma-separated ?SortBy=A,B and repeated ?SortBy=A&SortBy=B forms used by Retrofit/Yamby).
func queryAllCI(c *gin.Context, key string) string {
	var collected []string
	for k, vals := range c.Request.URL.Query() {
		if !strings.EqualFold(k, key) {
			continue
		}
		for _, v := range vals {
			if t := strings.TrimSpace(v); t != "" {
				collected = append(collected, t)
			}
		}
	}
	return strings.Join(collected, ",")
}

func queryIntCI(c *gin.Context, key string, fallback int) int {
	raw := queryCI(c, key)
	if raw == "" {
		return fallback
	}
	if n, err := strconv.Atoi(raw); err == nil {
		return n
	}
	return fallback
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func splitMulti(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '|' })
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func containsCI(slice []string, target string) bool {
	for _, s := range slice {
		if strings.EqualFold(s, target) {
			return true
		}
	}
	return false
}

func normalizeImageKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "primary":
		return "Primary"
	case "backdrop":
		return "Backdrop"
	case "thumb":
		return "Thumb"
	case "logo":
		return "Logo"
	case "banner":
		return "Banner"
	default:
		return strings.TrimSpace(raw)
	}
}

func hasAnyCI(slice []string, targets ...string) bool {
	for _, t := range targets {
		if containsCI(slice, t) {
			return true
		}
	}
	return false
}

func isDescendingOrder(raw string) bool {
	v := strings.TrimSpace(raw)
	return strings.EqualFold(v, "Descending") || strings.EqualFold(v, "Desc")
}

// sortNameExpr matches Emby/Jellyfin's SortName ordering: a case-insensitive ordinal
// comparison of the stored sort_name. Pinyin initials are only used for search matching,
// never for ordering.
const sortNameExpr = "LOWER(items.sort_name)"

// sortNameExprFor pins SortName ordering to UTF-8 code point order on PostgreSQL.
// Jellyfin compares SortName with StringComparison.OrdinalIgnoreCase, while PostgreSQL's
// default text collation depends on the database locale and can reorder CJK/punctuation.
func sortNameExprFor(dialect string) string {
	if dialect == "postgres" {
		return sortNameExpr + ` COLLATE "C"`
	}
	return sortNameExpr
}

type orderBuildOpts struct {
	Dialect              string
	HasUserDataJoin      bool
	HasLatestEpisodeJoin bool
}

func buildOrderClause(sortBy, sortOrder string) string {
	return buildOrderClauseWithOpts(sortBy, sortOrder, orderBuildOpts{})
}

func buildOrderClauseWithUserData(sortBy, sortOrder string, hasUserDataJoin bool) string {
	return buildOrderClauseWithOpts(sortBy, sortOrder, orderBuildOpts{HasUserDataJoin: hasUserDataJoin})
}

func buildOrderClauseWithOpts(sortBy, sortOrder string, opts orderBuildOpts) string {
	orders := splitCSV(sortOrder)
	dirFor := func(i int) string {
		raw := ""
		if i < len(orders) {
			raw = orders[i]
		} else if len(orders) > 0 {
			raw = orders[0]
		}
		if isDescendingOrder(raw) {
			return "DESC"
		}
		return "ASC"
	}
	fields := splitCSV(sortBy)
	sortExpr := sortNameExprFor(opts.Dialect)
	if len(fields) == 0 {
		dir := dirFor(0)
		return sortExpr + " " + dir + ", items.id ASC"
	}
	premiereExpr := "CASE WHEN items.premiere_date <> '' THEN substr(items.premiere_date, 1, 10) WHEN items.year > 0 THEN printf('%04d-01-01', items.year) ELSE '' END"
	if opts.Dialect == "postgres" {
		premiereExpr = "CASE WHEN items.premiere_date <> '' THEN substring(items.premiere_date from 1 for 10) WHEN items.year > 0 THEN lpad(CAST(items.year AS TEXT), 4, '0') || '-01-01' ELSE '' END"
	}
	var clauses []string
	isRandom := false
	for i, f := range fields {
		dir := dirFor(i)
		switch strings.ToLower(strings.TrimSpace(f)) {
		case "random":
			clauses = append(clauses, "RANDOM()")
			isRandom = true
		case "isfolder":
			// Emby's IsFolderComparer yields 0 for folders and 1 for everything
			// else, so an ascending order lists browsable containers first. Real
			// directory entries rank ahead of the other containers (Series/Season
			// also report is_folder=true) so a client asking for
			// IncludeItemTypes=Movie,Series,Video,Folder sees the folders first.
			// When a client passes a single SortOrder (e.g. SortBy=IsFolder,DateCreated
			// &SortOrder=Descending), that direction applies to the secondary sort
			// while folders stay pinned at the top just like the web client.
			folderDir := dir
			if len(fields) > 1 && len(orders) <= 1 {
				folderDir = "ASC"
			}
			clauses = append(clauses, "CASE WHEN items.type = 'Folder' THEN 0 WHEN items.is_folder THEN 1 ELSE 2 END "+folderDir)
		case "sortname", "name", "default", "seriessortname":
			clauses = append(clauses, sortExpr+" "+dir)
		case "productionyear":
			clauses = append(clauses, "CASE WHEN items.year > 0 THEN 0 ELSE 1 END ASC, items.year "+dir)
		case "datecreated", "latestadded":
			clauses = append(clauses, "items.added_at "+dir)
		case "datelastcontentadded", "seriesdatelastcontentadded", "datelastepisodeadded":
			if opts.HasLatestEpisodeJoin {
				clauses = append(clauses, "COALESCE(ep_latest.max_added_at, items.added_at) "+dir)
			} else {
				clauses = append(clauses, "items.added_at "+dir)
			}
		case "datelastsaved", "datemodified":
			clauses = append(clauses, "items.updated_at "+dir)
		case "dateplayed", "seriesdateplayed":
			if opts.HasUserDataJoin {
				clauses = append(clauses, "CASE WHEN ud_sort.last_played_at IS NULL AND ud_sort.updated_at IS NULL THEN 1 ELSE 0 END ASC, COALESCE(ud_sort.last_played_at, ud_sort.updated_at) "+dir)
			} else {
				clauses = append(clauses, "items.added_at "+dir)
			}
		case "playcount":
			if opts.HasUserDataJoin {
				clauses = append(clauses, "COALESCE(ud_sort.play_count, 0) "+dir)
			}
		case "isplayed":
			if opts.HasUserDataJoin {
				clauses = append(clauses, "CASE WHEN ud_sort.played THEN 1 ELSE 0 END "+dir)
			}
		case "isunplayed":
			if opts.HasUserDataJoin {
				clauses = append(clauses, "CASE WHEN ud_sort.played THEN 0 ELSE 1 END "+dir)
			}
		case "isfavoriteorliked":
			if opts.HasUserDataJoin {
				clauses = append(clauses, "CASE WHEN ud_sort.is_favorite THEN 1 ELSE 0 END "+dir)
			}
		case "premieredate", "startdate", "seriesdatelastreleased":
			clauses = append(clauses, "CASE WHEN items.premiere_date <> '' OR items.year > 0 THEN 0 ELSE 1 END ASC, "+premiereExpr+" "+dir)
		case "communityrating":
			clauses = append(clauses, "CASE WHEN items.community_rating > 0 THEN 0 ELSE 1 END ASC, items.community_rating "+dir)
		case "criticrating":
			clauses = append(clauses, "CASE WHEN items.critic_rating > 0 THEN 0 ELSE 1 END ASC, items.critic_rating "+dir)
		case "officialrating":
			clauses = append(clauses, "CASE WHEN items.official_rating <> '' THEN 0 ELSE 1 END ASC, LOWER(items.official_rating) "+dir)
		case "runtime":
			clauses = append(clauses, "CASE WHEN items.runtime_ticks > 0 THEN 0 ELSE 1 END ASC, items.runtime_ticks "+dir)
		case "indexnumber":
			clauses = append(clauses, "items.episode_num "+dir)
		case "parentindexnumber":
			clauses = append(clauses, "items.season_num "+dir)
		case "airedepisodeorder":
			clauses = append(clauses, "items.season_num "+dir+", items.episode_num "+dir)
		case "filename":
			clauses = append(clauses, sortExpr+" "+dir+", LOWER(items.dir_path) "+dir)
		case "path":
			clauses = append(clauses, "LOWER(items.dir_path) "+dir+", LOWER(items.sort_name) "+dir)
		case "studio":
			clauses = append(clauses, "CASE WHEN items.studios_json <> '' AND items.studios_json <> '[]' THEN 0 ELSE 1 END ASC, LOWER(items.studios_json) "+dir)
		case "videobitrate", "bitrate":
			clauses = append(clauses, "COALESCE((SELECT MAX(ms.bitrate) FROM media_sources ms WHERE ms.item_id = items.id), 0) "+dir)
		}
	}
	if len(clauses) == 0 {
		dir := dirFor(0)
		return sortExpr + " " + dir + ", items.id ASC"
	}
	if !isRandom {
		clauses = append(clauses, "items.id ASC")
	}
	return strings.Join(clauses, ", ")
}

func escapeSQLLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func (h *Handler) applyItemSearch(q *gorm.DB, rawTerm string) *gorm.DB {
	term := strings.TrimSpace(rawTerm)
	if term == "" {
		return q
	}
	excludeOrig := h.enhanceConfig().ExcludeOriginalTitleFromSearch
	tokens := strings.Fields(strings.ToLower(term))
	if len(tokens) <= 1 {
		like := "%" + escapeSQLLike(strings.ToLower(term)) + "%"
		if excludeOrig {
			switch {
			case h.db.Dialect == "postgres" && h.db.HasTrgm:
				return q.Where("(items.name % ? OR items.name ILIKE ? ESCAPE '\\' OR items.sort_name ILIKE ? ESCAPE '\\' OR items.pinyin_initials ILIKE ? ESCAPE '\\')",
					term, like, like, like)
			case h.db.Dialect == "sqlite" && h.db.HasFTS5:
				ftsQuery := sanitizeFTSQuery(term)
				if ftsQuery != "" {
					return q.Where("(items.id IN (SELECT item_id FROM items_fts WHERE items_fts MATCH ?) OR LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.sort_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials LIKE ? ESCAPE '\\')",
						"{name pinyin_initials} : "+ftsQuery, like, like, like)
				}
				return q.Where("(LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.sort_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials LIKE ? ESCAPE '\\')", like, like, like)
			default:
				return q.Where("(LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.sort_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials LIKE ? ESCAPE '\\')", like, like, like)
			}
		}
		switch {
		case h.db.Dialect == "postgres" && h.db.HasTrgm:
			return q.Where("(items.name % ? OR items.original_name % ? OR items.name ILIKE ? ESCAPE '\\' OR items.original_name ILIKE ? ESCAPE '\\' OR items.sort_name ILIKE ? ESCAPE '\\' OR items.pinyin_initials ILIKE ? ESCAPE '\\')",
				term, term, like, like, like, like)
		case h.db.Dialect == "sqlite" && h.db.HasFTS5:
			ftsQuery := sanitizeFTSQuery(term)
			if ftsQuery != "" {
				return q.Where("(items.id IN (SELECT item_id FROM items_fts WHERE items_fts MATCH ?) OR LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.original_name) LIKE ? ESCAPE '\\' OR LOWER(items.sort_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials LIKE ? ESCAPE '\\')",
					ftsQuery, like, like, like, like)
			}
			return q.Where("(LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.original_name) LIKE ? ESCAPE '\\' OR LOWER(items.sort_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials LIKE ? ESCAPE '\\')", like, like, like, like)
		default:
			return q.Where("(LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.original_name) LIKE ? ESCAPE '\\' OR LOWER(items.sort_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials LIKE ? ESCAPE '\\')", like, like, like, like)
		}
	}
	for _, tok := range tokens {
		like := "%" + escapeSQLLike(tok) + "%"
		if excludeOrig {
			if h.db.Dialect == "postgres" {
				q = q.Where("(items.name ILIKE ? ESCAPE '\\' OR items.sort_name ILIKE ? ESCAPE '\\' OR items.pinyin_initials ILIKE ? ESCAPE '\\')", like, like, like)
			} else {
				q = q.Where("(LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.sort_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials LIKE ? ESCAPE '\\')", like, like, like)
			}
		} else if h.db.Dialect == "postgres" {
			q = q.Where("(items.name ILIKE ? ESCAPE '\\' OR items.original_name ILIKE ? ESCAPE '\\' OR items.sort_name ILIKE ? ESCAPE '\\' OR items.pinyin_initials ILIKE ? ESCAPE '\\')", like, like, like, like)
		} else {
			q = q.Where("(LOWER(items.name) LIKE ? ESCAPE '\\' OR LOWER(items.original_name) LIKE ? ESCAPE '\\' OR LOWER(items.sort_name) LIKE ? ESCAPE '\\' OR items.pinyin_initials LIKE ? ESCAPE '\\')", like, like, like, like)
		}
	}
	return q
}

// GetSystemLogs implements Emby GET /System/Logs (admin-only).
func (h *Handler) GetSystemLogs(c *gin.Context) {
	p := getPrincipal(c)
	if p == nil || (!p.IsAPIKey && (p.User == nil || !p.User.IsAdmin)) {
		jsonErr(c, http.StatusForbidden, "admin required")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	size := 0
	if h.logging != nil {
		size = len(h.logging.RenderText(nil, 2000))
	}
	c.JSON(http.StatusOK, []map[string]any{
		{
			"Name":         "emby-lite.log",
			"DateCreated":  now,
			"DateModified": now,
			"Size":         size,
		},
	})
}

// GetSystemLogFile implements Emby GET /System/Logs/Log and /System/Logs/:name (admin-only).
func (h *Handler) GetSystemLogFile(c *gin.Context) {
	p := getPrincipal(c)
	if p == nil || (!p.IsAPIKey && (p.User == nil || !p.User.IsAdmin)) {
		jsonErr(c, http.StatusForbidden, "admin required")
		return
	}
	var rev *bool
	if raw := strings.TrimSpace(queryCI(c, "reverse")); raw != "" {
		b := strings.EqualFold(raw, "true") || raw == "1"
		rev = &b
	}
	limit := queryIntCI(c, "limit", 2000)
	text := ""
	if h.logging != nil {
		text = h.logging.RenderText(rev, limit)
	}
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(text))
}

func sanitizeFTSQuery(raw string) string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var terms []string
	for _, cleaned := range parts {
		cleaned = strings.TrimSpace(cleaned)
		if cleaned != "" {
			terms = append(terms, `"`+cleaned+`"*`)
		}
	}
	return strings.Join(terms, " ")
}
