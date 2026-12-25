package metatube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/scraper"

	"gorm.io/gorm"
)

// PluginID is the stable identifier of the MetaTube plugin/provider.
const PluginID = "metatube"

// Service owns MetaTube configuration, HTTP operations, actor enrichment and
// the metadata/image provider registered into scraper.
type Service struct {
	db       *database.DB
	store    *Store
	cacheDir string
	client   *http.Client

	mu            sync.Mutex
	actorInflight map[string]struct{}
	itemInflight  map[string]struct{}
}

// NewService creates a MetaTube service backed by db. cacheDir is where actor
// avatars are cached locally.
func NewService(db *database.DB, cacheDir string) *Service {
	return &Service{
		db:            db,
		store:         NewStore(db),
		cacheDir:      strings.TrimSpace(cacheDir),
		client:        &http.Client{Timeout: 60 * time.Second},
		actorInflight: make(map[string]struct{}),
		itemInflight:  make(map[string]struct{}),
	}
}

func (s *Service) Store() *Store { return s.store }

// Config returns the decrypted runtime config.
func (s *Service) Config() Config {
	if s == nil || s.store == nil {
		return DefaultConfig().Normalize()
	}
	return s.store.GetConfig()
}

func (s *Service) Enabled() bool {
	return s != nil && s.Config().Enabled
}

func (s *Service) SetEnabled(enabled bool) error {
	if s == nil || s.store == nil {
		return errors.New("metatube service unavailable")
	}
	return s.store.SetEnabled(enabled)
}

func (s *Service) GetPublicConfig() PublicConfig {
	if s == nil || s.store == nil {
		return DefaultConfig().ToPublic()
	}
	return s.store.GetPublicConfig()
}

func (s *Service) SavePublicConfig(in PublicConfig, enabled ...*bool) (PublicConfig, error) {
	if s == nil || s.store == nil {
		return PublicConfig{}, errors.New("metatube service unavailable")
	}
	return s.store.SavePublicConfig(in, enabled...)
}

func (s *Service) clientFromConfig(cfg Config) *Client {
	cfg = cfg.Normalize()
	return NewClient(cfg.ServerURL, cfg.Token, time.Duration(cfg.Timeout)*time.Second)
}

// TestConnection tests connectivity using either the supplied values (which may
// be unsaved form values) or the stored ones. Empty or masked token values reuse
// the stored token only when the target stays on the same origin and clearToken
// is not set.
func (s *Service) TestConnection(ctx context.Context, serverURL, token string, clearToken ...bool) ([]Provider, error) {
	cfg := s.Config()
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	sameTarget := true
	if base == "" {
		base = cfg.ServerURL
	} else {
		sameTarget = sameOriginURL(base, cfg.ServerURL)
	}
	if base == "" {
		return nil, errors.New("MetaTube Server URL 不能为空")
	}
	clear := len(clearToken) > 0 && clearToken[0]
	tok := strings.TrimSpace(token)
	if tok == "" || isMaskedPlaceholder(tok) {
		if clear || !sameTarget {
			tok = ""
		} else {
			tok = cfg.Token
		}
	}
	cl := NewClient(base, tok, time.Duration(cfg.Timeout)*time.Second)
	if err := cl.Health(ctx); err != nil {
		return nil, err
	}
	providers, err := cl.ListProviders(ctx)
	if err != nil {
		return nil, err
	}
	return providers, nil
}

// ListProviders returns providers from the currently configured server.
func (s *Service) ListProviders(ctx context.Context) ([]Provider, error) {
	cfg := s.Config()
	if strings.TrimSpace(cfg.ServerURL) == "" {
		return nil, errors.New("MetaTube Server URL 未配置")
	}
	return s.clientFromConfig(cfg).ListProviders(ctx)
}

// Provider adapts Service to scraper.MetadataProvider and scraper.ImageProvider.
type ServiceProvider struct {
	svc *Service
}

func NewProvider(svc *Service) *ServiceProvider { return &ServiceProvider{svc: svc} }

func (p *ServiceProvider) ID() string   { return PluginID }
func (p *ServiceProvider) Name() string { return "MetaTube" }

// Available reports whether the provider should participate in scraping.
func (p *ServiceProvider) Available() bool {
	if p == nil || p.svc == nil {
		return false
	}
	cfg := p.svc.Config()
	return cfg.Enabled && strings.TrimSpace(cfg.ServerURL) != ""
}

