package danmaku

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/netproxy"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	defaultRequestTimeout = 15 * time.Second
	maxUpstreamBodyBytes  = 32 << 20 // 32 MiB safety cap for large comment payloads
	zeroFileHash          = "00000000000000000000000000000000"
)

// Comment is the normalized danmaku item consumed directly by artplayer-plugin-danmuku.
type Comment struct {
	Text  string  `json:"text"`
	Time  float64 `json:"time"`
	Mode  int     `json:"mode"`  // 0: scroll, 1: top, 2: bottom
	Color string  `json:"color"` // #RRGGBB
}

type SearchEpisode struct {
	EpisodeID     int64  `json:"episode_id"`
	EpisodeTitle  string `json:"episode_title"`
	EpisodeNumber string `json:"episode_number,omitempty"`
}

type SearchAnime struct {
	AnimeID         int64           `json:"anime_id"`
	AnimeTitle      string          `json:"anime_title"`
	Type            string          `json:"type,omitempty"`
	TypeDescription string          `json:"type_description,omitempty"`
	Episodes        []SearchEpisode `json:"episodes"`
}

type ItemDanmakuResult struct {
	Enabled      bool      `json:"enabled"`
	Matched      bool      `json:"matched"`
	BindingScope string    `json:"binding_scope,omitempty"` // "" | "item" | "season"
	AnimeID      int64     `json:"anime_id,omitempty"`
	AnimeTitle   string    `json:"anime_title,omitempty"`
	EpisodeID    int64     `json:"episode_id,omitempty"`
	EpisodeTitle string    `json:"episode_title,omitempty"`
	FromCache    bool      `json:"from_cache"`
	TotalRaw     int       `json:"total_raw"`
	Comments     []Comment `json:"comments"`
}

type TestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms"`
	Matched   int    `json:"matched"`
	Error     string `json:"error,omitempty"`
}

type BindingInput struct {
	Scope        string `json:"scope"` // item | season
	AnimeID      int64  `json:"anime_id"`
	AnimeTitle   string `json:"anime_title"`
	EpisodeID    int64  `json:"episode_id"`
	EpisodeTitle string `json:"episode_title"`
}

type bangumiCacheEntry struct {
	anime     SearchAnime
	fetchedAt time.Time
}

type Service struct {
	db       *database.DB
	netProxy *netproxy.Manager
	cacheDir string

	// persistMu serializes the whole read→merge→persist→publish cycle of config
	// writes so a concurrent save and enable/disable toggle cannot interleave and
	// let a stale snapshot overwrite the other one.
	persistMu sync.Mutex
	mu        sync.RWMutex
	cfg       Config

	bangumiMu    sync.RWMutex
	bangumiCache map[int64]bangumiCacheEntry
}

func NewService(db *database.DB, netProxy *netproxy.Manager, cacheRoot string) *Service {
	dir := ""
	if strings.TrimSpace(cacheRoot) != "" {
		dir = filepath.Join(cacheRoot, "danmaku")
	}
	s := &Service{
		db:           db,
		netProxy:     netProxy,
		cacheDir:     dir,
		cfg:          DefaultConfig(),
		bangumiCache: make(map[int64]bangumiCacheEntry),
	}
	s.Reload()
	return s
}

func (s *Service) Reload() {
	if s.db == nil {
		return
	}
	raw := s.db.GetSetting(SettingConfigKey, "")
	if cfg, ok := unmarshalConfig(raw); ok {
		s.mu.Lock()
		s.cfg = cfg
		s.mu.Unlock()
	}
}

func (s *Service) GetConfig() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *Service) GetPublicConfig() PublicConfig {
	return s.GetConfig().ToPublic()
}

func (s *Service) SavePublicConfig(in PublicConfig) (PublicConfig, error) {
	return s.SavePublicConfigWithEnabled(in, &in.Enabled)
}

