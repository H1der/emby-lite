package emby

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/enhance"
	"emby-lite/internal/model"
	"emby-lite/internal/playback"

	"gorm.io/gorm"
)

const ProtocolVersion = "4.10.2.0"

const (
	embyLocalAuthProviderID  = "Emby.Server.Implementations.LocalAuthenticationProvider"
	embyLocalPasswordResetID = "Emby.Server.Implementations.LocalPasswordResetProvider"
)

// stableNumericID produces a deterministic positive 52-bit int64 ID for Emby NameLongIdPair
// objects (GenreItems, Studios, TagItems). Keeping it <= 52 bits guarantees exact representation
// in both int64 (Kotlin/Java/Go/Swift) and IEEE-754 double (JavaScript) clients.
func stableNumericID(prefix, name string) int64 {
	sum := sha256.Sum256([]byte(prefix + ":" + strings.ToLower(strings.TrimSpace(name))))
	v, err := strconv.ParseInt(hex.EncodeToString(sum[:])[:13], 16, 64)
	if err != nil || v <= 0 {
		return 1
	}
	return v
}

func (h *Handler) serverID() string {
	return h.serverIDCtx(context.Background())
}

func (h *Handler) serverIDCtx(ctx context.Context) string {
	return h.db.GetSettingCtx(ctx, "server_id", "emby-lite-server")
}

func (h *Handler) serverName() string {
	return h.db.GetSetting("server_name", h.cfg.Server.ServerName)
}

func (h *Handler) userDTO(ctx context.Context, u *model.User, policy auth.EffectivePolicy) (map[string]any, error) {
	configMap, err := h.effectiveUserConfigMap(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	m := map[string]any{
		"Name":                      u.Username,
		"ServerId":                  h.serverID(),
		"ServerName":                h.serverName(),
		"Id":                        u.ID,
		"HasPassword":               true,
		"HasConfiguredPassword":     true,
		"HasConfiguredEasyPassword": false,
		"EnableAutoLogin":           false,
		"Configuration":             configMap,
		"Policy": map[string]any{
			"IsAdministrator":                  u.IsAdmin,
			"IsHidden":                         false,
			"IsHiddenRemotely":                 false,
			"IsHiddenFromUnusedDevices":        false,
			"IsDisabled":                       u.Disabled,
			"EnableUserPreferenceAccess":       true,
			"EnableRemoteAccess":               true,
			"EnableMediaPlayback":              policy.AllowPlayback,
			"EnableAudioPlaybackTranscoding":   false,
			"EnableVideoPlaybackTranscoding":   false,
			"EnablePlaybackRemuxing":           false,
			"EnableContentDeletion":            u.IsAdmin,
			"EnableContentDownloading":         policy.AllowDownload,
			"EnableSubtitleDownloading":        false,
			"EnableSubtitleManagement":         false,
			"EnableSyncTranscoding":            false,
			"EnableMediaConversion":            false,
			"EnableLiveTvAccess":               false,
			"EnableLiveTvManagement":           false,
			"EnablePublicSharing":              false,
			"EnableCollectionManagement":       u.IsAdmin,
			"EnableRemoteControlOfOtherUsers":  false,
			"EnableSharedDeviceControl":        false,
			"EnableAllChannels":                true,
			"EnableAllFolders":                 u.IsAdmin,
			"EnableAllDevices":                 true,
			"SimultaneousStreamLimit":          policy.MaxConcurrentStreams,
			"RemoteClientBitrateLimit":         0,
			"InvalidLoginAttemptCount":         0,
			"BlockedTags":                      []string{},
			"IncludeTags":                      []string{},
			"AccessSchedules":                  []any{},
			"BlockUnratedItems":                []string{},
			"EnabledFolders":                   []string{},
			"EnabledDevices":                   []string{},
			"EnabledChannels":                  []string{},
			"ExcludedSubFolders":               []string{},
			"EnableContentDeletionFromFolders": []string{},
			"AuthenticationProviderId":         embyLocalAuthProviderID,
			"PasswordResetProviderId":          embyLocalPasswordResetID,
		},
	}
	if u.LastLoginAt != nil {
		ts := formatEmbyTime(*u.LastLoginAt)
		m["LastLoginDate"] = ts
		m["LastActivityDate"] = ts
	}
	return m, nil
}

func (h *Handler) libraryViewDTO(lib *model.Library, p *auth.Principal) map[string]any {
	return h.libraryViewDTOWithFallbackCtx(context.Background(), lib, p, "", true)
}

func (h *Handler) libraryViewDTOWithFallback(lib *model.Library, p *auth.Principal, fallbackTag string, allowQuery bool) map[string]any {
	return h.libraryViewDTOWithFallbackCtx(context.Background(), lib, p, fallbackTag, allowQuery)
}

func (h *Handler) libraryViewDTOWithFallbackCtx(ctx context.Context, lib *model.Library, p *auth.Principal, fallbackTag string, allowQuery bool) map[string]any {
	collectionType := "movies"
	switch lib.Kind {
	case "tvshows":
		collectionType = "tvshows"
	case "mixed":
		collectionType = "mixed"
	case "boxsets":
		collectionType = "boxsets"
	}

	imageTags := map[string]string{}
	if lib.CoverRevision != "" {
		imageTags["Primary"] = h.signTagCtx(ctx, p, lib.ID, "Primary", lib.CoverRevision)
	} else if fallbackTag != "" {
		imageTags["Primary"] = h.signTagCtx(ctx, p, lib.ID, "Primary", fallbackTag)
	} else if allowQuery {
		if firstImg, err := h.firstPrimaryImageForLibraryCtx(ctx, lib.ID); err == nil {
			imageTags["Primary"] = h.signTagCtx(ctx, p, lib.ID, "Primary", firstImg.Tag)
		}
	}

	return map[string]any{
		"Name":                     lib.Name,
		"SortName":                 strings.ToLower(lib.Name),
		"ServerId":                 h.serverIDCtx(ctx),
		"Id":                       lib.ID,
		"ParentId":                 "root",
		"Type":                     "CollectionFolder",
		"CollectionType":           collectionType,
		"IsFolder":                 true,
		"LocationType":             "Virtual",
		"DisplayPreferencesId":     lib.ID,
		"PlayAccess":               "Full",
		"CanDelete":                false,
		"CanDownload":              false,
		"EnableMediaSourceDisplay": true,
		"PrimaryImageAspectRatio":  16.0 / 9.0,
		"ImageTags":                imageTags,
		"BackdropImageTags":        []string{},
		"Genres":                   []string{},
		"GenreItems":               []map[string]any{},
		"Tags":                     []string{},
		"TagItems":                 []map[string]any{},
		"Studios":                  []map[string]any{},
		"ExternalUrls":             []any{},
		"ProviderIds":              map[string]string{},
		// Emby reports a library (CollectionFolder) as a virtual container with exactly
		// one child level: the physical root folders. Reporting the real item total here
		// makes clients render a bogus count next to the library name.
		"ChildCount":  1,
		"DateCreated": formatEmbyTime(lib.CreatedAt),
		// Emby's BaseItemDto.Path carries the folder location. For a CollectionFolder
		// that is the library's primary physical root, which media managers read to
		// map a library back to a directory (MoviePilot's get_librarys exposes it as
		// the library path). Without it those clients show a null path.
		"Path":      primaryLibraryPath(lib),
		"Locations": libraryPaths(lib),
		"UserData": map[string]any{
			"PlaybackPositionTicks": 0,
			"PlayCount":             0,
			"IsFavorite":            false,
			"Played":                false,
			"Key":                   lib.ID,
			"ItemId":                lib.ID,
		},
	}
}

// libraryPaths decodes a library's configured physical roots.
//
// Emby exposes these as BaseItemDto.Locations, and clients use them to map a
// library back to the directories it covers.
func libraryPaths(lib *model.Library) []string {
	var paths []string
	if err := json.Unmarshal([]byte(lib.PathsJSON), &paths); err != nil || paths == nil {
		return []string{}
	}
	return paths
}

// primaryLibraryPath returns the first configured root of a library, the value
// Emby reports in BaseItemDto.Path for a CollectionFolder. It returns an empty
// string for a library without roots rather than a null pointer.
func primaryLibraryPath(lib *model.Library) string {
	if paths := libraryPaths(lib); len(paths) > 0 {
		return paths[0]
	}
	return ""
}

func (h *Handler) libraryViewsDTOs(ctx context.Context, libs []model.Library, p *auth.Principal) ([]map[string]any, error) {
	if len(libs) == 0 {
		return []map[string]any{}, nil
	}
	var needIDs []string
	for i := range libs {
		if libs[i].CoverRevision == "" {
			needIDs = append(needIDs, libs[i].ID)
		}
	}
	fallbackTags := make(map[string]string, len(needIDs))
	if len(needIDs) > 0 {
		imgs, err := h.firstPrimaryImagesForLibrariesCtx(ctx, needIDs)
		if err != nil {
			return nil, err
		}
		for libID, img := range imgs {
			fallbackTags[libID] = img.Tag
		}
	}
	out := make([]map[string]any, 0, len(libs))
	for i := range libs {
		out = append(out, h.libraryViewDTOWithFallbackCtx(ctx, &libs[i], p, fallbackTags[libs[i].ID], false))
	}
	return out, nil
}

func (h *Handler) libCoverNegativeKey(libID string) string {
	return libID + ":" + h.db.GetLibraryRevision()
}

func (h *Handler) libraryCoverKnownEmpty(libID string) bool {
	key := libID + ":" + h.db.GetLibraryRevision()
	h.libNoCoverMu.RLock()
	exp, ok := h.libNoCover[key]
	h.libNoCoverMu.RUnlock()
	return ok && time.Now().Before(exp)
}

// markLibraryCoverEmpty pins the negative-cache entry to the library revision
// observed before the query started. If the revision moved (e.g. a scan added a
// cover) the stale empty result is discarded instead of hiding the new cover.
func (h *Handler) markLibraryCoverEmpty(libID, observedRev string) {
	if observedRev == "" || h.db.GetLibraryRevision() != observedRev {
		return
	}
	key := libID + ":" + observedRev
	h.libNoCoverMu.Lock()
	if h.libNoCover == nil || len(h.libNoCover) > 512 {
		h.libNoCover = make(map[string]time.Time, 64)
	}
	h.libNoCover[key] = time.Now().Add(5 * time.Minute)
	h.libNoCoverMu.Unlock()
}

type libraryCoverCacheEntry struct {
	img       model.ItemImage
	expiresAt time.Time
}

func (h *Handler) libraryCoverCached(libID, rev string) (model.ItemImage, bool) {
	key := libID + ":" + rev
	h.libCoverMu.RLock()
	entry, ok := h.libCover[key]
	h.libCoverMu.RUnlock()
	if !ok || time.Now().After(entry.expiresAt) {
		return model.ItemImage{}, false
	}
	return entry.img, true
}

// storeLibraryCover pins a positive cover result to the library revision that
// was observed before the query started; if the revision moved meanwhile the
// result is returned but not cached so it cannot mask newer media.
func (h *Handler) storeLibraryCover(libID, observedRev string, img model.ItemImage) {
	if observedRev == "" || h.db.GetLibraryRevision() != observedRev {
		return
	}
	key := libID + ":" + observedRev
	h.libCoverMu.Lock()
	if h.libCover == nil || len(h.libCover) > 512 {
		h.libCover = make(map[string]libraryCoverCacheEntry, 64)
	}
	h.libCover[key] = libraryCoverCacheEntry{img: img, expiresAt: time.Now().Add(5 * time.Minute)}
	h.libCoverMu.Unlock()
}

// firstPrimaryImageForLibrary returns the newest library item Primary image
// using the (library_id, soft_deleted_at, added_at DESC, id) index with LIMIT 1
// and per-library-revision positive/negative caches.
func (h *Handler) firstPrimaryImageForLibrary(libID string) (model.ItemImage, error) {
	return h.firstPrimaryImageForLibraryCtx(context.Background(), libID)
}

func (h *Handler) firstPrimaryImageForLibraryCtx(ctx context.Context, libID string) (model.ItemImage, error) {
	var img model.ItemImage
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return img, err
	}
	if strings.TrimSpace(libID) == "" {
		return img, gorm.ErrRecordNotFound
	}
	if h.libraryCoverKnownEmpty(libID) {
		return img, gorm.ErrRecordNotFound
	}
	observedRev := h.db.GetLibraryRevision()
	if cached, ok := h.libraryCoverCached(libID, observedRev); ok {
		return cached, nil
	}
	// Prefer top-level display types (Movie/Series/BoxSet) with locally servable
	// Primary images (matching GetItemImage's local/extracted/upload filter) via
	// idx_items_browse_added so TV/anime libraries with thousands of imageless
	// episodes avoid scanning episodes and never shadow a servable fallback with
	// a remote-only image that GetItemImage would reject with 404.
	servableSources := []string{"local", "extracted", "upload"}
	type coverCandidate struct {
		ID      string
		AddedAt time.Time
	}
	var best *coverCandidate
	for _, typ := range []string{"Movie", "Series", "BoxSet"} {
		var cands []coverCandidate
		err := h.db.Read().WithContext(ctx).Table("items").
			Select("items.id, items.added_at").
			Where("items.library_id = ? AND items.soft_deleted_at IS NULL AND items.type = ?", libID, typ).
			Where("EXISTS (SELECT 1 FROM item_images ii WHERE ii.item_id = items.id AND ii.kind = ? AND ii.source_type IN ?)", "Primary", servableSources).
			Order("items.added_at DESC, items.id ASC").
			Limit(1).Scan(&cands).Error
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return img, cerr
			}
			return img, err
		}
		if len(cands) == 1 {
			c := cands[0]
			if best == nil || c.AddedAt.After(best.AddedAt) || (c.AddedAt.Equal(best.AddedAt) && c.ID < best.ID) {
				cp := c
				best = &cp
			}
		}
	}
	if cerr := ctx.Err(); cerr != nil {
		return img, cerr
	}
	var imgs []model.ItemImage
	if best != nil {
		err := h.db.Read().WithContext(ctx).Table("item_images").
			Select("item_images.*").
			Joins("JOIN items ON items.id = item_images.item_id AND items.library_id = ? AND items.soft_deleted_at IS NULL", libID).
			Where("item_images.item_id = ? AND item_images.kind = ? AND item_images.source_type IN ?", best.ID, "Primary", servableSources).
			Order("item_images.index_num ASC, item_images.id ASC").
			Limit(1).Find(&imgs).Error
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return img, cerr
			}
			return img, err
		}
	}
	// Fallback 1: any servable Primary image in the library (e.g. raw Video/Episode/Folder).
	if len(imgs) == 0 {
		err := h.db.Read().WithContext(ctx).Table("items").
			Select("item_images.*").
			Joins("JOIN item_images ON item_images.item_id = items.id AND item_images.kind = ? AND item_images.source_type IN ?", "Primary", servableSources).
			Where("items.library_id = ? AND items.soft_deleted_at IS NULL", libID).
			Order("items.added_at DESC, items.id ASC, item_images.index_num ASC, item_images.id ASC").
			Limit(1).Find(&imgs).Error
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return img, cerr
			}
			return img, err
		}
	}
	// Fallback 2: if no locally servable cover exists at all, preserve any Primary tag.
	if len(imgs) == 0 {
		err := h.db.Read().WithContext(ctx).Table("items").
			Select("item_images.*").
			Joins("JOIN item_images ON item_images.item_id = items.id AND item_images.kind = ?", "Primary").
			Where("items.library_id = ? AND items.soft_deleted_at IS NULL", libID).
			Order("items.added_at DESC, items.id ASC, item_images.index_num ASC, item_images.id ASC").
			Limit(1).Find(&imgs).Error
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return img, cerr
			}
			return img, err
		}
	}
	if cerr := ctx.Err(); cerr != nil {
		return img, cerr
	}
	if len(imgs) == 0 {
		h.markLibraryCoverEmpty(libID, observedRev)
		return img, gorm.ErrRecordNotFound
	}
	h.storeLibraryCover(libID, observedRev, imgs[0])
	return imgs[0], nil
}