func (p *ServiceProvider) Search(ctx context.Context, req scraper.MetadataSearchRequest) ([]scraper.MetadataSearchResult, error) {
	if p == nil || p.svc == nil {
		return nil, errors.New("MetaTube 服务不可用")
	}
	if err := validateMetaTubeItemType(req.ItemType); err != nil {
		return nil, err
	}
	cfg := p.svc.Config()
	if !cfg.Enabled {
		return nil, errors.New("MetaTube 插件未启用")
	}
	if strings.TrimSpace(cfg.ServerURL) == "" {
		return nil, errors.New("MetaTube Server URL 未配置")
	}
	fallback := cfg.EnableFallback
	cl := p.svc.clientFromConfig(cfg)
	var movies []Movie
	if cfg.EnableMovieProviderFilter && len(cfg.MovieProviderFilter) > 0 {
		var lastErr error
		queried := 0
		for _, rawProvider := range cfg.MovieProviderFilter {
			providerName := strings.TrimSpace(rawProvider)
			if providerName == "" {
				continue
			}
			queried++
			opts := &MovieSearchOptions{
				Provider: providerName,
				Fallback: &fallback,
				Language: strings.TrimSpace(req.Language),
			}
			found, err := cl.SearchMovies(ctx, req.Query, opts)
			if err != nil {
				if lastErr == nil {
					lastErr = err
				}
				continue
			}
			for i := range found {
				if strings.TrimSpace(found[i].Provider) == "" {
					found[i].Provider = providerName
				}
			}
			movies = append(movies, found...)
		}
		if queried > 0 && len(movies) == 0 && lastErr != nil {
			return nil, lastErr
		}
	} else {
		opts := &MovieSearchOptions{
			Fallback: &fallback,
			Language: strings.TrimSpace(req.Language),
		}
		found, err := cl.SearchMovies(ctx, req.Query, opts)
		if err != nil {
			return nil, err
		}
		movies = found
	}
	movies = filterAndSortMovies(movies, cfg)
	out := make([]scraper.MetadataSearchResult, 0, len(movies))
	for _, m := range movies {
		provider := strings.TrimSpace(m.Provider)
		id := strings.TrimSpace(m.ID)
		if provider == "" || id == "" {
			continue
		}
		score := m.Score
		if score <= 0 {
			score = m.Rating
		}
		out = append(out, scraper.MetadataSearchResult{
			Provider:       PluginID,
			ProviderItemID: provider + ":" + id,
			Title:          strings.TrimSpace(m.Title),
			OriginalTitle:  strings.TrimSpace(m.TitleAlias),
			Number:         strings.TrimSpace(m.Number),
			Year:           yearFromDate(m.ReleaseDate),
			Score:          score,
		})
	}
	return out, nil
}

func validateMetaTubeItemType(raw string) error {
	itemType := strings.ToLower(strings.TrimSpace(raw))
	if itemType == "" || itemType == "movie" {
		return nil
	}
	return fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", strings.TrimSpace(raw))
}

func filterAndSortMovies(movies []Movie, cfg Config) []Movie {
	if !cfg.EnableMovieProviderFilter || len(cfg.MovieProviderFilter) == 0 {
		return movies
	}
	rank := make(map[string]int, len(cfg.MovieProviderFilter))
	for i, raw := range cfg.MovieProviderFilter {
		key := strings.ToLower(strings.TrimSpace(raw))
		if key != "" {
			if _, exists := rank[key]; !exists {
				rank[key] = i
			}
		}
	}
	if len(rank) == 0 {
		return movies
	}
	filtered := make([]Movie, 0, len(movies))
	for _, m := range movies {
		if _, ok := rank[strings.ToLower(strings.TrimSpace(m.Provider))]; ok {
			filtered = append(filtered, m)
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		ri := rank[strings.ToLower(strings.TrimSpace(filtered[i].Provider))]
		rj := rank[strings.ToLower(strings.TrimSpace(filtered[j].Provider))]
		return ri < rj
	})
	return filtered
}

func (p *ServiceProvider) Fetch(ctx context.Context, req scraper.MetadataFetchRequest) (*scraper.MetadataResult, error) {
	if p == nil || p.svc == nil {
		return nil, errors.New("MetaTube 服务不可用")
	}
	if err := validateMetaTubeItemType(req.ItemType); err != nil {
		return nil, err
	}
	cfg := p.svc.Config()
	if !cfg.Enabled {
		return nil, errors.New("MetaTube 插件未启用")
	}
	if strings.TrimSpace(cfg.ServerURL) == "" {
		return nil, errors.New("MetaTube Server URL 未配置")
	}
	provider, id, err := parseProviderItemID(req.ProviderItemID)
	if err != nil {
		return nil, err
	}
	cl := p.svc.clientFromConfig(cfg)
	movie, err := cl.GetMovie(ctx, provider, id)
	if err != nil {
		return nil, err
	}
	return p.svc.buildMetadataResult(ctx, cfg, cl, movie, provider, id, req.Language), nil
}

