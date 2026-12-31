package emby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/model"

	"gorm.io/gorm"
)

type resumePick struct {
	ID           string
	At           time.Time
	OrderAt      time.Time
	OrderUpdated time.Time
	OrderSeason  int
	OrderEpisode int
	OrderItemID  string
}

func newerPick(a, b resumePick) bool {
	if !a.At.Equal(b.At) {
		return a.At.After(b.At)
	}
	if !a.OrderAt.Equal(b.OrderAt) {
		return a.OrderAt.After(b.OrderAt)
	}
	if !a.OrderUpdated.Equal(b.OrderUpdated) {
		return a.OrderUpdated.After(b.OrderUpdated)
	}
	if a.OrderSeason != b.OrderSeason {
		return a.OrderSeason > b.OrderSeason
	}
	if a.OrderEpisode != b.OrderEpisode {
		return a.OrderEpisode > b.OrderEpisode
	}
	return a.OrderItemID < b.OrderItemID
}

func progressItemTypeAllowed(itemType string, opts resumeQueryOpts) bool {
	if len(opts.MediaTypes) > 0 && !containsCI(opts.MediaTypes, "Video") {
		return false
	}
	if len(opts.MediaTypes) > 0 && itemType != "Movie" && itemType != "Episode" {
		return false
	}
	if inc := normalizeItemTypes(opts.IncludeTypes); len(inc) > 0 && !containsCI(inc, itemType) {
		return false
	}
	if exc := normalizeItemTypes(opts.ExcludeTypes); len(exc) > 0 && containsCI(exc, itemType) {
		return false
	}
	return true
}