// firstPrimaryImagesForLibraries resolves cover fallbacks per library via the
// LIMIT 1 indexed query (never a window-function full scan over item_images)
// and honors both positive and negative per-library-revision caches.
func (h *Handler) firstPrimaryImagesForLibraries(libIDs []string) (map[string]model.ItemImage, error) {
	return h.firstPrimaryImagesForLibrariesCtx(context.Background(), libIDs)
}

func (h *Handler) firstPrimaryImagesForLibrariesCtx(ctx context.Context, libIDs []string) (map[string]model.ItemImage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out := make(map[string]model.ItemImage, len(libIDs))
	for _, id := range libIDs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if strings.TrimSpace(id) == "" {
			continue
		}
		if h.libraryCoverKnownEmpty(id) {
			continue
		}
		img, err := h.firstPrimaryImageForLibraryCtx(ctx, id)
		if err != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			return nil, err
		}
		out[id] = img
	}
	return out, nil
}

func (h *Handler) virtualLibraryViewDTO(vl *model.VirtualLibrary, p *auth.Principal) map[string]any {
	return h.virtualLibraryViewDTOCtx(context.Background(), vl, p)
}

func (h *Handler) virtualLibraryViewDTOCtx(ctx context.Context, vl *model.VirtualLibrary, p *auth.Principal) map[string]any {
	imageTags := map[string]string{}
	if vl.CoverRevision != "" {
		imageTags["Primary"] = h.signTagCtx(ctx, p, vl.ID, "Primary", vl.CoverRevision)
	}
	return map[string]any{
		"Name":                     vl.Name,
		"SortName":                 strings.ToLower(vl.Name),
		"ServerId":                 h.serverIDCtx(ctx),
		"Id":                       vl.ID,
		"ParentId":                 "root",
		"Type":                     "CollectionFolder",
		"CollectionType":           "mixed",
		"IsFolder":                 true,
		"LocationType":             "Virtual",
		"DisplayPreferencesId":     vl.ID,
		"PlayAccess":               "Full",
		"CanDelete":                false,
		"CanDownload":              false,
		"EnableMediaSourceDisplay": true,
		"PrimaryImageAspectRatio":  16.0 / 9.0,
		"ImageTags":                imageTags,
		"BackdropImageTags":        []string{},
		"Genres":                   []string{},
		"GenreItems":               []map[string]any{},
		"Tags":                     []string{},
		"TagItems":                 []map[string]any{},
		"Studios":                  []map[string]any{},
		"ExternalUrls":             []any{},
		"ProviderIds":              map[string]string{},
		"DateCreated":              formatEmbyTime(vl.CreatedAt),
		"UserData": map[string]any{
			"PlaybackPositionTicks": 0,
			"PlayCount":             0,
			"IsFavorite":            false,
			"Played":                false,
			"Key":                   vl.ID,
			"ItemId":                vl.ID,
		},
	}
}

func (h *Handler) itemDTOErr(r *http.Request, p *auth.Principal, item *model.Item, detail bool) (map[string]any, error) {
	if item == nil {
		return map[string]any{}, nil
	}
	list, err := h.itemsToDTOsErr(r, p, []model.Item{*item}, detail)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return map[string]any{}, nil
	}
	return list[0], nil
}

