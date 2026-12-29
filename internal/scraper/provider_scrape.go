package scraper

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"emby-lite/internal/collections"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
)

type scrapeAttempt struct {
	id   string
	meta bool
	img  bool
}

func metaTubeSupportsItemType(itemType string) bool {
	return strings.EqualFold(strings.TrimSpace(itemType), "Movie")
}

func isMetaTubeProviderID(providerID string) bool {
	return normalizeProviderID(providerID) == model.FetcherMetaTube
}

func isLocalImageFetcher(id string) bool {
	switch normalizeProviderID(id) {
	case model.FetcherLocalImages, model.FetcherEmbedded, model.FetcherScreenGrabber, model.FetcherLocalNFO:
		return true
	}
	return false
}

func orderedFetcherIDs(enabled, order []string) []string {
	enabledSet := make(map[string]bool, len(enabled))
	var enabledNorm []string
	for _, raw := range enabled {
		id := normalizeProviderID(raw)
		if id == "" || enabledSet[id] {
			continue
		}
		enabledSet[id] = true
		enabledNorm = append(enabledNorm, id)
	}
	out := make([]string, 0, len(enabledNorm))
	seen := make(map[string]bool, len(enabledNorm))
	appendID := func(raw string) {
		id := normalizeProviderID(raw)
		if id == "" || seen[id] || !enabledSet[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range order {
		appendID(id)
	}
	for _, id := range enabledNorm {
		appendID(id)
	}
	return out
}

func (s *Service) libraryMetadataOptions(libraryID string) (model.LibraryMetadataOptions, bool) {
	if strings.TrimSpace(libraryID) == "" {
		return model.DefaultLibraryMetadataOptions(), false
	}
	var lib model.Library
	if err := s.db.Read().Select("id, metadata_options_json").Where("id = ?", libraryID).First(&lib).Error; err != nil {
		return model.DefaultLibraryMetadataOptions(), false
	}
	return lib.EffectiveMetadataOptions(), true
}

func (s *Service) metadataFetcherAvailable(id string) bool {
	id = normalizeProviderID(id)
	if id == "" || id == model.FetcherLocalNFO {
		return false
	}
	if id == model.FetcherTMDB {
		return s.HasCredentials()
	}
	p, ok := s.MetadataProvider(id)
	return ok && providerAvailable(p)
}

func (s *Service) imageFetcherAvailable(id string) bool {
	id = normalizeProviderID(id)
	if id == "" || isLocalImageFetcher(id) {
		return false
	}
	if id == model.FetcherTMDB {
		return s.HasCredentials()
	}
	p, ok := s.ImageProvider(id)
	return ok && providerAvailable(p)
}

func (s *Service) libraryHasUsableFetcher(opts model.LibraryMetadataOptions) bool {
	for _, raw := range opts.MetadataFetchers {
		if s.metadataFetcherAvailable(raw) {
			return true
		}
	}
	for _, raw := range opts.ImageFetchers {
		id := normalizeProviderID(raw)
		if isLocalImageFetcher(id) {
			continue
		}
		if s.imageFetcherAvailable(id) {
			return true
		}
	}
	return false
}

// CanScrapeLibrary reports whether the library has at least one usable
// metadata or image fetcher (TMDB with credentials, or an enabled/available plugin).
func (s *Service) CanScrapeLibrary(libraryID string) bool {
	opts, found := s.libraryMetadataOptions(libraryID)
	if strings.TrimSpace(libraryID) != "" && !found {
		return false
	}
	return s.libraryHasUsableFetcher(opts)
}
func (s *Service) libraryHasRegisteredFetcher(opts model.LibraryMetadataOptions) bool {
	for _, raw := range opts.MetadataFetchers {
		id := normalizeProviderID(raw)
		if id == "" || id == model.FetcherLocalNFO || id == model.FetcherTMDB {
			continue
		}
		if p, ok := s.MetadataProvider(id); ok && providerAvailable(p) {
			return true
		}
	}
	for _, raw := range opts.ImageFetchers {
		id := normalizeProviderID(raw)
		if id == "" || isLocalImageFetcher(id) || id == model.FetcherTMDB {
			continue
		}
		if p, ok := s.ImageProvider(id); ok && providerAvailable(p) {
			return true
		}
	}
	return false
}

func providerIDKey(providerID string) string {
	switch normalizeProviderID(providerID) {
	case model.FetcherTMDB:
		return "Tmdb"
	case model.FetcherMetaTube:
		return "MetaTube"
	default:
		return strings.TrimSpace(providerID)
	}
}
func decodeProviderIDsMap(raw string) map[string]string {
	out := make(map[string]string)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return out
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil || m == nil {
		return out
	}
	for k, v := range m {
		if trimmedKey := strings.TrimSpace(k); trimmedKey != "" {
			out[trimmedKey] = strings.TrimSpace(v)
		}
	}
	return out
}

func mergeProviderIDsJSON(existingJSON string, incoming map[string]string) string {
	merged := decodeProviderIDsMap(existingJSON)
	for k, v := range incoming {
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key != "" && val != "" {
			merged[key] = val
		}
	}
	if b, err := json.Marshal(merged); err == nil {
		return string(b)
	}
	return existingJSON
}
func providerItemRefFromPIDs(pids map[string]string, providerID string) string {
	key := providerIDKey(providerID)
	if v := strings.TrimSpace(pids[key]); v != "" {
		return v
	}
	for k, v := range pids {
		if strings.EqualFold(strings.TrimSpace(k), key) || strings.EqualFold(strings.TrimSpace(k), normalizeProviderID(providerID)) {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func itemTypeForContent(itemType string) string {
	return strings.TrimSpace(itemType)
}

func contentTypeForMedia(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "tv", "series":
		return "Series"
	case "movie":
		return "Movie"
	default:
		trimmed := strings.TrimSpace(mediaType)
		if trimmed != "" {
			return trimmed
		}
		return "Movie"
	}
}

func canonicalImageKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "primary", "poster":
		return "Primary"
	case "backdrop", "fanart":
		return "Backdrop"
	case "thumb":
		return "Thumb"
	case "banner":
		return "Banner"
	case "logo":
		return "Logo"
	default:
		trimmed := strings.TrimSpace(kind)
		if trimmed == "" {
			return "Primary"
		}
		return trimmed
	}
}

func isUnambiguousCandidates(cands []MatchCandidate, threshold float64) bool {
	if len(cands) == 0 || cands[0].Score < threshold {
		return false
	}
	if len(cands) > 1 && cands[0].Score-cands[1].Score < 5.0 {
		return false
	}
	return true
}

func (s *Service) searchTMDB(ctx context.Context, query string, year int, mediaType string) ([]TMDBSearchItem, error) {
	client := s.Client()
	var hits []TMDBSearchItem
	var err error
	if mediaType == "tv" {
		hits, err = client.SearchTV(ctx, query, year)
		if err == nil && len(hits) == 0 && year > 0 {
			hits, err = client.SearchTV(ctx, query, 0)
		}
		return hits, err
	}
	hits, err = client.SearchMovie(ctx, query, year)
	if err == nil && len(hits) == 0 && year > 0 {
		hits, err = client.SearchMovie(ctx, query, 0)
	}
	return hits, err
}

func (s *Service) searchProvider(ctx context.Context, p MetadataProvider, providerID string, item *model.Item, mediaType string) ([]MetadataSearchResult, error) {
	if isMetaTubeProviderID(providerID) && !strings.EqualFold(strings.TrimSpace(mediaType), "movie") {
		return nil, fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", strings.TrimSpace(mediaType))
	}
	cfg := s.GetConfig()
	req := MetadataSearchRequest{
		Query:     strings.TrimSpace(item.Name),
		Year:      item.Year,
		ItemType:  contentTypeForMedia(mediaType),
		LibraryID: item.LibraryID,
		Language:  cfg.Language,
	}
	if req.Query == "" {
		req.Query = strings.TrimSpace(item.OriginalName)
	}
	hits, err := p.Search(ctx, req)
	if err != nil {
		return nil, err
	}
	orig := strings.TrimSpace(item.OriginalName)
	if len(hits) == 0 && orig != "" && orig != req.Query {
		req.Query = orig
		hits, err = p.Search(ctx, req)
		if err != nil {
			return nil, err
		}
	}
	return hits, nil
}

func (s *Service) scrapeItem(ctx context.Context, itemID string, force bool, source string) (string, error) {
	var item model.Item
	if err := s.db.Gorm.WithContext(ctx).Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		return "", err
	}
	source = normalizeProviderID(source)
	if source == "auto" || source == "default" || source == "library" {
		source = ""
	}
	if isMetaTubeProviderID(source) && !metaTubeSupportsItemType(item.Type) {
		return "", fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", strings.TrimSpace(item.Type))
	}
	if item.Type != "Movie" && item.Type != "Series" {
		return "skipped", nil
	}
	_ = force
	mediaType := "movie"
	if item.Type == "Series" {
		mediaType = "tv"
	}
	cfg := s.GetConfig()

	opts, _ := s.libraryMetadataOptions(item.LibraryID)
	var attempts []scrapeAttempt
	if source != "" {
		if source == model.FetcherTMDB {
			attempts = append(attempts, scrapeAttempt{id: model.FetcherTMDB, meta: true, img: true})
		} else {
			_, isMeta := s.MetadataProvider(source)
			_, isImg := s.ImageProvider(source)
			if !isMeta && !isImg {
				return "", fmt.Errorf("unknown metadata provider: %s", source)
			}
			if isMetaTubeProviderID(source) && !metaTubeSupportsItemType(item.Type) {
				return "", fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", strings.TrimSpace(item.Type))
			}
			attempts = append(attempts, scrapeAttempt{id: source, meta: isMeta, img: isImg})
		}
	} else {
		metaIDs := orderedFetcherIDs(opts.MetadataFetchers, opts.MetadataFetcherOrder)
		for _, id := range metaIDs {
			if id == model.FetcherLocalNFO {
				continue
			}
			if isMetaTubeProviderID(id) && !metaTubeSupportsItemType(item.Type) {
				continue
			}
			if s.metadataFetcherAvailable(id) {
				attempts = append(attempts, scrapeAttempt{id: id, meta: true, img: id == model.FetcherTMDB})
			}
		}
	}
	if len(attempts) == 0 {
		imgIDs := orderedFetcherIDs(opts.ImageFetchers, opts.ImageFetcherOrder)
		for _, id := range imgIDs {
			if isLocalImageFetcher(id) {
				continue
			}
			if isMetaTubeProviderID(id) && !metaTubeSupportsItemType(item.Type) {
				continue
			}
			if s.imageFetcherAvailable(id) {
				attempts = append(attempts, scrapeAttempt{id: id, meta: false, img: true})
			}
		}
	}

	if len(attempts) == 0 {
		if source == model.FetcherTMDB && !s.HasCredentials() {
			return "", errors.New("TMDB credentials not configured")
		}
		if source != "" {
			if p, ok := s.MetadataProvider(source); ok && !providerAvailable(p) {
				return "", fmt.Errorf("metadata provider %q is not available", source)
			}
			if p, ok := s.ImageProvider(source); ok && !providerAvailable(p) {
				return "", fmt.Errorf("image provider %q is not available", source)
			}
			return "skipped", nil
		}
		if opts.HasMetadataFetcher(model.FetcherTMDB) || opts.HasImageFetcher(model.FetcherTMDB) {
			if !s.HasCredentials() && !s.libraryHasRegisteredFetcher(opts) {
				return "", errors.New("TMDB credentials not configured")
			}
		}
		return "skipped", nil
	}

	pids := decodeProviderIDsMap(item.ProviderIDsJSON)

	var lastErr error
	var bestCandidates []MatchCandidate
	bestProvider := ""
	bestExternalID := ""
	bestScore := 0.0
	lastProvider := ""
	attempted := false
	imageOnlyHandled := false

	considerQueue := func(providerID, externalID string, cands []MatchCandidate) {
		if len(cands) == 0 {
			return
		}
		score := cands[0].Score
		if bestCandidates == nil || score > bestScore {
			bestCandidates = append([]MatchCandidate(nil), cands...)
			bestScore = score
			bestProvider = normalizeProviderID(providerID)
			bestExternalID = strings.TrimSpace(externalID)
			if bestExternalID == "" {
				bestExternalID = strings.TrimSpace(cands[0].ExternalID)
				if bestExternalID == "" && cands[0].ProviderID > 0 {
					bestExternalID = strconv.Itoa(cands[0].ProviderID)
				}
			}
		}
	}

	for _, attempt := range attempts {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		id := normalizeProviderID(attempt.id)
		if !attempt.meta && attempt.img {
			if isMetaTubeProviderID(id) && !metaTubeSupportsItemType(item.Type) {
				lastErr = fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", strings.TrimSpace(item.Type))
				continue
			}
			if id == model.FetcherTMDB {
				if !s.HasCredentials() {
					lastErr = errors.New("TMDB credentials not configured")
					continue
				}
			} else {
				imgP, ok := s.ImageProvider(id)
				if !ok || !providerAvailable(imgP) {
					continue
				}
			}
			if imageOnlyHandled {
				continue
			}
			imageOnlyHandled = true
			attempted = true
			lastProvider = id
			imageOrder := orderedFetcherIDs(opts.ImageFetchers, opts.ImageFetcherOrder)
			if source != "" {
				imageOrder = []string{id}
			}
			res := &MetadataResult{Provider: id}
			outcome := s.applyImageFetchersDetailed(ctx, &item, opts, id, res, nil, imageOrder, force || source != "")
			if outcome.Saved > 0 {
				s.markQueueResolved(ctx, item.ID)
				return "matched", nil
			}
			if outcome.Err != nil {
				lastErr = outcome.Err
				continue
			}
			if outcome.IdentityUnknown {
				continue
			}
			return "skipped", nil
		}
		if id == model.FetcherTMDB {
			if !s.HasCredentials() {
				lastErr = errors.New("TMDB credentials not configured")
				continue
			}
			attempted = true
			lastProvider = id
			imageOrder := []string(nil)
			if source != "" {
				imageOrder = []string{model.FetcherTMDB}
			}
			overwriteCache := force || source != ""
			applyTMDB := func(tmdbID int) error {
				if err := s.applyTMDBMatchWithOptions(ctx, &item, mediaType, tmdbID, attempt.meta, attempt.img, nil, imageOrder, overwriteCache); err != nil {
					return err
				}
				s.markQueueResolved(ctx, item.ID)
				return nil
			}
			if rawID := providerItemRefFromPIDs(pids, model.FetcherTMDB); rawID != "" {
				if tmdbID, err := strconv.Atoi(rawID); err == nil && tmdbID > 0 {
					if err := applyTMDB(tmdbID); err != nil {
						if ctxErr := ctx.Err(); ctxErr != nil {
							return "", ctxErr
						}
						lastErr = err
					} else {
						return "matched", nil
					}
				}
			}
			hits, err := s.searchTMDB(ctx, strings.TrimSpace(item.Name), item.Year, mediaType)
			if err != nil {
				lastErr = err
				continue
			}
			candidates := ScoreCandidates(item.Name, item.OriginalName, item.Year, mediaType, hits, s.Client().ImageURL)
			if len(candidates) > 0 {
				if candidates[0].Score >= cfg.AutoThreshold {
					if err := applyTMDB(candidates[0].ProviderID); err != nil {
						if ctxErr := ctx.Err(); ctxErr != nil {
							return "", ctxErr
						}
						lastErr = err
					} else {
						return "matched", nil
					}
				}
				considerQueue(model.FetcherTMDB, strconv.Itoa(candidates[0].ProviderID), candidates)
			}
			continue
		}

		if attempt.meta {
			if isMetaTubeProviderID(id) && !metaTubeSupportsItemType(item.Type) {
				lastErr = fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", strings.TrimSpace(item.Type))
				continue
			}
			p, ok := s.MetadataProvider(id)
			if !ok || !providerAvailable(p) {
				continue
			}
			attempted = true
			lastProvider = id
			ref := providerItemRefFromPIDs(pids, id)
			if ref != "" {
				res, err := p.Fetch(ctx, MetadataFetchRequest{
					Provider:       id,
					ProviderItemID: ref,
					Query:          strings.TrimSpace(item.Name),
					Year:           item.Year,
					ItemType:       itemTypeForContent(item.Type),
					ItemID:         item.ID,
					LibraryID:      item.LibraryID,
					Language:       cfg.Language,
				})
				if err != nil {
					lastErr = err
				} else if res != nil {
					var override []string
					if source != "" {
						override = []string{id}
					}
					if err := s.applyMetadataResult(ctx, &item, id, res, override, force || source != ""); err != nil {
						lastErr = err
					} else {
						s.callAfterApply(ctx, p, &item, res)
						s.markQueueResolved(ctx, item.ID)
						return "matched", nil
					}
				}
			}
			hits, err := s.searchProvider(ctx, p, id, &item, mediaType)
			if err != nil {
				lastErr = err
				continue
			}
			cands := ScoreMetadataCandidates(item.Name, item.OriginalName, item.Year, mediaType, id, hits)
			if len(cands) > 0 && isUnambiguousCandidates(cands, cfg.AutoThreshold) && cands[0].ExternalID != "" {
				res, err := p.Fetch(ctx, MetadataFetchRequest{
					Provider:       id,
					ProviderItemID: cands[0].ExternalID,
					Query:          strings.TrimSpace(item.Name),
					Year:           item.Year,
					ItemType:       itemTypeForContent(item.Type),
					ItemID:         item.ID,
					LibraryID:      item.LibraryID,
					Language:       cfg.Language,
				})
				if err != nil {
					lastErr = err
				} else if res != nil {
					var override []string
					if source != "" {
						override = []string{id}
					}
					if err := s.applyMetadataResult(ctx, &item, id, res, override, force || source != ""); err != nil {
						lastErr = err
					} else {
						s.callAfterApply(ctx, p, &item, res)
						s.markQueueResolved(ctx, item.ID)
						return "matched", nil
					}
				}
			}
			if len(cands) > 0 {
				externalID := strings.TrimSpace(cands[0].ExternalID)
				if externalID == "" {
					externalID = strings.TrimSpace(cands[0].Number)
				}
				considerQueue(id, externalID, cands)
			}
			continue
		}

		// Image-only fetcher fallback (metadata fetchers disabled/unavailable).
		if isMetaTubeProviderID(id) && !metaTubeSupportsItemType(item.Type) {
			lastErr = fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", strings.TrimSpace(item.Type))
			continue
		}
		if imageOnlyHandled {
			continue
		}
		imgP, ok := s.ImageProvider(id)
		if !ok || !providerAvailable(imgP) {
			continue
		}
		imageOnlyHandled = true
		attempted = true
		lastProvider = id
		imageOrder := orderedFetcherIDs(opts.ImageFetchers, opts.ImageFetcherOrder)
		if source != "" {
			imageOrder = []string{id}
		}
		res := &MetadataResult{Provider: id}
		outcome := s.applyImageFetchersDetailed(ctx, &item, opts, id, res, nil, imageOrder, force || source != "")
		if outcome.Saved > 0 {
			s.markQueueResolved(ctx, item.ID)
			return "matched", nil
		}
		if outcome.Err != nil {
			lastErr = outcome.Err
			continue
		}
		if outcome.IdentityUnknown {
			continue
		}
		return "skipped", nil
	}

	if !attempted {
		if lastErr != nil {
			return "", lastErr
		}
		if source != "" {
			if p, ok := s.MetadataProvider(source); ok && !providerAvailable(p) {
				return "", fmt.Errorf("metadata provider %q is not available", source)
			}
			if p, ok := s.ImageProvider(source); ok && !providerAvailable(p) {
				return "", fmt.Errorf("image provider %q is not available", source)
			}
		}
		if source == model.FetcherTMDB && !s.HasCredentials() {
			return "", errors.New("TMDB credentials not configured")
		}
		if source == "" && (opts.HasMetadataFetcher(model.FetcherTMDB) || opts.HasImageFetcher(model.FetcherTMDB)) &&
			!s.HasCredentials() && !s.libraryHasRegisteredFetcher(opts) {
			return "", errors.New("TMDB credentials not configured")
		}
		return "skipped", nil
	}

	if len(bestCandidates) > 0 {
		if err := s.enqueueMatchQueue(ctx, &item, bestProvider, bestExternalID, bestCandidates); err != nil {
			return "", err
		}
		return "queued", nil
	}
	if lastErr != nil {
		return "", lastErr
	}
	if err := s.enqueueMatchQueue(ctx, &item, lastProvider, "", nil); err != nil {
		return "", err
	}
	return "queued", nil
}

func (s *Service) enqueueMatchQueue(ctx context.Context, item *model.Item, provider, externalID string, candidates []MatchCandidate) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	bestScore := 0.0
	if len(candidates) > 0 {
		bestScore = candidates[0].Score
	}
	if strings.TrimSpace(externalID) == "" && len(candidates) > 0 {
		externalID = strings.TrimSpace(candidates[0].ExternalID)
	}
	candBytes, _ := json.Marshal(candidates)
	if candBytes == nil {
		candBytes = []byte("[]")
	}
	now := time.Now().UTC()
	provider = normalizeProviderID(provider)
	externalID = strings.TrimSpace(externalID)
	var existing model.ScrapeMatchQueue
	if err := s.db.Gorm.WithContext(ctx).Where("item_id = ?", item.ID).First(&existing).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return s.db.Gorm.WithContext(ctx).Create(&model.ScrapeMatchQueue{
			ID:             strings.ReplaceAll(uuid.NewString(), "-", ""),
			ItemID:         item.ID,
			LibraryID:      item.LibraryID,
			ItemType:       item.Type,
			ItemName:       item.Name,
			ItemYear:       item.Year,
			Status:         "pending",
			Provider:       provider,
			ExternalID:     externalID,
			BestScore:      bestScore,
			CandidatesJSON: string(candBytes),
			CreatedAt:      now,
			UpdatedAt:      now,
		}).Error
	} else if err != nil {
		return err
	}
	return s.db.Gorm.WithContext(ctx).Model(&existing).Updates(map[string]any{
		"item_name":       item.Name,
		"item_year":       item.Year,
		"status":          "pending",
		"provider":        provider,
		"external_id":     externalID,
		"best_score":      bestScore,
		"candidates_json": string(candBytes),
		"updated_at":      now,
	}).Error
}

