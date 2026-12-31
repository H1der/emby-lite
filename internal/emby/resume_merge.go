package emby

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/model"
)

// resumeMergeRow is a user_data row overlaid on an item. The merged Continue
// Watching view needs both in-progress rows and fully played rows: a played
// episode is the baseline from which the next unplayed episode is derived.
type resumeMergeRow struct {
	ID                 string
	Type               string
	SeriesID           string
	SeasonID           string
	SeasonSeriesID     string
	SeasonNum          int
	EpisodeNum         int
	PositionTicks      int64
	RuntimeTicks       int64
	SourceDurationSecs float64
	Played             bool
	LastPlayedAt       *time.Time
	UpdatedAt          time.Time
}

func (r resumeMergeRow) effectiveRuntimeTicks() int64 {
	if r.RuntimeTicks > 0 {
		return r.RuntimeTicks
	}
	if r.SourceDurationSecs > 0 {
		return int64(r.SourceDurationSecs * 1e7)
	}
	return 0
}

func (r resumeMergeRow) activityTime() time.Time {
	if r.LastPlayedAt != nil && !r.LastPlayedAt.IsZero() {
		return *r.LastPlayedAt
	}
	return r.UpdatedAt
}

type resumeSeriesState struct {
	key       string
	firstOrd  int
	latest    *resumeMergeRow
	playedMax *resumeMergeRow
}

type resumeSelection struct {
	ID    string
	At    time.Time
	Order int
}

func resumeSeriesKey(row resumeMergeRow) string {
	if row.SeriesID != "" {
		return row.SeriesID
	}
	if row.SeasonSeriesID != "" {
		return row.SeasonSeriesID
	}
	if row.SeasonID != "" {
		return "season:" + row.SeasonID
	}
	return ""
}

func episodeComesAfter(cursor, candidate resumeMergeRow) bool {
	if candidate.SeasonNum != cursor.SeasonNum {
		return candidate.SeasonNum > cursor.SeasonNum
	}
	return candidate.EpisodeNum > cursor.EpisodeNum
}

func isPlayedAfter(a, b *resumeMergeRow) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	if a.SeasonNum != b.SeasonNum {
		return a.SeasonNum > b.SeasonNum
	}
	return a.EpisodeNum > b.EpisodeNum
}

// buildResumeDTOsMerged implements Emby's Continue Watching aggregation:
// at most one episode per series, keeping the most recently touched episode
// while it is still being watched, otherwise the first unplayed episode after
// the most recently completed one. Resumable movies are returned as-is. If a
// no further episode, its latest partially watched episode is kept as a fallback.
func (h *Handler) buildResumeDTOsMergedLegacy(r *http.Request, p *auth.Principal, visibleIDs []string, opts resumeQueryOpts) ([]map[string]any, int64) {
	out, total, _ := h.buildResumeDTOsMergedLegacyE(r, p, visibleIDs, opts)
	return out, total
}