func (h *Handler) itemDTO(r *http.Request, p *auth.Principal, item *model.Item, detail bool) map[string]any {
	out, _ := h.itemDTOErr(r, p, item, detail)
	if out == nil {
		return map[string]any{}
	}
	return out
}

// instead of per-item N+1 queries.
func (h *Handler) itemsToDTOs(r *http.Request, p *auth.Principal, items []model.Item, detail bool) []map[string]any {
	out, _ := h.itemsToDTOsErr(r, p, items, detail)
	if out == nil {
		return []map[string]any{}
	}
	return out
}

func (h *Handler) itemsToDTOsErr(r *http.Request, p *auth.Principal, items []model.Item, detail bool) ([]map[string]any, error) {
	if detail {
		return h.itemsToDTOsWithMaskErr(r, p, items, dtoFieldsFull())
	}
	return h.itemsToDTOsWithMaskErr(r, p, items, dtoFieldsBasic())
}

// itemsToDTOsWithMask converts a batch of Items into Emby-compatible DTOs, materializing
// only the optional relations/fields requested by mask. Legacy wrapper: callers that
// populate shared caches must use itemsToDTOsWithMaskErr so dependency failures abort.
func (h *Handler) itemsToDTOsWithMask(r *http.Request, p *auth.Principal, items []model.Item, mask dtoFieldMask) []map[string]any {
	out, _ := h.itemsToDTOsWithMaskErr(r, p, items, mask)
	if out == nil {
		return []map[string]any{}
	}
	return out
}

// itemsToDTOsWithMaskErr is the error-propagating DTO builder for cache paths.
// Any required preload failure (images, user data, unplayed counts, genres, tags,
// people, media sources, chapters, counts, collections, folder scan) fails the
// whole component instead of producing a partial DTO that would be cached.
func dtoCtx(r *http.Request) context.Context {
	if r != nil {
		return r.Context()
	}
	return context.Background()
}

