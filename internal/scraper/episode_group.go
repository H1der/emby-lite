package scraper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
)

const LocalEpisodeGroupFileName = "episodegroup.json"

// TMDBEpisodeGroup matches TMDB /tv/episode_group/{id} JSON & MediaInfoKeeper's episodegroup.json.
type TMDBEpisodeGroup struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	Description  string                  `json:"description,omitempty"`
	EpisodeCount int                     `json:"episode_count,omitempty"`
	GroupCount   int                     `json:"group_count,omitempty"`
	Type         int                     `json:"type,omitempty"`
	Groups       []TMDBEpisodeGroupEntry `json:"groups"`
}

type TMDBEpisodeGroupEntry struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Order    int           `json:"order"`
	Locked   bool          `json:"locked,omitempty"`
	Episodes []TMDBEpisode `json:"episodes"`
}

// MissingEpisode describes an episode present in TMDB (or its Episode Group) but missing locally.
type MissingEpisode struct {
	SeriesID      string `json:"series_id"`
	SeriesName    string `json:"series_name"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	Name          string `json:"name"`
	Overview      string `json:"overview,omitempty"`
	PremiereDate  string `json:"premiere_date,omitempty"`
	StillURL      string `json:"still_url,omitempty"`
	Aired         bool   `json:"aired"`
}

// GetEpisodeGroup fetches a TMDB Episode Group by ID with language fallback support.
func (c *TMDBClient) GetEpisodeGroup(ctx context.Context, groupID, lang string) (*TMDBEpisodeGroup, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil, errors.New("empty episode group id")
	}
	if strings.TrimSpace(lang) == "" {
		lang = c.cfg.Language
	}
	params := url.Values{}
	params.Set("language", lang)
	cacheKey := fmt.Sprintf("episode_group:%s:%s", groupID, lang)
	var eg TMDBEpisodeGroup
	if err := c.getJSON(ctx, cacheKey, cacheTTLDetail, "/tv/episode_group/"+url.PathEscape(groupID), params, &eg); err != nil {
		return nil, err
	}
	return &eg, nil
}

// LoadOrFetchEpisodeGroup resolves the active TMDBEpisodeGroup for a Series:
// 1. If EnableLocalEpisodeGroup is enabled, checks <series.DirPath>/episodegroup.json then <dataDir>/episodegroups/<seriesId>.json.
// 2. If ProviderIDs["TmdbEg"] is set, fetches from TMDB (with fallback languages) and writes local episodegroup.json when enabled (falling back to dataDir on :ro).
func (s *Service) LoadOrFetchEpisodeGroup(ctx context.Context, series *model.Item, client *TMDBClient, enh EnhanceConfig) (*TMDBEpisodeGroup, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if series == nil || !enh.EnableMovieDbEpisodeGroup {
		return nil, nil
	}

	localPaths := s.episodeGroupCandidatePaths(series)
	if enh.EnableLocalEpisodeGroup {
		for _, p := range localPaths {
			if raw, err := os.ReadFile(p); err == nil && len(raw) > 0 {
				var eg TMDBEpisodeGroup
				if json.Unmarshal(raw, &eg) == nil && len(eg.Groups) > 0 {
					return &eg, nil
				}
			}
		}
	}

	pids := parseProviderIDsMap(series.ProviderIDsJSON)
	groupID := strings.TrimSpace(pids["tmdbeg"])
	if groupID == "" || client == nil || !client.HasCredentials() {
		return nil, nil
	}

	eg, err := client.GetEpisodeGroup(ctx, groupID, client.cfg.Language)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, err
	}

	// Fill missing Chinese episode titles/overviews from fallback languages if enabled.
	if enh.EnableAlternativeTitleFallback && wantsChineseLanguage(client.cfg.Language) {
		for _, fbLang := range enh.FallbackLanguages {
			if strings.EqualFold(fbLang, client.cfg.Language) {
				continue
			}
			fb, fbErr := client.GetEpisodeGroup(ctx, groupID, fbLang)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if fbErr != nil || fb == nil {
				continue
			}
			mergeEpisodeGroupFallback(eg, fb)
		}
	}
	if enh.BlockNonFallbackLanguage && wantsChineseLanguage(client.cfg.Language) {
		for gi := range eg.Groups {
			for ei := range eg.Groups[gi].Episodes {
				if !ContainsChinese(eg.Groups[gi].Episodes[ei].Overview) {
					eg.Groups[gi].Episodes[ei].Overview = ""
				}
			}
		}
	}

	// Persist local episodegroup.json when enabled (auto-fallback to DATA_DIR on read-only media mount).
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if enh.EnableLocalEpisodeGroup && len(eg.Groups) > 0 {
		s.saveLocalEpisodeGroup(series, eg)
	}
	return eg, nil
}

func (s *Service) episodeGroupCandidatePaths(series *model.Item) []string {
	var paths []string
	if dir := strings.TrimSpace(series.DirPath); dir != "" {
		paths = append(paths, filepath.Join(dir, LocalEpisodeGroupFileName))
	}
	if fb := s.episodeGroupFallbackPath(series.ID); fb != "" {
		paths = append(paths, fb)
	}
	return paths
}

func (s *Service) episodeGroupFallbackPath(seriesID string) string {
	base := strings.TrimSpace(s.dataDir)
	if base == "" {
		base = filepath.Join(".", "data")
	}
	return filepath.Join(base, "episodegroups", seriesID+".json")
}

func (s *Service) saveLocalEpisodeGroup(series *model.Item, eg *TMDBEpisodeGroup) {
	payload, err := json.MarshalIndent(eg, "", "  ")
	if err != nil {
		return
	}
	if dir := strings.TrimSpace(series.DirPath); dir != "" {
		target := filepath.Join(dir, LocalEpisodeGroupFileName)
		if s.onFSChangeBegin != nil {
			s.onFSChangeBegin(target)
		}
		writeErr := os.WriteFile(target, payload, 0o644)
		if s.onFSChangeEnd != nil {
			s.onFSChangeEnd(target, false)
		}
		if writeErr == nil {
			return
		}
		slog.Warn("series dir not writable for episodegroup.json, falling back to data_dir", "path", target, "err", writeErr)
	}
	fb := s.episodeGroupFallbackPath(series.ID)
	if err := os.MkdirAll(filepath.Dir(fb), 0o755); err == nil {
		_ = os.WriteFile(fb, payload, 0o644)
	}
}

func mergeEpisodeGroupFallback(primary, fb *TMDBEpisodeGroup) {
	fbGroups := make(map[int]TMDBEpisodeGroupEntry, len(fb.Groups))
	for _, g := range fb.Groups {
		fbGroups[g.Order] = g
	}
	for gi := range primary.Groups {
		g := &primary.Groups[gi]
		fbg, ok := fbGroups[g.Order]
		if !ok {
			continue
		}
		if !ContainsChinese(g.Name) && ContainsChinese(fbg.Name) {
			g.Name = fbg.Name
		}
		fbEps := make(map[int]TMDBEpisode, len(fbg.Episodes))
		for _, ep := range fbg.Episodes {
			fbEps[ep.Order] = ep
		}
		for ei := range g.Episodes {
			cur := &g.Episodes[ei]
			alt, ok := fbEps[cur.Order]
			if !ok {
				continue
			}
			if (IsPlaceholderEpisodeName(cur.Name) || !ContainsChinese(cur.Name)) &&
				!IsPlaceholderEpisodeName(alt.Name) && ContainsChinese(alt.Name) {
				cur.Name = alt.Name
			}
			if (strings.TrimSpace(cur.Overview) == "" || !ContainsChinese(cur.Overview)) &&
				strings.TrimSpace(alt.Overview) != "" && ContainsChinese(alt.Overview) {
				cur.Overview = alt.Overview
			}
		}
	}
}

// ScrapeSeriesEpisodes updates local Season and Episode metadata & still artwork for a Series
// using its active TMDB Episode Group (if configured) or standard TMDB /tv/{id}/season/{n}.
func (s *Service) ScrapeSeriesEpisodes(ctx context.Context, series *model.Item, replaceImages bool) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if s.db == nil || series == nil || series.Type != "Series" {
		return 0, nil
	}
	wantMeta, wantImages := s.libraryTMDBFlags(series.LibraryID)
	if !wantMeta && !wantImages {
		return 0, nil
	}
	client := s.Client()
	if !client.HasCredentials() {
		return 0, errors.New("TMDB credentials not configured")
	}
	pids := parseProviderIDsMap(series.ProviderIDsJSON)
	tmdbID, _ := strconv.Atoi(pids["tmdb"])
	enh := s.EffectiveEnhanceConfig()

	eg, egErr := s.LoadOrFetchEpisodeGroup(ctx, series, client, enh)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if egErr != nil && eg == nil {
		slog.Debug("episode group unavailable, falling back to standard seasons", "series_id", series.ID, "err", egErr)
	}
	if eg == nil && tmdbID <= 0 {
		return 0, nil
	}

	// Build lookup map[seasonNum]map[episodeNum]TMDBEpisode
	epLookup := make(map[int]map[int]TMDBEpisode)
	seasonNames := make(map[int]string)

	if eg != nil && len(eg.Groups) > 0 {
		for _, grp := range eg.Groups {
			sn := grp.Order
			if sn <= 0 {
				continue
			}
			seasonNames[sn] = grp.Name
			if epLookup[sn] == nil {
				epLookup[sn] = make(map[int]TMDBEpisode, len(grp.Episodes))
			}
			for idx, ep := range grp.Episodes {
				epNum := ep.Order + 1
				if epNum <= 0 {
					epNum = idx + 1
				}
				epLookup[sn][epNum] = ep
			}
		}
	} else {
		var seasonNums []int
		_ = s.db.Read().WithContext(ctx).Model(&model.Item{}).
			Where("series_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL", series.ID).
			Distinct("season_num").
			Pluck("season_num", &seasonNums).Error
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		for _, sn := range seasonNums {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			sd, err := client.FetchSeasonDetailEnhanced(ctx, tmdbID, sn, enh)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return 0, ctxErr
			}
			if err != nil || sd == nil {
				continue
			}
			seasonNames[sn] = sd.Name
			if epLookup[sn] == nil {
				epLookup[sn] = make(map[int]TMDBEpisode, len(sd.Episodes))
			}
			for _, ep := range sd.Episodes {
				epLookup[sn][ep.EpisodeNumber] = ep
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return 0, err
	}
	// Update Season names if unlocked
	if wantMeta && len(seasonNames) > 0 {
		var seasons []model.Item
		if err := s.db.Gorm.WithContext(ctx).Where("series_id = ? AND type = 'Season' AND soft_deleted_at IS NULL", series.ID).Find(&seasons).Error; err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return 0, ctxErr
			}
		}
		for i := range seasons {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			sn := &seasons[i]
			if name := strings.TrimSpace(seasonNames[sn.SeasonNum]); name != "" {
				locks := s.GetLockedFields(sn.ID)
				if !locks["name"] && sn.Name != name {
					sn.Name = name
					if err := s.db.Gorm.WithContext(ctx).Model(sn).Update("name", name).Error; err != nil {
						if ctxErr := ctx.Err(); ctxErr != nil {
							return 0, ctxErr
						}
					}
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	// Update local episodes
	var episodes []model.Item
	if err := s.db.Gorm.WithContext(ctx).Where("series_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL", series.ID).Find(&episodes).Error; err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, ctxErr
		}
		return 0, err
	}

	updated := 0
	for i := range episodes {
		if err := ctx.Err(); err != nil {
			return updated, err
		}
		ep := &episodes[i]
		m, ok := epLookup[ep.SeasonNum][ep.EpisodeNum]
		if !ok {
			continue
		}
		locks := s.GetLockedFields(ep.ID)
		changed := false
		if wantMeta {
			if !locks["name"] && strings.TrimSpace(m.Name) != "" && !IsPlaceholderEpisodeName(m.Name) {
				ep.Name = strings.TrimSpace(m.Name)
				if !locks["sort_name"] {
					ep.SortName = scanner.BuildSortName(ep.Name)
				}
				ep.PinyinInitials = scanner.PinyinInitials(ep.Name)
				changed = true
			}
			if !locks["overview"] && strings.TrimSpace(m.Overview) != "" {
				ep.Overview = strings.TrimSpace(m.Overview)
				changed = true
			}
			if !locks["premiere_date"] && strings.TrimSpace(m.AirDate) != "" {
				ep.PremiereDate = strings.TrimSpace(m.AirDate)
				changed = true
			}
			if !locks["community_rating"] && m.VoteAverage > 0 {
				ep.CommunityRating = m.VoteAverage
				changed = true
			}
			if ep.RuntimeTicks == 0 && m.Runtime > 0 {
				ep.RuntimeTicks = int64(m.Runtime) * 60 * 1e7
				changed = true
			}
			if changed {
				if err := ctx.Err(); err != nil {
					return updated, err
				}
				if err := s.db.Gorm.WithContext(ctx).Save(ep).Error; err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return updated, ctxErr
					}
					slog.Warn("failed to update episode metadata", "episode_id", ep.ID, "err", err)
				}
			}
		}
		if wantImages && strings.TrimSpace(m.StillPath) != "" {
			if err := ctx.Err(); err != nil {
				return updated, err
			}
			if replaceImages {
				if err := s.db.Gorm.WithContext(ctx).Where("item_id = ? AND kind = 'Primary' AND source_type = 'remote'", ep.ID).Delete(&model.ItemImage{}).Error; err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return updated, ctxErr
					}
				}
			}
			if err := ctx.Err(); err != nil {
				return updated, err
			}
			s.upsertRemoteImageIfMissingContext(ctx, ep.ID, "Primary", client.ImageURL("w780", m.StillPath))
			if err := ctx.Err(); err != nil {
				return updated, err
			}
			changed = true
		}
		if changed {
			updated++
			if hook := s.testHookAfterEpisodeWrite; hook != nil {
				hook(ep.ID)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return updated, err
	}
	if updated > 0 {
		s.db.BumpLibraryRevision()
	}
	return updated, nil
}

// FindMissingEpisodesForSeries returns TMDB / EpisodeGroup episodes missing from a local TV Series.
func (s *Service) FindMissingEpisodesForSeries(ctx context.Context, series *model.Item, includeUnaired bool) ([]MissingEpisode, error) {
	if s.db == nil || series == nil || series.Type != "Series" {
		return []MissingEpisode{}, nil
	}
	enh := s.EffectiveEnhanceConfig()
	if !enh.EnableMissingEpisodesEnhance {
		return []MissingEpisode{}, nil
	}

	client := s.Client()
	pids := parseProviderIDsMap(series.ProviderIDsJSON)
	tmdbID, _ := strconv.Atoi(pids["tmdb"])

	eg, _ := s.LoadOrFetchEpisodeGroup(ctx, series, client, enh)
	if eg == nil && (tmdbID <= 0 || !client.HasCredentials()) {
		return []MissingEpisode{}, nil
	}

	// Collect existing local (season, episode) pairs
	type epKey struct{ s, e int }
	var localRows []struct {
		SeasonNum  int
		EpisodeNum int
	}
	_ = s.db.Read().Model(&model.Item{}).
		Select("season_num, episode_num").
		Where("series_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL", series.ID).
		Scan(&localRows).Error
	present := make(map[epKey]bool, len(localRows))
	for _, r := range localRows {
		present[epKey{r.SeasonNum, r.EpisodeNum}] = true
	}

	today := time.Now().UTC().Format("2006-01-02")
	var missing []MissingEpisode

	appendIfMissing := func(sn, en int, ep TMDBEpisode) {
		if sn <= 0 || en <= 0 || present[epKey{sn, en}] {
			return
		}
		aired := ep.AirDate != "" && ep.AirDate <= today
		if !includeUnaired && !aired {
			return
		}
		still := ""
		if strings.TrimSpace(ep.StillPath) != "" {
			still = client.ImageURL("w500", ep.StillPath)
		}
		missing = append(missing, MissingEpisode{
			SeriesID:      series.ID,
			SeriesName:    series.Name,
			SeasonNumber:  sn,
			EpisodeNumber: en,
			Name:          strings.TrimSpace(ep.Name),
			Overview:      strings.TrimSpace(ep.Overview),
			PremiereDate:  strings.TrimSpace(ep.AirDate),
			StillURL:      still,
			Aired:         aired,
		})
	}

	if eg != nil && len(eg.Groups) > 0 {
		for _, grp := range eg.Groups {
			sn := grp.Order
			for idx, ep := range grp.Episodes {
				en := ep.Order + 1
				if en <= 0 {
					en = idx + 1
				}
				appendIfMissing(sn, en, ep)
			}
		}
	} else {
		detail, err := client.TVDetail(ctx, tmdbID)
		if err != nil {
			return nil, err
		}
		for _, sm := range detail.Seasons {
			if sm.SeasonNumber <= 0 {
				continue
			}
			if ctx.Err() != nil {
				return missing, ctx.Err()
			}
			sd, err := client.FetchSeasonDetailEnhanced(ctx, tmdbID, sm.SeasonNumber, enh)
			if err != nil || sd == nil {
				continue
			}
			for _, ep := range sd.Episodes {
				appendIfMissing(sm.SeasonNumber, ep.EpisodeNumber, ep)
			}
		}
	}

	sort.Slice(missing, func(i, j int) bool {
		if missing[i].SeasonNumber != missing[j].SeasonNumber {
			return missing[i].SeasonNumber < missing[j].SeasonNumber
		}
		return missing[i].EpisodeNumber < missing[j].EpisodeNumber
	})
	return missing, nil
}

func parseProviderIDsMap(raw string) map[string]string {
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
