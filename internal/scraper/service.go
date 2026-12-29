package scraper

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/netproxy"
	"emby-lite/internal/scanner"

	"gorm.io/gorm"
)

const (
	settingTMDBAPIKey    = "tmdb_api_key"
	settingTMDBReadToken = "tmdb_read_token"
	settingTMDBAPIBase   = "tmdb_api_base"
	settingTMDBImageBase = "tmdb_image_base"
	settingTMDBProxyURL  = "tmdb_proxy_url"
	settingTMDBLanguage  = "tmdb_language"
	settingTMDBThreshold = "tmdb_auto_threshold"
	settingTMDBWriteNFO  = "tmdb_write_nfo"
)

// ProgressFunc reports scraping progress into the task queue / SSE bus.
type ProgressFunc func(progress, total int, message string)

// MetadataUpdatePayload describes manual metadata edits and field locks.
type MetadataUpdatePayload struct {
	Name              *string           `json:"name"`
	OriginalName      *string           `json:"original_name"`
	SortName          *string           `json:"sort_name"`
	Overview          *string           `json:"overview"`
	Tagline           *string           `json:"tagline"`
	Year              *int              `json:"year"`
	PremiereDate      *string           `json:"premiere_date"`
	CommunityRating   *float64          `json:"community_rating"`
	OfficialRating    *string           `json:"official_rating"`
	Genres            []string          `json:"genres"`
	UpdateGenres      bool              `json:"update_genres"`
	Tags              []string          `json:"tags"`
	UpdateTags        bool              `json:"update_tags"`
	ProviderIDs       map[string]string `json:"provider_ids"`
	UpdateProviderIDs bool              `json:"update_provider_ids"`
	LockedFields      []string          `json:"locked_fields"`
	WriteNFO          bool              `json:"write_nfo"`
}

type Service struct {
	db                 *database.DB
	netProxy           *netproxy.Manager
	dataDir            string
	doubanBaseOverride string
	onFSChangeBegin    func(path string)
	onFSChangeEnd      func(path string, refreshPath bool)
	metadataProviders  *MetadataProviderRegistry
	imageProviders     *ImageProviderRegistry

	enhanceGateMu sync.RWMutex
	enhanceGate   func() bool

	// testHookAfterEpisodeWrite lets cancellation tests park after one episode
	// has been written and before the next episode in a series is processed.
	testHookAfterEpisodeWrite func(epID string)
}

func NewService(db *database.DB) *Service {
	return &Service{
		db:                db,
		metadataProviders: NewMetadataProviderRegistry(),
		imageProviders:    NewImageProviderRegistry(),
	}
}

// SetDataDir sets the writable data directory used for episodegroup.json fallbacks.
func (s *Service) SetDataDir(dir string) {
	s.dataDir = strings.TrimSpace(dir)
}

// SetDoubanBaseForTesting overrides Douban API base URLs in unit tests.
func (s *Service) SetDoubanBaseForTesting(baseURL string) {
	s.doubanBaseOverride = strings.TrimRight(strings.TrimSpace(baseURL), "/")
}

// SetNetProxy attaches the global domain-routed outbound proxy manager (used when TMDB ProxyURL is empty).
func (s *Service) SetNetProxy(mgr *netproxy.Manager) {
	s.netProxy = mgr
}

// SetFileChangeHooks attaches Jellyfin-style LibraryMonitor suppression hooks around local NFO writes.
func (s *Service) SetFileChangeHooks(begin func(path string), complete func(path string, refreshPath bool)) {
	s.onFSChangeBegin = begin
	s.onFSChangeEnd = complete
}

func (s *Service) secret() string {
	return s.db.GetSetting("image_secret", "default-secret")
}

// GetConfig loads decrypted TMDB settings for internal requests.
func (s *Service) GetConfig() TMDBConfig {
	apiKey, _ := decryptSecret(s.secret(), s.db.GetSetting(settingTMDBAPIKey, ""))
	readTok, _ := decryptSecret(s.secret(), s.db.GetSetting(settingTMDBReadToken, ""))
	proxyURL, _ := decryptSecret(s.secret(), s.db.GetSetting(settingTMDBProxyURL, ""))
	thresh, _ := strconv.ParseFloat(s.db.GetSetting(settingTMDBThreshold, "75"), 64)
	if thresh <= 0 || thresh > 100 {
		thresh = 75
	}
	return TMDBConfig{
		APIKey:        apiKey,
		ReadToken:     readTok,
		APIBaseURL:    s.db.GetSetting(settingTMDBAPIBase, defaultTMDBAPIBase),
		ImageBaseURL:  s.db.GetSetting(settingTMDBImageBase, defaultTMDBImageBase),
		ProxyURL:      proxyURL,
		Language:      s.db.GetSetting(settingTMDBLanguage, defaultTMDBLanguage),
		AutoThreshold: thresh,
		WriteNFO:      s.db.GetSetting(settingTMDBWriteNFO, "false") == "true",
	}
}

// GetPublicConfig returns config safe for Admin UI (credentials are write-only, never echoed back).
func (s *Service) GetPublicConfig() map[string]any {
	cfg := s.GetConfig()
	return map[string]any{
		"has_api_key":    cfg.APIKey != "",
		"has_read_token": cfg.ReadToken != "",
		"has_proxy":      cfg.ProxyURL != "",
		"api_base_url":   cfg.APIBaseURL,
		"image_base_url": cfg.ImageBaseURL,
		"language":       cfg.Language,
		"auto_threshold": cfg.AutoThreshold,
		"write_nfo":      cfg.WriteNFO,
	}
}