func (h *Handler) itemsToDTOsWithMaskErr(r *http.Request, p *auth.Principal, items []model.Item, mask dtoFieldMask) ([]map[string]any, error) {
	if len(items) == 0 {
		return []map[string]any{}, nil
	}

	batchCtx := dtoCtx(r)
	rdb := h.db.Read().WithContext(batchCtx)
	var qerr error
	fail := func(err error) {
		if qerr == nil && err != nil {
			qerr = err
		}
	}
	serverID := h.serverIDCtx(batchCtx)
	uid := ""
	if p != nil && p.User != nil {
		uid = p.User.ID
	}
	signUID := "anon"
	if uid != "" {
		signUID = uid
	}
	imgSecret := h.auth.ImageSecretCtx(batchCtx)
	signItemTag := func(itemID, kind, rawTag string) string {
		return auth.SignImageTag(imgSecret, signUID, itemID, kind, rawTag)
	}
	canDownload := p != nil && p.Policy.AllowDownload
	canDelete := p != nil && p.User != nil && p.User.IsAdmin

	itemIDs := make([]string, 0, len(items))
	parentCandidateSet := map[string]bool{}
	var playableItems []model.Item
	var allSeriesIDs []string
	var allSeasonIDs []string
	var seriesTypeIDs []string
	var seasonTypeIDs []string
	var boxsetTypeIDs []string
	type folderMeta struct {
		ID        string
		LibraryID string
		DirPath   string
	}
	var folderTypeIDs []string
	var folderMetas []folderMeta
	needLightSource := !mask.MediaSources && (mask.Path || mask.Container)
	for i := range items {
		it := &items[i]
		itemIDs = append(itemIDs, it.ID)
		if it.Type == "Series" {
			allSeriesIDs = append(allSeriesIDs, it.ID)
		} else if it.Type == "Season" {
			allSeasonIDs = append(allSeasonIDs, it.ID)
		}
		if it.Type == "Season" {
			if it.SeriesID != "" {
				parentCandidateSet[it.SeriesID] = true
			}
			if it.ParentID != "" {
				parentCandidateSet[it.ParentID] = true
			}
		}
		if it.Type == "Episode" {
			if it.SeasonID != "" {
				parentCandidateSet[it.SeasonID] = true
			}
			if it.SeriesID != "" {
				parentCandidateSet[it.SeriesID] = true
			}
			if it.ParentID != "" {
				parentCandidateSet[it.ParentID] = true
			}
		}
		if (mask.MediaSources || needLightSource) && (it.Type == "Movie" || it.Type == "Episode") {
			playableItems = append(playableItems, *it)
		}
		if mask.Counts {
			if it.Type == "Series" {
				seriesTypeIDs = append(seriesTypeIDs, it.ID)
			} else if it.Type == "Season" {
				seasonTypeIDs = append(seasonTypeIDs, it.ID)
			} else if it.Type == "BoxSet" {
				boxsetTypeIDs = append(boxsetTypeIDs, it.ID)
			}
		}
		// Folders always report how many children they hold: clients (and our own web
		// UI) use it to render "N 项" on a folder card, and Emby's ItemFields set is
		// not consistent about requesting Counts for folder listings.
		if it.Type == "Folder" {
			folderTypeIDs = append(folderTypeIDs, it.ID)
			folderMetas = append(folderMetas, folderMeta{
				ID:        it.ID,
				LibraryID: it.LibraryID,
				DirPath:   strings.TrimSpace(it.DirPath),
			})
		}
	}

	// 1. Batch-load parent Series/Season hierarchy first so Episodes/Seasons can recover
	// missing or dangling SeriesID/SeasonID links and load the right parent artwork.
	type parentRow struct {
		ID            string
		Type          string
		Name          string
		SeriesID      string
		ParentID      string
		SoftDeletedAt *time.Time
	}
	parentRowsByID := make(map[string]parentRow, len(parentCandidateSet))
	loadParents := func(idSet map[string]bool) {
		if len(idSet) == 0 {
			return
		}
		pIDs := make([]string, 0, len(idSet))
		for pid := range idSet {
			if pid != "" {
				if _, loaded := parentRowsByID[pid]; !loaded {
					pIDs = append(pIDs, pid)
				}
			}
		}
		if len(pIDs) == 0 {
			return
		}
		var rows []parentRow
		err := rdb.Table("items").
			Select("id, type, name, series_id, parent_id, soft_deleted_at").
			Where("id IN ?", pIDs).
			Scan(&rows).Error
		fail(err)
		for _, pr := range rows {
			parentRowsByID[pr.ID] = pr
		}
	}
	loadParents(parentCandidateSet)

	// One optional second-hop batch lookup when an Episode/Season only points to a Season/Folder
	// whose own SeriesID/ParentID was not in the initial candidate set.
	secondHopSet := map[string]bool{}
	for _, pr := range parentRowsByID {
		if pr.SeriesID != "" {
			if _, ok := parentRowsByID[pr.SeriesID]; !ok {
				secondHopSet[pr.SeriesID] = true
			}
		}
		if pr.ParentID != "" && pr.Type != "Series" {
			if _, ok := parentRowsByID[pr.ParentID]; !ok {
				secondHopSet[pr.ParentID] = true
			}
		}
	}
	loadParents(secondHopSet)

	resolveSeriesFor := func(item *model.Item) (string, string) {
		// Try active Series rows first, then soft-deleted Series rows, then path fallback.
		candidates := make([]string, 0, 4)
		addCand := func(id string) {
			if id == "" {
				return
			}
			for _, existing := range candidates {
				if existing == id {
					return
				}
			}
			candidates = append(candidates, id)
		}
		addCand(item.SeriesID)
		if item.SeasonID != "" {
			if sRow, ok := parentRowsByID[item.SeasonID]; ok {
				addCand(sRow.SeriesID)
				if sRow.ParentID != "" {
					if gRow, ok := parentRowsByID[sRow.ParentID]; ok && gRow.Type == "Series" {
						addCand(gRow.ID)
					}
				}
			}
		}
		if item.ParentID != "" {
			if pRow, ok := parentRowsByID[item.ParentID]; ok {
				if pRow.Type == "Series" {
					addCand(pRow.ID)
				} else {
					addCand(pRow.SeriesID)
					if pRow.ParentID != "" {
						if gRow, ok := parentRowsByID[pRow.ParentID]; ok && gRow.Type == "Series" {
							addCand(gRow.ID)
						}
					}
				}
			}
		}

		// Pass 1: active Series row with non-empty Name.
		for _, cid := range candidates {
			if r, ok := parentRowsByID[cid]; ok && r.SoftDeletedAt == nil && r.Type == "Series" && strings.TrimSpace(r.Name) != "" {
				return r.ID, strings.TrimSpace(r.Name)
			}
		}
		// Pass 2: any active row matching SeriesID candidate (e.g. legacy custom type).
		for _, cid := range candidates {
			if r, ok := parentRowsByID[cid]; ok && r.SoftDeletedAt == nil && r.Type != "Season" && strings.TrimSpace(r.Name) != "" {
				return r.ID, strings.TrimSpace(r.Name)
			}
		}
		// Pass 3: soft-deleted Series row (still preserves real show title over omitting SeriesName).
		for _, cid := range candidates {
			if r, ok := parentRowsByID[cid]; ok && r.Type == "Series" && strings.TrimSpace(r.Name) != "" {
				return r.ID, strings.TrimSpace(r.Name)
			}
		}
		// Pass 4: directory path fallback (matching MediaStationGo).
		resolvedID := item.SeriesID
		if resolvedID == "" && len(candidates) > 0 {
			resolvedID = candidates[0]
		}
		return resolvedID, inferSeriesNameFromDirPath(item.DirPath)
	}

	resolveSeasonFor := func(item *model.Item) (string, string) {
		seasonID := item.SeasonID
		if seasonID == "" && item.ParentID != "" {
			if pRow, ok := parentRowsByID[item.ParentID]; ok && pRow.Type == "Season" {
				seasonID = pRow.ID
			}
		}
		if seasonID != "" {
			if sRow, ok := parentRowsByID[seasonID]; ok && strings.TrimSpace(sRow.Name) != "" {
				return seasonID, strings.TrimSpace(sRow.Name)
			}
		}
		return seasonID, defaultSeasonName(item.SeasonNum)
	}

	type resolvedHierarchy struct {
		seriesID   string
		seriesName string
		seasonID   string
		seasonName string
	}
	resolvedByIdx := make([]resolvedHierarchy, len(items))
	seriesIDSet := map[string]bool{}
	seasonIDSet := map[string]bool{}
	for i := range items {
		it := &items[i]
		if it.Type == "Season" {
			sid, sname := resolveSeriesFor(it)
			resolvedByIdx[i] = resolvedHierarchy{seriesID: sid, seriesName: sname}
			if sid != "" {
				seriesIDSet[sid] = true
			}
		} else if it.Type == "Episode" {
			sid, sname := resolveSeriesFor(it)
			ssnID, ssnName := resolveSeasonFor(it)
			resolvedByIdx[i] = resolvedHierarchy{
				seriesID:   sid,
				seriesName: sname,
				seasonID:   ssnID,
				seasonName: ssnName,
			}
			if sid != "" {
				seriesIDSet[sid] = true
			}
			if ssnID != "" {
				seasonIDSet[ssnID] = true
			}
		}
	}

	// 2. Batch-load images (items + resolved parent Series & Seasons for artwork inheritance).
	imgLookupIDs := make([]string, 0, len(itemIDs)+len(seriesIDSet)+len(seasonIDSet))
	imgLookupSet := make(map[string]bool, len(itemIDs)+len(seriesIDSet)+len(seasonIDSet))
	addImgLookup := func(id string) {
		if id != "" && !imgLookupSet[id] {
			imgLookupSet[id] = true
			imgLookupIDs = append(imgLookupIDs, id)
		}
	}
	for _, id := range itemIDs {
		addImgLookup(id)
	}
	for sid := range seriesIDSet {
		addImgLookup(sid)
	}
	for ssnID := range seasonIDSet {
		addImgLookup(ssnID)
	}
	imagesByItem := make(map[string][]model.ItemImage, len(imgLookupIDs))
	var allImgs []model.ItemImage
	fail(rdb.WithContext(dtoCtx(r)).Where("item_id IN ?", imgLookupIDs).Order("index_num ASC").Find(&allImgs).Error)
	for _, img := range allImgs {
		imagesByItem[img.ItemID] = append(imagesByItem[img.ItemID], img)
	}

	// 3. Batch-load UserData + Series/Season UnplayedItemCount.
	enhCfg := h.enhanceConfig()
	userDataByItem := make(map[string]model.UserData, len(itemIDs))
	if uid != "" {
		var uds []model.UserData
		fail(rdb.WithContext(dtoCtx(r)).Where("user_id = ? AND item_id IN ?", uid, itemIDs).Find(&uds).Error)
		for _, ud := range uds {
			userDataByItem[ud.ItemID] = ud
		}
	}
	unplayedBySeries := make(map[string]int64, len(allSeriesIDs))
	if len(allSeriesIDs) > 0 {
		type unplayedRow struct {
			OwnerID string
			Cnt     int64
		}
		var rows []unplayedRow
		uq := rdb.Table("items").
			Select("series_id AS owner_id, COUNT(*) AS cnt").
			Where("series_id IN ? AND type = ? AND soft_deleted_at IS NULL", allSeriesIDs, "Episode")
		if uid != "" && !enhCfg.EnableSeriesTotalEpisodeCount {
			uq = uq.Where("NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.played = ?)", uid, true)
		}
		fail(uq.Group("series_id").Scan(&rows).Error)
		for _, ur := range rows {
			unplayedBySeries[ur.OwnerID] = ur.Cnt
		}
	}
	unplayedBySeason := make(map[string]int64, len(allSeasonIDs))
	if len(allSeasonIDs) > 0 {
		type unplayedRow struct {
			OwnerID string
			Cnt     int64
		}
		var rows []unplayedRow
		uq := rdb.Table("items").
			Select("season_id AS owner_id, COUNT(*) AS cnt").
			Where("season_id IN ? AND type = ? AND soft_deleted_at IS NULL", allSeasonIDs, "Episode")
		if uid != "" && !enhCfg.EnableSeriesTotalEpisodeCount {
			uq = uq.Where("NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.played = ?)", uid, true)
		}
		fail(uq.Group("season_id").Scan(&rows).Error)
		for _, ur := range rows {
			unplayedBySeason[ur.OwnerID] = ur.Cnt
		}
	}

	// 4. Batch-load Genres only when requested.
	var genresByItem map[string][]string
	if mask.Genres {
		genresByItem = make(map[string][]string, len(itemIDs))
		var allGenres []model.ItemGenre
		fail(rdb.WithContext(dtoCtx(r)).Where("item_id IN ?", itemIDs).Find(&allGenres).Error)
		for _, g := range allGenres {
			genresByItem[g.ItemID] = append(genresByItem[g.ItemID], g.Genre)
		}
	}

	// 5. Batch-load optional relations strictly according to mask.
	type lightSourceRow struct {
		ItemID     string
		SourceType string
		Path       string
		StrmURL    string
		Container  string
	}
	var (
		tagsByItem            map[string][]string
		peopleByItem          map[string][]map[string]any
		mediaSourcesByItem    map[string][]map[string]any
		lightSourceByItem     map[string]lightSourceRow
		introByItem           map[string]model.IntroMarker
		introBySeriesSeas     map[string]model.IntroMarker
		seriesSeasonCounts    map[string]int64
		seriesEpCounts        map[string]int64
		seasonEpCounts        map[string]int64
		boxsetMemberCounts    map[string]int64
		folderChildCounts     map[string]int64
		folderRecursiveCounts map[string]int64
		folderFallbackPrimary map[string]struct {
			ItemID string
			Tag    string
			Width  int
			Height int
		}
		chaptersByItem map[string][]model.ItemChapter
		// collectionsByItem holds the box sets an item belongs to (BaseItemDto.Collections).
		// Emby clients read it on item detail pages; an empty slice means "no collections".
		collectionsByItem map[string][]string
	)

	if mask.Tags {
		tagsByItem = make(map[string][]string, len(itemIDs))
		var allTags []model.ItemTag
		fail(rdb.WithContext(dtoCtx(r)).Where("item_id IN ?", itemIDs).Find(&allTags).Error)
		for _, t := range allTags {
			tagsByItem[t.ItemID] = append(tagsByItem[t.ItemID], t.Tag)
		}
	}
	if mask.Chapters {
		chaptersByItem = make(map[string][]model.ItemChapter, len(itemIDs))
		var allChapters []model.ItemChapter
		fail(rdb.WithContext(dtoCtx(r)).Where("item_id IN ?", itemIDs).Order("item_id, index_num").Find(&allChapters).Error)
		if h.introskip != nil {
			allChapters = h.introskip.FilterChaptersIfEnabled(allChapters)
		}
		for _, c := range allChapters {
			chaptersByItem[c.ItemID] = append(chaptersByItem[c.ItemID], c)
		}
	}

	if mask.People {
		type personRow struct {
			ItemID    string
			PersonID  string
			Name      string
			TMDBID    string
			RoleType  string
			RoleName  string
			ThumbPath string
		}
		var pRows []personRow
		fail(rdb.WithContext(dtoCtx(r)).Table("item_people").
			Select("item_people.item_id, item_people.person_id, people.name, people.tmdb_id, item_people.role_type, item_people.role_name, people.thumb_path").
			Joins("JOIN people ON people.id = item_people.person_id").
			Where("item_people.item_id IN ?", itemIDs).
			Order("CASE item_people.role_type WHEN 'Actor' THEN 0 WHEN 'GuestStar' THEN 1 WHEN 'Director' THEN 2 WHEN 'Writer' THEN 3 WHEN 'Producer' THEN 4 ELSE 5 END ASC, item_people.sort_idx ASC, item_people.person_id ASC").
			Scan(&pRows).Error)
		metaDir := h.embyMetadataDirCtx(batchCtx)
		canTMDB := h.canLookupTMDBPortraits()
		reqCtx := context.Background()
		if r != nil {
			reqCtx = r.Context()
		}
		embyPersonImgCache := make(map[string]bool)
		peopleByItem = make(map[string][]map[string]any, len(itemIDs))
		hideNoImg := enhCfg.HideNoImage()
		hideNonActors := enhCfg.HideNonActors()
		for _, pr := range pRows {
			if hideNonActors && !strings.EqualFold(pr.RoleType, "Actor") && !strings.EqualFold(pr.RoleType, "GuestStar") {
				continue
			}
			hasImg := h.personHasPrimaryImage(reqCtx, metaDir, canTMDB, pr.PersonID, pr.Name, pr.TMDBID, pr.ThumbPath, embyPersonImgCache)
			if hideNoImg && !hasImg {
				continue
			}
			pe := map[string]any{
				"Id":   pr.PersonID,
				"Name": pr.Name,
				"Role": pr.RoleName,
				"Type": pr.RoleType,
			}
			if hasImg {
				pe["PrimaryImageTag"] = signItemTag(pr.PersonID, "Primary", "person")
			}
			peopleByItem[pr.ItemID] = append(peopleByItem[pr.ItemID], pe)
		}
	}

	if mask.MediaSources && len(playableItems) > 0 {
		if h.playback != nil {
			var msErr error
			mediaSourcesByItem, msErr = h.playback.BuildMediaSourcesBatchE(dtoCtx(r), r, p, playableItems)
			fail(msErr)
		} else {
			mediaSourcesByItem = make(map[string][]map[string]any, len(playableItems))
		}
		if enhCfg.EnablePlaybackMediaSourceName {
			for _, srcs := range mediaSourcesByItem {
				for _, ms := range srcs {
					if name := enhance.FormatBeautifiedMediaSourceName(ms); name != "" {
						ms["Name"] = name
					}
				}
			}
		}
	} else if needLightSource && len(playableItems) > 0 {
		playIDs := make([]string, len(playableItems))
		for i := range playableItems {
			playIDs[i] = playableItems[i].ID
		}
		var lRows []lightSourceRow
		fail(rdb.WithContext(dtoCtx(r)).Table("media_sources").
			Select("item_id, source_type, path, strm_url, container").
			Where("item_id IN ?", playIDs).
			Order("height DESC, bitrate DESC, file_size DESC, id ASC").
			Scan(&lRows).Error)
		lightSourceByItem = make(map[string]lightSourceRow, len(playIDs))
		for _, lr := range lRows {
			if _, exists := lightSourceByItem[lr.ItemID]; !exists {
				lightSourceByItem[lr.ItemID] = lr
			}
		}
	}

	if mask.Chapters && len(playableItems) > 0 {
		playableIDs := make([]string, 0, len(playableItems))
		playSeriesSet := map[string]bool{}
		for i := range playableItems {
			playableIDs = append(playableIDs, playableItems[i].ID)
			if playableItems[i].SeriesID != "" {
				playSeriesSet[playableItems[i].SeriesID] = true
			}
		}
		introByItem = make(map[string]model.IntroMarker)
		introBySeriesSeas = make(map[string]model.IntroMarker)
		var markers []model.IntroMarker
		mq := rdb.Where("item_id IN ?", playableIDs)
		if len(playSeriesSet) > 0 {
			sIDs := make([]string, 0, len(playSeriesSet))
			for sid := range playSeriesSet {
				sIDs = append(sIDs, sid)
			}
			mq = rdb.Where("item_id IN ? OR (series_id IN ? AND item_id = '')", playableIDs, sIDs)
		}
		fail(mq.WithContext(dtoCtx(r)).Find(&markers).Error)
		for _, mk := range markers {
			if mk.ItemID != "" {
				introByItem[mk.ItemID] = mk
			} else if mk.SeriesID != "" {
				introBySeriesSeas[seriesSeasonKey(mk.SeriesID, mk.SeasonNum)] = mk
			}
		}
	}

	if mask.Counts && len(seriesTypeIDs) > 0 {
		seriesSeasonCounts = make(map[string]int64, len(seriesTypeIDs))
		seriesEpCounts = make(map[string]int64, len(seriesTypeIDs))
		type cntRow struct {
			SeriesID string
			Type     string
			Cnt      int64
		}
		var cnts []cntRow
		fail(rdb.WithContext(dtoCtx(r)).Table("items").
			Select("series_id, type, COUNT(*) AS cnt").
			Where("series_id IN ? AND type IN ? AND soft_deleted_at IS NULL", seriesTypeIDs, []string{"Season", "Episode"}).
			Group("series_id, type").
			Scan(&cnts).Error)
		for _, cr := range cnts {
			if cr.Type == "Season" {
				seriesSeasonCounts[cr.SeriesID] = cr.Cnt
			} else if cr.Type == "Episode" {
				seriesEpCounts[cr.SeriesID] = cr.Cnt
			}
		}
	}

	if mask.Counts && len(seasonTypeIDs) > 0 {
		seasonEpCounts = make(map[string]int64, len(seasonTypeIDs))
		type cntRow struct {
			SeasonID string
			Cnt      int64
		}
		var cnts []cntRow
		fail(rdb.WithContext(dtoCtx(r)).Table("items").
			Select("season_id, COUNT(*) AS cnt").
			Where("season_id IN ? AND type = ? AND soft_deleted_at IS NULL", seasonTypeIDs, "Episode").
			Group("season_id").
			Scan(&cnts).Error)
		for _, cr := range cnts {
			seasonEpCounts[cr.SeasonID] = cr.Cnt
		}
	}

	if mask.Counts && len(boxsetTypeIDs) > 0 {
		boxsetMemberCounts = make(map[string]int64, len(boxsetTypeIDs))
		type boxCntRow struct {
			BoxSetID string
			Cnt      int64
		}
		var cnts []boxCntRow
		fail(rdb.WithContext(dtoCtx(r)).Table("box_set_items").
			Select("box_set_id, COUNT(*) AS cnt").
			Where("box_set_id IN ?", boxsetTypeIDs).
			Group("box_set_id").
			Scan(&cnts).Error)
		for _, cr := range cnts {
			boxsetMemberCounts[cr.BoxSetID] = cr.Cnt
		}
	}

	if len(folderTypeIDs) > 0 {
		folderChildCounts = make(map[string]int64, len(folderTypeIDs))
		folderRecursiveCounts = make(map[string]int64, len(folderTypeIDs))
		type folderCntRow struct {
			ParentID string
			Cnt      int64
		}
		var cnts []folderCntRow
		fail(rdb.WithContext(dtoCtx(r)).Table("items").
			Select("parent_id, COUNT(*) AS cnt").
			Where("parent_id IN ? AND soft_deleted_at IS NULL", folderTypeIDs).
			Group("parent_id").
			Scan(&cnts).Error)
		for _, cr := range cnts {
			folderChildCounts[cr.ParentID] = cr.Cnt
		}

		type libDirKey struct {
			libID string
			dir   string
		}
		folderByLibDir := make(map[libDirKey]string, len(folderMetas))
		dirSet := make(map[string]bool, len(folderMetas))
		libSet := make(map[string]bool, len(folderMetas))
		var dirs []string
		var libIDs []string
		for _, fm := range folderMetas {
			if fm.DirPath == "" {
				continue
			}
			folderByLibDir[libDirKey{libID: fm.LibraryID, dir: fm.DirPath}] = fm.ID
			if !dirSet[fm.DirPath] {
				dirSet[fm.DirPath] = true
				dirs = append(dirs, fm.DirPath)
			}
			if fm.LibraryID != "" && !libSet[fm.LibraryID] {
				libSet[fm.LibraryID] = true
				libIDs = append(libIDs, fm.LibraryID)
			}
		}
		if len(dirs) > 0 {
			type dirCntRow struct {
				LibraryID string
				DirPath   string
				Cnt       int64
			}
			var dirCnts []dirCntRow
			// Only the extra items are counted here: anything already parented to a
			// folder was included by the parent_id query above.
			dirQ := rdb.Table("items").
				Select("library_id, dir_path, COUNT(*) AS cnt").
				Where("dir_path IN ? AND soft_deleted_at IS NULL AND type IN ? AND parent_id NOT IN ?",
					dirs, []string{"Movie", "Episode"}, folderTypeIDs)
			if len(libIDs) > 0 {
				dirQ = dirQ.Where("library_id IN ?", libIDs)
			}
			fail(dirQ.WithContext(dtoCtx(r)).Group("library_id, dir_path").Scan(&dirCnts).Error)
			for _, dc := range dirCnts {
				if id, ok := folderByLibDir[libDirKey{libID: dc.LibraryID, dir: dc.DirPath}]; ok {
					folderChildCounts[id] += dc.Cnt
				}
			}

			// Count direct child Folders whose parent_id wasn't linked to this folder
			// (matching GetItems' direct-child dir_path fallback) so ChildCount stays
			// consistent with the folder's listing.
			folderByNormDir := make(map[libDirKey]string, len(folderMetas))
			for _, fm := range folderMetas {
				if nk := normDirKey(fm.DirPath); nk != "" {
					folderByNormDir[libDirKey{libID: fm.LibraryID, dir: nk}] = fm.ID
				}
			}
			type subFolderRow struct {
				ID        string
				LibraryID string
				ParentID  string
				DirPath   string
			}
			var subFolders []subFolderRow
			subQ := rdb.Table("items").
				Select("id, library_id, parent_id, dir_path").
				Where("soft_deleted_at IS NULL AND type = ? AND dir_path <> ''", "Folder")
			if len(libIDs) > 0 {
				subQ = subQ.Where("library_id IN ?", libIDs)
			}
			fail(subQ.WithContext(dtoCtx(r)).Scan(&subFolders).Error)
			for _, sf := range subFolders {
				nk := normDirKey(sf.DirPath)
				if nk == "" || nk == "/" {
					continue
				}
				idx := strings.LastIndexByte(nk, '/')
				if idx < 0 {
					continue
				}
				parentKey := nk[:idx]
				if idx == 0 {
					parentKey = "/"
				} else if idx == 2 && len(nk) >= 3 && nk[1] == ':' {
					parentKey = nk[:3]
				}
				if parentFolderID, ok := folderByNormDir[libDirKey{libID: sf.LibraryID, dir: parentKey}]; ok && parentFolderID != sf.ID && sf.ParentID != parentFolderID {
					folderChildCounts[parentFolderID]++
				}
			}

			// RecursiveItemCount is Emby's recursive non-container count: everything below
			// the folder that is not itself a container (Folder/Series/Season/BoxSet).
			// One query fetches the candidate directories, then each folder counts the
			// rows beneath it in memory so the request stays at a single round trip.
			prefixes := make([]string, 0, len(dirs))
			args := make([]any, 0, len(dirs)*2)
			for _, dir := range dirs {
				prefixes = append(prefixes, "(dir_path = ? OR dir_path LIKE ? ESCAPE '\\')")
				args = append(args, dir, escapeSQLLike(dirChildPrefix(dir))+"%")
			}
			type recDirRow struct {
				LibraryID string
				DirPath   string
			}
			var recDirs []recDirRow
			recQ := rdb.Table("items").
				Select("library_id, dir_path").
				Where("soft_deleted_at IS NULL AND type NOT IN ?", []string{"Folder", "Series", "Season", "BoxSet"}).
				Where("("+strings.Join(prefixes, " OR ")+")", args...)
			if len(libIDs) > 0 {
				recQ = recQ.Where("library_id IN ?", libIDs)
			}
			fail(recQ.WithContext(dtoCtx(r)).Scan(&recDirs).Error)
			for _, fm := range folderMetas {
				if fm.DirPath == "" {
					continue
				}
				childPref := dirChildPrefix(fm.DirPath)
				var recCount int64
				for _, rd := range recDirs {
					if fm.LibraryID != "" && rd.LibraryID != fm.LibraryID {
						continue
					}
					if rd.DirPath == fm.DirPath || strings.HasPrefix(rd.DirPath, childPref) {
						recCount++
					}
				}
				folderRecursiveCounts[fm.ID] = recCount
			}
		}

		// Emby folders without their own folder.jpg/poster.jpg inherit PrimaryImageItemId
		// and PrimaryImageTag from a child/descendant item so folder cards show real posters.
		var needCover []folderMeta
		for _, fm := range folderMetas {
			hasOwn := false
			for _, img := range imagesByItem[fm.ID] {
				if strings.EqualFold(img.Kind, "Primary") {
					hasOwn = true
					break
				}
			}
			if !hasOwn {
				needCover = append(needCover, fm)
			}
		}
		if len(needCover) > 0 {
			folderFallbackPrimary = make(map[string]struct {
				ItemID string
				Tag    string
				Width  int
				Height int
			}, len(needCover))
			needIDs := make([]string, len(needCover))
			for i, fm := range needCover {
				needIDs[i] = fm.ID
			}
			type childCoverRow struct {
				ParentID string
				ItemID   string
				Tag      string
				Width    int
				Height   int
			}
			var directCovers []childCoverRow
			fail(rdb.WithContext(dtoCtx(r)).Table("items").
				Select("items.parent_id, item_images.item_id, item_images.tag, item_images.width, item_images.height").
				Joins("JOIN item_images ON item_images.item_id = items.id AND item_images.kind IN ? AND item_images.index_num = 0", []string{"Primary", "primary"}).
				Where("items.parent_id IN ? AND items.soft_deleted_at IS NULL", needIDs).
				Order("items.sort_name ASC, items.id ASC").
				Scan(&directCovers).Error)
			for _, dc := range directCovers {
				if _, exists := folderFallbackPrimary[dc.ParentID]; !exists {
					folderFallbackPrimary[dc.ParentID] = struct {
						ItemID string
						Tag    string
						Width  int
						Height int
					}{ItemID: dc.ItemID, Tag: dc.Tag, Width: dc.Width, Height: dc.Height}
				}
			}

			var stillNeed []folderMeta
			for _, fm := range needCover {
				if _, ok := folderFallbackPrimary[fm.ID]; !ok && fm.DirPath != "" {
					stillNeed = append(stillNeed, fm)
				}
			}
			if len(stillNeed) > 0 {
				var subPrefixes []string
				var subArgs []any
				subLibSet := map[string]bool{}
				var subLibs []string
				for _, fm := range stillNeed {
					subPrefixes = append(subPrefixes, "(items.dir_path = ? OR items.dir_path LIKE ? ESCAPE '\\')")
					subArgs = append(subArgs, fm.DirPath, escapeSQLLike(dirChildPrefix(fm.DirPath))+"%")
					if fm.LibraryID != "" && !subLibSet[fm.LibraryID] {
						subLibSet[fm.LibraryID] = true
						subLibs = append(subLibs, fm.LibraryID)
					}
				}
				type descCoverRow struct {
					LibraryID string
					DirPath   string
					ItemID    string
					Tag       string
					Width     int
					Height    int
				}
				var descCovers []descCoverRow
				descQ := rdb.Table("items").
					Select("items.library_id, items.dir_path, item_images.item_id, item_images.tag, item_images.width, item_images.height").
					Joins("JOIN item_images ON item_images.item_id = items.id AND item_images.kind IN ? AND item_images.index_num = 0", []string{"Primary", "primary"}).
					Where("items.soft_deleted_at IS NULL AND items.type <> ?", "Folder").
					Where("("+strings.Join(subPrefixes, " OR ")+")", subArgs...)
				if len(subLibs) > 0 {
					descQ = descQ.Where("items.library_id IN ?", subLibs)
				}
				fail(descQ.WithContext(dtoCtx(r)).Order("items.sort_name ASC, items.id ASC").Scan(&descCovers).Error)
				for _, fm := range stillNeed {
					childPref := dirChildPrefix(fm.DirPath)
					for _, dc := range descCovers {
						if fm.LibraryID != "" && dc.LibraryID != fm.LibraryID {
							continue
						}
						if dc.DirPath == fm.DirPath || strings.HasPrefix(dc.DirPath, childPref) {
							folderFallbackPrimary[fm.ID] = struct {
								ItemID string
								Tag    string
								Width  int
								Height int
							}{ItemID: dc.ItemID, Tag: dc.Tag, Width: dc.Width, Height: dc.Height}
							break
						}
					}
				}
			}
		}
	}

	// Batch-load the box sets each item belongs to (BaseItemDto.Collections). Emby clients
	// render an item's 合集 rail from this field; when it is missing they fall back to a
	// global BoxSet query and show unrelated collections.
	if mask.Collections {
		collectionsByItem = make(map[string][]string, len(itemIDs))
		type collectionRow struct {
			ItemID string
			Name   string
		}
		var rows []collectionRow
		fail(rdb.WithContext(dtoCtx(r)).Table("box_set_items AS bsi").
			Select("bsi.item_id AS item_id, items.name AS name").
			Joins("JOIN items ON items.id = bsi.box_set_id AND items.soft_deleted_at IS NULL").
			Where("bsi.item_id IN ?", itemIDs).
			Order("items.sort_name ASC, items.name ASC").
			Scan(&rows).Error)
		for _, row := range rows {
			collectionsByItem[row.ItemID] = append(collectionsByItem[row.ItemID], row.Name)
		}
	}

	if qerr != nil {
		return nil, qerr
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		item := &items[i]

		imageTags := map[string]string{}
		backdropTags := []string{}
		var primaryImgWidth, primaryImgHeight int
		for _, img := range imagesByItem[item.ID] {
			signed := signItemTag(item.ID, img.Kind, img.Tag)
			if strings.EqualFold(img.Kind, "Backdrop") {
				backdropTags = append(backdropTags, signed)
			} else if _, exists := imageTags[img.Kind]; !exists {
				imageTags[img.Kind] = signed
				if strings.EqualFold(img.Kind, "Primary") && img.Width > 0 && img.Height > 0 {
					primaryImgWidth = img.Width
					primaryImgHeight = img.Height
				}
			}
		}

		ud := userDataByItem[item.ID]
		userDataMap := map[string]any{
			"PlaybackPositionTicks": ud.PositionTicks,
			"PlayCount":             ud.PlayCount,
			"IsFavorite":            ud.IsFavorite,
			"Played":                ud.Played,
			"Key":                   item.ID,
			"ItemId":                item.ID,
		}
		if item.Type == "Series" {
			userDataMap["UnplayedItemCount"] = unplayedBySeries[item.ID]
		} else if item.Type == "Season" {
			userDataMap["UnplayedItemCount"] = unplayedBySeason[item.ID]
		}
		if ud.LastPlayedAt != nil {
			userDataMap["LastPlayedDate"] = formatEmbyTime(*ud.LastPlayedAt)
		}
		if item.RuntimeTicks > 0 && ud.PositionTicks > 0 {
			pct := float64(ud.PositionTicks) / float64(item.RuntimeTicks) * 100
			if pct > 100 {
				pct = 100
			}
			userDataMap["PlayedPercentage"] = pct
		}

		isFolder := item.Type == "Series" || item.Type == "Season" || item.Type == "Folder" || item.Type == "CollectionFolder" || item.Type == "BoxSet"
		mediaType := ""
		if item.Type == "Movie" || item.Type == "Episode" {
			mediaType = "Video"
		}
		aspectRatio := 2.0 / 3.0
		if item.Type == "Episode" {
			aspectRatio = 16.0 / 9.0
		}
		if primaryImgWidth > 0 && primaryImgHeight > 0 && !(item.Type == "Episode" && enhCfg.EnableEpisodeImageAspectRatioOptimize) {
			aspectRatio = float64(primaryImgWidth) / float64(primaryImgHeight)
		}

		modifiedAt := item.UpdatedAt
		if modifiedAt.IsZero() {
			modifiedAt = item.AddedAt
		}
		parentID := item.ParentID
		if item.Type == "Folder" && parentID == "" && item.LibraryID != "" {
			parentID = item.LibraryID
		}
		m := map[string]any{
			"Name":                    item.Name,
			"OriginalTitle":           item.OriginalName,
			"SortName":                item.SortName,
			"ServerId":                serverID,
			"Id":                      item.ID,
			"Etag":                    itemEtag(item),
			"ParentId":                parentID,
			"Type":                    item.Type,
			"IsFolder":                isFolder,
			"DateCreated":             formatEmbyTime(item.AddedAt),
			"DateModified":            formatEmbyTime(modifiedAt),
			"ImageTags":               imageTags,
			"BackdropImageTags":       backdropTags,
			"PrimaryImageAspectRatio": aspectRatio,
			"UserData":                userDataMap,
			"CanDownload":             canDownload,
			"CanDelete":               canDelete,
			"LocationType":            "FileSystem",
			"PlayAccess":              "Full",
			"DisplayPreferencesId":    item.ID,
			"ExternalUrls":            []any{},
			"RemoteTrailers":          []any{},
			"SupportsSync":            false,
		}
		if mask.Overview {
			m["Overview"] = item.Overview
		}
		if primaryTag := imageTags["Primary"]; primaryTag != "" {
			m["PrimaryImageItemId"] = item.ID
			m["PrimaryImageTag"] = primaryTag
		}
		if mediaType != "" {
			m["MediaType"] = mediaType
		}

		if item.Year > 0 {
			m["ProductionYear"] = item.Year
		}
		if item.PremiereDate != "" {
			if len(item.PremiereDate) == 10 {
				m["PremiereDate"] = item.PremiereDate + "T00:00:00.0000000Z"
			} else {
				m["PremiereDate"] = item.PremiereDate
			}
		}
		if item.CommunityRating > 0 {
			m["CommunityRating"] = item.CommunityRating
		}
		if item.OfficialRating != "" {
			m["OfficialRating"] = item.OfficialRating
		}
		if item.RuntimeTicks > 0 {
			m["RunTimeTicks"] = item.RuntimeTicks
		}
		if item.CustomRating != "" {
			m["CustomRating"] = item.CustomRating
		}
		if item.CriticRating != 0 {
			m["CriticRating"] = item.CriticRating
		}
		if item.Status != "" {
			m["Status"] = embySeriesStatus(item.Status)
		}
		if dispOrder := embyDisplayOrder(item.DisplayOrder); dispOrder != "" {
			m["DisplayOrder"] = dispOrder
		}
		if item.ProductionLocationsJSON != "" {
			var places []string
			if json.Unmarshal([]byte(item.ProductionLocationsJSON), &places) == nil && len(places) > 0 {
				m["ProductionLocations"] = places
			}
		}
		if item.Tagline != "" {
			m["Taglines"] = []string{item.Tagline}
		}

		if item.Type == "Season" {
			rh := resolvedByIdx[i]
			m["IndexNumber"] = item.SeasonNum
			if rh.seriesID != "" {
				m["SeriesId"] = rh.seriesID
			}
			if rh.seriesName != "" {
				m["SeriesName"] = rh.seriesName
			}
			var parentBackdrops []string
			for _, sImg := range imagesByItem[rh.seriesID] {
				switch {
				case strings.EqualFold(sImg.Kind, "Primary"):
					if _, exists := m["SeriesPrimaryImageTag"]; !exists {
						tag := signItemTag(rh.seriesID, "Primary", sImg.Tag)
						m["SeriesPrimaryImageTag"] = tag
						m["ParentPrimaryImageItemId"] = rh.seriesID
						m["ParentPrimaryImageTag"] = tag
						if _, hasOwnPrimary := m["PrimaryImageItemId"]; !hasOwnPrimary {
							m["PrimaryImageItemId"] = rh.seriesID
							m["PrimaryImageTag"] = tag
						}
					}
				case strings.EqualFold(sImg.Kind, "Backdrop"):
					parentBackdrops = append(parentBackdrops, signItemTag(rh.seriesID, sImg.Kind, sImg.Tag))
				case strings.EqualFold(sImg.Kind, "Thumb"):
					if imageTags["Thumb"] == "" {
						if _, exists := m["ParentThumbImageTag"]; !exists {
							m["ParentThumbItemId"] = rh.seriesID
							m["ParentThumbImageTag"] = signItemTag(rh.seriesID, "Thumb", sImg.Tag)
						}
					}
				case strings.EqualFold(sImg.Kind, "Logo"):
					if imageTags["Logo"] == "" {
						if _, exists := m["ParentLogoImageTag"]; !exists {
							m["ParentLogoItemId"] = rh.seriesID
							m["ParentLogoImageTag"] = signItemTag(rh.seriesID, "Logo", sImg.Tag)
						}
					}
				}
			}
			if len(parentBackdrops) > 0 {
				m["ParentBackdropItemId"] = rh.seriesID
				m["ParentBackdropImageTags"] = parentBackdrops
			}
		}
		if item.Type == "Episode" {
			rh := resolvedByIdx[i]
			m["IndexNumber"] = item.EpisodeNum
			m["ParentIndexNumber"] = item.SeasonNum
			if rh.seasonID != "" {
				m["SeasonId"] = rh.seasonID
			}
			if rh.seriesID != "" {
				m["SeriesId"] = rh.seriesID
			}
			if rh.seasonName != "" {
				m["SeasonName"] = rh.seasonName
			}
			if rh.seriesName != "" {
				m["SeriesName"] = rh.seriesName
			}
			var seasonPrimaryTag string
			if rh.seasonID != "" {
				for _, ssnImg := range imagesByItem[rh.seasonID] {
					if strings.EqualFold(ssnImg.Kind, "Primary") {
						seasonPrimaryTag = signItemTag(rh.seasonID, "Primary", ssnImg.Tag)
						break
					}
				}
			}
			var parentBackdrops []string
			var seriesPrimaryTag string
			if rh.seriesID != "" {
				for _, sImg := range imagesByItem[rh.seriesID] {
					switch {
					case strings.EqualFold(sImg.Kind, "Primary"):
						if seriesPrimaryTag == "" {
							seriesPrimaryTag = signItemTag(rh.seriesID, "Primary", sImg.Tag)
							m["SeriesPrimaryImageTag"] = seriesPrimaryTag
						}
					case strings.EqualFold(sImg.Kind, "Backdrop"):
						parentBackdrops = append(parentBackdrops, signItemTag(rh.seriesID, sImg.Kind, sImg.Tag))
					case strings.EqualFold(sImg.Kind, "Thumb"):
						if imageTags["Thumb"] == "" {
							if _, exists := m["ParentThumbImageTag"]; !exists {
								m["ParentThumbItemId"] = rh.seriesID
								m["ParentThumbImageTag"] = signItemTag(rh.seriesID, "Thumb", sImg.Tag)
							}
						}
					case strings.EqualFold(sImg.Kind, "Logo"):
						if imageTags["Logo"] == "" {
							if _, exists := m["ParentLogoImageTag"]; !exists {
								m["ParentLogoItemId"] = rh.seriesID
								m["ParentLogoImageTag"] = signItemTag(rh.seriesID, "Logo", sImg.Tag)
							}
						}
					}
				}
			}
			if seasonPrimaryTag != "" {
				m["ParentPrimaryImageItemId"] = rh.seasonID
				m["ParentPrimaryImageTag"] = seasonPrimaryTag
			} else if seriesPrimaryTag != "" {
				m["ParentPrimaryImageItemId"] = rh.seriesID
				m["ParentPrimaryImageTag"] = seriesPrimaryTag
			}
			if _, hasOwnPrimary := m["PrimaryImageItemId"]; !hasOwnPrimary && rh.seriesID != "" {
				if enhCfg.EnableEpisodeBackdropFallback && len(parentBackdrops) > 0 {
					m["PrimaryImageItemId"] = item.ID
					m["PrimaryImageTag"] = parentBackdrops[0]
					imageTags["Primary"] = parentBackdrops[0]
				} else {
					m["PrimaryImageItemId"] = rh.seriesID
					if seriesPrimaryTag != "" {
						m["PrimaryImageTag"] = seriesPrimaryTag
					}
				}
			}
			if len(parentBackdrops) > 0 {
				m["ParentBackdropItemId"] = rh.seriesID
				m["ParentBackdropImageTags"] = parentBackdrops
			}
		}

		providerIDs := map[string]string{}
		if item.ProviderIDsJSON != "" {
			_ = json.Unmarshal([]byte(item.ProviderIDsJSON), &providerIDs)
		}
		m["ProviderIds"] = providerIDs

		// BaseItemDto.Collections is NameLongIdPair[]: always present (empty when the item
		// belongs to no box set) so clients never need to query a global BoxSet list.
		if mask.Collections {
			names := collectionsByItem[item.ID]
			collections := make([]map[string]any, 0, len(names))
			for _, name := range names {
				collections = append(collections, map[string]any{"Name": name, "Id": stableNumericID("collection", name)})
			}
			m["Collections"] = collections
		}

		if mask.Genres {
			gNames := genresByItem[item.ID]
			if gNames == nil {
				gNames = []string{}
			}
			// Emby OpenAPI BaseItemDto.GenreItems is NameLongIdPair[] (Id MUST be int64).
			genreItems := make([]map[string]any, 0, len(gNames))
			for _, g := range gNames {
				genreItems = append(genreItems, map[string]any{"Name": g, "Id": stableNumericID("genre", g)})
			}
			m["Genres"] = gNames
			m["GenreItems"] = genreItems
		}

		if mask.Tags {
			tNames := tagsByItem[item.ID]
			if tNames == nil {
				tNames = []string{}
			}
			tagItems := make([]map[string]any, 0, len(tNames))
			for _, t := range tNames {
				tagItems = append(tagItems, map[string]any{"Name": t, "Id": stableNumericID("tag", t)})
			}
			m["Tags"] = tNames
			m["TagItems"] = tagItems
		}

		if mask.Studios {
			var studios []string
			if item.StudiosJSON != "" {
				_ = json.Unmarshal([]byte(item.StudiosJSON), &studios)
			}
			// Emby OpenAPI BaseItemDto.Studios is NameLongIdPair[] (Id MUST be int64; Yamby enforces numeric IDs).
			studioObjs := make([]map[string]any, 0, len(studios))
			for _, st := range studios {
				st = strings.TrimSpace(st)
				if st == "" {
					continue
				}
				studioObjs = append(studioObjs, map[string]any{"Name": st, "Id": stableNumericID("studio", st)})
			}
			m["Studios"] = studioObjs
		}

		if mask.People {
			pList := peopleByItem[item.ID]
			if pList == nil {
				pList = []map[string]any{}
			}
			m["People"] = pList
		}

		if item.Type == "Movie" || item.Type == "Episode" {
			if mask.MediaSources {
				sources := mediaSourcesByItem[item.ID]
				if sources == nil {
					sources = []map[string]any{}
				}
				m["MediaSources"] = sources
				m["MediaSourceCount"] = len(sources)
				if len(sources) > 0 {
					applyMediaSourceSummaryToItemDTO(m, sources[0])
				}
			} else if needLightSource {
				if lr, ok := lightSourceByItem[item.ID]; ok {
					if mask.Path {
						pVal := lr.Path
						if lr.SourceType == "strm" && strings.TrimSpace(lr.StrmURL) != "" {
							if h.playback == nil || !h.playback.ShouldInterceptSTRMForRequest(r, lr.StrmURL) {
								pVal = strings.TrimSpace(lr.StrmURL)
							}
						}
						if strings.TrimSpace(pVal) != "" {
							m["Path"] = pVal
						}
					}
					if mask.Container && strings.TrimSpace(lr.Container) != "" {
						m["Container"] = lr.Container
					}
				}
			}
			if mask.Chapters {
				if cs := chaptersByItem[item.ID]; len(cs) > 0 {
					chapters := make([]map[string]any, 0, len(cs))
					for idx, c := range cs {
						chIdx := c.IndexNum
						if chIdx < 0 {
							chIdx = idx
						}
						chapters = append(chapters, map[string]any{
							"StartPositionTicks": c.StartTicks,
							"Name":               c.Name,
							"MarkerType":         embyChapterMarkerName(c.MarkerType),
							"ChapterIndex":       chIdx,
						})
					}
					m["Chapters"] = chapters
				} else if mk, ok := introByItem[item.ID]; ok {
					if chapters := introMarkerToChapters(&mk); len(chapters) > 0 {
						m["Chapters"] = chapters
					}
				} else if item.SeriesID != "" {
					if mk, ok := introBySeriesSeas[seriesSeasonKey(item.SeriesID, item.SeasonNum)]; ok {
						if chapters := introMarkerToChapters(&mk); len(chapters) > 0 {
							m["Chapters"] = chapters
						}
					}
				}
			}
		} else {
			if mask.Path && strings.TrimSpace(item.DirPath) != "" {
				m["Path"] = item.DirPath
			}
			if mask.Counts {
				if item.Type == "Series" {
					m["ChildCount"] = seriesSeasonCounts[item.ID]
					m["RecursiveItemCount"] = seriesEpCounts[item.ID]
				} else if item.Type == "Season" {
					m["ChildCount"] = seasonEpCounts[item.ID]
				} else if item.Type == "BoxSet" {
					m["ChildCount"] = boxsetMemberCounts[item.ID]
				}
			}
			if item.Type == "Folder" {
				m["ChildCount"] = folderChildCounts[item.ID]
				m["RecursiveItemCount"] = folderRecursiveCounts[item.ID]
				// A library's physical root folder has no parent item (Emby keeps it
				// directly under the media root), so clients need the owning library to
				// offer "go up" navigation.
				m["LibraryId"] = item.LibraryID
				if _, hasOwnPrimary := m["PrimaryImageItemId"]; !hasOwnPrimary {
					if fb, ok := folderFallbackPrimary[item.ID]; ok {
						m["PrimaryImageItemId"] = fb.ItemID
						m["PrimaryImageTag"] = signItemTag(fb.ItemID, "Primary", fb.Tag)
						if fb.Width > 0 && fb.Height > 0 {
							m["PrimaryImageAspectRatio"] = float64(fb.Width) / float64(fb.Height)
						}
					}
				}
			}
		}

		out = append(out, m)
	}
	return out, qerr
}