func (s *Service) buildMetadataResult(ctx context.Context, cfg Config, cl *Client, movie *Movie, provider, id, reqLanguage string) *scraper.MetadataResult {
	rawTitle := strings.TrimSpace(movie.Title)
	if rawTitle == "" {
		rawTitle = strings.TrimSpace(movie.TitleAlias)
	}
	title := rawTitle
	titleTable := ParseSubstitutionTable(cfg.TitleSubstitutionTable)
	summary := strings.TrimSpace(movie.Summary)
	targetLang := strings.TrimSpace(firstNonEmpty(cfg.TargetLanguage, reqLanguage))
	translateTitle := cfg.TranslationMode == TranslationModeTitle || cfg.TranslationMode == TranslationModeBoth
	translateSummary := cfg.TranslationMode == TranslationModeSummary || cfg.TranslationMode == TranslationModeBoth
	if targetLang != "" && translateTitle && title != "" {
		translated, err := s.translate(ctx, cfg, cl, title, targetLang)
		if err != nil {
			slog.Warn("metatube translate title failed", "err", err)
		} else if translated != "" {
			title = translated
		}
	}
	if targetLang != "" && translateSummary && summary != "" {
		translated, err := s.translate(ctx, cfg, cl, summary, targetLang)
		if err != nil {
			slog.Warn("metatube translate summary failed", "err", err)
		} else if translated != "" {
			summary = translated
		}
	}

	actorTable := ParseSubstitutionTable(cfg.ActorSubstitutionTable)
	genreTable := ParseSubstitutionTable(cfg.GenreSubstitutionTable)

	var people []scraper.MetadataPerson
	seenPeople := make(map[string]bool)
	actorNames := make([]string, 0, len(movie.Actors))
	for _, a := range movie.Actors {
		name := strings.TrimSpace(a.Name)
		if cfg.EnableSubstitutions {
			name = strings.TrimSpace(actorTable.Apply(name))
		}
		if name == "" {
			continue
		}
		key := "actor|" + strings.ToLower(name)
		if seenPeople[key] {
			continue
		}
		seenPeople[key] = true
		actorNames = append(actorNames, name)
		mp := scraper.MetadataPerson{Name: name, RoleType: "Actor"}
		actorProvider := strings.TrimSpace(a.Provider)
		if actorProvider == "" {
			actorProvider = provider
		}
		actorID := strings.TrimSpace(a.ID)
		if actorID != "" {
			mp.ProviderIDs = map[string]string{"MetaTube": actorProvider + ":" + actorID}
		}
		if len(a.Images) > 0 {
			mp.Images = append([]string(nil), a.Images...)
			mp.ThumbURL = a.Images[0]
		}
		people = append(people, mp)
	}
	directorRaw := strings.TrimSpace(movie.Director)
	if cfg.EnableDirectors && directorRaw != "" {
		for _, part := range splitNames(directorRaw) {
			name := strings.TrimSpace(part)
			if cfg.EnableSubstitutions {
				name = strings.TrimSpace(actorTable.Apply(name))
			}
			if name == "" {
				continue
			}
			key := "director|" + strings.ToLower(name)
			if seenPeople[key] {
				continue
			}
			seenPeople[key] = true
			people = append(people, scraper.MetadataPerson{Name: name, RoleType: "Director"})
		}
	}

	genres := make([]string, 0, len(movie.Genres))
	seenGenres := make(map[string]bool)
	for _, g := range movie.Genres {
		name := strings.TrimSpace(g)
		if cfg.EnableSubstitutions {
			name = strings.TrimSpace(genreTable.Apply(name))
		}
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seenGenres[key] {
			continue
		}
		seenGenres[key] = true
		genres = append(genres, name)
	}

	rating := 0.0
	if cfg.EnableRatings {
		rawRating := movie.Score
		if rawRating <= 0 {
			rawRating = movie.Rating
		}
		if rawRating > 0 {
			if rawRating <= 5 {
				rawRating *= 2
			}
			if rawRating > 10 {
				rawRating = 10
			}
			rating = math.Round(rawRating*10) / 10
		}
	}

	date := strings.TrimSpace(movie.ReleaseDate)
	td := TemplateData{
		Number:   strings.TrimSpace(movie.Number),
		Title:    title,
		Actor:    strings.Join(actorNames, ", "),
		Actors:   strings.Join(actorNames, ", "),
		Maker:    strings.TrimSpace(movie.Maker),
		Label:    strings.TrimSpace(movie.Label),
		Series:   strings.TrimSpace(movie.Series),
		Year:     strconv.Itoa(yearFromDate(date)),
		Date:     date,
		Director: strings.TrimSpace(movie.Director),
	}
	if td.Year == "0" {
		td.Year = ""
	}
	tagline := ""
	if cfg.EnableTemplate {
		if rendered := strings.TrimSpace(RenderTitleTemplate(cfg.DefaultTitleTemplate, td)); rendered != "" {
			title = rendered
		}
		tagline = strings.TrimSpace(RenderTaglineTemplate(cfg.DefaultTaglineTemplate, td))
	}
	titleBase := title
	if cfg.EnableSubstitutions && len(titleTable) > 0 {
		if applied := strings.TrimSpace(titleTable.Apply(titleBase)); applied != "" {
			title = applied
		}
	}

	reference := provider + ":" + id
	extra := map[string]any{
		"enable_collections":      cfg.EnableCollections,
		"enable_real_actor_names": cfg.EnableRealActorNames,
		"provider":                provider,
		"provider_id":             id,
		"number":                  strings.TrimSpace(movie.Number),
		"series":                  strings.TrimSpace(movie.Series),
		"maker":                   strings.TrimSpace(movie.Maker),
		"label":                   strings.TrimSpace(movie.Label),
		"director":                strings.TrimSpace(movie.Director),
		"metadata_source":         strings.TrimSpace(movie.MetadataSource),
	}
	if titleRuleHash := titleSubstitutionHash(cfg.EnableSubstitutions, titleTable); titleRuleHash != "" {
		base := strings.TrimSpace(titleBase)
		applied := strings.TrimSpace(title)
		if base != "" && applied != "" {
			extra[scraper.MetadataExtraTitleOrganizeState] = scraper.TitleOrganizeState{
				Base:     base,
				Applied:  applied,
				RuleHash: titleRuleHash,
			}
		}
	}
	return &scraper.MetadataResult{
		Provider:       PluginID,
		ProviderItemID: reference,
		Title:          title,
		OriginalTitle:  rawTitle,
		Tagline:        tagline,
		Number:         strings.TrimSpace(movie.Number),
		Series:         strings.TrimSpace(movie.Series),
		Maker:          strings.TrimSpace(movie.Maker),
		Label:          strings.TrimSpace(movie.Label),
		Director:       strings.TrimSpace(movie.Director),
		Overview:       summary,
		ReleaseDate:    date,
		RuntimeMinutes: movie.Runtime,
		Rating:         rating,
		Genres:         genres,
		People:         people,
		ProviderIDs:    map[string]string{"MetaTube": reference},
		PosterURL:      firstNonEmpty(append([]string{movie.BigCover, movie.Cover, movie.Poster}, []string(movie.Images)...)...),
		BackdropURL:    firstNonEmpty(movie.Backdrop, movie.Thumb),
		CollectionName: func() string {
			if cfg.EnableCollections {
				return strings.TrimSpace(movie.Series)
			}
			return ""
		}(),
		Extra: extra,
	}
}