// SaveConfig encrypts secrets and updates TMDB settings immediately without restart.
func (s *Service) SaveConfig(in TMDBConfig) error {
	if strings.TrimSpace(in.APIKey) != "" {
		enc, err := encryptSecret(s.secret(), strings.TrimSpace(in.APIKey))
		if err != nil {
			return err
		}
		if err := s.db.SetSetting(settingTMDBAPIKey, enc, true); err != nil {
			return err
		}
	}
	if strings.TrimSpace(in.ReadToken) != "" {
		enc, err := encryptSecret(s.secret(), strings.TrimSpace(in.ReadToken))
		if err != nil {
			return err
		}
		if err := s.db.SetSetting(settingTMDBReadToken, enc, true); err != nil {
			return err
		}
	}
	if in.ProxyURL != "" {
		val := strings.TrimSpace(in.ProxyURL)
		if val == "__clear__" {
			_ = s.db.SetSetting(settingTMDBProxyURL, "", true)
		} else {
			enc, err := encryptSecret(s.secret(), val)
			if err != nil {
				return err
			}
			_ = s.db.SetSetting(settingTMDBProxyURL, enc, true)
		}
	}
	if strings.TrimSpace(in.APIBaseURL) != "" {
		_ = s.db.SetSetting(settingTMDBAPIBase, strings.TrimSpace(in.APIBaseURL), false)
	}
	if strings.TrimSpace(in.ImageBaseURL) != "" {
		_ = s.db.SetSetting(settingTMDBImageBase, strings.TrimSpace(in.ImageBaseURL), false)
	}
	if strings.TrimSpace(in.Language) != "" {
		_ = s.db.SetSetting(settingTMDBLanguage, strings.TrimSpace(in.Language), false)
	}
	if in.AutoThreshold > 0 && in.AutoThreshold <= 100 {
		_ = s.db.SetSetting(settingTMDBThreshold, fmt.Sprintf("%.0f", in.AutoThreshold), false)
	}
	_ = s.db.SetSetting(settingTMDBWriteNFO, strconv.FormatBool(in.WriteNFO), false)
	return nil
}

func (s *Service) Client() *TMDBClient {
	var rt http.RoundTripper
	if s.netProxy != nil {
		rt = s.netProxy.RoundTripper()
	}
	return NewTMDBClientWithTransport(s.db, s.GetConfig(), rt)
}

// HasCredentials reports whether a TMDB API Key or Read Access Token is configured.
func (s *Service) HasCredentials() bool {
	if s == nil {
		return false
	}
	cfg := s.GetConfig()
	return strings.TrimSpace(cfg.APIKey) != "" || strings.TrimSpace(cfg.ReadToken) != ""
}

// ResolveRemoteImage rewrites TMDB image URLs to custom mirror and returns an HTTP client honoring configured proxy.
func (s *Service) ResolveRemoteImage(rawURL string) (string, *http.Client) {
	c := s.Client()
	return c.RewriteImageURL(rawURL), c.HTTPClient()
}

// LookupPersonPortrait fetches a missing actor/director portrait from TMDB (cached in provider_cache).
// Prefers exact lookup by tmdbID when available, falling back to name search.
func (s *Service) LookupPersonPortrait(ctx context.Context, name, tmdbID string) (resolvedTMDBID string, imageURL string) {
	c := s.Client()
	if !c.HasCredentials() {
		return "", ""
	}
	if tid := strings.TrimSpace(tmdbID); tid != "" {
		if u, err := c.GetPersonProfileByID(ctx, tid); err == nil && u != "" {
			return tid, u
		}
	}
	id, u, err := c.SearchPersonProfile(ctx, name)
	if err != nil {
		return "", ""
	}
	return id, u
}

func (s *Service) TestConnection(ctx context.Context) error {
	return s.Client().TestConnection(ctx)
}

// ScrapeStats summarizes a scraping run.
type ScrapeStats struct {
	Total   int `json:"total"`
	Matched int `json:"matched"`
	Queued  int `json:"queued"`
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
}

