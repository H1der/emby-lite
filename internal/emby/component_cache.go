package emby

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/model"
	"emby-lite/internal/playback"
	"emby-lite/internal/progress"
	"github.com/gin-gonic/gin"
)

type viewsLibraryFlags struct {
	ShowInMyMedia bool `json:"m"`
	ShowInResume  bool `json:"r"`
	ShowInNextUp  bool `json:"n"`
	ShowInSidebar bool `json:"s"`
	ShowInLatest  bool `json:"l"`
}

// viewsConfigSnapshot freezes every user/config input Views depends on so the
// cache key and payload builder share one immutable snapshot per request.
type viewsConfigSnapshot struct {
	OrderedViews        []string
	MyMediaExcludes     []string
	SidebarExcludes     []string
	ResumeExcludes      []string
	NextUpExcludes      []string
	LatestItemsExcludes []string
	LibraryFlags        map[string]viewsLibraryFlags
	Hash                string
}

func (s *viewsConfigSnapshot) filterLibraryIDs(visibleIDs []string, section string) []string {
	if len(visibleIDs) == 0 {
		return nil
	}
	var excludes []string
	switch section {
	case "mymedia":
		excludes = s.MyMediaExcludes
	case "resume":
		excludes = s.ResumeExcludes
	case "nextup":
		excludes = s.NextUpExcludes
	case "sidebar":
		excludes = s.SidebarExcludes
	case "latest":
		excludes = s.LatestItemsExcludes
	}
	userExcludes := idSliceToSet(excludes)
	out := make([]string, 0, len(visibleIDs))
	for _, id := range visibleIDs {
		if userExcludes[id] {
			continue
		}
		if f, ok := s.LibraryFlags[id]; ok {
			switch section {
			case "mymedia":
				if !f.ShowInMyMedia {
					continue
				}
			case "resume":
				if !f.ShowInResume {
					continue
				}
			case "nextup":
				if !f.ShowInNextUp {
					continue
				}
			case "sidebar":
				if !f.ShowInSidebar {
					continue
				}
			case "latest":
				if !f.ShowInLatest {
					continue
				}
			}
		}
		out = append(out, id)
	}
	return out
}

func (h *Handler) buildViewsConfigSnapshot(ctx context.Context, p *auth.Principal, uid string, visibleIDs []string) (*viewsConfigSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snap := &viewsConfigSnapshot{
		OrderedViews:        []string{},
		MyMediaExcludes:     []string{},
		SidebarExcludes:     []string{},
		ResumeExcludes:      []string{},
		NextUpExcludes:      []string{},
		LatestItemsExcludes: []string{},
		LibraryFlags:        map[string]viewsLibraryFlags{},
	}
	userID := strings.TrimSpace(uid)
	if p != nil && p.User != nil && p.User.ID != "" {
		userID = p.User.ID
	}
	cfg := defaultUserConfig()
	if p != nil && p.User != nil {
		loaded, err := h.loadUserConfigCtx(ctx, p.User.ID)
		if err != nil {
			return nil, err
		}
		cfg = loaded
	}
	// effectiveOrderedViews errors must propagate: falling back to the personal
	// order could read/write a shared entry under the wrong enforced order.
	ordered, err := h.effectiveOrderedViews(ctx, userID, cfg)
	if err != nil {
		return nil, err
	}
	snap.OrderedViews = append([]string{}, ordered...)
	snap.MyMediaExcludes = append([]string{}, cfg.MyMediaExcludes...)
	snap.SidebarExcludes = append([]string{}, cfg.SidebarExcludes...)
	snap.ResumeExcludes = append([]string{}, cfg.ResumeExcludes...)
	snap.NextUpExcludes = append([]string{}, cfg.NextUpExcludes...)
	snap.LatestItemsExcludes = append([]string{}, cfg.LatestItemsExcludes...)
	if len(visibleIDs) > 0 {
		var libs []model.Library
		if err := h.db.Read().WithContext(ctx).
			Select("id, show_in_my_media, show_in_resume, show_in_next_up, show_in_sidebar, show_in_latest").
			Where("id IN ?", visibleIDs).Find(&libs).Error; err != nil {
			return nil, err
		}
		for _, l := range libs {
			snap.LibraryFlags[l.ID] = viewsLibraryFlags{
				ShowInMyMedia: l.ShowInMyMedia,
				ShowInResume:  l.ShowInResume,
				ShowInNextUp:  l.ShowInNextUp,
				ShowInSidebar: l.ShowInSidebar,
				ShowInLatest:  l.ShowInLatest,
			}
		}
	}
	payload, err := json.Marshal(struct {
		Ordered  []string                     `json:"o"`
		MyMedia  []string                     `json:"m"`
		Sidebar  []string                     `json:"s"`
		Resume   []string                     `json:"r"`
		NextUp   []string                     `json:"n"`
		Latest   []string                     `json:"l"`
		LibFlags map[string]viewsLibraryFlags `json:"f"`
	}{snap.OrderedViews, snap.MyMediaExcludes, snap.SidebarExcludes, snap.ResumeExcludes, snap.NextUpExcludes, snap.LatestItemsExcludes, snap.LibraryFlags})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(payload)
	snap.Hash = hex.EncodeToString(sum[:8])
	return snap, nil
}