func (s *Service) translate(ctx context.Context, cfg Config, cl *Client, text, target string) (string, error) {
	engine := strings.ToLower(strings.TrimSpace(cfg.TranslationEngine))
	req := TranslateRequest{
		Text:   text,
		Target: target,
		Engine: engine,
	}
	switch engine {
	case TranslationEngineBaidu:
		req.BaiduAppID = cfg.BaiduAppID
		req.BaiduKey = cfg.BaiduKey
		req.BaiduURL = cfg.BaiduURL
	case TranslationEngineGoogle:
		req.GoogleAPIKey = cfg.GoogleAPIKey
		req.GoogleURL = cfg.GoogleURL
	case TranslationEngineDeepL:
		req.DeepLAPIKey = cfg.DeepLAPIKey
		req.DeepLURL = cfg.DeepLURL
	case TranslationEngineOpenAI:
		req.OpenAIAPIKey = cfg.OpenAIAPIKey
		req.OpenAIURL = cfg.OpenAIURL
		req.OpenAIModel = cfg.OpenAIModel
	case TranslationEngineGoogleFree:
	}
	return cl.Translate(ctx, req)
}
func (p *ServiceProvider) FetchImages(ctx context.Context, req scraper.ProviderImageRequest) ([]scraper.ProviderImage, error) {
	if p == nil || p.svc == nil {
		return nil, errors.New("MetaTube 服务不可用")
	}
	if err := validateMetaTubeItemType(req.ItemType); err != nil {
		return nil, err
	}
	cfg := p.svc.Config()
	if !cfg.Enabled {
		return nil, errors.New("MetaTube 插件未启用")
	}
	if strings.TrimSpace(cfg.ServerURL) == "" {
		return nil, errors.New("MetaTube Server URL 未配置")
	}
	provider, id, err := parseProviderItemID(req.ProviderItemID)
	if err != nil {
		return nil, err
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "primary"
	}
	if kind != "primary" && kind != "thumb" && kind != "backdrop" {
		return nil, fmt.Errorf("unsupported image kind: %s", req.Kind)
	}
	imageReq := ImageRequest{Kind: kind, Provider: provider, ID: id}
	ratio := req.Ratio
	if ratio <= 0 && kind == "primary" && cfg.PrimaryImageRatio > 0 {
		ratio = cfg.PrimaryImageRatio
	}
	if ratio > 0 {
		imageReq.Ratio = &ratio
		auto := true
		imageReq.Auto = &auto
	}
	quality := req.Quality
	if quality <= 0 {
		quality = cfg.DefaultImageQuality
	}
	imageReq.Quality = quality
	if cfg.EnableBadges {
		if badgeURL := strings.TrimSpace(firstNonEmpty(req.BadgeURL, cfg.BadgeURL)); badgeURL != "" {
			imageReq.Badge = badgeURL
		}
	}
	data, err := p.svc.clientFromConfig(cfg).DownloadImage(ctx, imageReq)
	if err != nil {
		return nil, err
	}
	return []scraper.ProviderImage{{
		Provider:    PluginID,
		Kind:        kind,
		Data:        data,
		ContentType: http.DetectContentType(data),
	}}, nil
}

