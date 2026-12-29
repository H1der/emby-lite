package introskip

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/featuregate"
	"emby-lite/internal/model"

	"gorm.io/gorm/clause"
)

const (
	providerCacheTTL        = 6 * time.Hour
	cacheProviderIntroDB    = "introdb"
	cacheProviderTheIntroDB = "theintrodb"
)

// errNoSubmitKey is returned when a sharing run has no API key for either
// provider. Reads are anonymous on both, so this only blocks submission.
var errNoSubmitKey = errors.New("未配置 IntroDB / TheIntroDB API Key，无法共享上报（查询不需要 Key）")

// LookupResult holds normalized markers returned by IntroDB or TheIntroDB.
type LookupResult struct {
	Found             bool   `json:"found"`
	RateLimited       bool   `json:"rate_limited,omitempty"`
	Source            string `json:"source,omitempty"`
	Reason            string `json:"reason,omitempty"`
	IntroStartTicks   *int64 `json:"intro_start_ticks,omitempty"`
	IntroEndTicks     *int64 `json:"intro_end_ticks,omitempty"`
	CreditsStartTicks *int64 `json:"credits_start_ticks,omitempty"`
}

// SubmitStats summarizes a batch marker sharing run to IntroDB / TheIntroDB.
type SubmitStats struct {
	Total       int  `json:"total"`
	Submitted   int  `json:"submitted"`
	Skipped     int  `json:"skipped"`
	Failed      int  `json:"failed"`
	RateLimited bool `json:"rate_limited"`
}

type itemIdentity struct {
	MediaType string // movie | tv
	TMDBID    int
	TVDBID    int
	IMDBID    string
	Season    int
	Episode   int
}

func resolveItemIdentity(db *database.DB, item *model.Item) itemIdentity {
	if item == nil {
		return itemIdentity{}
	}
	id := itemIdentity{}
	var pids map[string]string
	if item.Type == "Episode" {
		id.MediaType = "tv"
		id.Season = item.SeasonNum
		id.Episode = item.EpisodeNum
		// Series holds TMDB/IMDb/TVDB IDs for TV shows.
		if db != nil && item.SeriesID != "" {
			var ser model.Item
			if err := db.Read().Select("provider_ids_json").Where("id = ?", item.SeriesID).First(&ser).Error; err == nil {
				pids = parseProviderIDs(ser.ProviderIDsJSON)
			}
		}
		if len(pids) == 0 {
			pids = parseProviderIDs(item.ProviderIDsJSON)
		}
	} else if item.Type == "Movie" {
		id.MediaType = "movie"
		pids = parseProviderIDs(item.ProviderIDsJSON)
	}
	id.TMDBID, _ = strconv.Atoi(pids["tmdb"])
	id.TVDBID, _ = strconv.Atoi(pids["tvdb"])
	id.IMDBID = pids["imdb"]
	return id
}

func parseProviderIDs(raw string) map[string]string {
	out := make(map[string]string)
	if strings.TrimSpace(raw) == "" {
		return out
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return out
	}
	for k, v := range m {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			out[strings.ToLower(strings.TrimSpace(k))] = trimmed
		}
	}
	return out
}

func getProviderCache(db *database.DB, provider, key string, dst any) bool {
	if db == nil {
		return false
	}
	var row model.ProviderCache
	err := db.Read().Where("provider = ? AND cache_key = ? AND expires_at > ?", provider, key, time.Now().UTC()).First(&row).Error
	if err != nil || strings.TrimSpace(row.PayloadJSON) == "" {
		return false
	}
	return json.Unmarshal([]byte(row.PayloadJSON), dst) == nil
}

func setProviderCache(db *database.DB, provider, key string, val any, ttl time.Duration) {
	setProviderCacheContext(context.Background(), db, provider, key, val, ttl)
}