// ScrapeLibrary scrapes Movies & Series in a library via TMDB (respecting local priority & field locks).
func (s *Service) ScrapeLibrary(ctx context.Context, libraryID string, force bool, report ProgressFunc) (*ScrapeStats, error) {
	startedAt := time.Now()
	libPrefix := ""
	var lib model.Library
	libFound := false
	if err := s.db.Read().Select("id, name, metadata_options_json").Where("id = ?", libraryID).First(&lib).Error; err == nil {
		libFound = true
		if strings.TrimSpace(lib.Name) != "" {
			libPrefix = fmt.Sprintf("【%s】", strings.TrimSpace(lib.Name))
		}
		opts := lib.EffectiveMetadataOptions()
		if !s.libraryHasUsableFetcher(opts) {
			if (opts.HasMetadataFetcher(model.FetcherTMDB) || opts.HasImageFetcher(model.FetcherTMDB)) &&
				!s.HasCredentials() && !s.libraryHasRegisteredFetcher(opts) {
				return nil, errors.New("请先在后台配置 TMDB API Key 或 Read Access Token")
			}
			return nil, errors.New("该媒体库未启用可用的元数据或图片获取源，请先在「编辑媒体库 → 元数据与图片获取源」中开启")
		}
	}
	if !libFound && !s.HasCredentials() && !s.libraryHasRegisteredFetcher(model.DefaultLibraryMetadataOptions()) {
		return nil, errors.New("请先在后台配置 TMDB API Key 或 Read Access Token")
	}

	var items []model.Item
	q := s.db.Gorm.Where("library_id = ? AND soft_deleted_at IS NULL AND type IN ?", libraryID, []string{"Movie", "Series"})
	if err := q.Order("added_at DESC").Find(&items).Error; err != nil {
		return nil, err
	}

	stats := &ScrapeStats{Total: len(items)}
	for i := range items {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		it := &items[i]
		if report != nil {
			report(i, len(items), fmt.Sprintf("%s刮削 (%d/%d): %s", libPrefix, i+1, len(items), it.Name))
		}
		// Skip already-matched items with overview & poster unless force=true.
		if !force && s.hasCompleteMetadata(it) {
			stats.Skipped++
			continue
		}
		outcome, err := s.ScrapeItem(ctx, it.ID, force)
		if err != nil {
			stats.Failed++
			continue
		}
		switch outcome {
		case "matched":
			stats.Matched++
		case "queued":
			stats.Queued++
		default:
			stats.Skipped++
		}
	}
	if stats.Matched > 0 {
		_, _ = scanner.ConsolidateLibraryWithEnhance(s.db, libraryID, s.EnhanceEnabled())
	}
	if report != nil {
		report(len(items), len(items), fmt.Sprintf("%s刮削完成（耗时 %s）：自动匹配 %d，待人工确认 %d，跳过 %d，失败 %d",
			libPrefix, scanner.FormatDuration(time.Since(startedAt)), stats.Matched, stats.Queued, stats.Skipped, stats.Failed))
	}
	s.db.BumpLibraryRevision()
	return stats, nil
}

// ScrapeItem scrapes a single Movie or Series using the library's configured
// metadata/image fetchers (local priority & field locks respected).
func (s *Service) ScrapeItem(ctx context.Context, itemID string, force bool) (string, error) {
	return s.scrapeItem(ctx, itemID, force, "")
}

// ScrapeItemWithSource scrapes a single item forcing a specific metadata source
// (for example "tmdb" or "metatube"). An empty source behaves like ScrapeItem.
func (s *Service) ScrapeItemWithSource(ctx context.Context, itemID string, force bool, source string) (string, error) {
	return s.scrapeItem(ctx, itemID, force, normalizeProviderID(source))
}

// ApplyTMDBMatch fetches full TMDB detail (with Chinese fallback, overview filter, and original poster)
// and merges unlocked fields, Douban Chinese roles (when enabled), and missing images into the item.
func (s *Service) ApplyTMDBMatch(ctx context.Context, item *model.Item, mediaType string, tmdbID int) error {
	return s.applyTMDBMatchWithOptions(ctx, item, mediaType, tmdbID, true, true, nil, []string{model.FetcherTMDB}, true)
}

func (s *Service) applyTMDBMatch(ctx context.Context, item *model.Item, mediaType string, tmdbID int, wantMeta, wantImages bool) error {
	return s.applyTMDBMatchWithOptions(ctx, item, mediaType, tmdbID, wantMeta, wantImages, nil, nil, false)
}

