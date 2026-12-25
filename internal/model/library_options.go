package model

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	// Metadata fetcher IDs (aligned with Jellyfin MetadataFetchers)
	FetcherLocalNFO = "local_nfo"
	FetcherTMDB     = "tmdb"
	FetcherMetaTube = "metatube"

	// Image fetcher IDs (aligned with Jellyfin ImageFetchers)
	FetcherLocalImages   = "local_images"
	FetcherEmbedded      = "embedded"
	FetcherScreenGrabber = "screen_grabber"
)

var (
	AllMetadataFetcherOrder = []string{FetcherLocalNFO, FetcherTMDB, FetcherMetaTube}
	AllImageFetcherOrder    = []string{FetcherLocalImages, FetcherTMDB, FetcherMetaTube, FetcherEmbedded, FetcherScreenGrabber}
)

// LibraryMetadataOptions configures per-library metadata & image fetchers and their priority order,
// following Jellyfin's per-library LibraryOptions / TypeOptions model, plus MediaInfoKeeper-aligned
// ingest and merge scopes.
type LibraryMetadataOptions struct {
	MetadataFetchers       []string `json:"metadata_fetchers"`
	MetadataFetcherOrder   []string `json:"metadata_fetcher_order"`
	ImageFetchers          []string `json:"image_fetchers"`
	ImageFetcherOrder      []string `json:"image_fetcher_order"`
	AutoScrapeOnScan       bool     `json:"auto_scrape_on_scan"`
	IngestExtractMediaInfo bool     `json:"ingest_extract_mediainfo"`
	IngestRefreshMetadata  bool     `json:"ingest_refresh_metadata"`
	IngestScanIntro        bool     `json:"ingest_scan_intro"`
	EnableDoubanRole       bool     `json:"enable_douban_role"`
	AutoAddToCollection    bool     `json:"auto_add_to_collection"`
	MergeMoviesScope       string   `json:"merge_movies_scope,omitempty"` // folder | library | global
	MergeSeriesScope       string   `json:"merge_series_scope,omitempty"` // library | global
}

// DefaultLibraryMetadataOptions returns safe defaults for new and existing libraries:
// local NFO/images and TMDB are enabled, while FFmpeg embedded/frame cover extraction
// is OFF by default so regular libraries do not run ffmpeg on every ingested file.
func DefaultLibraryMetadataOptions() LibraryMetadataOptions {
	return LibraryMetadataOptions{
		MetadataFetchers:       []string{FetcherLocalNFO, FetcherTMDB},
		MetadataFetcherOrder:   append([]string(nil), AllMetadataFetcherOrder...),
		ImageFetchers:          []string{FetcherLocalImages, FetcherTMDB},
		ImageFetcherOrder:      append([]string(nil), AllImageFetcherOrder...),
		AutoScrapeOnScan:       false,
		IngestExtractMediaInfo: false,
		IngestRefreshMetadata:  false,
		IngestScanIntro:        false,
		EnableDoubanRole:       false,
		AutoAddToCollection:    false,
		MergeMoviesScope:       "library",
		MergeSeriesScope:       "library",
	}
}

