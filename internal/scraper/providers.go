package scraper

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"

	"emby-lite/internal/model"
)

// ErrProviderIDRequired is returned when registering a provider without an ID.
var ErrProviderIDRequired = errors.New("provider id is required")

// MetadataSearchRequest is the provider-agnostic query passed to metadata providers.
type MetadataSearchRequest struct {
	Query     string `json:"query"`
	Year      int    `json:"year,omitempty"`
	ItemType  string `json:"item_type,omitempty"`
	LibraryID string `json:"library_id,omitempty"`
	Language  string `json:"language,omitempty"`
}

// MetadataSearchResult is a lightweight candidate returned by a metadata provider.
type MetadataSearchResult struct {
	Provider       string  `json:"provider"`
	ProviderItemID string  `json:"provider_item_id"`
	Title          string  `json:"title"`
	OriginalTitle  string  `json:"original_title,omitempty"`
	Number         string  `json:"number,omitempty"`
	Year           int     `json:"year,omitempty"`
	Score          float64 `json:"score,omitempty"`
}

// MetadataFetchRequest identifies the candidate to expand into full metadata.
type MetadataFetchRequest struct {
	Provider       string `json:"provider,omitempty"`
	ProviderItemID string `json:"provider_item_id,omitempty"`
	Query          string `json:"query,omitempty"`
	Year           int    `json:"year,omitempty"`
	ItemType       string `json:"item_type,omitempty"`
	ItemID         string `json:"item_id,omitempty"`
	LibraryID      string `json:"library_id,omitempty"`
	Language       string `json:"language,omitempty"`
}

// MetadataPerson is a provider-agnostic person record (actor, director, ...).
type MetadataPerson struct {
	Name                string            `json:"name"`
	RoleType            string            `json:"role_type,omitempty"`
	RoleName            string            `json:"role_name,omitempty"`
	ProviderIDs         map[string]string `json:"provider_ids,omitempty"`
	Overview            string            `json:"overview,omitempty"`
	PremiereDate        string            `json:"premiere_date,omitempty"`
	ProductionLocations []string          `json:"production_locations,omitempty"`
	ThumbURL            string            `json:"thumb_url,omitempty"`
	Images              []string          `json:"images,omitempty"`
}

type MetadataResult struct {
	Provider       string            `json:"provider"`
	ProviderItemID string            `json:"provider_item_id"`
	Title          string            `json:"title"`
	OriginalTitle  string            `json:"original_title,omitempty"`
	Tagline        string            `json:"tagline,omitempty"`
	Number         string            `json:"number,omitempty"`
	Series         string            `json:"series,omitempty"`
	Maker          string            `json:"maker,omitempty"`
	Label          string            `json:"label,omitempty"`
	Director       string            `json:"director,omitempty"`
	CollectionName string            `json:"collection_name,omitempty"`
	Overview       string            `json:"overview,omitempty"`
	ReleaseDate    string            `json:"release_date,omitempty"`
	RuntimeMinutes int               `json:"runtime_minutes,omitempty"`
	Rating         float64           `json:"rating,omitempty"`
	Genres         []string          `json:"genres,omitempty"`
	People         []MetadataPerson  `json:"people,omitempty"`
	ProviderIDs    map[string]string `json:"provider_ids,omitempty"`
	PosterURL      string            `json:"poster_url,omitempty"`
	BackdropURL    string            `json:"backdrop_url,omitempty"`
	Extra          map[string]any    `json:"extra,omitempty"`
}

// ProviderImageRequest asks an image provider for item images.
type ProviderImageRequest struct {
	Provider       string  `json:"provider,omitempty"`
	ProviderItemID string  `json:"provider_item_id,omitempty"`
	ItemID         string  `json:"item_id,omitempty"`
	LibraryID      string  `json:"library_id,omitempty"`
	ItemType       string  `json:"item_type,omitempty"`
	Language       string  `json:"language,omitempty"`
	Kind           string  `json:"kind,omitempty"` // primary | backdrop | thumb | ...
	Ratio          float64 `json:"ratio,omitempty"`
	Quality        int     `json:"quality,omitempty"`
	BadgeURL       string  `json:"badge_url,omitempty"`
}