func (h *Handler) ensureUserProgressForRequest(r *http.Request, uid string) error {
	if h == nil || h.progress == nil || uid == "" {
		return nil
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.progress.EnsureUserState(ctx, uid)
}

func parseSeriesLibraries(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var libs []string
	if err := json.Unmarshal([]byte(raw), &libs); err != nil {
		return nil
	}
	return libs
}

// loadItemsByIDs validates visibility, soft-delete state and type before a pick
// enters totals or DTOs. It returns the real rows keyed by id.
func (h *Handler) loadItemsByIDs(ctx context.Context, ids []string, allowedLibs []string) (map[string]model.Item, error) {
	out := make(map[string]model.Item, len(ids))
	if len(ids) == 0 || len(allowedLibs) == 0 {
		return out, nil
	}
	uniq := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	for i := 0; i < len(uniq); i += 500 {
		end := i + 500
		if end > len(uniq) {
			end = len(uniq)
		}
		var rows []model.Item
		if err := h.db.Read().WithContext(ctx).
			Where("id IN ? AND soft_deleted_at IS NULL AND library_id IN ?", uniq[i:end], allowedLibs).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, it := range rows {
			out[it.ID] = it
		}
	}
	return out, nil
}

// loadResumeNonEpisodePicks loads resumable non-episode rows straight from a
// SQL Top-K query (type <> 'Episode', ORDER BY ... LIMIT offset+limit) and
// returns the filtered page window plus the exact total count.
func loadResumeNonEpisodePicks(tx *gorm.DB, thresholds resumeThresholdConfig, p *auth.Principal, effectiveIDs []string, opts resumeQueryOpts, need int) ([]resumePick, int64, error) {
	if p == nil || p.User == nil || len(effectiveIDs) == 0 {
		return nil, 0, nil
	}
	base := tx.Table("user_data AS ud").
		Joins("CROSS JOIN items").
		Where("ud.item_id = items.id").
		Where("items.soft_deleted_at IS NULL AND items.library_id IN ?", effectiveIDs).
		Where("items.type <> ?", "Episode").
		Where("ud.user_id = ? AND ud.played = ? AND ud.hide_from_resume = ? AND ud.position_ticks > 0", p.User.ID, false, false)
	if len(opts.MediaTypes) > 0 {
		base = base.Where("items.type IN ?", []string{"Movie", "Episode"})
	}
	if inc := normalizeItemTypes(opts.IncludeTypes); len(inc) > 0 {
		base = base.Where("items.type IN ?", inc)
	}
	if exc := normalizeItemTypes(opts.ExcludeTypes); len(exc) > 0 {
		base = base.Where("items.type NOT IN ?", exc)
	}
	type row struct {
		ID           string
		Type         string
		SeasonNum    int
		EpisodeNum   int
		RuntimeTicks int64
		Position     int64
		UpdatedAt    time.Time
		LastPlayedAt *time.Time
	}
	orderClause := "COALESCE(ud.last_played_at, ud.updated_at) DESC, ud.updated_at DESC, items.season_num DESC, items.episode_num DESC, items.id ASC"
	selectCols := "items.id, items.type, items.season_num, items.episode_num, items.runtime_ticks, ud.position_ticks AS position, ud.updated_at, ud.last_played_at"
	minDurTicks := int64(thresholds.MinResumeDurationSeconds) * ticksPerSecond
	knownQ := base.Session(&gorm.Session{}).
		Where("items.runtime_ticks > 0 AND items.runtime_ticks >= ?", minDurTicks).
		Where("ud.position_ticks * 100 >= items.runtime_ticks * ?", thresholds.MinResumePct).
		Where("ud.position_ticks * 100 < items.runtime_ticks * ?", thresholds.MaxResumePct).
		Where("ud.position_ticks < items.runtime_ticks - ?", ticksPerSecond)
	var knownTotal int64
	if err := knownQ.Session(&gorm.Session{}).Count(&knownTotal).Error; err != nil {
		return nil, 0, err
	}
	var knownRows []row
	if need > 0 && knownTotal > 0 {
		if err := knownQ.Session(&gorm.Session{}).Select(selectCols).Order(orderClause).Limit(need).Scan(&knownRows).Error; err != nil {
			return nil, 0, err
		}
	}
	// Only candidates missing a stored runtime need media_sources duration lookups.
	var unknownRows []row
	if err := base.Session(&gorm.Session{}).Where("items.runtime_ticks <= 0").
		Select(selectCols).Order(orderClause).Scan(&unknownRows).Error; err != nil {
		return nil, 0, err
	}
	var needDur []string
	for _, r := range unknownRows {
		needDur = append(needDur, r.ID)
	}
	durByID := make(map[string]float64, len(needDur))
	for i := 0; i < len(needDur); i += 200 {
		end := i + 200
		if end > len(needDur) {
			end = len(needDur)
		}
		var durRows []struct {
			ItemID string
			MaxDur float64
		}
		if err := tx.Table("media_sources").
			Select("item_id, MAX(duration_secs) AS max_dur").
			Where("item_id IN ? AND duration_secs > 0", needDur[i:end]).
			Group("item_id").
			Scan(&durRows).Error; err != nil {
			return nil, 0, err
		}
		for _, dr := range durRows {
			durByID[dr.ItemID] = dr.MaxDur
		}
	}
	toPick := func(r row, at time.Time) resumePick {
		return resumePick{
			ID:           r.ID,
			At:           at,
			OrderAt:      at,
			OrderUpdated: r.UpdatedAt,
			OrderSeason:  r.SeasonNum,
			OrderEpisode: r.EpisodeNum,
			OrderItemID:  r.ID,
		}
	}
	picks := make([]resumePick, 0, len(knownRows)+len(unknownRows))
	for _, r := range knownRows {
		at := r.UpdatedAt
		if r.LastPlayedAt != nil && !r.LastPlayedAt.IsZero() {
			at = *r.LastPlayedAt
		}
		picks = append(picks, toPick(r, at))
	}
	unknownCount := 0
	for _, r := range unknownRows {
		rt := int64(0)
		if durByID[r.ID] > 0 {
			rt = int64(durByID[r.ID] * 1e7)
		}
		if !isPositionResumable(r.Position, rt, thresholds) {
			continue
		}
		at := r.UpdatedAt
		if r.LastPlayedAt != nil && !r.LastPlayedAt.IsZero() {
			at = *r.LastPlayedAt
		}
		picks = append(picks, toPick(r, at))
		unknownCount++
	}
	sort.SliceStable(picks, func(i, j int) bool {
		return newerPick(picks[i], picks[j])
	})
	total := knownTotal + int64(unknownCount)
	if need <= 0 || total == 0 {
		return nil, total, nil
	}
	if need > len(picks) {
		need = len(picks)
	}
	return picks[:need], total, nil
}

// buildResumeDTOsMerged reads the materialized series progress table for the
// heavy Continue Watching aggregation and falls back to the legacy full-scan
// implementation for scoped/cross-library queries.
func (h *Handler) buildResumeDTOsMerged(r *http.Request, p *auth.Principal, visibleIDs []string, opts resumeQueryOpts) ([]map[string]any, int64) {
	out, total, _ := h.buildResumeDTOsMergedE(r, p, visibleIDs, opts)
	return out, total
}

func (h *Handler) buildResumeDTOsMergedE(r *http.Request, p *auth.Principal, visibleIDs []string, opts resumeQueryOpts) ([]map[string]any, int64, error) {
	return h.buildResumeDTOsMergedAttemptE(r, p, visibleIDs, opts, true)
}

func (h *Handler) buildResumeDTOsMergedAttemptE(r *http.Request, p *auth.Principal, visibleIDs []string, opts resumeQueryOpts, allowRetry bool) ([]map[string]any, int64, error) {
	if p == nil || p.User == nil || len(visibleIDs) == 0 {
		return []map[string]any{}, 0, nil
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	if opts.ParentID != "" && opts.ParentID != "root" {
		return h.buildResumeDTOsMergedLegacyE(r, p, visibleIDs, opts)
	}
	if h.progress == nil {
		return h.buildResumeDTOsMergedLegacyE(r, p, visibleIDs, opts)
	}
	episodeAllowed := progressItemTypeAllowed("Episode", opts)
	if episodeAllowed {
		if err := h.ensureUserProgressForRequest(r, p.User.ID); err != nil {
			if ctx.Err() != nil {
				return nil, 0, err
			}
			return h.buildResumeDTOsMergedLegacyE(r, p, visibleIDs, opts)
		}
	}
	nextUpIDs, err := h.filterLibraryIDsForSectionCtx(ctx, p, visibleIDs, "nextup")
	if err != nil {
		return nil, 0, err
	}
	// PostgreSQL's default READ COMMITTED can see a different page after
	// counting. SQLite retains its WAL snapshot from the first read.
	txOpts := &sql.TxOptions{ReadOnly: true}
	if h.db.Dialect == "postgres" {
		txOpts.Isolation = sql.LevelRepeatableRead
	}
	thresholds := h.resumeThresholdsCtx(ctx)
	var page resumePage
	err = h.db.Read().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return page.load(tx, thresholds, p, visibleIDs, nextUpIDs, opts, episodeAllowed, allowRetry)
	}, txOpts)
	if err != nil {
		return nil, 0, err
	}
	// Never hold a reader while taking the writer or entering a fallback.
	if page.legacy {
		return h.buildResumeDTOsMergedLegacyE(r, p, visibleIDs, opts)
	}
	if len(page.repairKeys) != 0 {
		for _, key := range page.repairKeys {
			if err := h.progress.RecomputeUserSeriesProgress(ctx, p.User.ID, key); err != nil {
				return nil, 0, err
			}
		}
		return h.buildResumeDTOsMergedAttemptE(r, p, visibleIDs, opts, false)
	}
	if len(page.rows) == 0 {
		return []map[string]any{}, page.total, nil
	}
	var dtos []map[string]any
	if opts.HasMask {
		dtos, err = h.itemsToDTOsWithMaskErr(r, p, page.rows, opts.Mask)
	} else {
		dtos, err = h.itemsToDTOsErr(r, p, page.rows, opts.Detail)
	}
	if err != nil {
		return nil, 0, err
	}
	attachResumeSeriesArtwork(dtos)
	return dtos, page.total, nil
}