func (h *Handler) viewsCacheKey(ctx context.Context, p *auth.Principal, uid string, visibleIDs []string, includeHidden, filterSidebar bool) (string, error) {
	snapCfg, err := h.buildViewsConfigSnapshot(ctx, p, uid, visibleIDs)
	if err != nil {
		return "", err
	}
	return h.viewsCacheKeyWithSnapshot(ctx, p, uid, visibleIDs, includeHidden, filterSidebar, snapCfg)
}

func (h *Handler) viewsCacheKeyWithSnapshot(ctx context.Context, p *auth.Principal, uid string, visibleIDs []string, includeHidden, filterSidebar bool, snapCfg *viewsConfigSnapshot) (string, error) {
	snap, err := h.snapshotForKeys(ctx, p, uid)
	if err != nil {
		return "", err
	}
	cfgHash := "missing-snapshot"
	if snapCfg != nil {
		cfgHash = snapCfg.Hash
	}
	// Views depends on library data, the viewer's ordered/excluded library
	// configuration, visibility and policy -- NOT on playback/favorite writes.
	// Deliberately omit snap.UserRev so progress/favorite bumps keep Views warm.
	return dtoCacheVersion + ":views:" + snap.LibraryRev + ":" + cfgHash + ":" + uid + ":" + visibleIDsHash(visibleIDs) + ":" + snap.PolicyFP + ":" + strconv.FormatBool(includeHidden) + ":" + strconv.FormatBool(filterSidebar), nil
}

func (h *Handler) countsCacheKey(ctx context.Context, visibleIDs []string) (string, error) {
	snap, err := h.snapshotForKeys(ctx, nil, "")
	if err != nil {
		return "", err
	}
	return dtoCacheVersion + ":counts:" + snap.LibraryRev + ":" + visibleIDsHash(visibleIDs), nil
}

func (h *Handler) latestCacheKey(ctx context.Context, p *auth.Principal, uid string, visibleIDs []string, parentID string, limit int, includeTypesRaw, isPlayed string, mask dtoFieldMask, originSuffix string) (string, error) {
	snap, err := h.snapshotForKeys(ctx, p, uid)
	if err != nil {
		return "", err
	}
	return dtoCacheVersion + ":latest:" + snap.LibraryRev + ":" + snap.UserRev + ":" + uid + ":" + visibleIDsHash(visibleIDs) + ":" + snap.PolicyFP + ":" + parentID + ":" + strconv.Itoa(limit) + ":" + includeTypesRaw + ":" + isPlayed + ":" + mask.cacheKey() + originSuffix, nil
}

func (h *Handler) resumeCacheKey(ctx context.Context, p *auth.Principal, uid string, visibleIDs []string, parentID string, startIndex, limit int, includeTypesRaw, excludeTypesRaw, mediaTypesRaw, includeNextUpRaw string, mask dtoFieldMask, filmlyMode bool, originSuffix string) (string, error) {
	snap, err := h.snapshotForKeys(ctx, p, uid)
	if err != nil {
		return "", err
	}
	return dtoCacheVersion + ":resume:" + snap.LibraryRev + ":" + snap.UserRev + ":" + uid + ":" + visibleIDsHash(visibleIDs) + ":" + snap.PolicyFP + ":" + snap.RuleVer + ":" + parentID + ":" + strconv.Itoa(startIndex) + ":" + strconv.Itoa(limit) + ":" + includeTypesRaw + ":" + excludeTypesRaw + ":" + mediaTypesRaw + ":" + includeNextUpRaw + ":" + mask.cacheKey() + ":" + strconv.FormatBool(filmlyMode) + originSuffix, nil
}

