package scraper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

const (
	defaultTMDBAPIBase   = "https://api.themoviedb.org/3"
	defaultTMDBImageBase = "https://image.tmdb.org/t/p"
	defaultTMDBLanguage  = "zh-CN"
	cacheTTLSearch       = 7 * 24 * time.Hour
	cacheTTLDetail       = 30 * 24 * time.Hour
)

// TMDBConfig holds runtime TMDB provider settings (loaded from encrypted DB settings).
type TMDBConfig struct {
	APIKey        string  `json:"api_key,omitempty"`
	ReadToken     string  `json:"read_token,omitempty"`
	APIBaseURL    string  `json:"api_base_url"`
	ImageBaseURL  string  `json:"image_base_url"`
	ProxyURL      string  `json:"proxy_url"`
	Language      string  `json:"language"`
	AutoThreshold float64 `json:"auto_threshold"` // default 75
	WriteNFO      bool    `json:"write_nfo"`
}

// TMDBSearchItem represents a movie or TV candidate returned by TMDB search endpoints.
type TMDBSearchItem struct {
	ID            int     `json:"id"`
	Title         string  `json:"title"`          // movie
	OriginalTitle string  `json:"original_title"` // movie
	Name          string  `json:"name"`           // tv
	OriginalName  string  `json:"original_name"`  // tv
	Overview      string  `json:"overview"`
	PosterPath    string  `json:"poster_path"`
	BackdropPath  string  `json:"backdrop_path"`
	ReleaseDate   string  `json:"release_date"`   // movie
	FirstAirDate  string  `json:"first_air_date"` // tv
	VoteAverage   float64 `json:"vote_average"`
	Popularity    float64 `json:"popularity"`
}

func (it TMDBSearchItem) EffectiveTitle() string {
	if it.Title != "" {
		return it.Title
	}
	return it.Name
}

func (it TMDBSearchItem) EffectiveOriginalTitle() string {
	if it.OriginalTitle != "" {
		return it.OriginalTitle
	}
	return it.OriginalName
}

func (it TMDBSearchItem) EffectiveDate() string {
	if it.ReleaseDate != "" {
		return it.ReleaseDate
	}
	return it.FirstAirDate
}

func (it TMDBSearchItem) EffectiveYear() int {
	d := it.EffectiveDate()
	if len(d) >= 4 {
		y, _ := strconv.Atoi(d[:4])
		return y
	}
	return 0
}

type TMDBSeasonSummary struct {
	SeasonNumber int    `json:"season_number"`
	EpisodeCount int    `json:"episode_count"`
	Name         string `json:"name"`
	Overview     string `json:"overview"`
	PosterPath   string `json:"poster_path"`
	AirDate      string `json:"air_date"`
}

type TMDBEpisode struct {
	ID            int     `json:"id"`
	Name          string  `json:"name"`
	Overview      string  `json:"overview"`
	AirDate       string  `json:"air_date"`
	EpisodeNumber int     `json:"episode_number"`
	SeasonNumber  int     `json:"season_number"`
	Order         int     `json:"order"`
	StillPath     string  `json:"still_path"`
	VoteAverage   float64 `json:"vote_average"`
	Runtime       int     `json:"runtime"`
}

type TMDBSeasonDetail struct {
	ID           int           `json:"id"`
	Name         string        `json:"name"`
	Overview     string        `json:"overview"`
	PosterPath   string        `json:"poster_path"`
	SeasonNumber int           `json:"season_number"`
	AirDate      string        `json:"air_date"`
	Episodes     []TMDBEpisode `json:"episodes"`
}