func parseProviderItemID(raw string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	idx := strings.Index(raw, ":")
	if idx <= 0 || idx >= len(raw)-1 {
		return "", "", fmt.Errorf("invalid metatube provider item id %q (expected provider:id)", raw)
	}
	provider := strings.TrimSpace(raw[:idx])
	id := strings.TrimSpace(raw[idx+1:])
	if provider == "" || id == "" {
		return "", "", fmt.Errorf("invalid metatube provider item id %q (expected provider:id)", raw)
	}
	return provider, id, nil
}

func splitNames(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', '，', '、', '/', ';', '；', '|':
			return true
		}
		return false
	})
}

func yearFromDate(raw string) int {
	raw = strings.TrimSpace(raw)
	if len(raw) < 4 {
		return 0
	}
	y, err := strconv.Atoi(raw[:4])
	if err != nil {
		return 0
	}
	return y
}

// ---- After-apply hook & actor enrichment ----

// AfterApply implements scraper's optional post-apply hook, scheduling async
// enrichment of missing actor profiles/avatars without blocking movie scraping.
func (p *ServiceProvider) AfterApply(_ context.Context, item *model.Item, _ *scraper.MetadataResult) error {
	if p == nil || p.svc == nil || item == nil {
		return nil
	}
	if !p.Available() {
		return nil
	}
	p.svc.EnrichItemActorsAsync(item.ID)
	return nil
}

// EnrichItemActorsAsync starts (at most one per item at a time) a background
// actor enrichment job.
func (s *Service) EnrichItemActorsAsync(itemID string) {
	itemID = strings.TrimSpace(itemID)
	if s == nil || itemID == "" {
		return
	}
	s.mu.Lock()
	if s.itemInflight == nil {
		s.itemInflight = make(map[string]struct{})
	}
	if _, busy := s.itemInflight[itemID]; busy {
		s.mu.Unlock()
		return
	}
	s.itemInflight[itemID] = struct{}{}
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.itemInflight, itemID)
			s.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if _, err := s.RefreshMissingActors(ctx, itemID); err != nil {
			slog.Debug("metatube async actor enrichment finished with errors", "item_id", itemID, "err", err)
		}
	}()
}

// ActorRefreshSummary reports the outcome of a refresh batch.
type ActorRefreshSummary struct {
	Refreshed int      `json:"refreshed"`
	Skipped   int      `json:"skipped"`
	Failed    int      `json:"failed"`
	Errors    []string `json:"errors,omitempty"`
}