func setProviderCacheContext(ctx context.Context, db *database.DB, provider, key string, val any, ttl time.Duration) {
	if db == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return
	}
	b, err := json.Marshal(val)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	row := model.ProviderCache{
		Provider:    provider,
		CacheKey:    key,
		PayloadJSON: string(b),
		ExpiresAt:   now.Add(ttl),
		UpdatedAt:   now,
	}
	if err := ctx.Err(); err != nil {
		return
	}
	_ = db.Gorm.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error
}

func invalidateProviderCache(db *database.DB, provider, key string) {
	invalidateProviderCacheContext(context.Background(), db, provider, key)
}

func invalidateProviderCacheContext(ctx context.Context, db *database.DB, provider, key string) {
	if db == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return
	}
	_ = db.Gorm.WithContext(ctx).Where("provider = ? AND cache_key = ?", provider, key).Delete(&model.ProviderCache{}).Error
}

// LookupOnlineMarkers queries enabled online marker providers (TheIntroDB then IntroDB) and
// persists valid segments into intro_markers respecting source priority.
func (s *Service) LookupOnlineMarkers(ctx context.Context, item *model.Item) (*LookupResult, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return &LookupResult{Reason: err.Error()}, false
	}
	if !s.Enabled() {
		return &LookupResult{Reason: "mediainfo-keeper plugin disabled"}, false
	}
	if item == nil || (item.Type != "Movie" && item.Type != "Episode") {
		return &LookupResult{Reason: "unsupported item type"}, false
	}
	cfg := s.GetConfig()
	ident := resolveItemIdentity(s.db, item)
	if ident.MediaType == "" {
		return &LookupResult{Reason: "missing external ids"}, false
	}

	var best *LookupResult
	if cfg.EnableTheIntroDB {
		res := s.lookupTheIntroDB(ctx, cfg, item, ident)
		if err := ctx.Err(); err != nil {
			return &LookupResult{Reason: err.Error()}, false
		}
		if res.Found {
			best = res
		}
	}
	if (best == nil || !best.Found) && cfg.EnableIntroDB && ident.MediaType == "tv" {
		res := s.lookupIntroDB(ctx, cfg, item, ident)
		if err := ctx.Err(); err != nil {
			return &LookupResult{Reason: err.Error()}, false
		}
		if res.Found {
			best = res
		}
	}
	if err := ctx.Err(); err != nil {
		return &LookupResult{Reason: err.Error()}, false
	}
	if best == nil || !best.Found {
		return &LookupResult{Reason: "not found"}, false
	}
	if !s.Enabled() {
		return best, false
	}

	changed, err := UpsertItemMarkerContext(ctx, s.db, MarkerPatch{
		ItemID:            item.ID,
		SeriesID:          item.SeriesID,
		SeasonNum:         item.SeasonNum,
		IntroStartTicks:   best.IntroStartTicks,
		IntroEndTicks:     best.IntroEndTicks,
		CreditsStartTicks: best.CreditsStartTicks,
		Source:            best.Source,
		Confidence:        0.85,
		AllowSamePriority: false,
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return best, false
		}
		slog.Warn("failed to persist online intro marker", "item_id", item.ID, "source", best.Source, "err", err)
		return best, false
	}
	if changed && ctx.Err() == nil && s.Enabled() {
		s.db.BumpLibraryRevision()
	}
	return best, changed
}