func (h *Handler) buildResumeDTOsMergedLegacyE(r *http.Request, p *auth.Principal, visibleIDs []string, opts resumeQueryOpts) ([]map[string]any, int64, error) {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	rows, err := h.loadResumeMergeRows(ctx, p, visibleIDs, opts)
	if err != nil {
		return []map[string]any{}, 0, err
	}
	thresholds := h.resumeThresholdsCtx(ctx)
	// NextUp-derived episodes only surface from libraries enabled for both the
	// Resume and NextUp sections, mirroring Emby's per-library content flags.
	// Scoped queries (a single series/season) keep the caller's own filtering.
	var nextUpLibs map[string]bool
	if scoped := strings.TrimSpace(opts.ParentID); scoped == "" || scoped == "root" {
		nextUpLibs = make(map[string]bool)
		nextUpIDs, err := h.filterLibraryIDsForSectionCtx(ctx, p, visibleIDs, "nextup")
		if err != nil {
			return nil, 0, err
		}
		for _, id := range nextUpIDs {
			nextUpLibs[id] = true
		}
	}
	seriesOrder := make([]string, 0)
	states := make(map[string]*resumeSeriesState)
	selected := make([]resumeSelection, 0, len(rows))
	playedIDs := make(map[string]bool)

	for idx, row := range rows {
		rt := row.effectiveRuntimeTicks()
		if row.Type == "Episode" {
			// Specials (season 0) are not surfaced in Continue Watching. They
			// also must not become the baseline for next-up selection.
			if row.SeasonNum == 0 {
				continue
			}
			key := resumeSeriesKey(row)
			if key == "" {
				continue
			}
			effectivelyPlayed := row.Played
			if !effectivelyPlayed {
				switch classifyPlaybackPosition(row.PositionTicks, rt, thresholds) {
				case playbackDecisionCompleted:
					effectivelyPlayed = true
				case playbackDecisionResumable:
					// Keep in-progress episode as active resume candidate.
				default:
					// Ignore below-threshold / short-clip noise so brief opens do not
					// pollute Continue Watching or clobber a valid series cursor.
					continue
				}
			}
			if effectivelyPlayed {
				playedIDs[row.ID] = true
			}
			row.Played = effectivelyPlayed
			row.RuntimeTicks = rt
			st := states[key]
			if st == nil {
				st = &resumeSeriesState{key: key, firstOrd: idx}
				states[key] = st
				seriesOrder = append(seriesOrder, key)
			}
			if st.latest == nil || row.activityTime().After(st.latest.activityTime()) {
				copyRow := row
				st.latest = &copyRow
			}
			if effectivelyPlayed && (st.playedMax == nil || isPlayedAfter(&row, st.playedMax)) {
				copyRow := row
				st.playedMax = &copyRow
			}
			continue
		}
		if !row.Played && row.PositionTicks > 0 && isPositionResumable(row.PositionTicks, rt, thresholds) {
			selected = append(selected, resumeSelection{ID: row.ID, At: row.activityTime(), Order: idx})
		}
	}

	// Series keys may be stored as "season:<id>" for items whose series_id is
	// missing. Build the query-side sets so both forms can be resolved.
	seriesIDs := make([]string, 0, len(seriesOrder))
	seasonIDs := make([]string, 0)
	seasonToKey := make(map[string]string)
	for _, key := range seriesOrder {
		if strings.HasPrefix(key, "season:") {
			seasonID := strings.TrimPrefix(key, "season:")
			seasonIDs = append(seasonIDs, seasonID)
			seasonToKey[seasonID] = key
			continue
		}
		seriesIDs = append(seriesIDs, key)
		st := states[key]
		if st != nil && st.latest != nil && st.latest.SeasonID != "" {
			seasonIDs = append(seasonIDs, st.latest.SeasonID)
			seasonToKey[st.latest.SeasonID] = key
		}
	}

	episodesBySeries := make(map[string][]model.Item)
	if len(seriesIDs) > 0 || len(seasonIDs) > 0 {
		var eps []model.Item
		q := h.db.Read().WithContext(ctx).Model(&model.Item{}).
			Where("items.type = ? AND items.soft_deleted_at IS NULL AND items.library_id IN ?", "Episode", visibleIDs)
		switch {
		case len(seriesIDs) > 0 && len(seasonIDs) > 0:
			q = q.Where("items.series_id IN ? OR items.season_id IN ?", seriesIDs, seasonIDs)
		case len(seriesIDs) > 0:
			q = q.Where("items.series_id IN ?", seriesIDs)
		default:
			q = q.Where("items.season_id IN ?", seasonIDs)
		}
		if err := q.Order("items.season_num ASC, items.episode_num ASC, items.id ASC").Find(&eps).Error; err != nil {
			return nil, 0, err
		}
		for _, ep := range eps {
			key := ep.SeriesID
			if key == "" {
				key = seasonToKey[ep.SeasonID]
			}
			if key == "" {
				continue
			}
			episodesBySeries[key] = append(episodesBySeries[key], ep)
		}
	}

	for _, key := range seriesOrder {
		st := states[key]
		if st == nil {
			continue
		}
		pickID := ""
		pickAt := time.Time{}
		pickOrd := st.firstOrd

		// Keep the most recently touched episode of a series while it is still
		// resumable (within MinResumePct..MaxResumePct); once played or past
		// MaxResumePct, advance to the next unplayed episode (or drop the series
		// from Continue Watching when no unplayed episode remains).
		switch {
		case st.latest != nil && !st.latest.Played && st.latest.PositionTicks > 0:
			pickID = st.latest.ID
			pickAt = st.latest.activityTime()
			pickOrd = st.firstOrd
		default:
			cursor := st.latest
			if st.playedMax != nil && (cursor == nil || isPlayedAfter(st.playedMax, cursor)) {
				cursor = st.playedMax
			}
			if cursor != nil {
				for _, ep := range episodesBySeries[key] {
					if ep.SeasonNum == 0 || !episodeComesAfter(*cursor, resumeMergeRow{SeasonNum: ep.SeasonNum, EpisodeNum: ep.EpisodeNum}) {
						continue
					}
					if playedIDs[ep.ID] {
						continue
					}
					if nextUpLibs != nil && !nextUpLibs[ep.LibraryID] {
						continue
					}
					pickID = ep.ID
					pickAt = cursor.activityTime()
					pickOrd = st.firstOrd
					break
				}
			}
		}
		if pickID != "" {
			selected = append(selected, resumeSelection{ID: pickID, At: pickAt, Order: pickOrd})
		}
	}

	sort.SliceStable(selected, func(i, j int) bool {
		if !selected[i].At.Equal(selected[j].At) {
			return selected[i].At.After(selected[j].At)
		}
		return selected[i].Order < selected[j].Order
	})
	// Validate every selected pick against live items (soft-delete, visibility)
	// before computing the total so deleted/moved rows never inflate counts.
	allIDs := make([]string, 0, len(selected))
	for _, pick := range selected {
		allIDs = append(allIDs, pick.ID)
	}
	liveByID, err := h.loadItemsByIDs(ctx, allIDs, visibleIDs)
	if err != nil {
		return nil, 0, err
	}
	valid := make([]resumeSelection, 0, len(selected))
	for _, pick := range selected {
		if _, ok := liveByID[pick.ID]; ok {
			valid = append(valid, pick)
		}
	}
	selected = valid
	total := int64(len(selected))
	if opts.StartIndex >= len(selected) || opts.Limit <= 0 {
		return []map[string]any{}, total, nil
	}
	end := opts.StartIndex + opts.Limit
	if end > len(selected) {
		end = len(selected)
	}
	pageIDs := make([]string, 0, end-opts.StartIndex)
	for _, pick := range selected[opts.StartIndex:end] {
		pageIDs = append(pageIDs, pick.ID)
	}
	pageRows := make([]model.Item, 0, len(pageIDs))
	for _, id := range pageIDs {
		if it, ok := liveByID[id]; ok {
			pageRows = append(pageRows, it)
		}
	}

	var dtos []map[string]any
	var derr error
	if opts.HasMask {
		dtos, derr = h.itemsToDTOsWithMaskErr(r, p, pageRows, opts.Mask)
	} else {
		dtos, derr = h.itemsToDTOsErr(r, p, pageRows, opts.Detail)
	}
	if derr != nil {
		return nil, 0, derr
	}
	attachResumeSeriesArtwork(dtos)
	return dtos, total, nil
}