type resumePage struct {
	rows       []model.Item
	total      int64
	repairKeys []string
	legacy     bool
}

func (page *resumePage) load(tx *gorm.DB, thresholds resumeThresholdConfig, p *auth.Principal, visibleIDs, nextUpIDs []string, opts resumeQueryOpts, episodeAllowed, allowRetry bool) error {
	nextUpLibs := make(map[string]bool, len(nextUpIDs))
	for _, id := range nextUpIDs {
		nextUpLibs[id] = true
	}
	visibleSet := make(map[string]bool, len(visibleIDs))
	for _, id := range visibleIDs {
		visibleSet[id] = true
	}

	need := 0
	if opts.Limit > 0 {
		need = opts.StartIndex + opts.Limit
		if need < 0 {
			need = 0
		}
	}
	moviePicks, movieTotal, err := loadResumeNonEpisodePicks(tx, thresholds, p, visibleIDs, opts, need)
	if err != nil {
		return err
	}
	page.total = movieTotal
	picks := moviePicks
	if episodeAllowed {
		// Cross-library series with any library outside this viewer's scope
		// still need the request-scoped legacy path. Only rows actually spanning
		// multiple libraries are read; the common single-library case is zero rows.
		var multiLibRows []struct {
			SeriesLibrariesJSON string
		}
		var totalLibraries int64
		if err := tx.Model(&model.Library{}).Count(&totalLibraries).Error; err != nil {
			return err
		}
		if int64(len(visibleIDs)) < totalLibraries {
			if err := tx.Model(&model.UserSeriesProgress{}).
				Select("series_libraries_json").
				Where("user_id = ? AND series_libraries_json LIKE ?", p.User.ID, "%,%").
				Scan(&multiLibRows).Error; err != nil {
				return err
			}
		}
		for _, row := range multiLibRows {
			libs := parseSeriesLibraries(row.SeriesLibrariesJSON)
			if len(libs) > 1 {
				for _, lib := range libs {
					if lib != "" && !visibleSet[lib] {
						page.legacy = true
						return nil
					}
				}
			}
		}
		var anomaly int64
		if err := tx.Model(&model.UserSeriesProgress{}).
			Where("user_id = ? AND resume_item_id <> '' AND (resume_activity_at IS NULL OR resume_kind NOT IN ?)", p.User.ID, []string{"in_progress", "next_up"}).
			Count(&anomaly).Error; err != nil {
			return err
		}
		if anomaly > 0 {
			page.legacy = true
			return nil
		}
		// A cross-library NextUp winner in a library whose NextUp is disabled
		// must defer to the legacy scoped generator.
		if len(nextUpIDs) < len(visibleIDs) {
			var nextRows []struct {
				LibraryID           string
				SeriesLibrariesJSON string
			}
			if err := tx.Model(&model.UserSeriesProgress{}).
				Select("library_id, series_libraries_json").
				Where("user_id = ? AND resume_item_id <> '' AND resume_kind = ? AND library_id IN ?", p.User.ID, "next_up", visibleIDs).
				Scan(&nextRows).Error; err != nil {
				return err
			}
			for _, row := range nextRows {
				if nextUpLibs[row.LibraryID] {
					continue
				}
				for _, lib := range parseSeriesLibraries(row.SeriesLibrariesJSON) {
					if lib != "" && lib != row.LibraryID {
						page.legacy = true
						return nil
					}
				}
			}
		}
		// Counts and the ordered window share this predicate. Equality to
		// usp.library_id restricts the item to the same visible library.
		const actualKeyExpr = `(CASE
			WHEN items.series_id <> '' THEN items.series_id
			WHEN items.season_id <> '' THEN COALESCE(
				NULLIF((SELECT s.series_id FROM items s WHERE s.id = items.season_id), ''),
				'season:' || items.season_id)
			ELSE '' END)`
		const itemValidPred = `items.type = 'Episode' AND items.soft_deleted_at IS NULL
			AND items.library_id = usp.library_id AND usp.series_id <> '' AND ` + actualKeyExpr + ` = usp.series_id`
		match := "items ON items.id = usp.resume_item_id AND " + itemValidPred
		stateBaseQ := func() *gorm.DB {
			return tx.Table("user_series_progress AS usp").
				Where("usp.user_id = ? AND usp.hide_from_resume = ? AND usp.resume_item_id <> '' AND usp.resume_activity_at IS NOT NULL", p.User.ID, false).
				Where("usp.library_id IN ?", visibleIDs).
				Where("(usp.resume_kind = ? OR (usp.resume_kind = ? AND usp.library_id IN ?))", "in_progress", "next_up", nextUpIDs)
		}
		var counts struct{ BaseCount, ValidCount int64 }
		if err := stateBaseQ().Joins("LEFT JOIN " + match).
			Select("COUNT(*) AS base_count, COUNT(items.id) AS valid_count").Scan(&counts).Error; err != nil {
			return err
		}
		page.total += counts.ValidCount
		if allowRetry && counts.BaseCount != counts.ValidCount {
			var invalidRows []struct {
				SeriesID  string
				ActualKey string
			}
			invalidPred := "CASE WHEN (" + itemValidPred + ") THEN 1 ELSE 0 END = 0"
			if err := stateBaseQ().
				Joins("LEFT JOIN items ON items.id = usp.resume_item_id").
				Select("usp.series_id AS series_id, " + actualKeyExpr + " AS actual_key").
				Where(invalidPred).
				Scan(&invalidRows).Error; err != nil {
				return err
			}
			seenKey := map[string]bool{}
			keys := make([]string, 0, len(invalidRows)*2)
			addKey := func(k string) {
				if k != "" && !seenKey[k] {
					seenKey[k] = true
					keys = append(keys, k)
				}
			}
			for _, row := range invalidRows {
				addKey(row.SeriesID)
				addKey(row.ActualKey)
			}
			if len(keys) > 0 {
				sort.Strings(keys)
				page.repairKeys = keys
				return nil
			}
		}
		if need > 0 && counts.ValidCount > 0 && int64(opts.StartIndex) < page.total {
			const stateOrder = `usp.resume_activity_at DESC,
				COALESCE(usp.resume_order_activity_at, usp.resume_activity_at) DESC,
				CASE WHEN usp.resume_updated_at IS NULL THEN 1 ELSE 0 END ASC,
				usp.resume_updated_at DESC, usp.resume_season_num DESC, usp.resume_episode_num DESC,
				COALESCE(NULLIF(usp.resume_order_item_id, ''), usp.resume_item_id) ASC, usp.series_id ASC`
			var states []model.UserSeriesProgress
			if err := stateBaseQ().Joins("JOIN " + match).
				Select(`usp.resume_item_id, usp.resume_activity_at, usp.resume_order_activity_at,
					usp.resume_updated_at, usp.resume_season_num, usp.resume_episode_num, usp.resume_order_item_id`).
				Order(stateOrder).Limit(need).Find(&states).Error; err != nil {
				return err
			}
			for _, st := range states {
				pick := resumePick{
					ID:           st.ResumeItemID,
					At:           *st.ResumeActivityAt,
					OrderAt:      *st.ResumeActivityAt,
					OrderSeason:  st.ResumeSeasonNum,
					OrderEpisode: st.ResumeEpisodeNum,
					OrderItemID:  st.ResumeItemID,
				}
				if st.ResumeOrderActivityAt != nil && !st.ResumeOrderActivityAt.IsZero() {
					pick.OrderAt = *st.ResumeOrderActivityAt
				}
				if st.ResumeUpdatedAt != nil {
					pick.OrderUpdated = *st.ResumeUpdatedAt
				}
				if st.ResumeOrderItemID != "" {
					pick.OrderItemID = st.ResumeOrderItemID
				}
				picks = append(picks, pick)
			}
		}
	}
	if opts.StartIndex >= len(picks) || opts.Limit <= 0 {
		return nil
	}
	sort.SliceStable(picks, func(i, j int) bool { return newerPick(picks[i], picks[j]) })
	window := picks[opts.StartIndex:min(need, len(picks))]
	ids := make([]string, 0, len(window))
	for _, pick := range window {
		ids = append(ids, pick.ID)
	}
	// Fetch only the page by primary key. Adding a library predicate here
	// makes SQLite scan the entire library, so recheck visibility below.
	byID := make(map[string]model.Item, len(ids))
	for i := 0; i < len(ids); i += 500 {
		var items []model.Item
		if err := tx.Where("id IN ?", ids[i:min(i+500, len(ids))]).Find(&items).Error; err != nil {
			return err
		}
		for _, item := range items {
			byID[item.ID] = item
		}
	}
	page.rows = make([]model.Item, 0, len(ids))
	for _, id := range ids {
		it, ok := byID[id]
		if !ok || it.SoftDeletedAt != nil || !visibleSet[it.LibraryID] || !progressItemTypeAllowed(it.Type, opts) {
			return fmt.Errorf("resume page snapshot changed")
		}
		page.rows = append(page.rows, it)
	}
	return nil
}