func (s *Service) lookupIntroDB(ctx context.Context, cfg Config, item *model.Item, ident itemIdentity) *LookupResult {
	if err := ctx.Err(); err != nil {
		return &LookupResult{Reason: err.Error()}
	}
	if ident.IMDBID == "" || ident.Season <= 0 || ident.Episode <= 0 {
		return &LookupResult{Reason: "missing imdb/season/episode"}
	}
	cacheKey := fmt.Sprintf("%s&season=%d&episode=%d", ident.IMDBID, ident.Season, ident.Episode)
	var cached LookupResult
	if getProviderCache(s.db, cacheProviderIntroDB, cacheKey, &cached) {
		return &cached
	}

	endpoint := fmt.Sprintf("%s/segments?imdb_id=%s&season=%d&episode=%d",
		strings.TrimRight(cfg.IntroDBBaseURL, "/"),
		url.QueryEscape(ident.IMDBID), ident.Season, ident.Episode)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return &LookupResult{Reason: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Emby-Lite/IntroDB")

	resp, err := s.httpClient().Do(req)
	if err != nil {
		return &LookupResult{Reason: err.Error()}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err := ctx.Err(); err != nil {
		return &LookupResult{Reason: err.Error()}
	}

	if resp.StatusCode == http.StatusNotFound {
		nf := LookupResult{Found: false, Reason: "404"}
		setProviderCacheContext(ctx, s.db, cacheProviderIntroDB, cacheKey, nf, providerCacheTTL)
		return &nf
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return &LookupResult{Found: false, RateLimited: true, Reason: "rate limited"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &LookupResult{Found: false, Reason: fmt.Sprintf("http %d", resp.StatusCode)}
	}

	var parsed struct {
		Intro *struct {
			StartMs int64 `json:"start_ms"`
			EndMs   int64 `json:"end_ms"`
		} `json:"intro"`
		Outro *struct {
			StartMs int64 `json:"start_ms"`
			EndMs   int64 `json:"end_ms"`
		} `json:"outro"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return &LookupResult{Found: false, Reason: err.Error()}
	}

	res := LookupResult{Source: SourceIntroDB}
	if parsed.Intro != nil && parsed.Intro.EndMs > parsed.Intro.StartMs && parsed.Intro.StartMs >= 0 {
		st := parsed.Intro.StartMs * 10000
		et := parsed.Intro.EndMs * 10000
		if item.RuntimeTicks == 0 || et < item.RuntimeTicks {
			res.IntroStartTicks = &st
			res.IntroEndTicks = &et
			res.Found = true
		}
	}
	if parsed.Outro != nil && parsed.Outro.StartMs > 0 {
		ct := parsed.Outro.StartMs * 10000
		if item.RuntimeTicks == 0 || ct < item.RuntimeTicks {
			res.CreditsStartTicks = &ct
			res.Found = true
		}
	}
	setProviderCacheContext(ctx, s.db, cacheProviderIntroDB, cacheKey, res, providerCacheTTL)
	return &res
}

func (s *Service) lookupTheIntroDB(ctx context.Context, cfg Config, item *model.Item, ident itemIdentity) *LookupResult {
	if err := ctx.Err(); err != nil {
		return &LookupResult{Reason: err.Error()}
	}
	if ident.TMDBID <= 0 && ident.TVDBID <= 0 && ident.IMDBID == "" {
		return &LookupResult{Reason: "missing provider id"}
	}
	if ident.MediaType == "tv" && (ident.Season <= 0 || ident.Episode <= 0) {
		return &LookupResult{Reason: "missing season/episode"}
	}

	q := url.Values{}
	q.Set("type", ident.MediaType)
	if ident.TMDBID > 0 {
		q.Set("tmdb_id", strconv.Itoa(ident.TMDBID))
	} else if ident.TVDBID > 0 {
		q.Set("tvdb_id", strconv.Itoa(ident.TVDBID))
	} else if ident.IMDBID != "" {
		q.Set("imdb_id", ident.IMDBID)
	}
	if ident.MediaType == "tv" {
		q.Set("season", strconv.Itoa(ident.Season))
		q.Set("episode", strconv.Itoa(ident.Episode))
	}
	cacheKey := q.Encode()
	var cached LookupResult
	if getProviderCache(s.db, cacheProviderTheIntroDB, cacheKey, &cached) {
		return &cached
	}

	endpoint := strings.TrimRight(cfg.TheIntroDBBaseURL, "/") + "/media?" + cacheKey
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return &LookupResult{Reason: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Emby-Lite/TheIntroDB")
	if apiKey := s.theIntroDBAPIKey(); apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := s.httpClient().Do(req)
	if err != nil {
		return &LookupResult{Reason: err.Error()}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err := ctx.Err(); err != nil {
		return &LookupResult{Reason: err.Error()}
	}

	if resp.StatusCode == http.StatusNotFound {
		nf := LookupResult{Found: false, Reason: "404"}
		setProviderCacheContext(ctx, s.db, cacheProviderTheIntroDB, cacheKey, nf, providerCacheTTL)
		return &nf
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return &LookupResult{Found: false, RateLimited: true, Reason: "rate limited"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &LookupResult{Found: false, Reason: fmt.Sprintf("http %d", resp.StatusCode)}
	}

	type seg struct {
		StartMs *int64 `json:"start_ms"`
		EndMs   *int64 `json:"end_ms"`
	}
	var parsed struct {
		Intro   []seg `json:"intro"`
		Credits []seg `json:"credits"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return &LookupResult{Found: false, Reason: err.Error()}
	}

	res := LookupResult{Source: SourceTheIntroDB}
	for _, seg := range parsed.Intro {
		if seg.EndMs == nil || *seg.EndMs <= 0 {
			continue
		}
		startMs := int64(0)
		if seg.StartMs != nil && *seg.StartMs > 0 {
			startMs = *seg.StartMs
		}
		if *seg.EndMs <= startMs {
			continue
		}
		st := startMs * 10000
		et := *seg.EndMs * 10000
		if item.RuntimeTicks == 0 || et < item.RuntimeTicks {
			res.IntroStartTicks = &st
			res.IntroEndTicks = &et
			res.Found = true
			break
		}
	}
	for _, seg := range parsed.Credits {
		if seg.StartMs == nil || *seg.StartMs <= 0 {
			continue
		}
		ct := *seg.StartMs * 10000
		if item.RuntimeTicks == 0 || ct < item.RuntimeTicks {
			res.CreditsStartTicks = &ct
			res.Found = true
			break
		}
	}
	setProviderCacheContext(ctx, s.db, cacheProviderTheIntroDB, cacheKey, res, providerCacheTTL)
	return &res
}

// SubmitRecentMarkers shares locally stored IntroMarkers within the configured recent-ingest
// window to IntroDB and/or TheIntroDB (whichever has an API key configured).
// Reads need no key on either provider, but submissions do, so a provider without
// a key is skipped rather than failing the whole run.
func (s *Service) SubmitRecentMarkers(ctx context.Context, days int, libraryIDs []string, report ProgressFunc) (*SubmitStats, error) {
	if !s.Enabled() {
		return nil, featuregate.ErrDisabled
	}
	if s.db == nil {
		return &SubmitStats{}, nil
	}
	introKey := s.introDBAPIKey()
	theIntroKey := s.theIntroDBAPIKey()
	if introKey == "" && theIntroKey == "" {
		// Neither provider can accept a submission without a key; report it
		// instead of silently pretending the run did nothing.
		return &SubmitStats{}, errNoSubmitKey
	}

	cfg := s.GetConfig()
	type joinedRow struct {
		Marker model.IntroMarker `gorm:"embedded"`
		Item   model.Item        `gorm:"embedded;embeddedPrefix:it_"`
	}

	q := s.db.Read().WithContext(ctx).Model(&model.IntroMarker{}).
		Joins("JOIN items ON items.id = intro_markers.item_id").
		Where("items.soft_deleted_at IS NULL AND items.type IN ?", []string{"Movie", "Episode"})
	if days > 0 {
		cutoff := time.Now().UTC().AddDate(0, 0, -days)
		q = q.Where("items.added_at >= ?", cutoff)
	}
	if len(libraryIDs) > 0 {
		q = q.Where("items.library_id IN ?", libraryIDs)
	}
	var markers []model.IntroMarker
	if err := q.Order("intro_markers.updated_at DESC").Find(&markers).Error; err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	stats := &SubmitStats{Total: len(markers)}
	for i := range markers {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		if !s.Enabled() {
			return stats, featuregate.ErrDisabled
		}
		mk := &markers[i]
		var item model.Item
		if err := s.db.Read().Where("id = ?", mk.ItemID).First(&item).Error; err != nil {
			stats.Skipped++
			continue
		}
		ident := resolveItemIdentity(s.db, &item)
		if ident.MediaType == "" {
			stats.Skipped++
			continue
		}

		submittedAny := false
		failedAny := false

		if theIntroKey != "" && mk.SubmittedTheIntroDBAt == nil {
			ok, rl, err := s.submitToTheIntroDB(ctx, cfg, theIntroKey, &item, mk, ident)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return stats, ctxErr
			}
			if rl {
				stats.RateLimited = true
				break
			}
			if ok {
				now := time.Now().UTC()
				mk.SubmittedTheIntroDBAt = &now
				if err := s.db.Gorm.WithContext(ctx).Model(&model.IntroMarker{}).Where("id = ?", mk.ID).Update("submitted_the_intro_db_at", now).Error; err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return stats, ctxErr
					}
					return stats, err
				}
				submittedAny = true
			} else if err != nil {
				failedAny = true
			}
		}

		if introKey != "" && mk.SubmittedIntroDBAt == nil && ident.MediaType == "tv" && ident.IMDBID != "" {
			ok, rl, err := s.submitToIntroDB(ctx, cfg, introKey, &item, mk, ident)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return stats, ctxErr
			}
			if rl {
				stats.RateLimited = true
				break
			}
			if ok {
				now := time.Now().UTC()
				mk.SubmittedIntroDBAt = &now
				if err := s.db.Gorm.WithContext(ctx).Model(&model.IntroMarker{}).Where("id = ?", mk.ID).Update("submitted_intro_db_at", now).Error; err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return stats, ctxErr
					}
					return stats, err
				}
				submittedAny = true
			} else if err != nil {
				failedAny = true
			}
		}

		switch {
		case submittedAny:
			stats.Submitted++
		case failedAny:
			stats.Failed++
		default:
			stats.Skipped++
		}
		if report != nil && (i%10 == 0 || i == len(markers)-1) {
			report(i+1, len(markers), fmt.Sprintf("共享片头片尾：%d / %d（已提交 %d，跳过 %d，失败 %d）", i+1, len(markers), stats.Submitted, stats.Skipped, stats.Failed))
		}
	}
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	return stats, nil
}