func (h *Handler) nextUpCacheKey(ctx context.Context, p *auth.Principal, uid string, visibleIDs []string, parentID, seriesID string, startIndex, limit int, mask dtoFieldMask, originSuffix string) (string, error) {
	snap, err := h.snapshotForKeys(ctx, p, uid)
	if err != nil {
		return "", err
	}
	return dtoCacheVersion + ":nextup:" + snap.LibraryRev + ":" + snap.UserRev + ":" + uid + ":" + visibleIDsHash(visibleIDs) + ":" + snap.PolicyFP + ":" + snap.RuleVer + ":" + parentID + ":" + seriesID + ":" + strconv.Itoa(startIndex) + ":" + strconv.Itoa(limit) + ":" + mask.cacheKey() + originSuffix, nil
}

func (h *Handler) filtersCacheKey(ctx context.Context, visibleIDs []string, parentID string, isV2 bool) (string, error) {
	snap, err := h.snapshotForKeys(ctx, nil, "")
	if err != nil {
		return "", err
	}
	return dtoCacheVersion + ":filters:" + snap.LibraryRev + ":" + visibleIDsHash(visibleIDs) + ":" + parentID + ":" + strconv.FormatBool(isV2), nil
}

func (h *Handler) genresCacheKey(ctx context.Context, visibleIDs []string, parentID string) (string, error) {
	snap, err := h.snapshotForKeys(ctx, nil, "")
	if err != nil {
		return "", err
	}
	return dtoCacheVersion + ":genres:" + snap.LibraryRev + ":" + visibleIDsHash(visibleIDs) + ":" + parentID, nil
}

func (h *Handler) buildViewsPayload(ctx context.Context, p *auth.Principal, visibleIDs []string, includeHidden, filterSidebar bool) (any, error) {
	uid := ""
	if p != nil && p.User != nil {
		uid = p.User.ID
	}
	snap, err := h.buildViewsConfigSnapshot(ctx, p, uid, visibleIDs)
	if err != nil {
		return nil, err
	}
	return h.buildViewsPayloadWithSnapshot(ctx, p, visibleIDs, includeHidden, filterSidebar, snap)
}

func (h *Handler) buildViewsPayloadWithSnapshot(ctx context.Context, p *auth.Principal, visibleIDs []string, includeHidden, filterSidebar bool, snap *viewsConfigSnapshot) (any, error) {
	items, err := h.buildUserViewsItemsWithSnapshot(ctx, p, visibleIDs, includeHidden, filterSidebar, snap)
	if err != nil {
		return nil, err
	}
	return gin.H{"Items": items, "TotalRecordCount": len(items), "StartIndex": 0}, nil
}

func (h *Handler) buildResumePayload(r *http.Request, p *auth.Principal, visibleIDs []string, opts resumeQueryOpts, filmlyMode bool) (any, error) {
	out, total, err := h.buildResumeDTOsWithOptsE(r, p, visibleIDs, opts)
	if err != nil {
		return nil, err
	}
	if filmlyMode {
		applyFilmlyResumeCompatibility(out)
	}
	payload := gin.H{"Items": out, "TotalRecordCount": total, "StartIndex": opts.StartIndex}
	ctx := dtoCtx(r)
	if snap, ok := cacheSnapshotFromCtx(ctx); ok && p != nil && p.User != nil {
		// Read the committed revisions directly. Reusing the request snapshot
		// or the process-local revision cache would hide concurrent writes.
		var libRev, userRev string
		err := h.db.Read().WithContext(ctx).Raw(`SELECT
			COALESCE(NULLIF((SELECT value FROM settings WHERE key = 'library_revision'), ''), '1'),
			COALESCE(NULLIF(data_revision, ''), '0') FROM users WHERE id = ?`, p.User.ID).
			Row().Scan(&libRev, &userRev)
		if err != nil || libRev != snap.LibraryRev || userRev != snap.UserRev {
			return uncachedJSON(payload), nil
		}
	}
	return payload, nil
}