func (s *Service) markQueueResolved(ctx context.Context, itemID string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	_ = s.db.Gorm.WithContext(ctx).Model(&model.ScrapeMatchQueue{}).
		Where("item_id = ?", itemID).
		Updates(map[string]any{"status": "resolved", "updated_at": time.Now().UTC()}).Error
}

func (s *Service) callAfterApply(ctx context.Context, p MetadataProvider, item *model.Item, result *MetadataResult) {
	if hook, ok := p.(ProviderAfterApply); ok {
		_ = hook.AfterApply(ctx, item, result)
	}
}

// ResolveManualMatchByProvider resolves a pending item using an explicit metadata
// provider reference (for example metatube: "javbus:ABC-123").
func (s *Service) ResolveManualMatchByProvider(ctx context.Context, itemID, provider, mediaType, externalID string) error {
	provider = normalizeProviderID(provider)
	externalID = strings.TrimSpace(externalID)
	if provider == "" || provider == "auto" || provider == "default" || provider == "library" {
		provider = model.FetcherMetaTube
	}
	if provider == model.FetcherTMDB {
		id, err := strconv.Atoi(externalID)
		if err != nil || id <= 0 {
			return errors.New("invalid tmdb id")
		}
		return s.ResolveManualMatch(ctx, itemID, mediaType, id)
	}
	var item model.Item
	if err := s.db.Gorm.WithContext(ctx).Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		return err
	}
	if isMetaTubeProviderID(provider) && !metaTubeSupportsItemType(item.Type) {
		return fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", strings.TrimSpace(item.Type))
	}
	p, ok := s.MetadataProvider(provider)
	if !ok {
		return fmt.Errorf("unknown metadata provider: %s", provider)
	}
	if !providerAvailable(p) {
		return fmt.Errorf("metadata provider %q is not available", provider)
	}
	if externalID == "" {
		var q model.ScrapeMatchQueue
		if err := s.db.Gorm.Where("item_id = ?", itemID).First(&q).Error; err == nil {
			if normalizeProviderID(q.Provider) == provider {
				externalID = strings.TrimSpace(q.ExternalID)
			}
		}
	}
	if externalID == "" {
		return errors.New("external provider item id is required")
	}
	cfg := s.GetConfig()
	res, err := p.Fetch(ctx, MetadataFetchRequest{
		Provider:       provider,
		ProviderItemID: externalID,
		Query:          strings.TrimSpace(item.Name),
		Year:           item.Year,
		ItemType:       itemTypeForContent(item.Type),
		ItemID:         item.ID,
		LibraryID:      item.LibraryID,
		Language:       cfg.Language,
	})
	if err != nil {
		return err
	}
	if res == nil {
		return errors.New("empty metadata result")
	}
	if err := s.applyMetadataResult(ctx, &item, provider, res, []string{provider}, true); err != nil {
		return err
	}
	s.callAfterApply(ctx, p, &item, res)
	s.markQueueResolved(ctx, item.ID)
	_, _ = scanner.ConsolidateLibraryWithEnhance(s.db, item.LibraryID, s.EnhanceEnabled())
	s.db.BumpLibraryRevision()
	return nil
}