// ProviderImage is a candidate image returned by an image provider. Data may
// carry downloaded bytes; otherwise URL points at the remote image.
type ProviderImage struct {
	Provider    string `json:"provider,omitempty"`
	Kind        string `json:"kind"`
	URL         string `json:"url,omitempty"`
	Data        []byte `json:"-"`
	ContentType string `json:"content_type,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
}

// ProviderAvailability is an optional interface implemented by providers whose
// availability depends on runtime plugin state (for example a disabled plugin).
type ProviderAvailability interface {
	Available() bool
}

func providerAvailable(p any) bool {
	if a, ok := p.(ProviderAvailability); ok {
		return a.Available()
	}
	return true
}

// MetadataProvider is the lightweight extension point implemented by metadata
// sources such as TMDB or MetaTube.
type MetadataProvider interface {
	ID() string
	Name() string
	Search(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error)
	Fetch(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error)
}

// ProviderAfterApply is an optional hook for providers that need to perform
// follow-up work after their metadata has been applied to an item (for example
// asynchronous actor enrichment). Errors are logged by the scraper and do not
// fail the scrape.
type ProviderAfterApply interface {
	AfterApply(ctx context.Context, item *model.Item, result *MetadataResult) error
}

// ImageProvider is the lightweight extension point implemented by image sources.
type ImageProvider interface {
	ID() string
	Name() string
	FetchImages(ctx context.Context, req ProviderImageRequest) ([]ProviderImage, error)
}

// MetadataProviderRegistry keeps metadata providers addressable by fetcher ID.
type MetadataProviderRegistry struct {
	mu        sync.RWMutex
	providers map[string]MetadataProvider
}

func NewMetadataProviderRegistry() *MetadataProviderRegistry {
	return &MetadataProviderRegistry{providers: make(map[string]MetadataProvider)}
}

func normalizeProviderID(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}

// Register adds or replaces a metadata provider by normalized ID.
func (r *MetadataProviderRegistry) Register(p MetadataProvider) error {
	if p == nil {
		return ErrProviderIDRequired
	}
	id := normalizeProviderID(p.ID())
	if id == "" {
		return ErrProviderIDRequired
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.providers == nil {
		r.providers = make(map[string]MetadataProvider)
	}
	r.providers[id] = p
	return nil
}

func (r *MetadataProviderRegistry) Unregister(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.providers, normalizeProviderID(id))
}

func (r *MetadataProviderRegistry) Get(id string) (MetadataProvider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[normalizeProviderID(id)]
	return p, ok
}

func (r *MetadataProviderRegistry) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.providers))
	for id := range r.providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Ordered resolves enabled fetcher IDs into providers following the configured
// priority order, with any remaining enabled providers appended in enabled order.
func (r *MetadataProviderRegistry) Ordered(enabled, order []string) []MetadataProvider {
	enabledSet := make(map[string]bool, len(enabled))
	enabledNorm := make([]string, 0, len(enabled))
	for _, id := range enabled {
		norm := normalizeProviderID(id)
		if norm == "" || enabledSet[norm] {
			continue
		}
		enabledSet[norm] = true
		enabledNorm = append(enabledNorm, norm)
	}
	if len(enabledSet) == 0 {
		return nil
	}
	out := make([]MetadataProvider, 0, len(enabledSet))
	seen := make(map[string]bool, len(enabledSet))
	appendID := func(id string) {
		norm := normalizeProviderID(id)
		if norm == "" || seen[norm] || !enabledSet[norm] {
			return
		}
		p, ok := r.Get(norm)
		if !ok || !providerAvailable(p) {
			return
		}
		seen[norm] = true
		out = append(out, p)
	}
	for _, id := range order {
		appendID(id)
	}
	for _, id := range enabledNorm {
		appendID(id)
	}
	return out
}

// ImageProviderRegistry keeps image providers addressable by fetcher ID.
type ImageProviderRegistry struct {
	mu        sync.RWMutex
	providers map[string]ImageProvider
}

func NewImageProviderRegistry() *ImageProviderRegistry {
	return &ImageProviderRegistry{providers: make(map[string]ImageProvider)}
}

// Register adds or replaces an image provider by normalized ID.
func (r *ImageProviderRegistry) Register(p ImageProvider) error {
	if p == nil {
		return ErrProviderIDRequired
	}
	id := normalizeProviderID(p.ID())
	if id == "" {
		return ErrProviderIDRequired
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.providers == nil {
		r.providers = make(map[string]ImageProvider)
	}
	r.providers[id] = p
	return nil
}

func (r *ImageProviderRegistry) Unregister(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.providers, normalizeProviderID(id))
}

func (r *ImageProviderRegistry) Get(id string) (ImageProvider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[normalizeProviderID(id)]
	return p, ok
}

func (r *ImageProviderRegistry) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.providers))
	for id := range r.providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Ordered resolves enabled image fetcher IDs into providers following order.
func (r *ImageProviderRegistry) Ordered(enabled, order []string) []ImageProvider {
	enabledSet := make(map[string]bool, len(enabled))
	enabledNorm := make([]string, 0, len(enabled))
	for _, id := range enabled {
		norm := normalizeProviderID(id)
		if norm == "" || enabledSet[norm] {
			continue
		}
		enabledSet[norm] = true
		enabledNorm = append(enabledNorm, norm)
	}
	if len(enabledSet) == 0 {
		return nil
	}
	out := make([]ImageProvider, 0, len(enabledSet))
	seen := make(map[string]bool, len(enabledSet))
	appendID := func(id string) {
		norm := normalizeProviderID(id)
		if norm == "" || seen[norm] || !enabledSet[norm] {
			return
		}
		p, ok := r.Get(norm)
		if !ok || !providerAvailable(p) {
			return
		}
		seen[norm] = true
		out = append(out, p)
	}
	for _, id := range order {
		appendID(id)
	}
	for _, id := range enabledNorm {
		appendID(id)
	}
	return out
}

// RegisterMetadataProvider registers a metadata provider on the scraper service.
func (s *Service) RegisterMetadataProvider(p MetadataProvider) error {
	if s == nil || s.metadataProviders == nil {
		return ErrProviderIDRequired
	}
	return s.metadataProviders.Register(p)
}

// RegisterImageProvider registers an image provider on the scraper service.
func (s *Service) RegisterImageProvider(p ImageProvider) error {
	if s == nil || s.imageProviders == nil {
		return ErrProviderIDRequired
	}
	return s.imageProviders.Register(p)
}

// MetadataProvider returns a registered metadata provider by ID.
func (s *Service) MetadataProvider(id string) (MetadataProvider, bool) {
	if s == nil || s.metadataProviders == nil {
		return nil, false
	}
	return s.metadataProviders.Get(id)
}

// ImageProvider returns a registered image provider by ID.
func (s *Service) ImageProvider(id string) (ImageProvider, bool) {
	if s == nil || s.imageProviders == nil {
		return nil, false
	}
	return s.imageProviders.Get(id)
}

// MetadataProvidersForOptions returns metadata providers enabled for a library
// in the library's configured MetadataFetcherOrder.
func (s *Service) MetadataProvidersForOptions(opts model.LibraryMetadataOptions) []MetadataProvider {
	if s == nil || s.metadataProviders == nil {
		return nil
	}
	return s.metadataProviders.Ordered(opts.MetadataFetchers, opts.MetadataFetcherOrder)
}

// ImageProvidersForOptions returns image providers enabled for a library in the
// library's configured ImageFetcherOrder.
func (s *Service) ImageProvidersForOptions(opts model.LibraryMetadataOptions) []ImageProvider {
	if s == nil || s.imageProviders == nil {
		return nil
	}
	return s.imageProviders.Ordered(opts.ImageFetchers, opts.ImageFetcherOrder)
}