// RefreshMissingActors enriches actors with missing profile/avatar. If itemID
// is non-empty only actors linked to that item are considered; otherwise all
// actors of MetaTube movies are scanned.
func (s *Service) RefreshMissingActors(ctx context.Context, itemID string) (ActorRefreshSummary, error) {
	var summary ActorRefreshSummary
	if s == nil || s.db == nil {
		return summary, errors.New("MetaTube 服务不可用")
	}
	cfg := s.Config()
	if !cfg.Enabled {
		return summary, errors.New("MetaTube 插件未启用")
	}
	if strings.TrimSpace(cfg.ServerURL) == "" {
		return summary, errors.New("MetaTube Server URL 未配置")
	}
	ids, err := s.actorPersonIDsForEnrichment(itemID)
	if err != nil {
		return summary, err
	}
	for _, personID := range ids {
		if ctx.Err() != nil {
			summary.Errors = append(summary.Errors, ctx.Err().Error())
			break
		}
		if !s.acquireActor(personID) {
			summary.Skipped++
			continue
		}
		var person model.Person
		if err := s.db.Gorm.Where("id = ?", personID).First(&person).Error; err != nil {
			s.releaseActor(personID)
			summary.Skipped++
			continue
		}
		if personComplete(&person) {
			s.releaseActor(personID)
			summary.Skipped++
			continue
		}
		changed, err := s.refreshActorLocked(ctx, &person, false)
		s.releaseActor(personID)
		if err != nil {
			summary.Failed++
			summary.Errors = append(summary.Errors, person.Name+": "+err.Error())
			continue
		}
		if changed {
			summary.Refreshed++
		} else {
			summary.Skipped++
		}
	}
	return summary, nil
}

// RefreshActor force-refreshes (or fills) a single actor.
func (s *Service) RefreshActor(ctx context.Context, personID string, force bool) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("MetaTube 服务不可用")
	}
	cfg := s.Config()
	if !cfg.Enabled {
		return false, errors.New("MetaTube 插件未启用")
	}
	if strings.TrimSpace(cfg.ServerURL) == "" {
		return false, errors.New("MetaTube Server URL 未配置")
	}
	if !s.acquireActor(personID) {
		return false, nil
	}
	defer s.releaseActor(personID)
	var person model.Person
	if err := s.db.Gorm.Where("id = ?", personID).First(&person).Error; err != nil {
		return false, err
	}
	return s.refreshActorLocked(ctx, &person, force)
}

func (s *Service) acquireActor(personID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.actorInflight == nil {
		s.actorInflight = make(map[string]struct{})
	}
	if _, busy := s.actorInflight[personID]; busy {
		return false
	}
	s.actorInflight[personID] = struct{}{}
	return true
}

func (s *Service) releaseActor(personID string) {
	s.mu.Lock()
	delete(s.actorInflight, personID)
	s.mu.Unlock()
}

func personComplete(p *model.Person) bool {
	if p == nil {
		return false
	}
	return strings.TrimSpace(p.Overview) != "" && strings.TrimSpace(p.ThumbPath) != ""
}