func (h *Handler) buildLatestPayload(r *http.Request, p *auth.Principal, visibleIDs []string, parentID string, limit int, includeTypesRaw, isPlayed string, mask dtoFieldMask) (any, error) {
	return h.buildLatestDTOsWithMaskE(r, p, visibleIDs, parentID, limit, splitCSV(includeTypesRaw), isPlayed, mask)
}

func (h *Handler) buildNextUpPayload(r *http.Request, p *auth.Principal, visibleIDs []string, parentID, seriesID string, startIndex, limit int, mask dtoFieldMask) (any, error) {
	out, total, err := h.buildNextUpDTOsPagedMaskE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask)
	if err != nil {
		return nil, err
	}
	return gin.H{"Items": out, "TotalRecordCount": total, "StartIndex": startIndex}, nil
}

var webHomeAllowedSections = map[string]bool{
	"views":    true,
	"resume":   true,
	"next_up":  true,
	"latest":   true,
	"counts":   true,
	"featured": true,
}

var webHomeAllSections = []string{"views", "resume", "next_up", "latest", "featured", "counts"}

func parseWebHomeSections(raw string) ([]string, map[string]bool, error) {
	requested := map[string]bool{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		for _, s := range webHomeAllSections {
			requested[s] = true
		}
		return append([]string(nil), webHomeAllSections...), requested, nil
	}
	list := make([]string, 0, 6)
	for _, tok := range splitCSV(raw) {
		name := strings.ToLower(strings.TrimSpace(tok))
		if name == "" {
			continue
		}
		if !webHomeAllowedSections[name] {
			return nil, nil, fmt.Errorf("invalid sections value: %s", name)
		}
		if !requested[name] {
			requested[name] = true
			list = append(list, name)
		}
	}
	if len(list) == 0 {
		for _, s := range webHomeAllSections {
			requested[s] = true
		}
		return append([]string(nil), webHomeAllSections...), requested, nil
	}
	return list, requested, nil
}

type webHomeSpec struct {
	name string
	key  string
	run  func(context.Context) ([]byte, cacheFetchMeta, error)
}

type webHomeResult struct {
	raw  []byte
	meta cacheFetchMeta
	err  error
	dur  time.Duration
}

