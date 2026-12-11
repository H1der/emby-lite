package scraper

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"emby-lite/internal/model"
)

// TMDBCollectionDetail is the subset of TMDB /collection/{id} used for BoxSets.
type TMDBCollectionDetail struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Overview     string `json:"overview"`
	PosterPath   string `json:"poster_path"`
	BackdropPath string `json:"backdrop_path"`
}

// CollectionDetail fetches a TMDB collection (cached in provider_cache like movie details).
func (c *TMDBClient) CollectionDetail(ctx context.Context, id int) (*TMDBCollectionDetail, error) {
	params := url.Values{}
	params.Set("language", c.cfg.Language)
	cacheKey := fmt.Sprintf("detail:collection:%d:%s", id, c.cfg.Language)
	var d TMDBCollectionDetail
	if err := c.getJSON(ctx, cacheKey, cacheTTLDetail, fmt.Sprintf("/collection/%d", id), params, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// SearchCollection searches TMDB collections by name.
func (c *TMDBClient) SearchCollection(ctx context.Context, query string) ([]TMDBCollectionDetail, error) {
	params := url.Values{}
	params.Set("query", query)
	params.Set("language", c.cfg.Language)
	cacheKey := fmt.Sprintf("search:collection:%s:%s", strings.ToLower(strings.TrimSpace(query)), c.cfg.Language)
	var resp struct {
		Results []TMDBCollectionDetail `json:"results"`
	}
	if err := c.getJSON(ctx, cacheKey, cacheTTLSearch, "/search/collection", params, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// RefreshBoxSet fills a collection's TMDB id, overview and poster/backdrop (the
// equivalent of Jellyfin's TmdbBoxSetProvider). Existing overviews and local or
// uploaded artwork are never overwritten. It reports whether anything was written.
func (s *Service) RefreshBoxSet(ctx context.Context, boxSetID string) (bool, error) {
	var item model.Item
	if err := s.db.Gorm.Where("id = ? AND type = ? AND soft_deleted_at IS NULL", boxSetID, "BoxSet").First(&item).Error; err != nil {
		return false, err
	}
	wantMeta, wantImages := s.libraryTMDBFlags(item.LibraryID)
	if !wantMeta && !wantImages {
		return false, nil
	}
	pids := map[string]string{}
	_ = json.Unmarshal([]byte(item.ProviderIDsJSON), &pids)

	client := s.Client()
	tmdbID, _ := strconv.Atoi(strings.TrimSpace(pids["Tmdb"]))
	if tmdbID <= 0 {
		results, err := client.SearchCollection(ctx, item.Name)
		if err != nil {
			return false, err
		}
		for _, r := range results {
			if strings.EqualFold(strings.TrimSpace(r.Name), strings.TrimSpace(item.Name)) {
				tmdbID = r.ID
				break
			}
		}
		if tmdbID <= 0 {
			return false, nil
		}
	}
	detail, err := client.CollectionDetail(ctx, tmdbID)
	if err != nil {
		return false, err
	}

	changed := false
	if wantMeta {
		updates := map[string]any{}
		if pids["Tmdb"] != strconv.Itoa(tmdbID) {
			pids["Tmdb"] = strconv.Itoa(tmdbID)
			if b, err := json.Marshal(pids); err == nil {
				updates["provider_ids_json"] = string(b)
			}
		}
		if strings.TrimSpace(item.Overview) == "" && strings.TrimSpace(detail.Overview) != "" && !s.GetLockedFields(item.ID)["overview"] {
			updates["overview"] = strings.TrimSpace(detail.Overview)
		}
		if len(updates) > 0 {
			if err := s.db.Gorm.Model(&model.Item{}).Where("id = ?", item.ID).Updates(updates).Error; err != nil {
				return false, err
			}
			boxUpdates := map[string]any{}
			if v, ok := updates["provider_ids_json"]; ok {
				boxUpdates["provider_ids_json"] = v
			}
			if v, ok := updates["overview"]; ok {
				boxUpdates["overview"] = v
			}
			if len(boxUpdates) > 0 {
				_ = s.db.Gorm.Model(&model.BoxSet{}).Where("id = ?", item.ID).Updates(boxUpdates).Error
			}
			changed = true
		}
	}
	if wantImages {
		if detail.PosterPath != "" {
			s.upsertRemoteImageIfMissing(item.ID, "Primary", client.ImageURL("w780", detail.PosterPath))
			changed = true
		}
		if detail.BackdropPath != "" {
			s.upsertRemoteImageIfMissing(item.ID, "Backdrop", client.ImageURL("w1280", detail.BackdropPath))
			changed = true
		}
	}
	return changed, nil
}

// RefreshBoxSets refreshes several collections and bumps the library revision once.
func (s *Service) RefreshBoxSets(ctx context.Context, ids []string) int {
	if s == nil || len(ids) == 0 || !s.HasCredentials() {
		return 0
	}
	n := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		if changed, err := s.RefreshBoxSet(ctx, id); err == nil && changed {
			n++
		}
	}
	if n > 0 {
		s.db.BumpLibraryRevision()
	}
	return n
}