// SavePublicConfigWithEnabled persists in and optionally overrides the plugin
// master switch under the same lock, so a partial save that omits `enabled`
// can never silently disable the plugin, while an explicit flip goes through
// the exact same commit path as SetEnabled.
func (s *Service) SavePublicConfigWithEnabled(in PublicConfig, enabled *bool) (PublicConfig, error) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	cur := s.GetConfig()
	nextEnabled := cur.Enabled
	if enabled != nil {
		nextEnabled = *enabled
	}
	next := Config{
		Enabled:       nextEnabled,
		APIURL:        in.APIURL,
		AppID:         in.AppID,
		AppSecret:     cur.AppSecret,
		UseProxy:      in.UseProxy,
		ChConvert:     in.ChConvert,
		CacheTTLHours: in.CacheTTLHours,
		MaxComments:   in.MaxComments,
	}
	if in.ClearAppSecret {
		next.AppSecret = ""
	} else if strings.TrimSpace(in.AppSecret) != "" {
		next.AppSecret = strings.TrimSpace(in.AppSecret)
	}
	norm, err := next.Normalize()
	if err != nil {
		return PublicConfig{}, err
	}
	if err := s.commitConfigLocked(norm); err != nil {
		return PublicConfig{}, err
	}
	return norm.ToPublic(), nil
}

// commitConfigLocked persists and publishes norm. Callers must hold persistMu so
// the DB row and the in-memory snapshot can never be written from a stale read.
func (s *Service) commitConfigLocked(norm Config) error {
	if s.db != nil {
		raw, err := json.Marshal(norm)
		if err != nil {
			return err
		}
		if err := s.db.SetSetting(SettingConfigKey, string(raw), true); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.cfg = norm
	s.mu.Unlock()
	return nil
}

func (s *Service) httpClient(useProxy bool) *http.Client {
	if useProxy && s.netProxy != nil {
		return s.netProxy.NewHTTPClient(defaultRequestTimeout)
	}
	return &http.Client{Timeout: defaultRequestTimeout}
}

func applyDandanAuth(req *http.Request, appID, appSecret, apiPath string) {
	if appID == "" || appSecret == "" {
		return
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sum := sha256.Sum256([]byte(appID + ts + apiPath + appSecret))
	req.Header.Set("X-AppId", appID)
	req.Header.Set("X-Timestamp", ts)
	req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(sum[:]))
}

func (s *Service) doJSON(ctx context.Context, cfg Config, method, apiPath string, query url.Values, body any, out any) error {
	if strings.TrimSpace(cfg.APIURL) == "" {
		return errors.New("danmaku api_url is not configured")
	}
	endpoint := strings.TrimRight(cfg.APIURL, "/") + apiPath
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, reqBody)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Emby-Lite/Danmaku")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	applyDandanAuth(req, cfg.AppID, cfg.AppSecret, apiPath)

	resp, err := s.httpClient(cfg.UseProxy).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamBodyBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("upstream HTTP %d: %s", resp.StatusCode, msg)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode upstream JSON: %w", err)
	}
	return nil
}

// TestConnection tests upstream danmaku API reachability with optional unsaved overrides.
func (s *Service) TestConnection(ctx context.Context, override *PublicConfig) TestResult {
	cfg := s.GetConfig()
	if override != nil {
		if strings.TrimSpace(override.APIURL) != "" {
			cfg.APIURL = override.APIURL
		}
		if override.AppID != "" || override.ClearAppSecret {
			cfg.AppID = override.AppID
		}
		if override.ClearAppSecret {
			cfg.AppSecret = ""
		} else if strings.TrimSpace(override.AppSecret) != "" {
			cfg.AppSecret = override.AppSecret
		}
		cfg.UseProxy = override.UseProxy
	}
	norm, err := cfg.Normalize()
	if err != nil {
		return TestResult{OK: false, Error: err.Error()}
	}
	if norm.APIURL == "" {
		return TestResult{OK: false, Error: "请先填写弹幕 API 地址"}
	}

	start := time.Now()
	animes, err := s.searchEpisodesWithConfig(ctx, norm, "三体", "", "")
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return TestResult{OK: false, LatencyMs: latency, Error: err.Error()}
	}
	return TestResult{OK: true, LatencyMs: latency, Matched: len(animes)}
}