func seriesSeasonKey(seriesID string, seasonNum int) string {
	return seriesID + ":" + string(rune(seasonNum+48)) + ":" + itoaSimple(seasonNum)
}

func itoaSimple(n int) string {
	if n == 0 {
		return "0"
	}
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func (h *Handler) getItemByID(id string) *model.Item {
	return h.getItemByIDCtx(context.Background(), id)
}

func (h *Handler) getItemByIDCtx(ctx context.Context, id string) *model.Item {
	if id == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var item model.Item
	if err := h.db.Read().WithContext(ctx).Where("id = ? AND soft_deleted_at IS NULL", id).First(&item).Error; err != nil {
		return nil
	}
	return &item
}

func (h *Handler) signTag(p *auth.Principal, itemID, kind, rawTag string) string {
	return h.signTagCtx(context.Background(), p, itemID, kind, rawTag)
}

func (h *Handler) signTagCtx(ctx context.Context, p *auth.Principal, itemID, kind, rawTag string) string {
	uid := "anon"
	if p != nil && p.User != nil {
		uid = p.User.ID
	}
	return auth.SignImageTag(h.auth.ImageSecretCtx(ctx), uid, itemID, kind, rawTag)
}

func introMarkerToChapters(marker *model.IntroMarker) []map[string]any {
	var chapters []map[string]any
	if marker.IntroEndTicks > marker.IntroStartTicks {
		chapters = append(chapters,
			map[string]any{
				"StartPositionTicks": marker.IntroStartTicks,
				"Name":               "Intro Start",
				"MarkerType":         "IntroStart",
				"ChapterIndex":       len(chapters),
			},
			map[string]any{
				"StartPositionTicks": marker.IntroEndTicks,
				"Name":               "Intro End",
				"MarkerType":         "IntroEnd",
				"ChapterIndex":       len(chapters) + 1,
			},
		)
	}
	if marker.CreditsStartTicks > 0 {
		chapters = append(chapters, map[string]any{
			"StartPositionTicks": marker.CreditsStartTicks,
			"Name":               "Credits",
			"MarkerType":         "CreditsStart",
			"ChapterIndex":       len(chapters),
		})
	}
	return chapters
}

func embySeriesStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "continuing", "0":
		return "Continuing"
	case "2", "ended":
		return "Ended"
	default:
		return strings.TrimSpace(raw)
	}
}