// buildNextUpDTOsPagedMask reads the materialized next_up state per series while
// preserving the legacy 200-played-cursor window and visibility constraints.
func (h *Handler) buildNextUpDTOsPagedMask(r *http.Request, p *auth.Principal, visibleIDs []string, parentID, seriesID string, startIndex, limit int, mask dtoFieldMask) ([]map[string]any, int) {
	out, total, _ := h.buildNextUpDTOsPagedMaskE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask)
	return out, total
}

func (h *Handler) buildNextUpDTOsPagedMaskE(r *http.Request, p *auth.Principal, visibleIDs []string, parentID, seriesID string, startIndex, limit int, mask dtoFieldMask) ([]map[string]any, int, error) {
	return h.buildNextUpDTOsPagedMaskAttemptE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask, true)
}

func (h *Handler) buildNextUpDTOsPagedMaskAttemptE(r *http.Request, p *auth.Principal, visibleIDs []string, parentID, seriesID string, startIndex, limit int, mask dtoFieldMask, allowRetry bool) ([]map[string]any, int, error) {
	if p == nil || p.User == nil || len(visibleIDs) == 0 {
		return []map[string]any{}, 0, nil
	}
	if parentID != "" && parentID != "root" {
		return h.buildNextUpDTOsPagedMaskLegacyE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask)
	}
	if h.progress == nil {
		return h.buildNextUpDTOsPagedMaskLegacyE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask)
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	effectiveIDs := visibleIDs
	if seriesID == "" {
		var err error
		effectiveIDs, err = h.filterLibraryIDsForSectionCtx(ctx, p, visibleIDs, "nextup")
		if err != nil {
			return nil, 0, err
		}
		if len(effectiveIDs) == 0 {
			return []map[string]any{}, 0, nil
		}
	}
	if err := h.ensureUserProgressForRequest(r, p.User.ID); err != nil {
		if ctx.Err() != nil {
			return nil, 0, err
		}
		return h.buildNextUpDTOsPagedMaskLegacyE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask)
	}
	// P0-05: the legacy endpoint takes the most recent 200 played episode rows
	// in scope first and deduplicates to series cursors afterwards.
	type playedEpRow struct {
		SeriesID   string
		SeasonNum  int
		EpisodeNum int
	}
	q := h.db.Read().WithContext(ctx).Table("items").
		Select("items.series_id, items.season_num, items.episode_num").
		Joins("JOIN user_data ON user_data.item_id = items.id").
		Where("items.soft_deleted_at IS NULL AND items.type = ? AND items.library_id IN ?", "Episode", effectiveIDs).
		Where("user_data.user_id = ? AND user_data.played = ?", p.User.ID, true)
	if seriesID != "" {
		q = q.Where("items.series_id = ?", seriesID)
	}
	var playedEps []playedEpRow
	if err := q.Order("COALESCE(user_data.last_played_at, user_data.updated_at) DESC, user_data.updated_at DESC, user_data.item_id DESC").Limit(200).Scan(&playedEps).Error; err != nil {
		return nil, 0, err
	}
	type seriesCursor struct {
		seriesID   string
		seasonNum  int
		episodeNum int
	}
	seenSeries := make(map[string]bool, len(playedEps))
	ordered := make([]seriesCursor, 0, len(playedEps))
	seriesIDs := make([]string, 0, len(playedEps))
	for _, ep := range playedEps {
		if ep.SeriesID == "" || seenSeries[ep.SeriesID] {
			continue
		}
		seenSeries[ep.SeriesID] = true
		ordered = append(ordered, seriesCursor{seriesID: ep.SeriesID, seasonNum: ep.SeasonNum, episodeNum: ep.EpisodeNum})
		seriesIDs = append(seriesIDs, ep.SeriesID)
	}
	if len(seriesIDs) == 0 {
		return []map[string]any{}, 0, nil
	}
	var stateRows []model.UserSeriesProgress
	for i := 0; i < len(seriesIDs); i += 400 {
		end := i + 400
		if end > len(seriesIDs) {
			end = len(seriesIDs)
		}
		var chunk []model.UserSeriesProgress
		if err := h.db.Read().WithContext(ctx).
			Select("series_id, series_libraries_json, next_up_item_id, next_up_library_id").
			Where("user_id = ? AND series_id IN ?", p.User.ID, seriesIDs[i:end]).
			Find(&chunk).Error; err != nil {
			return nil, 0, err
		}
		stateRows = append(stateRows, chunk...)
	}
	stateBySeries := make(map[string]model.UserSeriesProgress, len(stateRows))
	effSet := make(map[string]bool, len(effectiveIDs))
	for _, id := range effectiveIDs {
		effSet[id] = true
	}
	for _, st := range stateRows {
		libs := parseSeriesLibraries(st.SeriesLibrariesJSON)
		if len(libs) > 1 {
			// Cross-library series: the single materialized row is
			// library-view-agnostic, so it can't be trusted for a viewer who
			// can't see every library the series spans. This still needs the
			// request-scoped legacy path.
			return h.buildNextUpDTOsPagedMaskLegacyE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask)
		}
		outOfScope := false
		for _, lib := range libs {
			if !effSet[lib] {
				outOfScope = true
				break
			}
		}
		if outOfScope {
			// Single-library candidate outside this viewer's scope: exclude
			// just this series from the fast path instead of discarding the
			// whole user's materialized NextUp state for every other series.
			continue
		}
		if st.NextUpItemID != "" && !effSet[st.NextUpLibraryID] {
			st.NextUpItemID = ""
		}
		stateBySeries[st.SeriesID] = st
	}
	type nextCandidate struct {
		id        string
		cursor    seriesCursor
		origLib   string
		seriesKey string
	}
	candidates := make([]nextCandidate, 0, len(ordered))
	mismatchKeys := map[string]bool{}
	for _, sc := range ordered {
		st, ok := stateBySeries[sc.seriesID]
		if !ok {
			mismatchKeys[sc.seriesID] = true
			continue
		}
		if st.NextUpItemID != "" {
			if st.NextUpLibraryID != "" && !effSet[st.NextUpLibraryID] {
				// Single-library candidate outside this viewer's scope: exclude
				// just this series' NextUp candidate instead of falling back to
				// legacy for the whole page.
				continue
			}
			candidates = append(candidates, nextCandidate{
				id:        st.NextUpItemID,
				cursor:    sc,
				origLib:   st.NextUpLibraryID,
				seriesKey: sc.seriesID,
			})
		}
	}
	if len(mismatchKeys) > 0 && allowRetry && h.progress != nil {
		keys := make([]string, 0, len(mismatchKeys))
		for k := range mismatchKeys {
			if k != "" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			if err := h.progress.RecomputeUserSeriesProgress(ctx, p.User.ID, key); err != nil {
				return nil, 0, err
			}
		}
		return h.buildNextUpDTOsPagedMaskAttemptE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask, false)
	}
	type narrowItem struct {
		ID            string
		Type          string
		LibraryID     string
		SeriesID      string
		SeasonNum     int
		EpisodeNum    int
		SoftDeletedAt *time.Time
	}
	narrowByID := make(map[string]narrowItem, len(candidates))
	if len(candidates) > 0 {
		ids := make([]string, 0, len(candidates))
		for _, c := range candidates {
			ids = append(ids, c.id)
		}
		for i := 0; i < len(ids); i += 500 {
			partEnd := i + 500
			if partEnd > len(ids) {
				partEnd = len(ids)
			}
			var rows []narrowItem
			if err := h.db.Read().WithContext(ctx).Table("items").
				Select("id, type, library_id, series_id, season_num, episode_num, soft_deleted_at").
				Where("id IN ?", ids[i:partEnd]).
				Scan(&rows).Error; err != nil {
				return nil, 0, err
			}
			for _, r := range rows {
				narrowByID[r.ID] = r
			}
		}
	}
	validIDs := make([]string, 0, len(candidates))
	mismatchKeys = map[string]bool{}
	for _, cand := range candidates {
		it, ok := narrowByID[cand.id]
		valid := ok &&
			it.Type == "Episode" &&
			it.SoftDeletedAt == nil &&
			it.LibraryID != "" &&
			effSet[it.LibraryID] &&
			(cand.origLib == "" || it.LibraryID == cand.origLib) &&
			it.SeriesID == cand.cursor.seriesID &&
			(it.SeasonNum > cand.cursor.seasonNum || (it.SeasonNum == cand.cursor.seasonNum && it.EpisodeNum > cand.cursor.episodeNum))
		if !valid {
			mismatchKeys[cand.seriesKey] = true
			continue
		}
		validIDs = append(validIDs, cand.id)
	}
	if len(mismatchKeys) > 0 && allowRetry && h.progress != nil {
		keys := make([]string, 0, len(mismatchKeys))
		for k := range mismatchKeys {
			if k != "" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			if err := h.progress.RecomputeUserSeriesProgress(ctx, p.User.ID, key); err != nil {
				return nil, 0, err
			}
		}
		return h.buildNextUpDTOsPagedMaskAttemptE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask, false)
	}
	total := len(validIDs)
	if startIndex >= total || limit <= 0 {
		return []map[string]any{}, total, nil
	}
	end := startIndex + limit
	if end > total {
		end = total
	}
	pageIDs := validIDs[startIndex:end]
	var fetched []model.Item
	if len(pageIDs) > 0 {
		if err := h.db.Read().WithContext(ctx).
			Where("id IN ?", pageIDs).
			Find(&fetched).Error; err != nil {
			return nil, 0, err
		}
	}
	byID := make(map[string]model.Item, len(fetched))
	for _, it := range fetched {
		byID[it.ID] = it
	}
	pageRows := make([]model.Item, 0, len(pageIDs))
	for _, id := range pageIDs {
		if it, ok := byID[id]; ok && it.SoftDeletedAt == nil && effSet[it.LibraryID] {
			pageRows = append(pageRows, it)
		}
	}
	if len(pageRows) != len(pageIDs) {
		return nil, 0, fmt.Errorf("nextup page snapshot changed")
	}
	dtos, derr := h.itemsToDTOsWithMaskErr(r, p, pageRows, mask)
	if derr != nil {
		return nil, 0, derr
	}
	return dtos, total, nil
}

func filterNextUpRows(rows []model.UserSeriesProgress) []model.UserSeriesProgress {
	out := rows[:0]
	for _, r := range rows {
		if r.NextUpItemID != "" {
			out = append(out, r)
		}
	}
	return out
}

func lenPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}