func emptyItemsPayload() []byte {
	b, _ := json.Marshal(gin.H{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
	return b
}

func extractItemsRaw(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("[]")
	}
	var obj struct {
		Items json.RawMessage `json:"Items"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && len(obj.Items) > 0 {
		return obj.Items
	}
	return json.RawMessage("[]")
}

func featuredFromLatestRaw(raw []byte) json.RawMessage {
	var latest []map[string]any
	if err := json.Unmarshal(raw, &latest); err != nil {
		return json.RawMessage("[]")
	}
	featured := make([]map[string]any, 0, 6)
	for _, it := range latest {
		hasBackdrop := false
		switch bgs := it["BackdropImageTags"].(type) {
		case []string:
			hasBackdrop = len(bgs) > 0
		case []any:
			hasBackdrop = len(bgs) > 0
		}
		if hasBackdrop {
			featured = append(featured, it)
			if len(featured) >= 6 {
				break
			}
		}
	}
	if len(featured) == 0 && len(latest) > 0 {
		maxN := 5
		if len(latest) < maxN {
			maxN = len(latest)
		}
		featured = append(featured, latest[:maxN]...)
	}
	b, err := json.Marshal(featured)
	if err != nil {
		return json.RawMessage("[]")
	}
	return b
}

func (h *Handler) serveWebHome(c *gin.Context) {
	start := time.Now()
	p := getPrincipal(c)
	visibleIDs, err := h.auth.VisibleLibraryIDs(p)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	uid := "anon"
	if p != nil && p.User != nil {
		uid = p.User.ID
	}
	list, requested, perr := parseWebHomeSections(c.Query("sections"))
	if perr != nil {
		jsonErr(c, http.StatusBadRequest, perr.Error())
		return
	}
	needLatest := requested["latest"] || requested["featured"]
	// Freeze all request/principal/revision inputs before any background work can
	// outlive the pooled *gin.Context / *http.Request.
	reqSnap := freezeRequest(c.Request)
	pSnap := freezePrincipal(p)
	ctx, _, snapErr := h.captureCacheSnapshot(c.Request.Context(), pSnap, uid)
	if snapErr != nil {
		ctx = progress.WithRuleSnapshot(c.Request.Context(), progress.LoadRule(h.db))
	}
	mask := dtoFieldsBasic()
	specs := make([]webHomeSpec, 0, len(list)+1)
	addSpec := func(name, key string, kerr error, build func(context.Context) (any, error)) {
		if kerr != nil || snapErr != nil {
			key = ""
		}
		specs = append(specs, webHomeSpec{name: name, key: key, run: func(cctx context.Context) ([]byte, cacheFetchMeta, error) {
			if key == "" {
				payload, e := build(cctx)
				if e != nil {
					return nil, cacheFetchMeta{}, e
				}
				if cerr := cctx.Err(); cerr != nil {
					return nil, cacheFetchMeta{}, cerr
				}
				b, me := json.Marshal(payload)
				return b, cacheFetchMeta{}, me
			}
			return h.getOrBuildRawWithMeta(cctx, h.cache, key, hotCacheTTL, build)
		}})
	}
	if requested["views"] {
		viewsSnap, vsErr := h.buildViewsConfigSnapshot(ctx, pSnap, uid, visibleIDs)
		if vsErr != nil {
			jsonErr(c, http.StatusInternalServerError, vsErr.Error())
			return
		}
		key, kerr := h.viewsCacheKeyWithSnapshot(ctx, pSnap, uid, visibleIDs, false, false, viewsSnap)
		addSpec("views", key, kerr, func(bctx context.Context) (any, error) {
			return h.buildViewsPayloadWithSnapshot(bctx, pSnap, visibleIDs, false, false, viewsSnap)
		})
	}
	if requested["resume"] {
		key, kerr := h.resumeCacheKey(ctx, pSnap, uid, visibleIDs, "", 0, 16, "", "", "", "", mask, false, "")
		opts := resumeQueryOpts{Limit: 16, Mask: mask, HasMask: true}
		addSpec("resume", key, kerr, func(bctx context.Context) (any, error) {
			return h.buildResumePayload(reqSnap.WithContext(bctx), pSnap, visibleIDs, opts, false)
		})
	}
	if requested["next_up"] {
		key, kerr := h.nextUpCacheKey(ctx, pSnap, uid, visibleIDs, "", "", 0, 12, mask, "")
		addSpec("next_up", key, kerr, func(bctx context.Context) (any, error) {
			return h.buildNextUpPayload(reqSnap.WithContext(bctx), pSnap, visibleIDs, "", "", 0, 12, mask)
		})
	}
	if needLatest {
		key, kerr := h.latestCacheKey(ctx, pSnap, uid, visibleIDs, "", 24, "", "", mask, "")
		addSpec("latest", key, kerr, func(bctx context.Context) (any, error) {
			return h.buildLatestPayload(reqSnap.WithContext(bctx), pSnap, visibleIDs, "", 24, "", "", mask)
		})
	}
	if requested["counts"] {
		key, kerr := h.countsCacheKey(ctx, visibleIDs)
		addSpec("counts", key, kerr, func(bctx context.Context) (any, error) {
			return h.buildCounts(bctx, visibleIDs)
		})
	}

	// Fast path: check assembled WebHome cache keyed by the exact component
	// cache keys so warm hits avoid spawning goroutines, unmarshaling each
	// component's Items, recomputing featured, and re-marshaling JSON.
	assembledKey := ""
	if h.cache != nil && snapErr == nil && len(specs) > 0 {
		allKeyed := true
		var kb strings.Builder
		kb.WriteString(strings.Join(list, ","))
		for _, sp := range specs {
			if sp.key == "" {
				allKeyed = false
				break
			}
			kb.WriteByte('|')
			kb.WriteString(sp.key)
		}
		if allKeyed {
			sum := sha256.Sum256([]byte(kb.String()))
			assembledKey = dtoCacheVersion + ":webhome:" + hex.EncodeToString(sum[:12])
			if b, ok := h.cache.Get(ctx, assembledKey); ok {
				if raw, softAt, valid := decodeCacheEnvelope(b); valid {
					// If still within soft TTL, serve immediately; if soft-expired,
					// fall through once so component SWR refreshes trigger normally.
					if softAt.IsZero() || !time.Now().After(softAt) {
						for _, sp := range specs {
							addServerTiming(c, sp.name, 0)
						}
						addServerTiming(c, "webhome", time.Since(start))
						c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
						return
					}
				}
			}
		}
	}

	buildCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(map[string]webHomeResult, len(specs))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range specs {
		sp := specs[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			t0 := time.Now()
			var raw []byte
			var meta cacheFetchMeta
			var e error
			func() {
				defer func() {
					if r := recover(); r != nil {
						slog.Error("webhome component panic", "component", sp.name, "err", r, "stack", string(debug.Stack()))
						raw = nil
						meta = cacheFetchMeta{}
						e = fmt.Errorf("webhome component %s panic", sp.name)
					}
				}()
				raw, meta, e = sp.run(buildCtx)
			}()
			res := webHomeResult{raw: raw, meta: meta, err: e, dur: time.Since(t0)}
			mu.Lock()
			results[sp.name] = res
			mu.Unlock()
			if sp.name == "views" && e != nil {
				cancel()
			}
		}()
	}
	wg.Wait()

	// Any failed component fails the request instead of synthesizing 200 empty data.
	for name, res := range results {
		if res.err != nil {
			if name == "latest" && !requested["latest"] && requested["featured"] {
				jsonErr(c, http.StatusInternalServerError, res.err.Error())
				return
			}
			if requested[name] || name == "latest" {
				jsonErr(c, http.StatusInternalServerError, res.err.Error())
				return
			}
		}
	}

	for _, sp := range specs {
		if res, ok := results[sp.name]; ok {
			addServerTiming(c, sp.name, res.dur)
		}
	}
	out := map[string]json.RawMessage{}
	if requested["views"] {
		out["views"] = extractItemsRaw(results["views"].raw)
	}
	if requested["resume"] {
		out["resume"] = extractItemsRaw(results["resume"].raw)
	}
	if requested["next_up"] {
		out["next_up"] = extractItemsRaw(results["next_up"].raw)
	}
	if requested["latest"] {
		raw := results["latest"].raw
		if len(raw) == 0 {
			raw = []byte("[]")
		}
		out["latest"] = json.RawMessage(raw)
	}
	if requested["featured"] {
		raw := results["latest"].raw
		if len(raw) == 0 {
			out["featured"] = json.RawMessage("[]")
		} else {
			out["featured"] = featuredFromLatestRaw(raw)
		}
	}
	if requested["counts"] {
		out["counts"] = json.RawMessage(results["counts"].raw)
	}
	payload, merr := json.Marshal(out)
	if merr != nil {
		jsonErr(c, http.StatusInternalServerError, merr.Error())
		return
	}
	// Only cache the assembled payload when EVERY component is explicitly
	// cacheable and fresh (not stale SWR and not uncachedJSON), and bound both
	// soft and hard TTL to the earliest component soft expiration so the
	// assembled entry never renews stale component data or outlives any
	// component's expiration.
	if assembledKey != "" && h.cache != nil {
		allFreshAndCacheable := true
		var minSoftExp time.Time
		for _, sp := range specs {
			res, ok := results[sp.name]
			if !ok || !res.meta.cacheable || res.meta.stale || res.meta.softExpires.IsZero() {
				allFreshAndCacheable = false
				break
			}
			if minSoftExp.IsZero() || res.meta.softExpires.Before(minSoftExp) {
				minSoftExp = res.meta.softExpires
			}
		}
		if allFreshAndCacheable {
			if rem := time.Until(minSoftExp); rem > 0 {
				h.storeRawCache(ctx, assembledKey, payload, rem, rem)
			}
		}
	}
	addServerTiming(c, "webhome", time.Since(start))
	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
}

// ensure playback import is used on all build configurations.
var _ = playback.PublicOrigin