func embyChapterMarkerName(markerType int) string {
	switch markerType {
	case 1:
		return "IntroStart"
	case 2:
		return "IntroEnd"
	case 3:
		return "CreditsStart"
	default:
		return "Chapter"
	}
}

func embyDisplayOrder(raw int) string {
	switch raw {
	case 1:
		return "aired"
	case 2:
		return "dvd"
	case 3:
		return "absolute"
	default:
		return ""
	}
}

func itemEtag(item *model.Item) string {
	if item == nil {
		return ""
	}
	sum := sha256.Sum256([]byte(item.ID + "|" + strconv.FormatInt(item.UpdatedAt.UnixNano(), 10)))
	return hex.EncodeToString(sum[:8])
}

func applyMediaSourceSummaryToItemDTO(m map[string]any, src map[string]any) {
	delete(m, "Path")
	delete(m, "FileName")
	delete(m, "MediaStreams")
	delete(m, "HasSubtitles")
	delete(m, "Container")
	delete(m, "Width")
	delete(m, "Height")
	delete(m, "IsHD")
	delete(m, "Size")
	delete(m, "Bitrate")
	delete(m, "PartCount")
	if src == nil {
		return
	}
	if pathStr, _ := src["Path"].(string); strings.TrimSpace(pathStr) != "" {
		m["Path"] = pathStr
		if strings.HasPrefix(strings.ToLower(pathStr), "http://") || strings.HasPrefix(strings.ToLower(pathStr), "https://") {
			if base := path.Base(pathStr); base != "" && base != "." && base != "/" {
				m["FileName"] = base
			}
		} else if base := filepath.Base(pathStr); base != "" && base != "." && base != "/" {
			m["FileName"] = base
		}
	}
	if streams, ok := src["MediaStreams"]; ok {
		m["MediaStreams"] = streams
		hasSubs := false
		if sList, ok := streams.([]map[string]any); ok {
			for _, st := range sList {
				if stType, _ := st["Type"].(string); strings.EqualFold(stType, "Subtitle") {
					hasSubs = true
					break
				}
			}
		}
		m["HasSubtitles"] = hasSubs
	}
	if container, ok := src["Container"]; ok {
		m["Container"] = container
	}
	if sz, ok := src["Size"].(int64); ok && sz > 0 {
		m["Size"] = sz
	}
	if br, ok := src["Bitrate"].(int64); ok && br > 0 {
		m["Bitrate"] = br
	}
	m["PartCount"] = 1
	w, _ := src["Width"].(int)
	h, _ := src["Height"].(int)
	if w > 0 {
		m["Width"] = w
	}
	if h > 0 {
		m["Height"] = h
	}
	if w > 0 || h > 0 {
		m["IsHD"] = w >= 1280 || h >= 720
	}
	if rt, ok := src["RunTimeTicks"].(int64); ok && rt > 0 {
		m["RunTimeTicks"] = rt
	}
}

func applySelectedMediaSourceToItemDTO(m map[string]any, itemID, selectedSourceID string) {
	selectedSourceID = strings.TrimSpace(selectedSourceID)
	if m == nil || selectedSourceID == "" {
		return
	}
	sources, ok := m["MediaSources"].([]map[string]any)
	if !ok {
		return
	}
	filtered := playback.FilterMediaSources(sources, itemID, selectedSourceID)
	m["MediaSources"] = filtered
	if len(filtered) > 0 {
		applyMediaSourceSummaryToItemDTO(m, filtered[0])
	} else {
		applyMediaSourceSummaryToItemDTO(m, nil)
		m["MediaStreams"] = []map[string]any{}
		m["HasSubtitles"] = false
	}
}