func (s *Service) refreshActorLocked(ctx context.Context, person *model.Person, force bool) (bool, error) {
	cfg := s.Config()
	if !force && personComplete(person) {
		return false, nil
	}
	cl := s.clientFromConfig(cfg)
	provider, id, ok := personMetaTubeRef(person)
	var actor *Actor
	var lookupErr error
	if ok {
		actor, lookupErr = cl.GetActor(ctx, provider, id)
	}
	if actor == nil {
		results, searchErr := cl.SearchActors(ctx, person.Name, "")
		if searchErr != nil {
			if lookupErr != nil {
				return false, lookupErr
			}
			return false, searchErr
		}
		chosen, chosenProvider, chosenID := uniqueExactActorMatch(results, person.Name)
		if chosen == nil || chosenID == "" {
			if lookupErr != nil {
				return false, lookupErr
			}
			return false, fmt.Errorf("未找到演员 %s 的唯一精确匹配 MetaTube 资料", person.Name)
		}
		provider = chosenProvider
		if provider == "" {
			provider = strings.TrimSpace(chosen.Provider)
		}
		if provider == "" {
			provider = PluginID
		}
		id = chosenID
		detail, detailErr := cl.GetActor(ctx, provider, id)
		if detailErr != nil {
			return false, detailErr
		}
		if detail == nil {
			return false, fmt.Errorf("未找到演员 %s 的 MetaTube 详情", person.Name)
		}
		actor = detail
	}
	if actor == nil {
		return false, fmt.Errorf("未找到演员 %s 的 MetaTube 资料", person.Name)
	}

	updates := map[string]any{}
	if overview := strings.TrimSpace(firstNonEmpty(actor.Overview, actor.Summary)); overview != "" && overview != person.Overview {
		updates["overview"] = overview
	}
	// Birthday (PremiereDate) only comes from birthday / birth_date. Never use
	// debut_date (or a legacy premiere_date field) as a birthday.
	if date := strings.TrimSpace(firstNonEmpty(actor.Birthday, actor.BirthDate)); date != "" && date != person.PremiereDate {
		updates["premiere_date"] = date
	}
	locations := make([]string, 0, len(actor.ProductionLocations))
	for _, loc := range actor.ProductionLocations {
		if trimmed := strings.TrimSpace(loc); trimmed != "" {
			locations = append(locations, trimmed)
		}
	}
	if len(locations) == 0 {
		if nationality := strings.TrimSpace(actor.Nationality); nationality != "" {
			locations = []string{nationality}
		}
	}
	if len(locations) > 0 {
		if raw, err := json.Marshal(locations); err == nil {
			val := string(raw)
			if val != person.ProductionLocationsJSON {
				updates["production_locations_json"] = val
			}
		}
	}
	providerRef := ""
	if provider != "" && id != "" {
		providerRef = provider + ":" + id
	}
	if person.MetadataSource != PluginID {
		updates["metadata_source"] = PluginID
	}
	if cfg.EnableRealActorNames {
		if realName := strings.TrimSpace(actor.Name); realName != "" && realName != person.Name {
			updates["name"] = realName
		}
	}
	if (force || strings.TrimSpace(person.ThumbPath) == "") && len(actor.Images) > 0 {
		for _, img := range actor.Images {
			if strings.TrimSpace(img) == "" {
				continue
			}
			if path, err := s.downloadActorAvatar(ctx, cfg, person.ID, img); err == nil && path != "" {
				if person.ThumbPath != path {
					updates["thumb_path"] = path
				}
				break
			}
		}
	}
	changed := false
	err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
		if providerRef != "" {
			// Re-read the latest provider ids inside the transaction so a
			// concurrent TMDB enrichment is merged instead of rolled back.
			var latest model.Person
			if err := tx.Select("id", "provider_ids_json").Where("id = ?", person.ID).First(&latest).Error; err != nil {
				return err
			}
			pids := map[string]string{}
			if raw := strings.TrimSpace(latest.ProviderIDsJSON); raw != "" {
				var decoded map[string]string
				if err := json.Unmarshal([]byte(raw), &decoded); err == nil && decoded != nil {
					pids = decoded
				}
			}
			if pids == nil {
				pids = map[string]string{}
			}
			if pids["MetaTube"] != providerRef {
				pids["MetaTube"] = providerRef
				if raw, err := json.Marshal(pids); err == nil && string(raw) != latest.ProviderIDsJSON {
					updates["provider_ids_json"] = string(raw)
				}
			}
		}
		if len(updates) == 0 {
			return nil
		}
		updates["updated_at"] = time.Now().UTC()
		res := tx.Model(&model.Person{}).Where("id = ?", person.ID).Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			changed = true
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

func uniqueExactActorMatch(results []Actor, personName string) (*Actor, string, string) {
	target := strings.TrimSpace(personName)
	if target == "" {
		return nil, "", ""
	}
	matches := make([]Actor, 0, 1)
	seen := make(map[string]bool)
	for _, candidate := range results {
		id := strings.TrimSpace(candidate.ID)
		if id == "" || !actorMatchesName(candidate, target) {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(candidate.Provider)) + "\x00" + id
		if seen[key] {
			continue
		}
		seen[key] = true
		matches = append(matches, candidate)
	}
	if len(matches) != 1 {
		return nil, "", ""
	}
	match := matches[0]
	return &match, strings.TrimSpace(match.Provider), strings.TrimSpace(match.ID)
}

func actorMatchesName(candidate Actor, target string) bool {
	if strings.EqualFold(strings.TrimSpace(candidate.Name), target) {
		return true
	}
	for _, alias := range candidate.Aliases {
		if strings.EqualFold(strings.TrimSpace(alias), target) {
			return true
		}
	}
	return false
}

func personMetaTubeRef(person *model.Person) (string, string, bool) {
	if person == nil || strings.TrimSpace(person.ProviderIDsJSON) == "" {
		return "", "", false
	}
	pids := map[string]string{}
	if err := json.Unmarshal([]byte(person.ProviderIDsJSON), &pids); err != nil {
		return "", "", false
	}
	for k, v := range pids {
		if strings.EqualFold(strings.TrimSpace(k), "MetaTube") {
			if provider, id, err := parseProviderItemID(v); err == nil {
				return provider, id, true
			}
		}
	}
	return "", "", false
}

func (s *Service) actorPersonIDsForEnrichment(itemID string) ([]string, error) {
	var ids []string
	itemID = strings.TrimSpace(itemID)
	if itemID != "" {
		err := s.db.Gorm.Table("item_people").
			Where("item_id = ? AND role_type = ?", itemID, "Actor").
			Distinct("person_id").
			Pluck("person_id", &ids).Error
		return ids, err
	}
	err := s.db.Gorm.Table("item_people").
		Joins("JOIN items ON items.id = item_people.item_id").
		Where("items.type = ? AND items.soft_deleted_at IS NULL AND items.provider_ids_json LIKE ?", "Movie", "%\"MetaTube\"%").
		Where("item_people.role_type = ?", "Actor").
		Distinct("item_people.person_id").
		Pluck("item_people.person_id", &ids).Error
	return ids, err
}

func (s *Service) downloadActorAvatar(ctx context.Context, cfg Config, personID, rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	personID = strings.TrimSpace(personID)
	if rawURL == "" || personID == "" {
		return "", errors.New("empty actor image")
	}
	var baseURL *url.URL
	if raw := strings.TrimSpace(cfg.ServerURL); raw != "" {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			baseURL = u
		}
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid actor image url")
	}
	if !parsed.IsAbs() {
		if baseURL == nil {
			return "", fmt.Errorf("invalid actor image url")
		}
		parsed = baseURL.ResolveReference(parsed)
	}
	sameServer := baseURL != nil && sameOriginParsed(parsed, baseURL)
	if err := validateActorImageTarget(ctx, parsed, baseURL, sameServer); err != nil {
		return "", err
	}
	imgURL := parsed.String()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(cfg.Token)
	if sameServer && token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	hc := s.actorImageHTTPClient(ctx, baseURL, token)
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("download actor image: status %d", resp.StatusCode)
	}
	if ct := strings.TrimSpace(resp.Header.Get("Content-Type")); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil {
			return "", fmt.Errorf("download actor image: invalid content type %q", ct)
		}
		mt := strings.ToLower(strings.TrimSpace(mediaType))
		if !strings.HasPrefix(mt, "image/") && mt != "application/octet-stream" {
			return "", fmt.Errorf("download actor image: unexpected content type %q", mediaType)
		}
	}
	const maxActorImageBytes = 10 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxActorImageBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxActorImageBytes {
		return "", fmt.Errorf("download actor image: response too large")
	}
	if len(data) == 0 {
		return "", errors.New("empty actor image response")
	}
	detected := strings.ToLower(http.DetectContentType(data))
	if !strings.HasPrefix(detected, "image/") {
		return "", fmt.Errorf("download actor image: response is not an image (%s)", detected)
	}
	dir := filepath.Join(s.imageCacheRoot(), "actors")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ext := imageExt(data, imgURL)
	target := filepath.Join(dir, personID+ext)
	if err := os.WriteFile(target, data, 0o644); err != nil {
		return "", err
	}
	return target, nil
}