// Normalize filters unknown fetcher IDs, deduplicates, and ensures order slices contain every known fetcher.
func (o LibraryMetadataOptions) Normalize() LibraryMetadataOptions {
	movieScope := strings.ToLower(strings.TrimSpace(o.MergeMoviesScope))
	switch movieScope {
	case "folder", "library", "global":
	default:
		movieScope = "library"
	}
	seriesScope := strings.ToLower(strings.TrimSpace(o.MergeSeriesScope))
	switch seriesScope {
	case "library", "global":
	default:
		seriesScope = "library"
	}
	out := LibraryMetadataOptions{
		MetadataFetchers:       normalizeFetcherEnabled(o.MetadataFetchers, AllMetadataFetcherOrder),
		MetadataFetcherOrder:   normalizeFetcherOrder(o.MetadataFetcherOrder, AllMetadataFetcherOrder),
		ImageFetchers:          normalizeFetcherEnabled(o.ImageFetchers, AllImageFetcherOrder),
		ImageFetcherOrder:      normalizeFetcherOrder(o.ImageFetcherOrder, AllImageFetcherOrder),
		AutoScrapeOnScan:       o.AutoScrapeOnScan,
		IngestExtractMediaInfo: o.IngestExtractMediaInfo,
		IngestRefreshMetadata:  o.IngestRefreshMetadata,
		IngestScanIntro:        o.IngestScanIntro,
		EnableDoubanRole:       o.EnableDoubanRole,
		AutoAddToCollection:    o.AutoAddToCollection,
		MergeMoviesScope:       movieScope,
		MergeSeriesScope:       seriesScope,
	}
	return out
}

func normalizeFetcherEnabled(raw []string, allowed []string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		id := strings.ToLower(strings.TrimSpace(s))
		if id == "" || seen[id] || !slices.Contains(allowed, id) {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func normalizeFetcherOrder(raw []string, allowed []string) []string {
	seen := make(map[string]bool, len(allowed))
	out := make([]string, 0, len(allowed))
	for _, s := range raw {
		id := strings.ToLower(strings.TrimSpace(s))
		if id == "" || seen[id] || !slices.Contains(allowed, id) {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range allowed {
		if !seen[id] {
			out = append(out, id)
		}
	}
	return out
}

func (o LibraryMetadataOptions) HasMetadataFetcher(id string) bool {
	return slices.Contains(o.MetadataFetchers, strings.ToLower(strings.TrimSpace(id)))
}

func (o LibraryMetadataOptions) HasImageFetcher(id string) bool {
	return slices.Contains(o.ImageFetchers, strings.ToLower(strings.TrimSpace(id)))
}

// OrderedDynamicImageFetchers returns enabled FFmpeg dynamic image fetchers ("embedded", "screen_grabber")
// in the library's configured ImageFetcherOrder.
func (o LibraryMetadataOptions) OrderedDynamicImageFetchers() []string {
	norm := o.Normalize()
	enabled := make(map[string]bool, len(norm.ImageFetchers))
	for _, id := range norm.ImageFetchers {
		enabled[id] = true
	}
	var out []string
	for _, id := range norm.ImageFetcherOrder {
		if (id == FetcherEmbedded || id == FetcherScreenGrabber) && enabled[id] {
			out = append(out, id)
		}
	}
	return out
}

// HasDynamicCoverFetcher reports whether either Embedded Image Extractor or Screen Grabber is enabled.
func (o LibraryMetadataOptions) HasDynamicCoverFetcher() bool {
	return len(o.OrderedDynamicImageFetchers()) > 0
}

// EffectiveMetadataOptions parses Library.MetadataOptionsJSON or returns safe defaults when unset.
func (l Library) EffectiveMetadataOptions() LibraryMetadataOptions {
	raw := strings.TrimSpace(l.MetadataOptionsJSON)
	if raw == "" {
		return DefaultLibraryMetadataOptions()
	}
	var opts LibraryMetadataOptions
	if err := json.Unmarshal([]byte(raw), &opts); err != nil {
		return DefaultLibraryMetadataOptions()
	}
	// Distinguish explicit empty slice [] vs omitted nil field in older/partial JSON.
	if opts.MetadataFetchers == nil {
		opts.MetadataFetchers = DefaultLibraryMetadataOptions().MetadataFetchers
	}
	if opts.ImageFetchers == nil {
		opts.ImageFetchers = DefaultLibraryMetadataOptions().ImageFetchers
	}
	return opts.Normalize()
}

// EncodeMetadataOptions serializes normalized LibraryMetadataOptions to JSON.
func EncodeMetadataOptions(opts LibraryMetadataOptions) string {
	b, _ := json.Marshal(opts.Normalize())
	return string(b)
}