// SearchEpisodes proxies /api/v2/search/episodes to search anime/movies and episodes.
func (s *Service) SearchEpisodes(ctx context.Context, keyword, episode, mediaType string) ([]SearchAnime, error) {
	cfg := s.GetConfig()
	if !cfg.IsActive() {
		return []SearchAnime{}, nil
	}
	return s.searchEpisodesWithConfig(ctx, cfg, keyword, episode, mediaType)
}

func (s *Service) searchEpisodesWithConfig(ctx context.Context, cfg Config, keyword, episode, mediaType string) ([]SearchAnime, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return []SearchAnime{}, nil
	}
	q := url.Values{}
	q.Set("anime", keyword)
	if strings.TrimSpace(episode) != "" {
		q.Set("episode", strings.TrimSpace(episode))
	}
	if strings.TrimSpace(mediaType) != "" {
		q.Set("type", strings.TrimSpace(mediaType))
	}

	var resp struct {
		Animes []struct {
			AnimeID         int64  `json:"animeId"`
			AnimeTitle      string `json:"animeTitle"`
			Type            string `json:"type"`
			TypeDescription string `json:"typeDescription"`
			Episodes        []struct {
				EpisodeID    int64  `json:"episodeId"`
				EpisodeTitle string `json:"episodeTitle"`
			} `json:"episodes"`
		} `json:"animes"`
	}
	if err := s.doJSON(ctx, cfg, http.MethodGet, "/api/v2/search/episodes", q, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]SearchAnime, 0, len(resp.Animes))
	for _, a := range resp.Animes {
		eps := make([]SearchEpisode, 0, len(a.Episodes))
		for _, ep := range a.Episodes {
			if ep.EpisodeID <= 0 {
				continue
			}
			eps = append(eps, SearchEpisode{
				EpisodeID:    ep.EpisodeID,
				EpisodeTitle: ep.EpisodeTitle,
			})
		}
		out = append(out, SearchAnime{
			AnimeID:         a.AnimeID,
			AnimeTitle:      a.AnimeTitle,
			Type:            a.Type,
			TypeDescription: a.TypeDescription,
			Episodes:        eps,
		})
	}
	return out, nil
}

// GetBangumiEpisodes retrieves all episodes for an animeId from /api/v2/bangumi/{animeId}, with a short memory cache.
func (s *Service) GetBangumiEpisodes(ctx context.Context, animeID int64) (*SearchAnime, error) {
	cfg := s.GetConfig()
	if !cfg.IsActive() || animeID <= 0 {
		return nil, errors.New("danmaku service unavailable or invalid animeId")
	}

	s.bangumiMu.RLock()
	if hit, ok := s.bangumiCache[animeID]; ok && time.Since(hit.fetchedAt) < 30*time.Minute {
		s.bangumiMu.RUnlock()
		cp := hit.anime
		return &cp, nil
	}
	s.bangumiMu.RUnlock()

	var resp struct {
		Bangumi struct {
			AnimeID         int64  `json:"animeId"`
			AnimeTitle      string `json:"animeTitle"`
			Type            string `json:"type"`
			TypeDescription string `json:"typeDescription"`
			Episodes        []struct {
				EpisodeID     int64  `json:"episodeId"`
				EpisodeTitle  string `json:"episodeTitle"`
				EpisodeNumber string `json:"episodeNumber"`
			} `json:"episodes"`
		} `json:"bangumi"`
	}
	apiPath := fmt.Sprintf("/api/v2/bangumi/%d", animeID)
	if err := s.doJSON(ctx, cfg, http.MethodGet, apiPath, nil, nil, &resp); err != nil {
		return nil, err
	}
	eps := make([]SearchEpisode, 0, len(resp.Bangumi.Episodes))
	for _, ep := range resp.Bangumi.Episodes {
		if ep.EpisodeID <= 0 {
			continue
		}
		eps = append(eps, SearchEpisode{
			EpisodeID:     ep.EpisodeID,
			EpisodeTitle:  ep.EpisodeTitle,
			EpisodeNumber: ep.EpisodeNumber,
		})
	}
	res := SearchAnime{
		AnimeID:         resp.Bangumi.AnimeID,
		AnimeTitle:      resp.Bangumi.AnimeTitle,
		Type:            resp.Bangumi.Type,
		TypeDescription: resp.Bangumi.TypeDescription,
		Episodes:        eps,
	}
	if res.AnimeID <= 0 {
		res.AnimeID = animeID
	}

	s.bangumiMu.Lock()
	if len(s.bangumiCache) > 256 {
		s.bangumiCache = make(map[int64]bangumiCacheEntry)
	}
	s.bangumiCache[animeID] = bangumiCacheEntry{anime: res, fetchedAt: time.Now()}
	s.bangumiMu.Unlock()

	return &res, nil
}