type TMDBImageItem struct {
	FilePath    string  `json:"file_path"`
	ISO6391     string  `json:"iso_639_1"`
	VoteAverage float64 `json:"vote_average"`
	VoteCount   int     `json:"vote_count"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
}

type TMDBImagesResponse struct {
	Posters   []TMDBImageItem `json:"posters"`
	Backdrops []TMDBImageItem `json:"backdrops"`
}

type TMDBDetail struct {
	ID                  int                   `json:"id"`
	IMDBID              string                `json:"imdb_id"`
	OriginalLanguage    string                `json:"original_language"`
	Status              string                `json:"status"`
	NumberOfSeasons     int                   `json:"number_of_seasons"`
	BelongsToCollection *TMDBCollectionDetail `json:"belongs_to_collection"`
	Seasons             []TMDBSeasonSummary   `json:"seasons"`
	Title               string                `json:"title"`
	OriginalTitle       string                `json:"original_title"`
	Name                string                `json:"name"`
	OriginalName        string                `json:"original_name"`
	Overview            string                `json:"overview"`
	Tagline             string                `json:"tagline"`
	ReleaseDate         string                `json:"release_date"`
	FirstAirDate        string                `json:"first_air_date"`
	VoteAverage         float64               `json:"vote_average"`
	Runtime             int                   `json:"runtime"`
	PosterPath          string                `json:"poster_path"`
	BackdropPath        string                `json:"backdrop_path"`
	Genres              []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"genres"`
	ProductionCompanies []struct {
		Name string `json:"name"`
	} `json:"production_companies"`
	Credits struct {
		Cast []struct {
			ID          int    `json:"id"`
			Name        string `json:"name"`
			Character   string `json:"character"`
			ProfilePath string `json:"profile_path"`
		} `json:"cast"`
		Crew []struct {
			ID          int    `json:"id"`
			Name        string `json:"name"`
			Job         string `json:"job"`
			ProfilePath string `json:"profile_path"`
		} `json:"crew"`
	} `json:"credits"`
	ExternalIDs struct {
		IMDBID string `json:"imdb_id"`
		TVDBID int    `json:"tvdb_id"`
	} `json:"external_ids"`
}

func (d *TMDBDetail) EffectiveTitle() string {
	if d.Title != "" {
		return d.Title
	}
	return d.Name
}

func (d *TMDBDetail) EffectiveOriginalTitle() string {
	if d.OriginalTitle != "" {
		return d.OriginalTitle
	}
	return d.OriginalName
}

func (d *TMDBDetail) EffectiveDate() string {
	if d.ReleaseDate != "" {
		return d.ReleaseDate
	}
	return d.FirstAirDate
}

func (d *TMDBDetail) EffectiveIMDB() string {
	if d.IMDBID != "" {
		return d.IMDBID
	}
	return d.ExternalIDs.IMDBID
}

// TMDBClient queries TMDB with transparent DB provider_cache persistence.
type TMDBClient struct {
	db  *database.DB
	cfg TMDBConfig
	hc  *http.Client
}

func NewTMDBClient(db *database.DB, cfg TMDBConfig) *TMDBClient {
	return NewTMDBClientWithTransport(db, cfg, nil)
}

func NewTMDBClientWithTransport(db *database.DB, cfg TMDBConfig, fallbackRT http.RoundTripper) *TMDBClient {
	if strings.TrimSpace(cfg.APIBaseURL) == "" {
		cfg.APIBaseURL = defaultTMDBAPIBase
	}
	cfg.APIBaseURL = strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if strings.TrimSpace(cfg.ImageBaseURL) == "" {
		cfg.ImageBaseURL = defaultTMDBImageBase
	}
	cfg.ImageBaseURL = strings.TrimRight(strings.TrimSpace(cfg.ImageBaseURL), "/")
	if strings.TrimSpace(cfg.Language) == "" {
		cfg.Language = defaultTMDBLanguage
	}

	var rt http.RoundTripper
	if strings.TrimSpace(cfg.ProxyURL) != "" {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if pu, err := url.Parse(strings.TrimSpace(cfg.ProxyURL)); err == nil {
			transport.Proxy = http.ProxyURL(pu)
		}
		rt = transport
	} else if fallbackRT != nil {
		rt = fallbackRT
	} else {
		rt = http.DefaultTransport.(*http.Transport).Clone()
	}
	return &TMDBClient{
		db:  db,
		cfg: cfg,
		hc: &http.Client{
			Timeout:   15 * time.Second,
			Transport: rt,
		},
	}
}