func (s *Service) submitToIntroDB(ctx context.Context, cfg Config, apiKey string, item *model.Item, mk *model.IntroMarker, ident itemIdentity) (submitted bool, rateLimited bool, err error) {
	postSeg := func(segType string, startSec, endSec float64) (bool, bool, error) {
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		if !s.Enabled() {
			return false, false, featuregate.ErrDisabled
		}
		payload := map[string]any{
			"segment_type": segType,
			"imdb_id":      ident.IMDBID,
			"season":       ident.Season,
			"episode":      ident.Episode,
			"start_sec":    startSec,
			"end_sec":      endSec,
		}
		if ident.TMDBID > 0 {
			payload["tmdb_id"] = ident.TMDBID
		}
		if ident.TVDBID > 0 {
			payload["tvdb_id"] = ident.TVDBID
		}
		b, _ := json.Marshal(payload)
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.IntroDBBaseURL, "/")+"/submit", bytes.NewReader(b))
		if reqErr != nil {
			return false, false, reqErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "Emby-Lite/IntroDB")
		req.Header.Set("X-API-Key", apiKey)

		resp, doErr := s.httpClient().Do(req)
		if doErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return false, false, ctxErr
			}
			return false, false, doErr
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
		if resp.StatusCode == http.StatusTooManyRequests {
			return false, true, nil
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return true, false, nil
		}
		return false, false, fmt.Errorf("introdb submit http %d", resp.StatusCode)
	}

	if mk.IntroEndTicks > mk.IntroStartTicks {
		ok, rl, e := postSeg("intro", float64(mk.IntroStartTicks)/1e7, float64(mk.IntroEndTicks)/1e7)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return submitted, false, ctxErr
		}
		if rl {
			return submitted, true, nil
		}
		if ok {
			submitted = true
		} else if e != nil {
			err = e
		}
	}
	if mk.CreditsStartTicks > 0 && item.RuntimeTicks > mk.CreditsStartTicks {
		ok, rl, e := postSeg("outro", float64(mk.CreditsStartTicks)/1e7, float64(item.RuntimeTicks)/1e7)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return submitted, false, ctxErr
		}
		if rl {
			return submitted, true, nil
		}
		if ok {
			submitted = true
		} else if e != nil {
			err = e
		}
	}
	if submitted {
		cacheKey := fmt.Sprintf("%s&season=%d&episode=%d", ident.IMDBID, ident.Season, ident.Episode)
		invalidateProviderCacheContext(ctx, s.db, cacheProviderIntroDB, cacheKey)
	}
	return submitted, false, err
}