func (s *Service) applyTMDBMatchWithOptions(ctx context.Context, item *model.Item, mediaType string, tmdbID int, wantMeta, wantImages bool, detail *TMDBDetail, imageOrder []string, overwriteCache bool) error {
	cfg := s.GetConfig()
	enh := s.EffectiveEnhanceConfig()
	client := s.Client()
	effectiveType := "movie"
	if mediaType == "tv" || item.Type == "Series" {
		effectiveType = "tv"
	}
	if !wantMeta && !wantImages {
		return errors.New("TMDB 来源未启用")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if detail == nil {
		d, err := client.FetchDetailEnhanced(ctx, effectiveType, tmdbID, enh)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		detail = d
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if wantMeta {
		if err := s.applyTMDBDetail(ctx, item, effectiveType, tmdbID, detail); err != nil {
			return err
		}
		if cfg.WriteNFO {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.WriteItemNFOCtx(ctx, item); err != nil && ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if wantImages {
		opts, _ := s.libraryMetadataOptions(item.LibraryID)
		order := imageOrder
		if order == nil {
			order = orderedFetcherIDs(opts.ImageFetchers, opts.ImageFetcherOrder)
		}
		s.applyImageFetchers(ctx, item, opts, model.FetcherTMDB, &MetadataResult{
			Provider:       model.FetcherTMDB,
			ProviderItemID: strconv.Itoa(tmdbID),
		}, detail, order, overwriteCache)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) applyTMDBDetail(ctx context.Context, item *model.Item, effectiveType string, tmdbID int, detail *TMDBDetail) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if item == nil || detail == nil {
		return errors.New("empty TMDB detail")
	}
	original := *item
	restoreOnError := func(err error) error {
		*item = original
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	client := s.Client()
	locks := s.GetLockedFields(item.ID)
	isLocked := func(field string) bool { return locks[strings.ToLower(field)] }

	if !isLocked("name") && strings.TrimSpace(detail.EffectiveTitle()) != "" {
		item.Name = strings.TrimSpace(detail.EffectiveTitle())
		if !isLocked("sort_name") {
			item.SortName = scanner.BuildSortName(item.Name)
		}
	}
	if !isLocked("original_name") && strings.TrimSpace(detail.EffectiveOriginalTitle()) != "" {
		item.OriginalName = strings.TrimSpace(detail.EffectiveOriginalTitle())
	}
	item.PinyinInitials = scanner.PinyinInitials(item.Name + " " + item.OriginalName)

	if !isLocked("overview") && strings.TrimSpace(detail.Overview) != "" {
		item.Overview = strings.TrimSpace(detail.Overview)
	}
	if !isLocked("tagline") && strings.TrimSpace(detail.Tagline) != "" {
		item.Tagline = strings.TrimSpace(detail.Tagline)
	}
	if d := strings.TrimSpace(detail.EffectiveDate()); d != "" {
		if !isLocked("premiere_date") {
			item.PremiereDate = d
		}
		if !isLocked("year") && len(d) >= 4 {
			if y, err := strconv.Atoi(d[:4]); err == nil && y > 1900 {
				item.Year = y
			}
		}
	}
	if !isLocked("community_rating") && detail.VoteAverage > 0 {
		item.CommunityRating = detail.VoteAverage
	}
	if item.RuntimeTicks == 0 && detail.Runtime > 0 {
		item.RuntimeTicks = int64(detail.Runtime) * 60 * 1e7
	}
	if strings.TrimSpace(detail.Status) != "" {
		item.Status = strings.TrimSpace(detail.Status)
	}

	// Merge ProviderIds without dropping other providers.
	pids := decodeProviderIDsMap(item.ProviderIDsJSON)
	pids["Tmdb"] = strconv.Itoa(detail.ID)
	if effectiveType == "movie" && detail.BelongsToCollection != nil && strings.TrimSpace(detail.BelongsToCollection.Name) != "" && !isLocked("collection") {
		item.CollectionName = strings.TrimSpace(detail.BelongsToCollection.Name)
		item.CollectionTmdbID = strconv.Itoa(detail.BelongsToCollection.ID)
	}
	if imdb := strings.TrimSpace(detail.EffectiveIMDB()); imdb != "" {
		pids["Imdb"] = imdb
	}
	if detail.ExternalIDs.TVDBID > 0 {
		pids["Tvdb"] = strconv.Itoa(detail.ExternalIDs.TVDBID)
	}
	if b, err := json.Marshal(pids); err == nil {
		item.ProviderIDsJSON = string(b)
	}

	// Studios
	var studios []string
	for _, st := range detail.ProductionCompanies {
		if n := strings.TrimSpace(st.Name); n != "" {
			studios = append(studios, n)
		}
	}
	if len(studios) > 0 && !isLocked("studios") {
		if b, err := json.Marshal(studios); err == nil {
			item.StudiosJSON = string(b)
		}
	}

	// Prepare genre and people replacements in memory; all association writes
	// happen in the single transaction below.
	var genreNames []string
	replaceGenres := !isLocked("genres") && len(detail.Genres) > 0
	if replaceGenres {
		seenGenres := make(map[string]struct{}, len(detail.Genres))
		for _, g := range detail.Genres {
			n := strings.TrimSpace(g.Name)
			if n == "" {
				continue
			}
			if _, ok := seenGenres[n]; ok {
				continue
			}
			seenGenres[n] = struct{}{}
			genreNames = append(genreNames, n)
		}
	}

	type tmdbPersonPlan struct {
		Name   string
		TMDBID string
		Thumb  string
		Link   model.ItemPerson
	}
	var peoplePlans []tmdbPersonPlan
	replacePeople := !isLocked("people") && (len(detail.Credits.Cast) > 0 || len(detail.Credits.Crew) > 0)
	if replacePeople {
		idx := 0
		for _, c := range detail.Credits.Cast {
			if idx >= 15 {
				break
			}
			name := strings.TrimSpace(c.Name)
			if name == "" {
				continue
			}
			thumb := ""
			if c.ProfilePath != "" {
				thumb = client.ImageURL("w185", c.ProfilePath)
			}
			peoplePlans = append(peoplePlans, tmdbPersonPlan{
				Name:   name,
				TMDBID: strconv.Itoa(c.ID),
				Thumb:  thumb,
				Link: model.ItemPerson{
					ItemID:   item.ID,
					PersonID: scanner.StableID("person", strings.ToLower(name)),
					RoleType: "Actor",
					RoleName: strings.TrimSpace(c.Character),
					SortIdx:  idx,
				},
			})
			idx++
		}
		for _, cr := range detail.Credits.Crew {
			if cr.Job != "Director" {
				continue
			}
			name := strings.TrimSpace(cr.Name)
			if name == "" {
				continue
			}
			thumb := ""
			if cr.ProfilePath != "" {
				thumb = client.ImageURL("w185", cr.ProfilePath)
			}
			peoplePlans = append(peoplePlans, tmdbPersonPlan{
				Name:   name,
				TMDBID: strconv.Itoa(cr.ID),
				Thumb:  thumb,
				Link: model.ItemPerson{
					ItemID:   item.ID,
					PersonID: scanner.StableID("person", strings.ToLower(name)),
					RoleType: "Director",
					SortIdx:  idx,
				},
			})
			idx++
		}
	}

	var roleUpdates []doubanRoleUpdate
	if !isLocked("people") {
		if replacePeople {
			targets := make([]doubanRoleTarget, 0, len(peoplePlans))
			for _, p := range peoplePlans {
				targets = append(targets, doubanRoleTarget{
					PersonID: p.Link.PersonID,
					Name:     p.Name,
					RoleType: p.Link.RoleType,
					RoleName: p.Link.RoleName,
				})
			}
			roleUpdates = s.prepareDoubanRoleUpdates(ctx, item, targets)
			if len(roleUpdates) > 0 {
				type roleKey struct{ personID, roleType string }
				updates := make(map[roleKey]string, len(roleUpdates))
				for _, u := range roleUpdates {
					updates[roleKey{u.PersonID, u.RoleType}] = u.RoleName
				}
				for i := range peoplePlans {
					if v, ok := updates[roleKey{peoplePlans[i].Link.PersonID, peoplePlans[i].Link.RoleType}]; ok {
						peoplePlans[i].Link.RoleName = v
					}
				}
			}
		} else {
			targets := s.loadDoubanRoleTargets(ctx, item.ID)
			roleUpdates = s.prepareDoubanRoleUpdates(ctx, item, targets)
		}
	}
	if err := ctx.Err(); err != nil {
		return restoreOnError(err)
	}

	err := s.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		tx = tx.WithContext(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := tx.Save(item).Error; err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.db.HasFTS5 {
			if err := tx.Exec("DELETE FROM items_fts WHERE item_id = ?", item.ID).Error; err != nil {
				return err
			}
			if err := tx.Exec("INSERT INTO items_fts(item_id, name, original_name, pinyin_initials) VALUES (?, ?, ?, ?)",
				item.ID, item.Name, item.OriginalName, item.PinyinInitials).Error; err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
		}

		if replaceGenres {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := tx.Where("item_id = ?", item.ID).Delete(&model.ItemGenre{}).Error; err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			for _, n := range genreNames {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := tx.Create(&model.ItemGenre{ItemID: item.ID, Genre: n}).Error; err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
			}
		}

		if replacePeople {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := tx.Where("item_id = ?", item.ID).Delete(&model.ItemPerson{}).Error; err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			type personRoleKey struct{ personID, roleType string }
			resolvedLinks := make([]model.ItemPerson, 0, len(peoplePlans))
			linkIndex := make(map[personRoleKey]int, len(peoplePlans))
			for i := range peoplePlans {
				if err := ctx.Err(); err != nil {
					return err
				}
				pid, err := upsertTMDBPersonWithDB(tx, ctx, peoplePlans[i].Name, peoplePlans[i].TMDBID, peoplePlans[i].Thumb)
				if err != nil {
					return err
				}
				link := peoplePlans[i].Link
				link.PersonID = pid
				link.RoleName = strings.TrimSpace(link.RoleName)
				key := personRoleKey{personID: link.PersonID, roleType: link.RoleType}
				if idx, ok := linkIndex[key]; ok {
					resolvedLinks[idx].RoleName = mergeRoleName(resolvedLinks[idx].RoleName, link.RoleName)
					continue
				}
				linkIndex[key] = len(resolvedLinks)
				resolvedLinks = append(resolvedLinks, link)
			}
			for i := range resolvedLinks {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := tx.Create(&resolvedLinks[i]).Error; err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
			}
		} else if len(roleUpdates) > 0 {
			for _, u := range roleUpdates {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := tx.Model(&model.ItemPerson{}).
					Where("item_id = ? AND person_id = ? AND role_type = ?", item.ID, u.PersonID, u.RoleType).
					Update("role_name", u.RoleName).Error; err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return restoreOnError(err)
	}
	return nil
}

func mergeRoleName(existing, incoming string) string {
	existing = strings.TrimSpace(existing)
	incoming = strings.TrimSpace(incoming)
	if incoming == "" || incoming == existing {
		return existing
	}
	if existing == "" {
		return incoming
	}
	for _, part := range strings.Split(existing, " / ") {
		if strings.TrimSpace(part) == incoming {
			return existing
		}
	}
	return existing + " / " + incoming
}

func findPersonForUpsertWithDB(db *gorm.DB, ctx context.Context, pid, name string) (model.Person, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return model.Person{}, false, err
	}
	var existing model.Person
	err := db.WithContext(ctx).Where("id = ?", pid).First(&existing).Error
	if err == nil {
		return existing, true, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return model.Person{}, false, err
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return model.Person{}, false, nil
	}
	err = db.WithContext(ctx).Where("LOWER(name) = ?", strings.ToLower(trimmed)).First(&existing).Error
	if err == nil && strings.TrimSpace(existing.ID) != "" {
		return existing, true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.Person{}, false, nil
	}
	return model.Person{}, false, err
}

func (s *Service) findPersonForUpsert(ctx context.Context, pid, name string) (model.Person, bool, error) {
	return findPersonForUpsertWithDB(s.db.Gorm, ctx, pid, name)
}

func upsertTMDBPersonWithDB(db *gorm.DB, ctx context.Context, name, tmdbID, thumb string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	name = strings.TrimSpace(name)
	pid := scanner.StableID("person", strings.ToLower(name))
	if err := ctx.Err(); err != nil {
		return pid, err
	}
	now := time.Now().UTC()
	existing, found, err := findPersonForUpsertWithDB(db, ctx, pid, name)
	if err != nil {
		return pid, err
	}
	if found {
		updates := map[string]any{"name": name, "updated_at": now}
		if v := strings.TrimSpace(tmdbID); v != "" {
			updates["tmdb_id"] = v
		}
		if v := strings.TrimSpace(thumb); v != "" {
			updates["thumb_path"] = v
		}
		if err := ctx.Err(); err != nil {
			return existing.ID, err
		}
		if err := db.WithContext(ctx).Model(&model.Person{}).Where("id = ?", existing.ID).Updates(updates).Error; err != nil {
			return existing.ID, err
		}
		return existing.ID, nil
	}
	if err := ctx.Err(); err != nil {
		return pid, err
	}
	if err := db.WithContext(ctx).Create(&model.Person{
		ID:        pid,
		Name:      name,
		TMDBID:    strings.TrimSpace(tmdbID),
		ThumbPath: strings.TrimSpace(thumb),
		UpdatedAt: now,
	}).Error; err != nil {
		return pid, err
	}
	return pid, nil
}

func (s *Service) upsertTMDBPerson(ctx context.Context, name, tmdbID, thumb string) string {
	pid, _ := upsertTMDBPersonWithDB(s.db.Gorm, ctx, name, tmdbID, thumb)
	return pid
}
func (s *Service) libraryTMDBFlags(libraryID string) (wantMeta, wantImages bool) {
	if strings.TrimSpace(libraryID) == "" {
		return true, true
	}
	var lib model.Library
	if err := s.db.Read().Select("id, metadata_options_json").Where("id = ?", libraryID).First(&lib).Error; err != nil {
		return true, true
	}
	opts := lib.EffectiveMetadataOptions()
	return opts.HasMetadataFetcher(model.FetcherTMDB), opts.HasImageFetcher(model.FetcherTMDB)
}

func (s *Service) upsertRemoteImageIfMissing(itemID, kind, remoteURL string) {
	s.upsertRemoteImageIfMissingWithOptionsContext(context.Background(), itemID, kind, remoteURL, false)
}

func (s *Service) upsertRemoteImageIfMissingContext(ctx context.Context, itemID, kind, remoteURL string) {
	s.upsertRemoteImageIfMissingWithOptionsContext(ctx, itemID, kind, remoteURL, false)
}

func (s *Service) upsertRemoteImageIfMissingWithOptions(itemID, kind, remoteURL string, overwriteCache bool) bool {
	return s.upsertRemoteImageIfMissingWithOptionsContext(context.Background(), itemID, kind, remoteURL, overwriteCache)
}

func (s *Service) upsertRemoteImageIfMissingWithOptionsContext(ctx context.Context, itemID, kind, remoteURL string, overwriteCache bool) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}
	kind = canonicalImageKind(kind)
	if remoteURL == "" {
		return false
	}
	if !s.canWriteProviderImage(ctx, itemID, kind, 0, overwriteCache) {
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	tag := scanner.StableID("imgtag", remoteURL)
	if len(tag) > 16 {
		tag = tag[:16]
	}
	err := s.db.Gorm.WithContext(ctx).Save(&model.ItemImage{
		ID:         scanner.StableID("img", itemID+"|"+kind+"|0"),
		ItemID:     itemID,
		Kind:       kind,
		IndexNum:   0,
		SourceType: "remote",
		SourceRef:  remoteURL,
		Tag:        tag,
		UpdatedAt:  time.Now().UTC(),
	}).Error
	return err == nil
}

func (s *Service) hasCompleteMetadata(item *model.Item) bool {
	if strings.TrimSpace(item.Overview) == "" {
		return false
	}
	var imgCount int64
	s.db.Gorm.Model(&model.ItemImage{}).
		Where("item_id = ? AND kind = ? AND source_type IN ?", item.ID, "Primary", []string{"local", "remote", "upload"}).
		Count(&imgCount)
	return imgCount > 0
}

// --- Manual Match Queue ---

func (s *Service) ListMatchQueue(status string) ([]map[string]any, error) {
	q := s.db.Gorm.Model(&model.ScrapeMatchQueue{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var rows []model.ScrapeMatchQueue
	if err := q.Order("updated_at DESC").Limit(100).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		var cands []MatchCandidate
		_ = json.Unmarshal([]byte(r.CandidatesJSON), &cands)
		out = append(out, map[string]any{
			"id":          r.ID,
			"item_id":     r.ItemID,
			"library_id":  r.LibraryID,
			"item_type":   r.ItemType,
			"item_name":   r.ItemName,
			"item_year":   r.ItemYear,
			"status":      r.Status,
			"provider":    r.Provider,
			"external_id": r.ExternalID,
			"best_score":  r.BestScore,
			"candidates":  cands,
			"updated_at":  r.UpdatedAt,
		})
	}
	return out, nil
}

func (s *Service) ResolveManualMatch(ctx context.Context, itemID, mediaType string, tmdbID int) error {
	var item model.Item
	if err := s.db.Gorm.WithContext(ctx).Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		return err
	}
	if err := s.applyTMDBMatchWithOptions(ctx, &item, mediaType, tmdbID, true, true, nil, []string{model.FetcherTMDB}, true); err != nil {
		return err
	}
	_ = s.db.Gorm.WithContext(ctx).Model(&model.ScrapeMatchQueue{}).
		Where("item_id = ?", itemID).
		Updates(map[string]any{"status": "resolved", "updated_at": time.Now().UTC()}).Error
	_, _ = scanner.ConsolidateLibraryWithEnhance(s.db, item.LibraryID, s.EnhanceEnabled())
	s.db.BumpLibraryRevision()
	return nil
}

func (s *Service) IgnoreManualMatch(itemID string) error {
	return s.db.Gorm.Model(&model.ScrapeMatchQueue{}).
		Where("item_id = ?", itemID).
		Updates(map[string]any{"status": "ignored", "updated_at": time.Now().UTC()}).Error
}

// --- Manual Metadata Editing & Field Locking ---

func (s *Service) GetLockedFields(itemID string) map[string]bool {
	out := map[string]bool{}
	var lock model.ItemMetadataLock
	if err := s.db.Gorm.Where("item_id = ?", itemID).First(&lock).Error; err != nil {
		return out
	}
	var fields []string
	if json.Unmarshal([]byte(lock.LockedFieldsJSON), &fields) == nil {
		for _, f := range fields {
			out[strings.ToLower(strings.TrimSpace(f))] = true
		}
	}
	return out
}

func (s *Service) GetItemMetadata(itemID string) (map[string]any, error) {
	var item model.Item
	if err := s.db.Gorm.Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		return nil, err
	}
	var genres []string
	_ = s.db.Gorm.Model(&model.ItemGenre{}).Where("item_id = ?", itemID).Pluck("genre", &genres).Error
	var tags []string
	_ = s.db.Gorm.Model(&model.ItemTag{}).Where("item_id = ?", itemID).Pluck("tag", &tags).Error

	var lockedFields []string
	var lock model.ItemMetadataLock
	if err := s.db.Gorm.Where("item_id = ?", itemID).First(&lock).Error; err == nil {
		_ = json.Unmarshal([]byte(lock.LockedFieldsJSON), &lockedFields)
	}
	pids := decodeProviderIDsMap(item.ProviderIDsJSON)

	return map[string]any{
		"id":               item.ID,
		"type":             item.Type,
		"name":             item.Name,
		"original_name":    item.OriginalName,
		"sort_name":        item.SortName,
		"overview":         item.Overview,
		"tagline":          item.Tagline,
		"year":             item.Year,
		"premiere_date":    item.PremiereDate,
		"community_rating": item.CommunityRating,
		"official_rating":  item.OfficialRating,
		"genres":           genres,
		"tags":             tags,
		"provider_ids":     pids,
		"locked_fields":    lockedFields,
	}, nil
}

func (s *Service) UpdateItemMetadata(itemID string, in MetadataUpdatePayload) error {
	var item model.Item
	if err := s.db.Gorm.Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		return err
	}
	if in.Name != nil {
		item.Name = strings.TrimSpace(*in.Name)
	}
	if in.OriginalName != nil {
		item.OriginalName = strings.TrimSpace(*in.OriginalName)
	}
	if in.SortName != nil && strings.TrimSpace(*in.SortName) != "" {
		item.SortName = strings.TrimSpace(*in.SortName)
	} else {
		item.SortName = scanner.BuildSortName(item.Name)
	}
	item.PinyinInitials = scanner.PinyinInitials(item.Name + " " + item.OriginalName)

	if in.Overview != nil {
		item.Overview = strings.TrimSpace(*in.Overview)
	}
	if in.Tagline != nil {
		item.Tagline = strings.TrimSpace(*in.Tagline)
	}
	if in.Year != nil {
		item.Year = *in.Year
	}
	if in.PremiereDate != nil {
		item.PremiereDate = strings.TrimSpace(*in.PremiereDate)
	}
	if in.CommunityRating != nil {
		item.CommunityRating = *in.CommunityRating
	}
	if in.OfficialRating != nil {
		item.OfficialRating = strings.TrimSpace(*in.OfficialRating)
	}
	if in.UpdateProviderIDs && in.ProviderIDs != nil {
		cleaned := make(map[string]string, len(in.ProviderIDs))
		for k, v := range in.ProviderIDs {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				cleaned[k] = v
			}
		}
		if b, err := json.Marshal(cleaned); err == nil {
			item.ProviderIDsJSON = string(b)
		}
	}

	if err := s.db.Gorm.Save(&item).Error; err != nil {
		return err
	}
	if s.db.HasFTS5 {
		_ = s.db.Gorm.Exec("DELETE FROM items_fts WHERE item_id = ?", item.ID).Error
		_ = s.db.Gorm.Exec("INSERT INTO items_fts(item_id, name, original_name, pinyin_initials) VALUES (?, ?, ?, ?)",
			item.ID, item.Name, item.OriginalName, item.PinyinInitials).Error
	}

	if in.UpdateGenres {
		_ = s.db.Gorm.Where("item_id = ?", itemID).Delete(&model.ItemGenre{}).Error
		for _, g := range in.Genres {
			if n := strings.TrimSpace(g); n != "" {
				_ = s.db.Gorm.Create(&model.ItemGenre{ItemID: itemID, Genre: n}).Error
			}
		}
	}
	if in.UpdateTags {
		_ = s.db.Gorm.Where("item_id = ?", itemID).Delete(&model.ItemTag{}).Error
		for _, t := range in.Tags {
			if n := strings.TrimSpace(t); n != "" {
				_ = s.db.Gorm.Create(&model.ItemTag{ItemID: itemID, Tag: n}).Error
			}
		}
	}

	// Persist locked fields list.
	cleanedLocks := make([]string, 0, len(in.LockedFields))
	for _, f := range in.LockedFields {
		if lf := strings.ToLower(strings.TrimSpace(f)); lf != "" {
			cleanedLocks = append(cleanedLocks, lf)
		}
	}
	lockBytes, _ := json.Marshal(cleanedLocks)
	var existingLock model.ItemMetadataLock
	var rev int64 = 1
	if err := s.db.Gorm.Where("item_id = ?", itemID).First(&existingLock).Error; err == nil {
		rev = existingLock.Revision + 1
	}
	_ = s.db.Gorm.Save(&model.ItemMetadataLock{
		ItemID:           itemID,
		LockedFieldsJSON: string(lockBytes),
		Revision:         rev,
		UpdatedAt:        time.Now().UTC(),
	}).Error

	if in.WriteNFO {
		_ = s.WriteItemNFO(&item)
	}
	s.db.BumpLibraryRevision()
	return nil
}

// WriteItemNFO writes an Emby/Kodi-compatible XML NFO next to the media item.
func (s *Service) WriteItemNFO(item *model.Item) error {
	return s.WriteItemNFOCtx(context.Background(), item)
}

// WriteItemNFOCtx writes an Emby/Kodi-compatible XML NFO next to the media item,
// honoring context cancellation before DB reads and file writes.
func (s *Service) WriteItemNFOCtx(ctx context.Context, item *model.Item) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if item.DirPath == "" {
		return nil
	}
	var targetPath, rootTag string
	switch item.Type {
	case "Series":
		targetPath = filepath.Join(item.DirPath, "tvshow.nfo")
		rootTag = "tvshow"
	case "Movie":
		var src model.MediaSource
		if err := s.db.Gorm.WithContext(ctx).Where("item_id = ?", item.ID).First(&src).Error; err == nil && src.Path != "" {
			stem := strings.TrimSuffix(src.Path, filepath.Ext(src.Path))
			targetPath = stem + ".nfo"
		} else {
			targetPath = filepath.Join(item.DirPath, "movie.nfo")
		}
		rootTag = "movie"
	default:
		return nil
	}

	var genres []string
	_ = s.db.Gorm.WithContext(ctx).Model(&model.ItemGenre{}).Where("item_id = ?", item.ID).Pluck("genre", &genres).Error
	pids := decodeProviderIDsMap(item.ProviderIDsJSON)

	type xmlUniqueID struct {
		Type  string `xml:"type,attr"`
		Value string `xml:",chardata"`
	}
	var uniqueIDs []xmlUniqueID
	if v := strings.TrimSpace(pids["MetaTube"]); v != "" {
		uniqueIDs = append(uniqueIDs, xmlUniqueID{Type: "MetaTube", Value: v})
	}

	type xmlDoc struct {
		XMLName       xml.Name
		Title         string        `xml:"title"`
		OriginalTitle string        `xml:"originaltitle,omitempty"`
		SortTitle     string        `xml:"sorttitle,omitempty"`
		Plot          string        `xml:"plot,omitempty"`
		Tagline       string        `xml:"tagline,omitempty"`
		Year          int           `xml:"year,omitempty"`
		Premiered     string        `xml:"premiered,omitempty"`
		Rating        float64       `xml:"rating,omitempty"`
		MPAA          string        `xml:"mpaa,omitempty"`
		Genres        []string      `xml:"genre,omitempty"`
		TMDBID        string        `xml:"tmdbid,omitempty"`
		IMDBID        string        `xml:"imdbid,omitempty"`
		UniqueIDs     []xmlUniqueID `xml:"uniqueid,omitempty"`
	}
	doc := xmlDoc{
		XMLName:       xml.Name{Local: rootTag},
		Title:         item.Name,
		OriginalTitle: item.OriginalName,
		SortTitle:     item.SortName,
		Plot:          item.Overview,
		Tagline:       item.Tagline,
		Year:          item.Year,
		Premiered:     item.PremiereDate,
		Rating:        item.CommunityRating,
		MPAA:          item.OfficialRating,
		Genres:        genres,
		TMDBID:        pids["Tmdb"],
		IMDBID:        pids["Imdb"],
		UniqueIDs:     uniqueIDs,
	}
	out, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	content := append([]byte(xml.Header), out...)
	if s.onFSChangeBegin != nil {
		s.onFSChangeBegin(targetPath)
	}
	if err := ctx.Err(); err != nil {
		if s.onFSChangeEnd != nil {
			s.onFSChangeEnd(targetPath, false)
		}
		return err
	}
	writeErr := os.WriteFile(targetPath, content, 0o644)
	if s.onFSChangeEnd != nil {
		s.onFSChangeEnd(targetPath, false)
	}
	return writeErr
}