type matchCandidate struct {
	AnimeID      int64
	AnimeTitle   string
	EpisodeID    int64
	EpisodeTitle string
}

func (s *Service) matchByFileName(ctx context.Context, cfg Config, fileName string, durationSecs int) (*matchCandidate, error) {
	fileName = strings.TrimSpace(fileName)
	if fileName == "" {
		return nil, nil
	}
	payload := map[string]any{
		"fileName":      fileName,
		"fileHash":      zeroFileHash,
		"fileSize":      0,
		"videoDuration": durationSecs,
		"matchMode":     "fileNameOnly",
	}
	var resp struct {
		IsMatched bool `json:"isMatched"`
		Matches   []struct {
			EpisodeID    int64  `json:"episodeId"`
			AnimeID      int64  `json:"animeId"`
			AnimeTitle   string `json:"animeTitle"`
			EpisodeTitle string `json:"episodeTitle"`
		} `json:"matches"`
	}
	if err := s.doJSON(ctx, cfg, http.MethodPost, "/api/v2/match", nil, payload, &resp); err != nil {
		return nil, err
	}
	if len(resp.Matches) == 0 {
		return nil, nil
	}
	best := resp.Matches[0]
	if best.EpisodeID <= 0 {
		return nil, nil
	}
	return &matchCandidate{
		AnimeID:      best.AnimeID,
		AnimeTitle:   best.AnimeTitle,
		EpisodeID:    best.EpisodeID,
		EpisodeTitle: best.EpisodeTitle,
	}, nil
}

// ParseDandanComment converts a DandanPlay v2 comment ("time,mode,colorInt,uid" + text) to ArtPlayer format.
func ParseDandanComment(p, m string) (Comment, bool) {
	text := strings.TrimSpace(m)
	if text == "" {
		return Comment{}, false
	}
	parts := strings.Split(p, ",")
	if len(parts) < 3 {
		return Comment{}, false
	}
	t, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	if err != nil || t < 0 {
		return Comment{}, false
	}
	rawMode, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
	mode := 0 // scroll
	switch rawMode {
	case 5:
		mode = 1 // top
	case 4:
		mode = 2 // bottom
	}
	colorHex := "#ffffff"
	if rawColor, err := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64); err == nil && rawColor > 0 {
		colorHex = fmt.Sprintf("#%06x", rawColor&0xffffff)
	}
	return Comment{
		Text:  text,
		Time:  t,
		Mode:  mode,
		Color: colorHex,
	}, true
}

// DownsampleComments caps comments to maxCount using uniform stride sampling to preserve timeline coverage.
func DownsampleComments(comments []Comment, maxCount int) []Comment {
	if maxCount <= 0 || len(comments) <= maxCount {
		return comments
	}
	out := make([]Comment, 0, maxCount)
	step := float64(len(comments)) / float64(maxCount)
	for i := 0; i < maxCount; i++ {
		idx := int(float64(i) * step)
		if idx >= len(comments) {
			idx = len(comments) - 1
		}
		out = append(out, comments[idx])
	}
	return out
}

func (s *Service) cachePath(episodeID int64, chConvert int) string {
	if s.cacheDir == "" {
		return ""
	}
	return filepath.Join(s.cacheDir, fmt.Sprintf("ep_%d_c%d.json", episodeID, chConvert))
}