func (s *Service) submitToTheIntroDB(ctx context.Context, cfg Config, apiKey string, item *model.Item, mk *model.IntroMarker, ident itemIdentity) (submitted bool, rateLimited bool, err error) {
	if apiKey == "" {
		// Submissions require a key; anonymous reads do not.
		return false, false, nil
	}
	if ident.TMDBID <= 0 && ident.TVDBID <= 0 {
		return false, false, nil
	}
	postSeg := func(segment string, startMs int64, endMs *int64) (bool, bool, error) {
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		if !s.Enabled() {
			return false, false, featuregate.ErrDisabled
		}
		payload := map[string]any{
			"type":     ident.MediaType,
			"segment":  segment,
			"start_ms": startMs,
		}
		if ident.TMDBID > 0 {
			payload["tmdb_id"] = ident.TMDBID
		}
		if ident.TVDBID > 0 {
			payload["tvdb_id"] = ident.TVDBID
		}
		if ident.IMDBID != "" {
			payload["imdb_id"] = ident.IMDBID
		}
		if ident.MediaType == "tv" {
			payload["season"] = ident.Season
			payload["episode"] = ident.Episode
		}
		if item.RuntimeTicks > 0 {
			payload["video_duration_ms"] = item.RuntimeTicks / 10000
		}
		if endMs != nil {
			payload["end_ms"] = *endMs
		}
		b, _ := json.Marshal(payload)
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.TheIntroDBBaseURL, "/")+"/submit", bytes.NewReader(b))
		if reqErr != nil {
			return false, false, reqErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "Emby-Lite/TheIntroDB")
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}

		resp, doErr := s.httpClient().Do(req)
		if doErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return false, false, ctxErr
			}
			return false, false, doErr
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
		if resp.StatusCode == http.StatusTooManyRequests {
			return false, true, nil
		}
		if resp.StatusCode == http.StatusConflict {
			// Already exists upstream — treat as submitted so we don't retry forever.
			return true, false, nil
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return true, false, nil
		}
		return false, false, fmt.Errorf("theintrodb submit http %d", resp.StatusCode)
	}

	if mk.IntroEndTicks > mk.IntroStartTicks {
		endMs := mk.IntroEndTicks / 10000
		ok, rl, e := postSeg("intro", mk.IntroStartTicks/10000, &endMs)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return submitted, false, ctxErr
		}
		if rl {
			return submitted, true, nil
		}
		if ok {
			submitted = true
		} else if e != nil {
			err = e
		}
	}
	if mk.CreditsStartTicks > 0 {
		ok, rl, e := postSeg("credits", mk.CreditsStartTicks/10000, nil)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return submitted, false, ctxErr
		}
		if rl {
			return submitted, true, nil
		}
		if ok {
			submitted = true
		} else if e != nil {
			err = e
		}
	}
	return submitted, false, err
}