func (c *TMDBClient) HasCredentials() bool {
	return strings.TrimSpace(c.cfg.APIKey) != "" || strings.TrimSpace(c.cfg.ReadToken) != ""
}

func (c *TMDBClient) HTTPClient() *http.Client {
	return c.hc
}

// RewriteImageURL rewrites default image.tmdb.org URLs to the configured custom image mirror if set.
func (c *TMDBClient) RewriteImageURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if c.cfg.ImageBaseURL != "" && c.cfg.ImageBaseURL != defaultTMDBImageBase {
		if strings.HasPrefix(raw, defaultTMDBImageBase) {
			return c.cfg.ImageBaseURL + strings.TrimPrefix(raw, defaultTMDBImageBase)
		}
	}
	return raw
}

// GetPersonProfileByID fetches a person's TMDB profile image URL directly by TMDB person ID
// (cached in provider_cache, avoiding name-search ambiguity).
func (c *TMDBClient) GetPersonProfileByID(ctx context.Context, tmdbID string) (string, error) {
	tmdbID = strings.TrimSpace(tmdbID)
	if !c.HasCredentials() || tmdbID == "" {
		return "", nil
	}
	params := url.Values{}
	params.Set("language", c.cfg.Language)
	cacheKey := fmt.Sprintf("person:profile:%s", tmdbID)
	var resp struct {
		ID          int    `json:"id"`
		ProfilePath string `json:"profile_path"`
	}
	if err := c.getJSON(ctx, cacheKey, cacheTTLDetail, "/person/"+url.PathEscape(tmdbID), params, &resp); err != nil {
		return "", err
	}
	if resp.ProfilePath != "" {
		return c.ImageURL("w185", resp.ProfilePath), nil
	}
	return "", nil
}

// SearchPersonProfile looks up a person's TMDB profile image URL (cached in provider_cache).
func (c *TMDBClient) SearchPersonProfile(ctx context.Context, name string) (string, string, error) {
	if !c.HasCredentials() || strings.TrimSpace(name) == "" {
		return "", "", nil
	}
	params := url.Values{}
	params.Set("query", strings.TrimSpace(name))
	params.Set("language", c.cfg.Language)
	params.Set("include_adult", "false")
	cacheKey := fmt.Sprintf("search:person:%s:%s", strings.ToLower(strings.TrimSpace(name)), c.cfg.Language)
	var resp struct {
		Results []struct {
			ID          int    `json:"id"`
			Name        string `json:"name"`
			ProfilePath string `json:"profile_path"`
		} `json:"results"`
	}
	if err := c.getJSON(ctx, cacheKey, cacheTTLDetail, "/search/person", params, &resp); err != nil {
		return "", "", err
	}
	for _, r := range resp.Results {
		if r.ProfilePath != "" {
			return strconv.Itoa(r.ID), c.ImageURL("w185", r.ProfilePath), nil
		}
	}
	return "", "", nil
}

func (c *TMDBClient) ImageURL(size, path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return c.cfg.ImageBaseURL + "/" + size + path
}

func (c *TMDBClient) TestConnection(ctx context.Context) error {
	if !c.HasCredentials() {
		return errors.New("未配置 TMDB API Key 或 Read Access Token")
	}
	var out map[string]any
	return c.getJSON(ctx, "", 0, "/configuration", nil, &out)
}