func (s *Service) readCachedComments(episodeID int64, chConvert int, ttl time.Duration) ([]Comment, bool) {
	p := s.cachePath(episodeID, chConvert)
	if p == "" {
		return nil, false
	}
	fi, err := os.Stat(p)
	if err != nil || time.Since(fi.ModTime()) > ttl {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	var comments []Comment
	if err := json.Unmarshal(raw, &comments); err != nil {
		return nil, false
	}
	return comments, true
}

func (s *Service) writeCachedComments(episodeID int64, chConvert int, comments []Comment) {
	p := s.cachePath(episodeID, chConvert)
	if p == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	raw, err := json.Marshal(comments)
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

// ClearCache removes all cached danmaku files and clears in-memory bangumi cache.
func (s *Service) ClearCache() (int, error) {
	s.bangumiMu.Lock()
	s.bangumiCache = make(map[int64]bangumiCacheEntry)
	s.bangumiMu.Unlock()

	if s.cacheDir == "" {
		return 0, nil
	}
	entries, err := os.ReadDir(s.cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if err := os.Remove(filepath.Join(s.cacheDir, entry.Name())); err == nil {
			removed++
		}
	}
	return removed, nil
}

// FetchComments returns normalized comments for a given episodeId using disk cache + upstream API.
func (s *Service) FetchComments(ctx context.Context, episodeID int64, refresh bool) ([]Comment, int, bool, error) {
	cfg := s.GetConfig()
	if !cfg.IsActive() {
		return []Comment{}, 0, false, nil
	}
	if episodeID <= 0 {
		return []Comment{}, 0, false, errors.New("invalid episodeId")
	}

	ttl := time.Duration(cfg.CacheTTLHours) * time.Hour
	if !refresh {
		if cached, ok := s.readCachedComments(episodeID, cfg.ChConvert, ttl); ok {
			return DownsampleComments(cached, cfg.MaxComments), len(cached), true, nil
		}
	}

	q := url.Values{}
	q.Set("withRelated", "true")
	q.Set("chConvert", strconv.Itoa(cfg.ChConvert))

	var resp struct {
		Comments []struct {
			P string `json:"p"`
			M string `json:"m"`
		} `json:"comments"`
	}
	apiPath := fmt.Sprintf("/api/v2/comment/%d", episodeID)
	if err := s.doJSON(ctx, cfg, http.MethodGet, apiPath, q, nil, &resp); err != nil {
		return nil, 0, false, err
	}

	parsed := make([]Comment, 0, len(resp.Comments))
	seen := make(map[string]struct{}, len(resp.Comments))
	for _, raw := range resp.Comments {
		if c, ok := ParseDandanComment(raw.P, raw.M); ok {
			key := fmt.Sprintf("%d|%d|%s", int(c.Time*10), c.Mode, c.Text)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			parsed = append(parsed, c)
		}
	}
	sort.Slice(parsed, func(i, j int) bool {
		return parsed[i].Time < parsed[j].Time
	})

	s.writeCachedComments(episodeID, cfg.ChConvert, parsed)
	return DownsampleComments(parsed, cfg.MaxComments), len(parsed), false, nil
}

var episodeNumPattern = regexp.MustCompile(`(?:^|\D)0*(\d+)(?:\D|$)`)

func pickEpisodeFromList(episodes []SearchEpisode, targetEpNum int) *SearchEpisode {
	if len(episodes) == 0 {
		return nil
	}
	if targetEpNum <= 0 {
		return &episodes[0]
	}
	targetStr := strconv.Itoa(targetEpNum)
	for i := range episodes {
		if strings.TrimSpace(episodes[i].EpisodeNumber) == targetStr {
			return &episodes[i]
		}
	}
	for i := range episodes {
		if m := episodeNumPattern.FindStringSubmatch(episodes[i].EpisodeTitle); len(m) == 2 && m[1] == targetStr {
			return &episodes[i]
		}
	}
	if targetEpNum >= 1 && targetEpNum <= len(episodes) {
		return &episodes[targetEpNum-1]
	}
	return nil
}

func (s *Service) resolveSeriesInfo(item *model.Item) (seriesName string, seriesOrigName string, seriesYear int) {
	if item == nil || item.SeriesID == "" || s.db == nil {
		return "", "", 0
	}
	var series model.Item
	if err := s.db.Read().Select("name, original_name, year").Where("id = ?", item.SeriesID).First(&series).Error; err == nil {
		return strings.TrimSpace(series.Name), strings.TrimSpace(series.OriginalName), series.Year
	}
	return "", "", 0
}

func (s *Service) resolvePrimarySource(itemID string) (fileName string, durationSecs int) {
	if s.db == nil || itemID == "" {
		return "", 0
	}
	var src model.MediaSource
	if err := s.db.Read().Select("path, duration_secs").Where("item_id = ?", itemID).Order("height DESC, bitrate DESC, id ASC").First(&src).Error; err == nil {
		if src.Path != "" {
			fileName = filepath.Base(src.Path)
		}
		if src.DurationSecs > 0 {
			durationSecs = int(src.DurationSecs)
		}
	}
	return fileName, durationSecs
}

// ResolveForItem finds the matching danmaku episode (binding > auto-match) and fetches its comments.
func (s *Service) ResolveForItem(ctx context.Context, item *model.Item, overrideEpisodeID int64, refresh bool) (*ItemDanmakuResult, error) {
	cfg := s.GetConfig()
	if !cfg.IsActive() {
		return &ItemDanmakuResult{Enabled: false, Comments: []Comment{}}, nil
	}
	if item == nil {
		return &ItemDanmakuResult{Enabled: true, Matched: false, Comments: []Comment{}}, nil
	}

	// Explicit override episodeId (e.g. previewing before binding)
	if overrideEpisodeID > 0 {
		comments, totalRaw, fromCache, err := s.FetchComments(ctx, overrideEpisodeID, refresh)
		if err != nil {
			return nil, err
		}
		return &ItemDanmakuResult{
			Enabled:   true,
			Matched:   true,
			EpisodeID: overrideEpisodeID,
			FromCache: fromCache,
			TotalRaw:  totalRaw,
			Comments:  comments,
		}, nil
	}

	var matched *matchCandidate
	bindingScope := ""

	// 1. Check item-level binding
	if s.db != nil {
		var itemBinding model.DanmakuBinding
		if err := s.db.Read().Where("scope = ? AND item_id = ?", "item", item.ID).First(&itemBinding).Error; err == nil && itemBinding.EpisodeID > 0 {
			matched = &matchCandidate{
				AnimeID:      itemBinding.AnimeID,
				AnimeTitle:   itemBinding.AnimeTitle,
				EpisodeID:    itemBinding.EpisodeID,
				EpisodeTitle: itemBinding.EpisodeTitle,
			}
			bindingScope = "item"
		}
	}

	// 2. Check season-level binding (for Episodes)
	if matched == nil && item.Type == "Episode" && item.SeriesID != "" && s.db != nil {
		var seasonBinding model.DanmakuBinding
		if err := s.db.Read().Where("scope = ? AND series_id = ? AND season_num = ?", "season", item.SeriesID, item.SeasonNum).First(&seasonBinding).Error; err == nil && seasonBinding.AnimeID > 0 {
			var picked *SearchEpisode
			if bangumi, err := s.GetBangumiEpisodes(ctx, seasonBinding.AnimeID); err == nil && bangumi != nil {
				picked = pickEpisodeFromList(bangumi.Episodes, item.EpisodeNum)
			}
			if picked == nil && seasonBinding.AnimeTitle != "" {
				if animes, err := s.searchEpisodesWithConfig(ctx, cfg, seasonBinding.AnimeTitle, strconv.Itoa(item.EpisodeNum), ""); err == nil {
					for _, a := range animes {
						if a.AnimeID == seasonBinding.AnimeID {
							picked = pickEpisodeFromList(a.Episodes, item.EpisodeNum)
							break
						}
					}
				}
			}
			if picked != nil && picked.EpisodeID > 0 {
				matched = &matchCandidate{
					AnimeID:      seasonBinding.AnimeID,
					AnimeTitle:   seasonBinding.AnimeTitle,
					EpisodeID:    picked.EpisodeID,
					EpisodeTitle: picked.EpisodeTitle,
				}
				bindingScope = "season"
			}
		}
	}

	// 3. Auto-match (POST /api/v2/match -> fallback GET /api/v2/search/episodes)
	if matched == nil {
		matched = s.autoMatchItem(ctx, cfg, item)
	}

	if matched == nil || matched.EpisodeID <= 0 {
		return &ItemDanmakuResult{
			Enabled:  true,
			Matched:  false,
			Comments: []Comment{},
		}, nil
	}

	comments, totalRaw, fromCache, err := s.FetchComments(ctx, matched.EpisodeID, refresh)
	if err != nil {
		return nil, err
	}
	return &ItemDanmakuResult{
		Enabled:      true,
		Matched:      true,
		BindingScope: bindingScope,
		AnimeID:      matched.AnimeID,
		AnimeTitle:   matched.AnimeTitle,
		EpisodeID:    matched.EpisodeID,
		EpisodeTitle: matched.EpisodeTitle,
		FromCache:    fromCache,
		TotalRaw:     totalRaw,
		Comments:     comments,
	}, nil
}

func (s *Service) autoMatchItem(ctx context.Context, cfg Config, item *model.Item) *matchCandidate {
	fileName, durationSecs := s.resolvePrimarySource(item.ID)
	if durationSecs == 0 && item.RuntimeTicks > 0 {
		durationSecs = int(item.RuntimeTicks / 1e7)
	}

	if item.Type == "Episode" {
		seriesName, seriesOrig, _ := s.resolveSeriesInfo(item)
		title := seriesName
		if title == "" {
			title = strings.TrimSpace(item.Name)
		}
		if title != "" && item.EpisodeNum > 0 {
			seasonNum := item.SeasonNum
			if seasonNum <= 0 {
				seasonNum = 1
			}
			canonical := fmt.Sprintf("%s S%02dE%02d.mkv", title, seasonNum, item.EpisodeNum)
			if cand, err := s.matchByFileName(ctx, cfg, canonical, durationSecs); err == nil && cand != nil {
				return cand
			}
		}
		if fileName != "" {
			if cand, err := s.matchByFileName(ctx, cfg, fileName, durationSecs); err == nil && cand != nil {
				return cand
			}
		}
		// Fallback to /api/v2/search/episodes
		queries := make([]string, 0, 3)
		if title != "" {
			if item.SeasonNum > 1 {
				queries = append(queries, fmt.Sprintf("%s 第%d季", title, item.SeasonNum))
			}
			queries = append(queries, title)
		}
		if seriesOrig != "" && !strings.EqualFold(seriesOrig, title) {
			queries = append(queries, seriesOrig)
		}
		epStr := ""
		if item.EpisodeNum > 0 {
			epStr = strconv.Itoa(item.EpisodeNum)
		}
		for _, q := range queries {
			animes, err := s.searchEpisodesWithConfig(ctx, cfg, q, epStr, "")
			if err != nil || len(animes) == 0 {
				continue
			}
			for _, a := range animes {
				if ep := pickEpisodeFromList(a.Episodes, item.EpisodeNum); ep != nil && ep.EpisodeID > 0 {
					return &matchCandidate{
						AnimeID:      a.AnimeID,
						AnimeTitle:   a.AnimeTitle,
						EpisodeID:    ep.EpisodeID,
						EpisodeTitle: ep.EpisodeTitle,
					}
				}
			}
		}
		return nil
	}

	// Movie or other standalone video
	title := strings.TrimSpace(item.Name)
	if title != "" {
		canonical := title + ".mkv"
		if item.Year > 0 {
			canonical = fmt.Sprintf("%s (%d).mkv", title, item.Year)
		}
		if cand, err := s.matchByFileName(ctx, cfg, canonical, durationSecs); err == nil && cand != nil {
			return cand
		}
	}
	if fileName != "" {
		if cand, err := s.matchByFileName(ctx, cfg, fileName, durationSecs); err == nil && cand != nil {
			return cand
		}
	}
	queries := []string{title}
	if orig := strings.TrimSpace(item.OriginalName); orig != "" && !strings.EqualFold(orig, title) {
		queries = append(queries, orig)
	}
	for _, q := range queries {
		if q == "" {
			continue
		}
		animes, err := s.searchEpisodesWithConfig(ctx, cfg, q, "movie", "")
		if err != nil || len(animes) == 0 {
			animes, err = s.searchEpisodesWithConfig(ctx, cfg, q, "", "")
		}
		if err != nil || len(animes) == 0 {
			continue
		}
		for _, a := range animes {
			if len(a.Episodes) > 0 && a.Episodes[0].EpisodeID > 0 {
				return &matchCandidate{
					AnimeID:      a.AnimeID,
					AnimeTitle:   a.AnimeTitle,
					EpisodeID:    a.Episodes[0].EpisodeID,
					EpisodeTitle: a.Episodes[0].EpisodeTitle,
				}
			}
		}
	}
	return nil
}

// SaveBinding persists a manual item-level or season-level danmaku binding.
func (s *Service) SaveBinding(item *model.Item, in BindingInput, userID string) (*model.DanmakuBinding, error) {
	if s.db == nil || item == nil {
		return nil, errors.New("invalid item or database")
	}
	scope := strings.ToLower(strings.TrimSpace(in.Scope))
	if scope != "season" {
		scope = "item"
	}
	if scope == "season" && (item.Type != "Episode" || item.SeriesID == "") {
		scope = "item"
	}
	if scope == "item" && in.EpisodeID <= 0 {
		return nil, errors.New("episode_id is required for item binding")
	}
	if scope == "season" && in.AnimeID <= 0 {
		return nil, errors.New("anime_id is required for season binding")
	}

	var existing model.DanmakuBinding
	var err error
	if scope == "season" {
		err = s.db.Gorm.Where("scope = ? AND series_id = ? AND season_num = ?", "season", item.SeriesID, item.SeasonNum).First(&existing).Error
		// Remove any stale per-item override for this episode so the new season binding takes effect cleanly.
		_ = s.db.Gorm.Where("scope = ? AND item_id = ?", "item", item.ID).Delete(&model.DanmakuBinding{}).Error
	} else {
		err = s.db.Gorm.Where("scope = ? AND item_id = ?", "item", item.ID).First(&existing).Error
	}

	if errors.Is(err, gorm.ErrRecordNotFound) {
		existing = model.DanmakuBinding{
			ID: uuid.NewString(),
		}
	} else if err != nil {
		return nil, err
	}

	existing.Scope = scope
	if scope == "season" {
		existing.ItemID = ""
		existing.SeriesID = item.SeriesID
		existing.SeasonNum = item.SeasonNum
	} else {
		existing.ItemID = item.ID
		existing.SeriesID = item.SeriesID
		existing.SeasonNum = item.SeasonNum
	}
	existing.AnimeID = in.AnimeID
	existing.AnimeTitle = strings.TrimSpace(in.AnimeTitle)
	existing.EpisodeID = in.EpisodeID
	existing.EpisodeTitle = strings.TrimSpace(in.EpisodeTitle)
	existing.UpdatedBy = userID

	if err := s.db.Gorm.Save(&existing).Error; err != nil {
		return nil, err
	}
	return &existing, nil
}

// DeleteBinding removes item binding (and optionally season binding if clearSeason is true).
func (s *Service) DeleteBinding(item *model.Item, clearSeason bool) error {
	if s.db == nil || item == nil {
		return nil
	}
	if err := s.db.Gorm.Where("scope = ? AND item_id = ?", "item", item.ID).Delete(&model.DanmakuBinding{}).Error; err != nil {
		return err
	}
	if clearSeason && item.Type == "Episode" && item.SeriesID != "" {
		if err := s.db.Gorm.Where("scope = ? AND series_id = ? AND season_num = ?", "season", item.SeriesID, item.SeasonNum).Delete(&model.DanmakuBinding{}).Error; err != nil {
			return err
		}
	}
	return nil
}