func (h *Handler) loadResumeMergeRows(ctx context.Context, p *auth.Principal, visibleIDs []string, opts resumeQueryOpts) ([]resumeMergeRow, error) {
	q := h.db.Read().WithContext(ctx).Table("items").
		Select("items.id, items.type, items.series_id, items.season_id, COALESCE(season_parent.series_id, '') AS season_series_id, items.season_num, items.episode_num, user_data.position_ticks, items.runtime_ticks, COALESCE((SELECT MAX(ms.duration_secs) FROM media_sources ms WHERE ms.item_id = items.id AND ms.duration_secs > 0), 0) AS source_duration_secs, user_data.played, user_data.last_played_at, user_data.updated_at").
		Joins("JOIN user_data ON user_data.item_id = items.id").
		Joins("LEFT JOIN items AS season_parent ON season_parent.id = items.season_id AND items.type = 'Episode' AND items.series_id = ''").
		Where("items.soft_deleted_at IS NULL AND items.library_id IN ?", visibleIDs).
		Where("user_data.user_id = ? AND user_data.hide_from_resume = ?", p.User.ID, false).
		Where("(user_data.position_ticks > 0 OR (items.type = ? AND user_data.played = ?))", "Episode", true)
	if opts.ParentID != "" && opts.ParentID != "root" && !strings.HasPrefix(opts.ParentID, "vlib-") {
		q = q.Where("(items.library_id = ? OR items.parent_id = ? OR items.series_id = ?)", opts.ParentID, opts.ParentID, opts.ParentID)
	}
	if len(opts.MediaTypes) > 0 {
		q = q.Where("items.type IN ?", []string{"Movie", "Episode"})
	}
	if inc := normalizeItemTypes(opts.IncludeTypes); len(inc) > 0 {
		q = q.Where("items.type IN ?", inc)
	}
	if exc := normalizeItemTypes(opts.ExcludeTypes); len(exc) > 0 {
		q = q.Where("items.type NOT IN ?", exc)
	}
	var rows []resumeMergeRow
	err := q.Order("COALESCE(user_data.last_played_at, user_data.updated_at) DESC, user_data.updated_at DESC, items.season_num DESC, items.episode_num DESC, items.id ASC").Scan(&rows).Error
	return rows, err
}