func (c *TMDBClient) SearchMovie(ctx context.Context, query string, year int) ([]TMDBSearchItem, error) {
	params := url.Values{}
	params.Set("query", query)
	params.Set("language", c.cfg.Language)
	params.Set("include_adult", "false")
	if year > 0 {
		params.Set("year", strconv.Itoa(year))
	}
	cacheKey := fmt.Sprintf("search:movie:%s:%d:%s", strings.ToLower(strings.TrimSpace(query)), year, c.cfg.Language)
	var resp struct {
		Results []TMDBSearchItem `json:"results"`
	}
	if err := c.getJSON(ctx, cacheKey, cacheTTLSearch, "/search/movie", params, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

func (c *TMDBClient) SearchTV(ctx context.Context, query string, year int) ([]TMDBSearchItem, error) {
	params := url.Values{}
	params.Set("query", query)
	params.Set("language", c.cfg.Language)
	params.Set("include_adult", "false")
	if year > 0 {
		params.Set("first_air_date_year", strconv.Itoa(year))
	}
	cacheKey := fmt.Sprintf("search:tv:%s:%d:%s", strings.ToLower(strings.TrimSpace(query)), year, c.cfg.Language)
	var resp struct {
		Results []TMDBSearchItem `json:"results"`
	}
	if err := c.getJSON(ctx, cacheKey, cacheTTLSearch, "/search/tv", params, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

func (c *TMDBClient) MovieDetail(ctx context.Context, tmdbID int) (*TMDBDetail, error) {
	return c.MovieDetailWithLang(ctx, tmdbID, c.cfg.Language)
}

func (c *TMDBClient) MovieDetailWithLang(ctx context.Context, tmdbID int, lang string) (*TMDBDetail, error) {
	if strings.TrimSpace(lang) == "" {
		lang = c.cfg.Language
	}
	params := url.Values{}
	params.Set("language", lang)
	params.Set("append_to_response", "credits,external_ids")
	cacheKey := fmt.Sprintf("detail:movie:%d:%s", tmdbID, lang)
	var detail TMDBDetail
	if err := c.getJSON(ctx, cacheKey, cacheTTLDetail, fmt.Sprintf("/movie/%d", tmdbID), params, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

func (c *TMDBClient) TVDetail(ctx context.Context, tmdbID int) (*TMDBDetail, error) {
	return c.TVDetailWithLang(ctx, tmdbID, c.cfg.Language)
}

func (c *TMDBClient) TVDetailWithLang(ctx context.Context, tmdbID int, lang string) (*TMDBDetail, error) {
	if strings.TrimSpace(lang) == "" {
		lang = c.cfg.Language
	}
	params := url.Values{}
	params.Set("language", lang)
	params.Set("append_to_response", "credits,external_ids")
	cacheKey := fmt.Sprintf("detail:tv:%d:%s", tmdbID, lang)
	var detail TMDBDetail
	if err := c.getJSON(ctx, cacheKey, cacheTTLDetail, fmt.Sprintf("/tv/%d", tmdbID), params, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

func (c *TMDBClient) TVSeasonDetailWithLang(ctx context.Context, tmdbID, seasonNum int, lang string) (*TMDBSeasonDetail, error) {
	if strings.TrimSpace(lang) == "" {
		lang = c.cfg.Language
	}
	params := url.Values{}
	params.Set("language", lang)
	cacheKey := fmt.Sprintf("detail:tv:%d:s:%d:%s", tmdbID, seasonNum, lang)
	var detail TMDBSeasonDetail
	if err := c.getJSON(ctx, cacheKey, cacheTTLDetail, fmt.Sprintf("/tv/%d/season/%d", tmdbID, seasonNum), params, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

func (c *TMDBClient) GetImages(ctx context.Context, mediaType string, tmdbID int) (*TMDBImagesResponse, error) {
	endpoint := fmt.Sprintf("/movie/%d/images", tmdbID)
	if mediaType == "tv" {
		endpoint = fmt.Sprintf("/tv/%d/images", tmdbID)
	}
	cacheKey := fmt.Sprintf("images:%s:%d", mediaType, tmdbID)
	var resp TMDBImagesResponse
	if err := c.getJSON(ctx, cacheKey, cacheTTLDetail, endpoint, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// FetchDetailEnhanced fetches Movie or TV metadata applying Chinese fallback languages,
// optional non-fallback overview blocking, and original-language poster prioritization.
func (c *TMDBClient) FetchDetailEnhanced(ctx context.Context, mediaType string, tmdbID int, enh EnhanceConfig) (*TMDBDetail, error) {
	fetch := func(lang string) (*TMDBDetail, error) {
		if mediaType == "tv" {
			return c.TVDetailWithLang(ctx, tmdbID, lang)
		}
		return c.MovieDetailWithLang(ctx, tmdbID, lang)
	}

	detail, err := fetch(c.cfg.Language)
	if err != nil {
		return nil, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}

	wantZH := wantsChineseLanguage(c.cfg.Language)
	needTitle := func(d *TMDBDetail) bool {
		t := strings.TrimSpace(d.EffectiveTitle())
		if t == "" {
			return true
		}
		return wantZH && !ContainsChinese(t)
	}
	needOverview := func(d *TMDBDetail) bool {
		ov := strings.TrimSpace(d.Overview)
		if ov == "" {
			return true
		}
		return wantZH && !ContainsChinese(ov)
	}

	if enh.EnableAlternativeTitleFallback && (needTitle(detail) || needOverview(detail)) {
		for _, fbLang := range enh.FallbackLanguages {
			if strings.EqualFold(fbLang, c.cfg.Language) {
				continue
			}
			fb, fbErr := fetch(fbLang)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if fbErr != nil || fb == nil {
				continue
			}
			if needTitle(detail) && strings.TrimSpace(fb.EffectiveTitle()) != "" && (!wantZH || ContainsChinese(fb.EffectiveTitle())) {
				if mediaType == "tv" {
					detail.Name = fb.EffectiveTitle()
				} else {
					detail.Title = fb.EffectiveTitle()
				}
			}
			if needOverview(detail) && strings.TrimSpace(fb.Overview) != "" && (!wantZH || ContainsChinese(fb.Overview)) {
				detail.Overview = fb.Overview
			}
			if strings.TrimSpace(detail.Tagline) == "" && strings.TrimSpace(fb.Tagline) != "" {
				detail.Tagline = fb.Tagline
			}
			if !needTitle(detail) && !needOverview(detail) {
				break
			}
		}
	}

	// Block non-fallback (e.g. English) overview when explicitly enabled.
	if enh.BlockNonFallbackLanguage && wantZH && strings.TrimSpace(detail.Overview) != "" && !ContainsChinese(detail.Overview) {
		detail.Overview = ""
	}

	// Prioritize original-language poster when enabled.
	if enh.EnableOriginalPoster && strings.TrimSpace(detail.OriginalLanguage) != "" {
		imgs, imgErr := c.GetImages(ctx, mediaType, tmdbID)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if imgErr == nil && imgs != nil {
			if bestPoster := pickOriginalLanguageImage(imgs.Posters, detail.OriginalLanguage); bestPoster != "" {
				detail.PosterPath = bestPoster
			}
		}
	}

	return detail, nil
}

// FetchSeasonDetailEnhanced fetches a TMDB TV season applying Chinese fallback languages
// to placeholder episode names ("第 1 集" / "Episode 1") and missing overviews.
func (c *TMDBClient) FetchSeasonDetailEnhanced(ctx context.Context, tmdbID, seasonNum int, enh EnhanceConfig) (*TMDBSeasonDetail, error) {
	season, err := c.TVSeasonDetailWithLang(ctx, tmdbID, seasonNum, c.cfg.Language)
	if err != nil {
		return nil, err
	}
	wantZH := wantsChineseLanguage(c.cfg.Language)

	needsFallback := func() bool {
		if wantZH && strings.TrimSpace(season.Overview) != "" && !ContainsChinese(season.Overview) {
			return true
		}
		if strings.TrimSpace(season.Overview) == "" {
			return true
		}
		for _, ep := range season.Episodes {
			if IsPlaceholderEpisodeName(ep.Name) || (wantZH && !ContainsChinese(ep.Name)) {
				return true
			}
			if strings.TrimSpace(ep.Overview) == "" || (wantZH && !ContainsChinese(ep.Overview)) {
				return true
			}
		}
		return false
	}

	if enh.EnableAlternativeTitleFallback && needsFallback() {
		for _, fbLang := range enh.FallbackLanguages {
			if strings.EqualFold(fbLang, c.cfg.Language) {
				continue
			}
			fb, fbErr := c.TVSeasonDetailWithLang(ctx, tmdbID, seasonNum, fbLang)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if fbErr != nil || fb == nil {
				continue
			}
			if (strings.TrimSpace(season.Overview) == "" || (wantZH && !ContainsChinese(season.Overview))) &&
				strings.TrimSpace(fb.Overview) != "" && (!wantZH || ContainsChinese(fb.Overview)) {
				season.Overview = fb.Overview
			}
			fbByEp := make(map[int]TMDBEpisode, len(fb.Episodes))
			for _, ep := range fb.Episodes {
				fbByEp[ep.EpisodeNumber] = ep
			}
			for i := range season.Episodes {
				cur := &season.Episodes[i]
				alt, ok := fbByEp[cur.EpisodeNumber]
				if !ok {
					continue
				}
				if (IsPlaceholderEpisodeName(cur.Name) || (wantZH && !ContainsChinese(cur.Name))) &&
					!IsPlaceholderEpisodeName(alt.Name) && (!wantZH || ContainsChinese(alt.Name)) {
					cur.Name = alt.Name
				}
				if (strings.TrimSpace(cur.Overview) == "" || (wantZH && !ContainsChinese(cur.Overview))) &&
					strings.TrimSpace(alt.Overview) != "" && (!wantZH || ContainsChinese(alt.Overview)) {
					cur.Overview = alt.Overview
				}
			}
		}
	}

	if enh.BlockNonFallbackLanguage && wantZH {
		if strings.TrimSpace(season.Overview) != "" && !ContainsChinese(season.Overview) {
			season.Overview = ""
		}
		for i := range season.Episodes {
			if strings.TrimSpace(season.Episodes[i].Overview) != "" && !ContainsChinese(season.Episodes[i].Overview) {
				season.Episodes[i].Overview = ""
			}
		}
	}
	return season, nil
}

func pickOriginalLanguageImage(images []TMDBImageItem, origLang string) string {
	origLang = strings.ToLower(strings.TrimSpace(origLang))
	if origLang == "" || len(images) == 0 {
		return ""
	}
	var best *TMDBImageItem
	for i := range images {
		im := &images[i]
		if !strings.EqualFold(strings.TrimSpace(im.ISO6391), origLang) || strings.TrimSpace(im.FilePath) == "" {
			continue
		}
		if best == nil || im.VoteCount > best.VoteCount || (im.VoteCount == best.VoteCount && im.VoteAverage > best.VoteAverage) {
			best = im
		}
	}
	if best != nil {
		return best.FilePath
	}
	return ""
}

func (c *TMDBClient) getJSON(ctx context.Context, cacheKey string, ttl time.Duration, endpoint string, params url.Values, dst any) error {
	// 1. Check DB provider_cache first (zero API call on re-scrape!).
	if cacheKey != "" && c.db != nil {
		var cached model.ProviderCache
		if err := c.db.Gorm.WithContext(ctx).Where("provider = ? AND cache_key = ? AND expires_at > ?", "tmdb", cacheKey, time.Now().UTC()).First(&cached).Error; err == nil {
			if json.Unmarshal([]byte(cached.PayloadJSON), dst) == nil {
				return nil
			}
		}
	}

	if !c.HasCredentials() {
		return errors.New("TMDB credentials not configured")
	}

	q := url.Values{}
	for k, vals := range params {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	if strings.TrimSpace(c.cfg.ReadToken) == "" && strings.TrimSpace(c.cfg.APIKey) != "" {
		q.Set("api_key", strings.TrimSpace(c.cfg.APIKey))
	}

	fullURL := c.cfg.APIBaseURL + endpoint
	if enc := q.Encode(); enc != "" {
		fullURL += "?" + enc
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if tok := strings.TrimSpace(c.cfg.ReadToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("TMDB HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return err
	}

	// 2. Persist raw JSON into provider_cache.
	if cacheKey != "" && ttl > 0 && c.db != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		now := time.Now().UTC()
		_ = c.db.Gorm.WithContext(ctx).Save(&model.ProviderCache{
			Provider:    "tmdb",
			CacheKey:    cacheKey,
			PayloadJSON: string(body),
			ExpiresAt:   now.Add(ttl),
			UpdatedAt:   now,
		}).Error
	}
	return nil
}