// SearchManualCandidates powers admin manual matching search across TMDB and
// registered metadata providers. An empty source uses the library's first
// available metadata fetcher.
func (s *Service) SearchManualCandidates(ctx context.Context, query string, year int, mediaType, source, libraryID string, itemTypes ...string) ([]MatchCandidate, error) {
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if mediaType == "" {
		mediaType = "movie"
	}
	itemType := ""
	if len(itemTypes) > 0 {
		itemType = itemTypeForContent(itemTypes[0])
	}
	metaTubeItemType := itemType
	if metaTubeItemType == "" {
		metaTubeItemType = contentTypeForMedia(mediaType)
	}
	source = normalizeProviderID(source)
	if source == "auto" || source == "default" || source == "library" {
		source = ""
	}
	if isMetaTubeProviderID(source) && (!strings.EqualFold(mediaType, "movie") || !metaTubeSupportsItemType(metaTubeItemType)) {
		return nil, fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", metaTubeItemType)
	}
	if source == "" {
		opts, found := s.libraryMetadataOptions(libraryID)
		if strings.TrimSpace(libraryID) != "" && !found {
			return nil, nil
		}
		var lastErr error
		for _, id := range orderedFetcherIDs(opts.MetadataFetchers, opts.MetadataFetcherOrder) {
			if id == model.FetcherLocalNFO {
				continue
			}
			if isMetaTubeProviderID(id) && (!strings.EqualFold(mediaType, "movie") || !metaTubeSupportsItemType(metaTubeItemType)) {
				continue
			}
			if !s.metadataFetcherAvailable(id) {
				continue
			}
			if id == model.FetcherTMDB {
				hits, err := s.searchTMDB(ctx, strings.TrimSpace(query), year, mediaType)
				if err != nil {
					lastErr = err
					continue
				}
				cands := ScoreCandidates(query, "", year, mediaType, hits, s.Client().ImageURL)
				if len(cands) > 0 {
					return cands, nil
				}
				continue
			}
			p, ok := s.MetadataProvider(id)
			if !ok || !providerAvailable(p) {
				continue
			}
			req := MetadataSearchRequest{
				Query:     strings.TrimSpace(query),
				Year:      year,
				ItemType:  metaTubeItemType,
				LibraryID: libraryID,
				Language:  s.GetConfig().Language,
			}
			hits, err := p.Search(ctx, req)
			if err != nil {
				lastErr = err
				continue
			}
			cands := ScoreMetadataCandidates(query, "", year, mediaType, id, hits)
			if len(cands) > 0 {
				return cands, nil
			}
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, nil
	}
	if source == model.FetcherTMDB {
		if !s.HasCredentials() {
			return nil, errors.New("TMDB credentials not configured")
		}
		hits, err := s.searchTMDB(ctx, strings.TrimSpace(query), year, mediaType)
		if err != nil {
			return nil, err
		}
		return ScoreCandidates(query, "", year, mediaType, hits, s.Client().ImageURL), nil
	}
	p, ok := s.MetadataProvider(source)
	if !ok {
		return nil, fmt.Errorf("unknown metadata provider: %s", source)
	}
	if !providerAvailable(p) {
		return nil, fmt.Errorf("metadata provider %q is not available", source)
	}
	req := MetadataSearchRequest{
		Query:     strings.TrimSpace(query),
		Year:      year,
		ItemType:  metaTubeItemType,
		LibraryID: libraryID,
		Language:  s.GetConfig().Language,
	}
	hits, err := p.Search(ctx, req)
	if err != nil {
		return nil, err
	}
	return ScoreMetadataCandidates(query, "", year, mediaType, source, hits), nil
}

func (s *Service) applyMetadataResult(ctx context.Context, item *model.Item, providerID string, result *MetadataResult, imageOverride []string, overwriteCache bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if item == nil || result == nil {
		return errors.New("empty metadata result")
	}
	providerID = normalizeProviderID(providerID)
	if providerID == "" {
		providerID = normalizeProviderID(result.Provider)
	}
	if isMetaTubeProviderID(providerID) && !metaTubeSupportsItemType(item.Type) {
		return fmt.Errorf("MetaTube 仅支持 Movie 类型，不支持 %q", strings.TrimSpace(item.Type))
	}
	cfg := s.GetConfig()
	opts, _ := s.libraryMetadataOptions(item.LibraryID)
	locks := s.GetLockedFields(item.ID)
	isLocked := func(field string) bool { return locks[strings.ToLower(field)] }

	originalItem := *item
	titleWritten := false
	if title := strings.TrimSpace(result.Title); title != "" {
		if !isLocked("name") {
			item.Name = title
			titleWritten = true
			if !isLocked("sort_name") {
				item.SortName = scanner.BuildSortName(item.Name)
			}
		}
	}
	if orig := strings.TrimSpace(result.OriginalTitle); orig != "" && !isLocked("original_name") {
		item.OriginalName = orig
	}
	item.PinyinInitials = scanner.PinyinInitials(item.Name + " " + item.OriginalName)
	if overview := strings.TrimSpace(result.Overview); overview != "" && !isLocked("overview") {
		item.Overview = overview
	}
	if tagline := strings.TrimSpace(result.Tagline); tagline != "" && !isLocked("tagline") {
		item.Tagline = tagline
	}
	if d := strings.TrimSpace(result.ReleaseDate); d != "" {
		if !isLocked("premiere_date") {
			item.PremiereDate = d
		}
		if !isLocked("year") && len(d) >= 4 {
			if y, err := strconv.Atoi(d[:4]); err == nil && y > 1900 {
				item.Year = y
			}
		}
	}
	if result.Rating > 0 && !isLocked("community_rating") {
		item.CommunityRating = result.Rating
	}
	if item.RuntimeTicks == 0 && result.RuntimeMinutes > 0 {
		item.RuntimeTicks = int64(result.RuntimeMinutes) * 60 * 1e7
	}
	if item.OriginalName == "" && !isLocked("original_name") && result.Title != "" {
		item.OriginalName = strings.TrimSpace(result.Title)
	}

	pids := decodeProviderIDsMap(item.ProviderIDsJSON)
	for k, v := range result.ProviderIDs {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			pids[k] = v
		}
	}
	if providerID == model.FetcherMetaTube {
		ref := strings.TrimSpace(pids["MetaTube"])
		if ref == "" {
			ref = strings.TrimSpace(result.ProviderItemID)
		}
		if ref == "" {
			ref = providerItemRefFromPIDs(pids, model.FetcherMetaTube)
		}
		if ref != "" {
			pids["MetaTube"] = ref
		}
	} else if providerID != "" {
		key := providerIDKey(providerID)
		ref := strings.TrimSpace(result.ProviderItemID)
		if ref == "" {
			ref = providerItemRefFromPIDs(pids, providerID)
		}
		if ref != "" {
			pids[key] = ref
		}
	}
	if b, err := json.Marshal(pids); err == nil {
		item.ProviderIDsJSON = string(b)
	}

	if !isLocked("studios") {
		existing := []string{}
		if strings.TrimSpace(item.StudiosJSON) != "" {
			_ = json.Unmarshal([]byte(item.StudiosJSON), &existing)
		}
		seen := make(map[string]bool, len(existing))
		for _, st := range existing {
			if n := strings.TrimSpace(st); n != "" {
				seen[strings.ToLower(n)] = true
			}
		}
		changed := false
		for _, candidate := range []string{result.Maker, result.Label, result.Series} {
			n := strings.TrimSpace(candidate)
			if n == "" || seen[strings.ToLower(n)] {
				continue
			}
			seen[strings.ToLower(n)] = true
			existing = append(existing, n)
			changed = true
		}
		if changed {
			if b, err := json.Marshal(existing); err == nil {
				item.StudiosJSON = string(b)
			}
		}
	}

	collectionChanged := false
	if !isLocked("collection") && opts.AutoAddToCollection {
		if name := strings.TrimSpace(result.CollectionName); name != "" && item.CollectionName != name {
			item.CollectionName = name
			collectionChanged = true
		}
	}

	var titleState TitleOrganizeState
	saveTitleState := false
	if providerID == model.FetcherMetaTube && titleWritten {
		if state, ok := TitleOrganizeStateFromExtra(result.Extra); ok {
			titleState = state
			saveTitleState = true
		}
	}
	var genreNames []string
	if !isLocked("genres") && len(result.Genres) > 0 {
		seenGenres := make(map[string]struct{}, len(result.Genres))
		for _, g := range result.Genres {
			n := strings.TrimSpace(g)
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
	if err := ctx.Err(); err != nil {
		*item = originalItem
		return err
	}
	if err := s.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		tx = tx.WithContext(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := tx.Save(item).Error; err != nil {
			return err
		}
		if saveTitleState {
			if err := SaveTitleOrganizeStateTx(tx, item.ID, titleState); err != nil {
				return err
			}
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

		if len(genreNames) > 0 {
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

		if !isLocked("people") && len(result.People) > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := tx.Where("item_id = ?", item.ID).Delete(&model.ItemPerson{}).Error; err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			now := time.Now().UTC()
			type personRoleKey struct{ personID, roleType string }
			resolvedLinks := make([]model.ItemPerson, 0, len(result.People))
			linkIndex := make(map[personRoleKey]int, len(result.People))
			idx := 0
			for _, p := range result.People {
				if err := ctx.Err(); err != nil {
					return err
				}
				if idx >= 30 {
					break
				}
				name := strings.TrimSpace(p.Name)
				if name == "" {
					continue
				}
				pid := scanner.StableID("person", strings.ToLower(name))
				roleType := strings.TrimSpace(p.RoleType)
				if roleType == "" {
					roleType = "Actor"
				}
				incomingPIDs := map[string]string{}
				for k, v := range p.ProviderIDs {
					key := strings.TrimSpace(k)
					val := strings.TrimSpace(v)
					if key != "" && val != "" {
						incomingPIDs[key] = val
					}
				}
				locsJSON := ""
				if len(p.ProductionLocations) > 0 {
					b, err := json.Marshal(p.ProductionLocations)
					if err != nil {
						return err
					}
					locsJSON = string(b)
				}
				existing, found, err := findPersonForUpsertWithDB(tx, ctx, pid, name)
				if err != nil {
					return err
				}
				if found {
					pid = existing.ID
					updates := map[string]any{"name": name, "updated_at": now}
					if v := strings.TrimSpace(p.Overview); v != "" {
						updates["overview"] = v
					}
					if v := strings.TrimSpace(p.PremiereDate); v != "" {
						updates["premiere_date"] = v
					}
					if len(incomingPIDs) > 0 {
						updates["provider_ids_json"] = mergeProviderIDsJSON(existing.ProviderIDsJSON, incomingPIDs)
					}
					if locsJSON != "" {
						updates["production_locations_json"] = locsJSON
					}
					if providerID != "" {
						updates["metadata_source"] = providerID
					}
					if err := ctx.Err(); err != nil {
						return err
					}
					if err := tx.Model(&model.Person{}).Where("id = ?", pid).Updates(updates).Error; err != nil {
						return err
					}
				} else {
					providerIDsJSON := ""
					if len(incomingPIDs) > 0 {
						providerIDsJSON = mergeProviderIDsJSON("", incomingPIDs)
					}
					if err := ctx.Err(); err != nil {
						return err
					}
					if err := tx.Create(&model.Person{
						ID:                      pid,
						Name:                    name,
						Overview:                strings.TrimSpace(p.Overview),
						PremiereDate:            strings.TrimSpace(p.PremiereDate),
						ProductionLocationsJSON: locsJSON,
						ProviderIDsJSON:         providerIDsJSON,
						MetadataSource:          providerID,
						UpdatedAt:               now,
					}).Error; err != nil {
						return err
					}
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				link := model.ItemPerson{
					ItemID:   item.ID,
					PersonID: pid,
					RoleType: roleType,
					RoleName: strings.TrimSpace(p.RoleName),
					SortIdx:  idx,
				}
				key := personRoleKey{personID: pid, roleType: roleType}
				if existingIdx, ok := linkIndex[key]; ok {
					resolvedLinks[existingIdx].RoleName = mergeRoleName(resolvedLinks[existingIdx].RoleName, link.RoleName)
				} else {
					linkIndex[key] = len(resolvedLinks)
					resolvedLinks = append(resolvedLinks, link)
				}
				idx++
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
		}
		return ctx.Err()
	}); err != nil {
		*item = originalItem
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	if saveTitleState {
		SyncTitleOrganizeStateCache(s.db, item.ID, titleState)
	}

	imageOrder := imageOverride
	if imageOrder == nil {
		imageOrder = orderedFetcherIDs(opts.ImageFetchers, opts.ImageFetcherOrder)
	}
	s.applyImageFetchers(ctx, item, opts, providerID, result, nil, imageOrder, overwriteCache)

	if err := ctx.Err(); err != nil {
		return err
	}
	if collectionChanged {
		_, _ = collections.AutoCollect(s.db)
	}
	if cfg.WriteNFO {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.WriteItemNFOCtx(ctx, item); err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

func (s *Service) isProviderCacheImage(path string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if cleaned == "" || cleaned == "." {
		return false
	}
	base := strings.TrimSpace(s.dataDir)
	if base == "" {
		base = filepath.Join(".", "data")
	}
	cacheDir := filepath.Clean(filepath.Join(base, "metadata", "images"))
	rel, err := filepath.Rel(cacheDir, cleaned)
	if err != nil {
		return false
	}
	return rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".."
}

func (s *Service) canWriteProviderImage(ctx context.Context, itemID, kind string, index int, overwriteCache bool) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}
	var existing model.ItemImage
	if err := s.db.Gorm.WithContext(ctx).Where("item_id = ? AND kind = ? AND index_num = ?", itemID, kind, index).First(&existing).Error; err == nil {
		switch existing.SourceType {
		case "upload":
			return false
		case "local":
			if !s.isProviderCacheImage(existing.SourceRef) {
				return false
			}
			return overwriteCache
		}
	}
	return true
}

func (s *Service) resolveProviderImageRef(ctx context.Context, item *model.Item, pids map[string]string, mediaType, imgID, providerID string, result *MetadataResult, cfg TMDBConfig) (string, bool, error) {
	norm := normalizeProviderID(imgID)
	if isMetaTubeProviderID(norm) && !metaTubeSupportsItemType(item.Type) {
		return "", false, nil
	}
	if result != nil && norm == normalizeProviderID(result.Provider) {
		if ref := strings.TrimSpace(result.ProviderItemID); ref != "" {
			return ref, true, nil
		}
	}
	if ref := providerItemRefFromPIDs(pids, norm); ref != "" {
		return ref, true, nil
	}
	mp, ok := s.MetadataProvider(norm)
	if !ok || !providerAvailable(mp) {
		return "", false, nil
	}
	hits, err := s.searchProvider(ctx, mp, norm, item, mediaType)
	if err != nil {
		return "", false, err
	}
	cands := ScoreMetadataCandidates(item.Name, item.OriginalName, item.Year, mediaType, norm, hits)
	if len(cands) > 0 && isUnambiguousCandidates(cands, cfg.AutoThreshold) && strings.TrimSpace(cands[0].ExternalID) != "" {
		return strings.TrimSpace(cands[0].ExternalID), true, nil
	}
	return "", false, nil
}

type imageApplyOutcome struct {
	Saved           int
	IdentityKnown   bool
	IdentityUnknown bool
	RemoteFailed    bool
	NoWriteNeeded   bool
	Err             error
}

func (s *Service) applyImageFetchers(ctx context.Context, item *model.Item, opts model.LibraryMetadataOptions, providerID string, result *MetadataResult, tmdbDetail *TMDBDetail, imageOrder []string, overwriteCache bool) int {
	return s.applyImageFetchersDetailed(ctx, item, opts, providerID, result, tmdbDetail, imageOrder, overwriteCache).Saved
}

func (s *Service) applyImageFetchersDetailed(ctx context.Context, item *model.Item, opts model.LibraryMetadataOptions, providerID string, result *MetadataResult, tmdbDetail *TMDBDetail, imageOrder []string, overwriteCache bool) imageApplyOutcome {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return imageApplyOutcome{RemoteFailed: true, Err: err}
	}
	var outcome imageApplyOutcome
	if item == nil {
		return outcome
	}
	if imageOrder == nil {
		imageOrder = orderedFetcherIDs(opts.ImageFetchers, opts.ImageFetcherOrder)
	}
	if len(imageOrder) == 0 {
		return outcome
	}
	cfg := s.GetConfig()
	pids := decodeProviderIDsMap(item.ProviderIDsJSON)
	mediaType := "movie"
	if item.Type == "Series" {
		mediaType = "tv"
	}
	for _, kind := range []string{"primary", "backdrop", "thumb"} {
		canon := canonicalImageKind(kind)
		kindSaved := 0
		for _, rawID := range imageOrder {
			imgID := normalizeProviderID(rawID)
			if imgID == "" || isLocalImageFetcher(imgID) {
				continue
			}
			if isMetaTubeProviderID(imgID) && !metaTubeSupportsItemType(item.Type) {
				continue
			}
			if imgID == model.FetcherTMDB {
				if !s.HasCredentials() {
					continue
				}
				if canon != "Primary" && canon != "Backdrop" {
					continue
				}
				tmdbID := 0
				if tmdbDetail != nil {
					outcome.IdentityKnown = true
				}
				if ref := providerItemRefFromPIDs(pids, model.FetcherTMDB); ref != "" {
					tmdbID, _ = strconv.Atoi(ref)
				}
				if tmdbID <= 0 && result != nil && normalizeProviderID(result.Provider) == model.FetcherTMDB {
					tmdbID, _ = strconv.Atoi(strings.TrimSpace(result.ProviderItemID))
				}
				if tmdbID <= 0 && providerID == model.FetcherTMDB && result != nil {
					tmdbID, _ = strconv.Atoi(strings.TrimSpace(result.ProviderItemID))
				}
				if tmdbID > 0 {
					outcome.IdentityKnown = true
				}
				if err := ctx.Err(); err != nil {
					outcome.Err = err
					outcome.RemoteFailed = true
					return outcome
				}
				if !s.canWriteProviderImage(ctx, item.ID, canon, 0, overwriteCache) {
					continue
				}
				detail := tmdbDetail
				if detail == nil {
					if tmdbID <= 0 {
						hits, err := s.searchTMDB(ctx, strings.TrimSpace(item.Name), item.Year, mediaType)
						if err != nil {
							outcome.RemoteFailed = true
							if outcome.Err == nil {
								outcome.Err = err
							}
							continue
						}
						cands := ScoreCandidates(item.Name, item.OriginalName, item.Year, mediaType, hits, s.Client().ImageURL)
						if len(cands) > 0 && isUnambiguousCandidates(cands, cfg.AutoThreshold) {
							tmdbID = cands[0].ProviderID
							outcome.IdentityKnown = true
						}
					}
					if tmdbID <= 0 {
						outcome.IdentityUnknown = true
						continue
					}
					d, err := s.Client().FetchDetailEnhanced(ctx, mediaType, tmdbID, s.EffectiveEnhanceConfig())
					if err != nil || d == nil {
						if err == nil {
							err = errors.New("TMDB detail is empty")
						}
						outcome.RemoteFailed = true
						if outcome.Err == nil {
							outcome.Err = err
						}
						continue
					}
					detail = d
				}
				remoteURL := ""
				switch strings.ToLower(kind) {
				case "primary":
					if strings.TrimSpace(detail.PosterPath) != "" {
						remoteURL = s.Client().ImageURL("w780", detail.PosterPath)
					}
				case "backdrop":
					if strings.TrimSpace(detail.BackdropPath) != "" {
						remoteURL = s.Client().ImageURL("w1280", detail.BackdropPath)
					}
				}
				if remoteURL != "" {
					if s.upsertRemoteImageIfMissingWithOptionsContext(ctx, item.ID, canon, remoteURL, overwriteCache) {
						outcome.Saved++
						kindSaved++
					} else if s.canWriteProviderImage(ctx, item.ID, canon, 0, overwriteCache) {
						outcome.RemoteFailed = true
						if outcome.Err == nil {
							outcome.Err = errors.New("save TMDB image failed")
						}
					}
				}
				if kindSaved > 0 {
					break
				}
				continue
			}
			imgP, ok := s.ImageProvider(imgID)
			if !ok || !providerAvailable(imgP) {
				continue
			}
			explicitRef := ""
			if result != nil && imgID == normalizeProviderID(result.Provider) {
				explicitRef = strings.TrimSpace(result.ProviderItemID)
			}
			if explicitRef == "" {
				explicitRef = providerItemRefFromPIDs(pids, imgID)
			}
			if err := ctx.Err(); err != nil {
				outcome.Err = err
				outcome.RemoteFailed = true
				return outcome
			}
			canWrite := s.canWriteProviderImage(ctx, item.ID, canon, 0, overwriteCache)
			ref := explicitRef
			if ref != "" {
				outcome.IdentityKnown = true
				if !canWrite {
					continue
				}
			} else {
				if !canWrite {
					continue
				}
				resolvedRef, known, err := s.resolveProviderImageRef(ctx, item, pids, mediaType, imgID, providerID, result, cfg)
				if err != nil {
					outcome.RemoteFailed = true
					if outcome.Err == nil {
						outcome.Err = err
					}
					continue
				}
				if resolvedRef == "" {
					outcome.IdentityUnknown = true
					continue
				}
				ref = resolvedRef
				if known {
					outcome.IdentityKnown = true
				}
			}
			imgs, err := imgP.FetchImages(ctx, ProviderImageRequest{
				Provider:       imgID,
				ProviderItemID: ref,
				ItemID:         item.ID,
				LibraryID:      item.LibraryID,
				ItemType:       item.Type,
				Language:       cfg.Language,
				Kind:           kind,
			})
			if err != nil {
				outcome.RemoteFailed = true
				if outcome.Err == nil {
					outcome.Err = err
				}
				continue
			}
			if len(imgs) == 0 {
				continue
			}
			for idx, im := range imgs {
				if idx > 0 && !s.canWriteProviderImage(ctx, item.ID, canon, idx, overwriteCache) {
					continue
				}
				if err := s.saveProviderImageLocal(ctx, item.ID, canon, idx, im); err != nil {
					outcome.RemoteFailed = true
					if outcome.Err == nil {
						outcome.Err = err
					}
					continue
				}
				outcome.Saved++
				kindSaved++
			}
			if kindSaved > 0 {
				break
			}
		}
	}
	if outcome.Saved == 0 && !outcome.IdentityUnknown && !outcome.RemoteFailed {
		outcome.NoWriteNeeded = true
	}
	if outcome.IdentityKnown {
		outcome.IdentityUnknown = false
	}
	return outcome
}

func (s *Service) applyProviderImages(ctx context.Context, item *model.Item, providerID string, result *MetadataResult, imageOrder []string) int {
	if item == nil {
		return 0
	}
	opts, _ := s.libraryMetadataOptions(item.LibraryID)
	return s.applyImageFetchers(ctx, item, opts, providerID, result, nil, imageOrder, false)
}

func imageExtFromContentType(contentType string) string {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if idx := strings.Index(ct, ";"); idx >= 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	switch ct {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/bmp":
		return ".bmp"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	default:
		return ".jpg"
	}
}

func shortStableID(prefix, value string) string {
	id := scanner.StableID(prefix, value)
	if len(id) > 16 {
		return id[:16]
	}
	return id
}

func (s *Service) saveProviderImageLocal(ctx context.Context, itemID, kind string, index int, img ProviderImage) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data := img.Data
	if len(data) == 0 && strings.TrimSpace(img.URL) != "" {
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimSpace(img.URL), nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("download image failed: status %d", resp.StatusCode)
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			return err
		}
		if strings.TrimSpace(img.ContentType) == "" {
			img.ContentType = resp.Header.Get("Content-Type")
		}
	}
	if len(data) == 0 {
		return errors.New("empty image data")
	}
	ct := strings.TrimSpace(img.ContentType)
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	base := strings.TrimSpace(s.dataDir)
	if base == "" {
		base = filepath.Join(".", "data")
	}
	dir := filepath.Join(base, "metadata", "images", shortStableID("item", itemID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	kindCanon := canonicalImageKind(kind)
	filename := fmt.Sprintf("%s_%d%s", strings.ToLower(kindCanon), index, imageExtFromContentType(ct))
	path := filepath.Join(dir, filename)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	now := time.Now().UTC()
	imgID := scanner.StableID("img", itemID+"|"+kindCanon+"|"+strconv.Itoa(index))
	sum := sha256.Sum256(data)
	tag := fmt.Sprintf("%x", sum[:8])
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.db.Gorm.WithContext(ctx).Save(&model.ItemImage{
		ID:         imgID,
		ItemID:     itemID,
		Kind:       kindCanon,
		IndexNum:   index,
		SourceType: "local",
		SourceRef:  path,
		Tag:        tag,
		Width:      img.Width,
		Height:     img.Height,
		UpdatedAt:  now,
	}).Error
}