func (s *Service) actorImageHTTPClient(ctx context.Context, serverURL *url.URL, token string) *http.Client {
	base := s.client
	if base == nil {
		base = &http.Client{Timeout: 60 * time.Second}
	}
	clone := *base
	internal := clone.Transport
	if internal == nil {
		internal = http.DefaultTransport
	}
	clone.Transport = &originRoutingTransport{
		serverURL: serverURL,
		internal:  internal,
		external:  newExternalImageTransport(),
	}
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("download actor image: too many redirects")
		}
		if req == nil || req.URL == nil {
			return errors.New("download actor image: invalid redirect target")
		}
		sameServer := serverURL != nil && sameOriginParsed(req.URL, serverURL)
		if err := validateActorImageTarget(ctx, req.URL, serverURL, sameServer); err != nil {
			return err
		}
		if sameServer && strings.TrimSpace(token) != "" {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
		} else {
			req.Header.Del("Authorization")
		}
		return nil
	}
	return &clone
}

func (s *Service) imageCacheRoot() string {
	base := strings.TrimSpace(s.cacheDir)
	if base == "" {
		base = filepath.Join(os.TempDir(), "emby-lite")
	}
	return filepath.Join(base, "metatube")
}

func imageExt(data []byte, rawURL string) string {
	ct := http.DetectContentType(data)
	switch {
	case strings.Contains(ct, "png"):
		return ".png"
	case strings.Contains(ct, "webp"):
		return ".webp"
	case strings.Contains(ct, "gif"):
		return ".gif"
	case strings.Contains(ct, "jpeg"):
		return ".jpg"
	}
	if parsed, err := url.Parse(rawURL); err == nil {
		switch strings.ToLower(filepath.Ext(parsed.Path)) {
		case ".png", ".webp", ".gif", ".jpg", ".jpeg":
			ext := strings.ToLower(filepath.Ext(parsed.Path))
			if ext == ".jpeg" {
				ext = ".jpg"
			}
			return ext
		}
	}
	return ".jpg"
}
