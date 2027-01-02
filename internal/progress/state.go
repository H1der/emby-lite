package progress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	DefaultMinResumePct             = 5
	DefaultMaxResumePct             = 90
	DefaultMinResumeDurationSeconds = 300
	DefaultMinResumeUnknownSeconds  = 60
	ticksPerSecond                  = int64(10_000_000)
)

type Rule struct {
	MinResumePct             int
	MaxResumePct             int
	MinResumeDurationSeconds int
	MinResumeUnknownSeconds  int
	Version                  string
}

func LoadRule(db *database.DB) Rule {
	r := Rule{
		MinResumePct:             DefaultMinResumePct,
		MaxResumePct:             DefaultMaxResumePct,
		MinResumeDurationSeconds: DefaultMinResumeDurationSeconds,
		MinResumeUnknownSeconds:  DefaultMinResumeUnknownSeconds,
	}
	if db == nil {
		r.Version = ruleVersionString(r)
		return r
	}
	if v, err := strconv.Atoi(strings.TrimSpace(db.GetSetting("min_resume_pct", ""))); err == nil && v >= 0 && v < 50 {
		r.MinResumePct = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(db.GetSetting("max_resume_pct", ""))); err == nil && v > 50 && v <= 100 {
		r.MaxResumePct = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(db.GetSetting("min_resume_duration_seconds", ""))); err == nil && v >= 0 {
		r.MinResumeDurationSeconds = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(db.GetSetting("min_resume_seconds", ""))); err == nil && v >= 0 {
		r.MinResumeUnknownSeconds = v
	}
	r.Version = ruleVersionString(r)
	return r
}

func ruleVersionString(r Rule) string {
	return fmt.Sprintf("v2:%d:%d:%d:%d", r.MinResumePct, r.MaxResumePct, r.MinResumeDurationSeconds, r.MinResumeUnknownSeconds)
}

func RuleVersion(db *database.DB) string { return LoadRule(db).Version }

type decision int

const (
	decisionIgnore decision = iota
	decisionResumable
	decisionCompleted
	decisionShortClip
)

func classify(posTicks, runtimeTicks int64, cfg Rule) decision {
	if posTicks <= 0 {
		return decisionIgnore
	}
	if runtimeTicks > 0 {
		pct := float64(posTicks) / float64(runtimeTicks) * 100.0
		if pct >= float64(cfg.MaxResumePct) || posTicks >= runtimeTicks-ticksPerSecond {
			return decisionCompleted
		}
		if cfg.MinResumeDurationSeconds > 0 && runtimeTicks < int64(cfg.MinResumeDurationSeconds)*ticksPerSecond {
			return decisionShortClip
		}
		if cfg.MinResumePct > 0 && pct < float64(cfg.MinResumePct) {
			return decisionIgnore
		}
		return decisionResumable
	}
	if cfg.MinResumeUnknownSeconds > 0 && posTicks < int64(cfg.MinResumeUnknownSeconds)*ticksPerSecond {
		return decisionIgnore
	}
	return decisionResumable
}

func isResumable(posTicks, runtimeTicks int64, cfg Rule) bool {
	return classify(posTicks, runtimeTicks, cfg) == decisionResumable
}

type episodeRow struct {
	ID                 string
	Type               string
	SeriesID           string
	SeasonID           string
	SeasonSeriesID     string
	SeasonNum          int
	EpisodeNum         int
	RuntimeTicks       int64
	LibraryID          string
	SourceDurationSecs float64
	UDUserID           string
	PositionTicks      *int64
	Played             *bool
	LastPlayedAt       *time.Time
	UpdatedAt          *time.Time
	HideFromResume     *bool
}

type resumeRow struct {
	ID             string
	SeriesID       string
	SeasonID       string
	SeasonNum      int
	EpisodeNum     int
	RuntimeTicks   int64
	PositionTicks  int64
	Played         bool // effective played after threshold classification
	ActivityAt     time.Time
	UpdatedAt      time.Time
	LibraryID      string
	SourceDuration float64
}

func (r resumeRow) effectiveRuntimeTicks() int64 {
	if r.RuntimeTicks > 0 {
		return r.RuntimeTicks
	}
	if r.SourceDuration > 0 {
		return int64(r.SourceDuration * 1e7)
	}
	return 0
}

func timeOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func activityOf(lastPlayed, updated *time.Time) time.Time {
	if lastPlayed != nil && !lastPlayed.IsZero() {
		return *lastPlayed
	}
	if updated != nil && !updated.IsZero() {
		return *updated
	}
	return time.Time{}
}

func derefInt(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func derefBool(p *bool) bool { return p != nil && *p }

func episodeComesAfter(cursor, candidate resumeRow) bool {
	if candidate.SeasonNum != cursor.SeasonNum {
		return candidate.SeasonNum > cursor.SeasonNum
	}
	return candidate.EpisodeNum > cursor.EpisodeNum
}

func isPlayedAfter(a, b *resumeRow) bool {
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

func sameResumeKey(row episodeRow) string {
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

// Service provides materialized per-user series progress with singleflight
// rebuild/repair on demand.
type Service struct {
	db *database.DB

	mu      sync.Mutex
	flights map[string]*flightCall
	sem     chan struct{}
}

type flightCall struct {
	done chan struct{}
	err  error
}

func NewService(db *database.DB) *Service {
	return &Service{db: db, flights: make(map[string]*flightCall), sem: make(chan struct{}, 8)}
}

func (s *Service) DB() *database.DB { return s.db }

var errProgressStale = errors.New("progress state generation changed")

func (s *Service) singleflight(ctx context.Context, key string, fn func() error) error {
	s.mu.Lock()
	if s.flights == nil {
		s.flights = make(map[string]*flightCall)
	}
	if call, ok := s.flights[key]; ok {
		s.mu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	call := &flightCall{done: make(chan struct{})}
	s.flights[key] = call
	s.mu.Unlock()
	if s.sem != nil {
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		case <-ctx.Done():
			call.err = ctx.Err()
			s.mu.Lock()
			delete(s.flights, key)
			s.mu.Unlock()
			close(call.done)
			return call.err
		}
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				call.err = fmt.Errorf("progress state panic: %v", r)
			}
			s.mu.Lock()
			delete(s.flights, key)
			s.mu.Unlock()
			close(call.done)
		}()
		call.err = fn()
	}()
	return call.err
}

func (s *Service) loadEpisodes(ctx context.Context, userID, seriesKey string) ([]episodeRow, error) {
	batched, err := s.loadEpisodesBatch(ctx, userID, []string{seriesKey})
	if err != nil {
		return nil, err
	}
	return batched[seriesKey], nil
}

// loadEpisodesBatch preloads episode rows, user_data and missing durations for
// many series keys in bounded batches, avoiding per-series/per-episode N+1 SQL.
func (s *Service) loadEpisodesBatch(ctx context.Context, userID string, seriesKeys []string) (map[string][]episodeRow, error) {
	result := make(map[string][]episodeRow, len(seriesKeys))
	if len(seriesKeys) == 0 {
		return result, nil
	}
	keySet := make(map[string]bool, len(seriesKeys))
	var normalKeys []string
	var seasonKeys []string
	for _, k := range seriesKeys {
		if k == "" || keySet[k] {
			continue
		}
		keySet[k] = true
		if strings.HasPrefix(k, "season:") {
			seasonKeys = append(seasonKeys, strings.TrimPrefix(k, "season:"))
		} else {
			normalKeys = append(normalKeys, k)
		}
	}
	seasonSeries := make(map[string]string)
	seasonIDSet := make(map[string]bool)
	for _, id := range seasonKeys {
		if id != "" {
			seasonIDSet[id] = true
		}
	}
	for i := 0; i < len(normalKeys); i += 400 {
		end := i + 400
		if end > len(normalKeys) {
			end = len(normalKeys)
		}
		var seasons []model.Item
		if err := s.db.Read().WithContext(ctx).Select("id, series_id").
			Where("type = ? AND series_id IN ?", "Season", normalKeys[i:end]).Find(&seasons).Error; err != nil {
			return nil, err
		}
		for _, se := range seasons {
			seasonSeries[se.ID] = se.SeriesID
			seasonIDSet[se.ID] = true
		}
	}
	seasonIDs := make([]string, 0, len(seasonIDSet))
	for id := range seasonIDSet {
		seasonIDs = append(seasonIDs, id)
	}
	if len(seasonIDs) > 0 {
		for i := 0; i < len(seasonIDs); i += 400 {
			end := i + 400
			if end > len(seasonIDs) {
				end = len(seasonIDs)
			}
			var ss []model.Item
			if err := s.db.Read().WithContext(ctx).Select("id, series_id").
				Where("type = ? AND id IN ?", "Season", seasonIDs[i:end]).Find(&ss).Error; err != nil {
				return nil, err
			}
			for _, se := range ss {
				if _, ok := seasonSeries[se.ID]; !ok {
					seasonSeries[se.ID] = se.SeriesID
				}
			}
		}
	}
	itemByID := make(map[string]model.Item)
	loadItems := func(q *gorm.DB) error {
		var its []model.Item
		if err := q.WithContext(ctx).Select("id, type, series_id, season_id, season_num, episode_num, runtime_ticks, library_id").
			Where("type = ? AND soft_deleted_at IS NULL", "Episode").Find(&its).Error; err != nil {
			return err
		}
		for _, it := range its {
			itemByID[it.ID] = it
		}
		return nil
	}
	for i := 0; i < len(normalKeys); i += 400 {
		end := i + 400
		if end > len(normalKeys) {
			end = len(normalKeys)
		}
		if err := loadItems(s.db.Read().Where("series_id IN ?", normalKeys[i:end])); err != nil {
			return nil, err
		}
	}
	for i := 0; i < len(seasonIDs); i += 400 {
		end := i + 400
		if end > len(seasonIDs) {
			end = len(seasonIDs)
		}
		if err := loadItems(s.db.Read().Where("series_id = ? AND season_id IN ?", "", seasonIDs[i:end])); err != nil {
			return nil, err
		}
	}
	if len(itemByID) == 0 {
		return result, nil
	}
	itemIDs := make([]string, 0, len(itemByID))
	for id := range itemByID {
		itemIDs = append(itemIDs, id)
	}
	sort.Strings(itemIDs)
	udByItem := make(map[string]model.UserData, len(itemIDs))
	for i := 0; i < len(itemIDs); i += 500 {
		end := i + 500
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		var uds []model.UserData
		if err := s.db.Read().WithContext(ctx).Select("user_id, item_id, position_ticks, played, last_played_at, updated_at, hide_from_resume").
			Where("user_id = ? AND item_id IN ?", userID, itemIDs[i:end]).Find(&uds).Error; err != nil {
			return nil, err
		}
		for _, ud := range uds {
			udByItem[ud.ItemID] = ud
		}
	}
	var needDur []string
	for _, id := range itemIDs {
		if itemByID[id].RuntimeTicks <= 0 {
			needDur = append(needDur, id)
		}
	}
	durByItem := make(map[string]float64)
	for i := 0; i < len(needDur); i += 500 {
		end := i + 500
		if end > len(needDur) {
			end = len(needDur)
		}
		type durRow struct {
			ItemID string
			MaxDur float64
		}
		var rows []durRow
		if err := s.db.Read().WithContext(ctx).Table("media_sources").
			Select("item_id, MAX(duration_secs) AS max_dur").
			Where("item_id IN ? AND duration_secs > 0", needDur[i:end]).
			Group("item_id").Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			durByItem[r.ItemID] = r.MaxDur
		}
	}
	for _, id := range itemIDs {
		it := itemByID[id]
		ep := episodeRow{
			ID:                 it.ID,
			Type:               it.Type,
			SeriesID:           it.SeriesID,
			SeasonID:           it.SeasonID,
			SeasonSeriesID:     seasonSeries[it.SeasonID],
			SeasonNum:          it.SeasonNum,
			EpisodeNum:         it.EpisodeNum,
			RuntimeTicks:       it.RuntimeTicks,
			LibraryID:          it.LibraryID,
			SourceDurationSecs: durByItem[it.ID],
		}
		if ud, ok := udByItem[it.ID]; ok {
			ep.UDUserID = ud.UserID
			pos := ud.PositionTicks
			ep.PositionTicks = &pos
			played := ud.Played
			ep.Played = &played
			ep.LastPlayedAt = ud.LastPlayedAt
			upd := ud.UpdatedAt
			ep.UpdatedAt = &upd
			hide := ud.HideFromResume
			ep.HideFromResume = &hide
		}
		key := sameResumeKey(ep)
		if key == "" || !keySet[key] {
			continue
		}
		result[key] = append(result[key], ep)
	}
	for k := range result {
		sort.SliceStable(result[k], func(i, j int) bool {
			a, b := result[k][i], result[k][j]
			if a.SeasonNum != b.SeasonNum {
				return a.SeasonNum < b.SeasonNum
			}
			if a.EpisodeNum != b.EpisodeNum {
				return a.EpisodeNum < b.EpisodeNum
			}
			return a.ID < b.ID
		})
	}
	return result, nil
}

func (s *Service) computeSeriesState(ctx context.Context, userID, seriesKey string, rule Rule, episodes []episodeRow) *model.UserSeriesProgress {
	// Filter to episodes that actually map to this series key.
	eps := make([]episodeRow, 0, len(episodes))
	for _, ep := range episodes {
		if sameResumeKey(ep) == seriesKey {
			eps = append(eps, ep)
		}
	}
	if len(eps) == 0 {
		return nil
	}
	hasHistory := false
	librarySet := make(map[string]bool)
	for _, ep := range eps {
		if ep.LibraryID != "" {
			librarySet[ep.LibraryID] = true
		}
		if ep.UDUserID != "" && (derefBool(ep.Played) || derefInt(ep.PositionTicks) > 0) {
			hasHistory = true
		}
	}
	// Resume merged rows: same conditions as legacy loadResumeMergeRows.
	var rrows []resumeRow
	playedIDs := map[string]bool{}
	for _, ep := range eps {
		if ep.UDUserID == "" {
			continue
		}
		hide := derefBool(ep.HideFromResume)
		if hide {
			continue
		}
		pos := derefInt(ep.PositionTicks)
		played := derefBool(ep.Played)
		if !(pos > 0 || (ep.Type == "Episode" && played)) {
			continue
		}
		// Legacy loop ignores Season 0 rows entirely (including NextUp baseline).
		if ep.SeasonNum == 0 {
			continue
		}
		r := resumeRow{
			ID:             ep.ID,
			SeriesID:       ep.SeriesID,
			SeasonID:       ep.SeasonID,
			SeasonNum:      ep.SeasonNum,
			EpisodeNum:     ep.EpisodeNum,
			RuntimeTicks:   ep.RuntimeTicks,
			PositionTicks:  pos,
			Played:         played,
			ActivityAt:     activityOf(ep.LastPlayedAt, ep.UpdatedAt),
			UpdatedAt:      timeOrZero(ep.UpdatedAt),
			LibraryID:      ep.LibraryID,
			SourceDuration: ep.SourceDurationSecs,
		}
		rt := r.effectiveRuntimeTicks()
		effectivelyPlayed := played
		if !effectivelyPlayed {
			switch classify(pos, rt, rule) {
			case decisionCompleted:
				effectivelyPlayed = true
			case decisionResumable:
				// keep in-progress
			default:
				continue
			}
		}
		if effectivelyPlayed {
			playedIDs[ep.ID] = true
		}
		r.Played = effectivelyPlayed
		r.RuntimeTicks = rt
		rrows = append(rrows, r)
	}
	sort.SliceStable(rrows, func(i, j int) bool {
		a, b := rrows[i], rrows[j]
		if !a.ActivityAt.Equal(b.ActivityAt) {
			return a.ActivityAt.After(b.ActivityAt)
		}
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		if a.SeasonNum != b.SeasonNum {
			return a.SeasonNum > b.SeasonNum
		}
		if a.EpisodeNum != b.EpisodeNum {
			return a.EpisodeNum > b.EpisodeNum
		}
		return a.ID < b.ID
	})
	var latest, playedMax *resumeRow
	for i := range rrows {
		r := rrows[i]
		if latest == nil || r.ActivityAt.After(latest.ActivityAt) {
			c := r
			latest = &c
		}
		if r.Played && (playedMax == nil || isPlayedAfter(&r, playedMax)) {
			c := r
			playedMax = &c
		}
	}

	// Episodes ordered like the legacy episodesBySeries pass.
	epsSorted := make([]episodeRow, len(eps))
	copy(epsSorted, eps)
	sort.SliceStable(epsSorted, func(i, j int) bool {
		a, b := epsSorted[i], epsSorted[j]
		if a.SeasonNum != b.SeasonNum {
			return a.SeasonNum < b.SeasonNum
		}
		if a.EpisodeNum != b.EpisodeNum {
			return a.EpisodeNum < b.EpisodeNum
		}
		return a.ID < b.ID
	})
	libByItem := make(map[string]string, len(eps))
	for _, ep := range eps {
		libByItem[ep.ID] = ep.LibraryID
	}

	// Resume pick.
	resumeID, resumeKind := "", ""
	var resumeAct *time.Time
	if latest != nil && !latest.Played && latest.PositionTicks > 0 {
		resumeID = latest.ID
		resumeKind = "in_progress"
		t := latest.ActivityAt
		resumeAct = &t
	} else {
		cursor := latest
		if playedMax != nil && (cursor == nil || isPlayedAfter(playedMax, cursor)) {
			cursor = playedMax
		}
		if cursor != nil {
			resumeSeasonID := ""
			if latest != nil {
				resumeSeasonID = latest.SeasonID
			}
			seasonScoped := strings.HasPrefix(seriesKey, "season:")
			seasonScopedID := strings.TrimPrefix(seriesKey, "season:")
			for _, ep := range epsSorted {
				if ep.SeasonNum == 0 {
					continue
				}
				if seasonScoped {
					if ep.SeriesID != "" || ep.SeasonID != seasonScopedID {
						continue
					}
				} else if ep.SeriesID != seriesKey && !(ep.SeriesID == "" && resumeSeasonID != "" && ep.SeasonID == resumeSeasonID) {
					continue
				}
				cand := resumeRow{SeasonNum: ep.SeasonNum, EpisodeNum: ep.EpisodeNum}
				if !episodeComesAfter(*cursor, cand) {
					continue
				}
				if playedIDs[ep.ID] {
					continue
				}
				resumeID = ep.ID
				resumeKind = "next_up"
				t := cursor.ActivityAt
				resumeAct = &t
				break
			}
		}
	}

	// NextUp endpoint semantics: played episodes (ignore hide_from_resume and
	// resume thresholds), most recent played row per series is the cursor,
	// then first unplayed episode strictly after it (Season 0 allowed).
	type playedCursor struct {
		row   episodeRow
		act   time.Time
		upd   time.Time
		extra bool
	}
	nextEps := make([]episodeRow, 0, len(epsSorted))
	if !strings.HasPrefix(seriesKey, "season:") {
		for _, ep := range epsSorted {
			// Legacy GetNextUp groups strictly by non-empty items.series_id and
			// queries candidates with series_id IN (...), so Season-only/missing
			// series_id rows never appear there.
			if ep.SeriesID == seriesKey {
				nextEps = append(nextEps, ep)
			}
		}
	}
	nextSet := make(map[string]bool, len(nextEps))
	for _, ep := range nextEps {
		nextSet[ep.ID] = true
	}
	playedFlags := map[string]bool{}
	var playedRows []playedCursor
	for _, ep := range eps {
		if ep.UDUserID == "" {
			continue
		}
		if derefBool(ep.Played) {
			playedFlags[ep.ID] = true
			if nextSet[ep.ID] {
				playedRows = append(playedRows, playedCursor{
					row: ep,
					act: activityOf(ep.LastPlayedAt, ep.UpdatedAt),
					upd: timeOrZero(ep.UpdatedAt),
				})
			}
		}
	}
	sort.SliceStable(playedRows, func(i, j int) bool {
		a, b := playedRows[i], playedRows[j]
		if !a.act.Equal(b.act) {
			return a.act.After(b.act)
		}
		if !a.upd.Equal(b.upd) {
			return a.upd.After(b.upd)
		}
		return a.row.ID > b.row.ID
	})
	nextUpID := ""
	var nextUpAct, nextUpUpdated *time.Time
	if len(playedRows) > 0 {
		cur := playedRows[0].row
		for _, ep := range nextEps {
			if playedFlags[ep.ID] {
				continue
			}
			if ep.SeasonNum > cur.SeasonNum || (ep.SeasonNum == cur.SeasonNum && ep.EpisodeNum > cur.EpisodeNum) {
				nextUpID = ep.ID
				a := playedRows[0].act
				u := playedRows[0].upd
				nextUpAct = &a
				nextUpUpdated = &u
				break
			}
		}
	}
	if resumeID == "" && nextUpID == "" && !hasHistory {
		return nil
	}
	now := time.Now().UTC()
	row := &model.UserSeriesProgress{
		UserID:           userID,
		SeriesID:         seriesKey,
		ResumeItemID:     resumeID,
		ResumeKind:       resumeKind,
		ResumeActivityAt: resumeAct,
		NextUpItemID:     nextUpID,
		NextUpActivityAt: nextUpAct,
		NextUpUpdatedAt:  nextUpUpdated,
		RuleVersion:      rule.Version,
		UpdatedAt:        now,
	}
	if resumeID != "" {
		row.LibraryID = libByItem[resumeID]
		if latest != nil {
			u := latest.UpdatedAt
			if !u.IsZero() {
				row.ResumeUpdatedAt = &u
			}
			oa := latest.ActivityAt
			row.ResumeOrderActivityAt = &oa
			row.ResumeSeasonNum = latest.SeasonNum
			row.ResumeEpisodeNum = latest.EpisodeNum
			row.ResumeOrderItemID = latest.ID
		}
		row.ResumeOrderItemID = latestOrID(row.ResumeOrderItemID, latest)
	}
	if nextUpID != "" {
		row.NextUpLibraryID = libByItem[nextUpID]
	}
	if len(librarySet) > 0 {
		libs := make([]string, 0, len(librarySet))
		for id := range librarySet {
			libs = append(libs, id)
		}
		sort.Strings(libs)
		if b, err := json.Marshal(libs); err == nil {
			row.SeriesLibrariesJSON = string(b)
		}
	}
	return row
}

func latestOrID(id string, latest *resumeRow) string {
	if id != "" {
		return id
	}
	if latest != nil {
		return latest.ID
	}
	return ""
}

// RecomputeUserSeriesProgress recomputes one user's series state (O(episodes of
// that series)) and upserts/deletes the materialized row.
func (s *Service) RecomputeUserSeriesProgress(ctx context.Context, userID, seriesKey string) error {
	if s == nil || s.db == nil || userID == "" || seriesKey == "" {
		return nil
	}
	rule := ruleFromContext(ctx, s.db)
	for attempt := 0; attempt < 8; attempt++ {
		var meta model.UserResumeState
		metaErr := s.db.Read().WithContext(ctx).Where("user_id = ?", userID).First(&meta).Error
		if metaErr != nil {
			if errors.Is(metaErr, gorm.ErrRecordNotFound) {
				return s.EnsureUserState(ctx, userID)
			}
			return metaErr
		}
		if strings.TrimSpace(meta.RuleVersion) == "" {
			return s.EnsureUserState(ctx, userID)
		}
		if meta.RuleVersion != rule.Version || meta.FullDirty {
			return s.EnsureUserState(ctx, userID)
		}
		gen := meta.Generation
		expectedEpoch, expectedLibRev, capErr := s.captureEpochAndRev(ctx)
		if capErr != nil {
			return capErr
		}
		if meta.ProgressEpoch != expectedEpoch {
			// The rest of this user's materialized series were built under an
			// older progress epoch (e.g. a library reset/migration happened
			// since). Recomputing just this one series and then stamping
			// progress_epoch to the current epoch would falsely certify every
			// other still-stale row as current. Do a full rebuild instead.
			return s.EnsureUserState(ctx, userID)
		}
		eps, err := s.loadEpisodes(ctx, userID, seriesKey)
		if err != nil {
			return err
		}
		row := s.computeSeriesState(ctx, userID, seriesKey, rule, eps)
		now := time.Now().UTC()
		err = s.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := lockProgressBarrierTx(tx); err != nil {
				return err
			}
			var m model.UserResumeState
			if err := lockState(tx).Where("user_id = ?", userID).First(&m).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errProgressStale
				}
				return err
			}
			curEpoch, epochErr := readProgressEpochTx(tx)
			if epochErr != nil {
				return epochErr
			}
			if curEpoch != expectedEpoch {
				return errProgressStale
			}
			curRev, revErr := readLibraryRevisionTx(tx)
			if revErr != nil {
				return revErr
			}
			if curRev != expectedLibRev {
				return errProgressStale
			}
			if m.Generation != gen || m.RuleVersion != rule.Version || m.FullDirty {
				return errProgressStale
			}
			if row == nil {
				if err := tx.Where("user_id = ? AND series_id = ?", userID, seriesKey).Delete(&model.UserSeriesProgress{}).Error; err != nil {
					return err
				}
			} else {
				if err := tx.Clauses(clause.OnConflict{
					Columns:   []clause.Column{{Name: "user_id"}, {Name: "series_id"}},
					UpdateAll: true,
				}).Create(row).Error; err != nil {
					return err
				}
			}
			if !m.FullDirty {
				if err := tx.Where("user_id = ? AND series_id = ?", userID, seriesKey).Delete(&model.UserProgressDirty{}).Error; err != nil {
					return err
				}
			}
			return tx.Model(&model.UserResumeState{}).Where("user_id = ?", userID).
				Updates(map[string]any{"updated_at": now, "progress_epoch": expectedEpoch}).Error
		})
		if errors.Is(err, errProgressStale) {
			continue
		}
		return err
	}
	return s.EnsureUserState(ctx, userID)
}

// RecomputeForItem repairs the materialized state after a user_data write. The
// write hook already marked the affected series dirty in the same transaction.
func (s *Service) RecomputeForItem(ctx context.Context, userID, itemID string) error {
	if s == nil || s.db == nil || userID == "" || itemID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var it model.Item
	err := s.db.Read().WithContext(ctx).Select("id, type, series_id, season_id").
		Where("id = ?", itemID).Take(&it).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	key, ok := s.SeriesKeyForItem(&it)
	if !ok || key == "" {
		// Non-episode writes (movies, etc.) are read live; no episode progress rebuild needed.
		return nil
	}
	return s.RecomputeUserSeriesProgress(ctx, userID, key)
}

// SeriesKeyForItemID resolves the legacy resume series key for an item id.
func (s *Service) SeriesKeyForItemID(itemID string) (string, bool) {
	if s == nil || s.db == nil || itemID == "" {
		return "", false
	}
	var it model.Item
	if err := s.db.Read().Where("id = ?", itemID).First(&it).Error; err != nil {
		return "", false
	}
	return s.SeriesKeyForItem(&it)
}

func (s *Service) SeriesKeyForItem(it *model.Item) (string, bool) {
	if it == nil {
		return "", false
	}
	if it.Type == "Episode" {
		if it.SeriesID != "" {
			return it.SeriesID, true
		}
		if it.SeasonID != "" {
			var season model.Item
			if err := s.db.Read().Select("id, series_id").Where("id = ?", it.SeasonID).First(&season).Error; err == nil && season.SeriesID != "" {
				return season.SeriesID, true
			}
			return "season:" + it.SeasonID, true
		}
		return "", false
	}
	if it.Type == "Series" {
		return it.ID, true
	}
	if it.Type == "Season" {
		if it.SeriesID != "" {
			return it.SeriesID, true
		}
		return "season:" + it.ID, true
	}
	return "", false
}

// userSeriesKeys collects all series keys that this user has any user_data rows
// for (episodes only; keys are derived via SeriesKeyForItem). Queries drive from
// user_data and batch-load item rows, avoiding a full items scan on PostgreSQL.
func (s *Service) userSeriesKeys(ctx context.Context, userID string) ([]string, error) {
	var uds []model.UserData
	if err := s.db.Read().WithContext(ctx).Where("user_id = ?", userID).Find(&uds).Error; err != nil {
		return nil, err
	}
	if len(uds) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(uds))
	for _, ud := range uds {
		if ud.ItemID != "" {
			ids = append(ids, ud.ItemID)
		}
	}
	itemByID := map[string]model.Item{}
	for i := 0; i < len(ids); i += 500 {
		end := i + 500
		if end > len(ids) {
			end = len(ids)
		}
		var its []model.Item
		if err := s.db.Read().WithContext(ctx).Select("id, type, series_id, season_id, soft_deleted_at").
			Where("id IN ?", ids[i:end]).Find(&its).Error; err != nil {
			return nil, err
		}
		for _, it := range its {
			itemByID[it.ID] = it
		}
	}
	seasonIDs := map[string]bool{}
	for _, it := range itemByID {
		if it.Type == "Episode" && it.SeriesID == "" && it.SeasonID != "" {
			seasonIDs[it.SeasonID] = true
		}
	}
	seasonSeries := map[string]string{}
	if len(seasonIDs) > 0 {
		sl := make([]string, 0, len(seasonIDs))
		for id := range seasonIDs {
			sl = append(sl, id)
		}
		for i := 0; i < len(sl); i += 500 {
			end := i + 500
			if end > len(sl) {
				end = len(sl)
			}
			var seasons []model.Item
			if err := s.db.Read().WithContext(ctx).Select("id, series_id").Where("id IN ?", sl[i:end]).Find(&seasons).Error; err != nil {
				return nil, err
			}
			for _, se := range seasons {
				seasonSeries[se.ID] = se.SeriesID
			}
		}
	}
	keySet := map[string]bool{}
	for _, it := range itemByID {
		if it.Type != "Episode" || it.SoftDeletedAt != nil {
			continue
		}
		key := it.SeriesID
		if key == "" {
			key = seasonSeries[it.SeasonID]
		}
		if key == "" && it.SeasonID != "" {
			key = "season:" + it.SeasonID
		}
		if key != "" {
			keySet[key] = true
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

func (s *Service) buildUserRows(ctx context.Context, userID string, keys []string) ([]model.UserSeriesProgress, error) {
	return s.buildUserRowsWithRule(ctx, userID, keys, LoadRule(s.db))
}

func (s *Service) buildUserRowsWithRule(ctx context.Context, userID string, keys []string, rule Rule) ([]model.UserSeriesProgress, error) {
	rows := make([]model.UserSeriesProgress, 0, len(keys))
	batched, err := s.loadEpisodesBatch(ctx, userID, keys)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		eps := batched[key]
		if row := s.computeSeriesState(ctx, userID, key, rule, eps); row != nil {
			rows = append(rows, *row)
		}
	}
	return rows, nil
}

// EnsureUserState builds or repairs the user's materialized state when missing,
// stale for the active rule version, or containing dirty series rows. It uses
// singleflight per user and never writes a clean marker when a build fails.
func lockState(tx *gorm.DB) *gorm.DB {
	if tx != nil && tx.Dialector.Name() == "postgres" {
		return tx.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return tx
}

type ruleCtxKey struct{}

// WithRuleSnapshot pins the resume rule (including Version) into ctx so all
// reads/writes within one request use the same Rule snapshot.
func WithRuleSnapshot(ctx context.Context, r Rule) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ruleCtxKey{}, r)
}

func ruleFromContext(ctx context.Context, db *database.DB) Rule {
	if ctx != nil {
		if r, ok := ctx.Value(ruleCtxKey{}).(Rule); ok && r.Version != "" {
			return r
		}
	}
	return LoadRule(db)
}

func RuleFromContext(ctx context.Context, db *database.DB) Rule {
	return ruleFromContext(ctx, db)
}

func lockProgressBarrierTx(tx *gorm.DB) error {
	if tx == nil || tx.Dialector.Name() != "postgres" {
		return nil
	}
	// Ordinary progress writers take only a shared KEY SHARE lock on the
	// epoch/revision rows so independent users' writes never serialize
	// against each other; only ResetAll's explicit FOR UPDATE below is
	// mutually exclusive with this lock. Each row uses its own Setting
	// variable: reusing one across both First() calls let GORM fold the
	// first call's now-populated primary key into the second call's
	// WHERE clause, so the second lookup silently matched nothing.
	var epochSetting model.Setting
	if err := tx.Clauses(clause.Locking{Strength: "KEY SHARE"}).Where("key = ?", "progress_epoch").First(&epochSetting).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	var revSetting model.Setting
	if err := tx.Clauses(clause.Locking{Strength: "KEY SHARE"}).Where("key = ?", "library_revision").First(&revSetting).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	return nil
}

// lockProgressBarrierForInvalidateTx is used only by content-publishing
// paths (InvalidateSeries) that bump library_revision transactionally. It
// takes the shared epoch lock first (same fixed order as ordinary writers,
// avoiding deadlock), then an EXCLUSIVE FOR UPDATE lock on library_revision
// -- creating the row first if it doesn't exist yet, so the exclusivity is
// never silently skipped. Ordinary rebuild/repair paths keep taking only a
// compatible FOR KEY SHARE lock on the same row via lockProgressBarrierTx;
// that shared lock now conflicts with this exclusive one, closing the
// window where a rebuild could read stale pre-invalidation data and still
// commit a clean anchor between this transaction's enumeration step and
// its revision bump.
func lockProgressBarrierForInvalidateTx(tx *gorm.DB, now time.Time) error {
	if tx == nil || tx.Dialector.Name() != "postgres" {
		return nil
	}
	var epochSetting model.Setting
	if err := tx.Clauses(clause.Locking{Strength: "KEY SHARE"}).Where("key = ?", "progress_epoch").First(&epochSetting).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	var revSetting model.Setting
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("key = ?", "library_revision").First(&revSetting).Error
	if err == nil {
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if err := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoNothing: true,
	}).Create(&model.Setting{Key: "library_revision", Value: "1", UpdatedAt: now}).Error; err != nil {
		return err
	}
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("key = ?", "library_revision").First(&revSetting).Error
}

// AcquireBarrier takes the shared progress barrier lock within tx (a no-op
// outside PostgreSQL). Callers that write a users row and, later in the
// SAME transaction, do something that itself takes this barrier (e.g. a
// UserData AfterSave hook during a bulk restore) must acquire it here FIRST,
// before touching users -- otherwise a concurrent ResetAll (which locks the
// barrier EXCLUSIVELY before updating every users row) can deadlock:
// ResetAll blocked on the users row this transaction already holds, and this
// transaction blocked on the barrier ResetAll already holds.
func AcquireBarrier(tx *gorm.DB) error {
	return lockProgressBarrierTx(tx)
}

// AcquireExclusiveBarrier takes the EXCLUSIVE progress barrier lock within
// tx (a no-op outside PostgreSQL): the same FOR UPDATE lock on progress_epoch
// that ResetAll uses, which conflicts with every ordinary writer's shared
// FOR KEY SHARE (lockProgressBarrierTx/lockProgressBarrier). Bulk restores
// that save many users rows and, later in the SAME transaction, save many
// user_data rows (whose AfterSave hook writes users.data_revision) must call
// this FIRST, before touching any business row -- not AcquireBarrier. A
// shared barrier only keeps restore compatible with concurrent ordinary
// writers, it does not keep their business-row lock order (user_data then
// users) from running concurrently with restore's own (users then
// user_data), which is a reverse-order deadlock the shared lock cannot
// prevent. Ordinary writers must likewise call AcquireBarrier as the very
// FIRST statement of their transaction -- before their own business-row
// write, not only inside a later hook -- so that whichever side (restore's
// exclusive request or a writer's shared request) arrives first blocks the
// other out before either one touches users or user_data, closing the
// cycle entirely instead of just upgrading restore's own lock strength.
func AcquireExclusiveBarrier(tx *gorm.DB) error {
	if tx == nil || tx.Dialector.Name() != "postgres" {
		return nil
	}
	var es model.Setting
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("key = ?", "progress_epoch").First(&es).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key"}},
			DoNothing: true,
		}).Create(&model.Setting{Key: "progress_epoch", Value: "1", UpdatedAt: time.Now().UTC()}).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("key = ?", "progress_epoch").First(&es).Error; err != nil {
			return err
		}
	}
	return nil
}

// BumpLibraryRevision publishes a new library revision for callers that
// have no specific series/user set to mark dirty (e.g. a root-folder
// reparent or a migration pass) -- it still goes through the same exclusive
// barrier and same-transaction commit protocol as InvalidateSeries, so a
// rebuild reading the old revision under the ordinary shared barrier lock
// can never race a plain revision bump the way it could race a bare
// BumpLibraryRevisionErr call that took no PostgreSQL row lock at all.
func BumpLibraryRevision(db *database.DB) error {
	if db == nil {
		return nil
	}
	now := time.Now().UTC()
	libRev := fmt.Sprintf("%d", now.UnixNano())
	err := db.Gorm.Transaction(func(tx *gorm.DB) error {
		if err := lockProgressBarrierForInvalidateTx(tx, now); err != nil {
			return err
		}
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
		}).Create(&model.Setting{Key: "library_revision", Value: libRev, UpdatedAt: now}).Error
	})
	if err == nil {
		db.PublishLibraryRevision()
	}
	return err
}

func readLibraryRevisionTx(tx *gorm.DB) (string, error) {
	var s model.Setting
	err := tx.Where("key = ?", "library_revision").First(&s).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "1", nil
		}
		return "", err
	}
	if strings.TrimSpace(s.Value) == "" {
		return "1", nil
	}
	return s.Value, nil
}

func readProgressEpochTx(tx *gorm.DB) (int64, error) {
	var s model.Setting
	err := tx.Where("key = ?", "progress_epoch").First(&s).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, nil
		}
		return 0, err
	}
	var v int64
	if _, err := fmt.Sscanf(strings.TrimSpace(s.Value), "%d", &v); err != nil {
		return 0, nil
	}
	return v, nil
}

func (s *Service) captureEpochAndRev(ctx context.Context) (int64, string, error) {
	q := s.db.Read()
	if ctx != nil {
		q = q.WithContext(ctx)
	}
	var epochSetting, revSetting model.Setting
	if err := q.Where("key = ?", "progress_epoch").First(&epochSetting).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, "", err
		}
	}
	if err := s.db.Read().WithContext(ctx).Where("key = ?", "library_revision").First(&revSetting).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, "", err
		}
	}
	var epoch int64
	if strings.TrimSpace(epochSetting.Value) != "" {
		_, _ = fmt.Sscanf(strings.TrimSpace(epochSetting.Value), "%d", &epoch)
	}
	rev := strings.TrimSpace(revSetting.Value)
	if rev == "" {
		rev = "1"
	}
	return epoch, rev, nil
}

func (s *Service) currentProgressEpoch(ctx context.Context) (int64, error) {
	q := s.db.Read()
	if ctx != nil {
		q = q.WithContext(ctx)
	}
	var setting model.Setting
	if err := q.Where("key = ?", "progress_epoch").First(&setting).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, nil
		}
		return 0, err
	}
	var v int64
	if _, err := fmt.Sscanf(strings.TrimSpace(setting.Value), "%d", &v); err != nil {
		return 0, nil
	}
	return v, nil
}
func (s *Service) loadDirtyKeys(ctx context.Context, userID string, ruleVersion string) ([]string, error) {
	keySet := map[string]bool{}
	var ruleDirty []string
	// Count both sides via covering indexes first: in the steady state every
	// materialized row already carries the active rule_version, so this avoids
	// a full table scan just to discover there are zero mismatched rows.
	var totalStates, currentRuleStates int64
	if err := s.db.Read().WithContext(ctx).Model(&model.UserSeriesProgress{}).
		Where("user_id = ?", userID).Count(&totalStates).Error; err != nil {
		return nil, err
	}
	if totalStates > 0 {
		if err := s.db.Read().WithContext(ctx).Model(&model.UserSeriesProgress{}).
			Where("user_id = ? AND rule_version = ?", userID, ruleVersion).Count(&currentRuleStates).Error; err != nil {
			return nil, err
		}
	}
	if totalStates != currentRuleStates {
		if err := s.db.Read().WithContext(ctx).Model(&model.UserSeriesProgress{}).
			Where("user_id = ? AND rule_version <> ?", userID, ruleVersion).
			Distinct("series_id").Pluck("series_id", &ruleDirty).Error; err != nil {
			return nil, err
		}
	}
	for _, k := range ruleDirty {
		if k != "" {
			keySet[k] = true
		}
	}
	var tracked []string
	if err := s.db.Read().WithContext(ctx).Model(&model.UserProgressDirty{}).
		Where("user_id = ?", userID).Pluck("series_id", &tracked).Error; err != nil {
		return nil, err
	}
	for _, k := range tracked {
		if k != "" {
			keySet[k] = true
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

func (s *Service) EnsureUserState(ctx context.Context, userID string) error {
	if s == nil || s.db == nil || userID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	rule := ruleFromContext(ctx, s.db)
	type cleanCheckRow struct {
		RuleVersion     string
		Dirty           bool
		FullDirty       bool
		ProgressEpoch   int64
		CurEpochRaw     string
		HasTrackedDirty bool
		HasRuleDirty    bool
	}
	for attempt := 0; attempt < 12; attempt++ {
		var rows []cleanCheckRow
		if err := s.db.Read().WithContext(ctx).Raw(`SELECT
			urs.rule_version,
			urs.dirty,
			urs.full_dirty,
			urs.progress_epoch,
			COALESCE((SELECT value FROM settings WHERE key = 'progress_epoch'), '0') AS cur_epoch_raw,
			EXISTS(SELECT 1 FROM user_progress_dirty WHERE user_id = ?) AS has_tracked_dirty,
			EXISTS(SELECT 1 FROM user_series_progress WHERE user_id = ? AND (rule_version < ? OR rule_version > ?)) AS has_rule_dirty
		FROM user_resume_state urs
		WHERE urs.user_id = ?
		LIMIT 1`, userID, userID, rule.Version, rule.Version, userID).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 1 {
			meta := rows[0]
			var curEpoch int64
			if trimmed := strings.TrimSpace(meta.CurEpochRaw); trimmed != "" {
				_, _ = fmt.Sscanf(trimmed, "%d", &curEpoch)
			}
			if meta.RuleVersion == rule.Version && !meta.Dirty && !meta.FullDirty && !meta.HasTrackedDirty && !meta.HasRuleDirty && meta.ProgressEpoch == curEpoch {
				return nil
			}
		}
		err := s.singleflight(ctx, userID+":state:"+rule.Version, func() error {
			epoch, libRev, capErr := s.captureEpochAndRev(ctx)
			if capErr != nil {
				return capErr
			}
			var m model.UserResumeState
			mErr := s.db.Read().WithContext(ctx).Where("user_id = ?", userID).First(&m).Error
			if mErr != nil && !errors.Is(mErr, gorm.ErrRecordNotFound) {
				return mErr
			}
			hasM := mErr == nil
			dk, derr := s.loadDirtyKeys(ctx, userID, rule.Version)
			if derr != nil {
				return derr
			}
			if hasM && m.RuleVersion == rule.Version {
				if !m.Dirty && !m.FullDirty && len(dk) == 0 && m.ProgressEpoch == epoch {
					return nil
				}
				if !m.FullDirty && len(dk) > 0 && m.ProgressEpoch == epoch {
					return s.repairDirtyCASWithEpochRev(ctx, userID, rule, dk, m.Generation, epoch, libRev)
				}
			}
			gen := int64(0)
			if hasM {
				gen = m.Generation
			}
			return s.rebuildAllCASWithEpochRev(ctx, userID, rule, gen, epoch, libRev)
		})
		if errors.Is(err, errProgressStale) {
			continue
		}
		return err
	}
	return errProgressStale
}

func (s *Service) rebuildAllCAS(ctx context.Context, userID string, rule Rule, expectedGen int64) error {
	return s.rebuildAllCASWithEpoch(ctx, userID, rule, expectedGen, s.db.GetProgressEpoch())
}

func (s *Service) rebuildAllCASWithEpoch(ctx context.Context, userID string, rule Rule, expectedGen int64, expectedEpoch int64) error {
	_, libRev, err := s.captureEpochAndRev(ctx)
	if err != nil {
		return err
	}
	return s.rebuildAllCASWithEpochRev(ctx, userID, rule, expectedGen, expectedEpoch, libRev)
}

func (s *Service) rebuildAllCASWithEpochRev(ctx context.Context, userID string, rule Rule, expectedGen int64, expectedEpoch int64, expectedLibRev string) error {
	keys, err := s.userSeriesKeys(ctx, userID)
	if err != nil {
		return err
	}
	rows, err := s.buildUserRowsWithRule(ctx, userID, keys, rule)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	return s.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockProgressBarrierTx(tx); err != nil {
			return err
		}
		var m model.UserResumeState
		mErr := lockState(tx).Where("user_id = ?", userID).First(&m).Error
		if mErr != nil && !errors.Is(mErr, gorm.ErrRecordNotFound) {
			return mErr
		}
		curEpoch, epochErr := readProgressEpochTx(tx)
		if epochErr != nil {
			return epochErr
		}
		if curEpoch != expectedEpoch {
			return errProgressStale
		}
		curRev, revErr := readLibraryRevisionTx(tx)
		if revErr != nil {
			return revErr
		}
		if curRev != expectedLibRev {
			return errProgressStale
		}
		if mErr == nil && m.Generation != expectedGen {
			return errProgressStale
		}
		if errors.Is(mErr, gorm.ErrRecordNotFound) && expectedGen != 0 {
			return errProgressStale
		}
		if err := tx.Where("user_id = ?", userID).Delete(&model.UserSeriesProgress{}).Error; err != nil {
			return err
		}
		if len(rows) > 0 {
			if err := tx.CreateInBatches(&rows, 200).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("user_id = ?", userID).Delete(&model.UserProgressDirty{}).Error; err != nil {
			return err
		}
		res := tx.Exec(`INSERT INTO user_resume_state (user_id, rule_version, dirty, full_dirty, generation, progress_epoch, built_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (user_id) DO UPDATE SET
				rule_version = ?,
				dirty = ?,
				full_dirty = ?,
				progress_epoch = ?,
				built_at = ?,
				updated_at = ?
			WHERE user_resume_state.generation = ?`,
			userID, rule.Version, false, false, expectedGen, expectedEpoch, now, now,
			rule.Version, false, false, expectedEpoch, now, now, expectedGen)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errProgressStale
		}
		return nil
	})
}

func (s *Service) repairDirtyCAS(ctx context.Context, userID string, rule Rule, keys []string, expectedGen int64) error {
	return s.repairDirtyCASWithEpoch(ctx, userID, rule, keys, expectedGen, s.db.GetProgressEpoch())
}

func (s *Service) repairDirtyCASWithEpoch(ctx context.Context, userID string, rule Rule, keys []string, expectedGen int64, expectedEpoch int64) error {
	_, libRev, err := s.captureEpochAndRev(ctx)
	if err != nil {
		return err
	}
	return s.repairDirtyCASWithEpochRev(ctx, userID, rule, keys, expectedGen, expectedEpoch, libRev)
}

func (s *Service) repairDirtyCASWithEpochRev(ctx context.Context, userID string, rule Rule, keys []string, expectedGen int64, expectedEpoch int64, expectedLibRev string) error {
	rows, err := s.buildUserRowsWithRule(ctx, userID, keys, rule)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	rowByKey := map[string]model.UserSeriesProgress{}
	for _, r := range rows {
		rowByKey[r.SeriesID] = r
	}
	return s.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockProgressBarrierTx(tx); err != nil {
			return err
		}
		var m model.UserResumeState
		if err := lockState(tx).Where("user_id = ?", userID).First(&m).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errProgressStale
			}
			return err
		}
		curEpoch, epochErr := readProgressEpochTx(tx)
		if epochErr != nil {
			return epochErr
		}
		if curEpoch != expectedEpoch {
			return errProgressStale
		}
		curRev, revErr := readLibraryRevisionTx(tx)
		if revErr != nil {
			return revErr
		}
		if curRev != expectedLibRev {
			return errProgressStale
		}
		if m.Generation != expectedGen || m.RuleVersion != rule.Version || m.FullDirty || m.ProgressEpoch != expectedEpoch {
			return errProgressStale
		}
		for _, key := range keys {
			if err := tx.Where("user_id = ? AND series_id = ?", userID, key).Delete(&model.UserSeriesProgress{}).Error; err != nil {
				return err
			}
			if r, ok := rowByKey[key]; ok {
				rr := r
				if err := tx.Create(&rr).Error; err != nil {
					return err
				}
			}
			if key != "" {
				if err := tx.Where("user_id = ? AND series_id = ?", userID, key).Delete(&model.UserProgressDirty{}).Error; err != nil {
					return err
				}
			}
		}
		var remaining int64
		if err := tx.Model(&model.UserSeriesProgress{}).
			Where("user_id = ? AND rule_version <> ?", userID, rule.Version).
			Count(&remaining).Error; err != nil {
			return err
		}
		var remainingTracked int64
		if err := tx.Model(&model.UserProgressDirty{}).Where("user_id = ?", userID).Count(&remainingTracked).Error; err != nil {
			return err
		}
		stillDirty := remaining > 0 || remainingTracked > 0
		res := tx.Exec(`UPDATE user_resume_state
			SET dirty = ?, full_dirty = ?, rule_version = ?, progress_epoch = ?, built_at = CASE WHEN ? THEN ? ELSE built_at END, updated_at = ?
			WHERE user_id = ? AND generation = ?`,
			stillDirty, false, rule.Version, expectedEpoch, !stillDirty, now, now, userID, expectedGen)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errProgressStale
		}
		return nil
	})
}

// MarkUserDirty marks a user's state for rebuild on the next read.
func MarkUserDirty(db *database.DB, userID string) error {
	if db == nil || userID == "" {
		return nil
	}
	return db.Gorm.Transaction(func(tx *gorm.DB) error {
		return model.BumpUserGenerationDirty(tx, userID)
	})
}

// InvalidateSeries marks materialized rows for the given series keys dirty for
// all users; the next read repairs only those series. It runs in one
// transaction so callers can safely publish a new library revision afterwards.
func InvalidateSeries(db *database.DB, keys ...string) error {
	if db == nil || len(keys) == 0 {
		return nil
	}
	clean := make([]string, 0, len(keys))
	seen := map[string]bool{}
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		clean = append(clean, k)
	}
	if len(clean) == 0 {
		return nil
	}
	now := time.Now().UTC()
	libRev := fmt.Sprintf("%d", now.UnixNano())
	// Lock order: shared epoch lock first, then an EXCLUSIVE lock on
	// library_revision (so this invalidation is mutually exclusive with any
	// rebuild's compatible FOR KEY SHARE lock on the same row), then sorted
	// user_resume_state rows (explicitly ordered FOR UPDATE on PostgreSQL),
	// then child tables.
	err := db.Gorm.Transaction(func(tx *gorm.DB) error {
		if err := lockProgressBarrierForInvalidateTx(tx, now); err != nil {
			return err
		}
		userSet := map[string]bool{}
		for i := 0; i < len(clean); i += 500 {
			end := i + 500
			if end > len(clean) {
				end = len(clean)
			}
			var userIDs []string
			if err := tx.Model(&model.UserSeriesProgress{}).
				Where("series_id IN ?", clean[i:end]).
				Distinct("user_id").Pluck("user_id", &userIDs).Error; err != nil {
				return err
			}
			for _, u := range userIDs {
				userSet[u] = true
			}
		}
		if len(userSet) > 0 {
			users := make([]string, 0, len(userSet))
			for u := range userSet {
				users = append(users, u)
			}
			sort.Strings(users)
			for i := 0; i < len(users); i += 500 {
				end := i + 500
				if end > len(users) {
					end = len(users)
				}
				if tx.Dialector.Name() == "postgres" {
					var locked []model.UserResumeState
					if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
						Where("user_id IN ?", users[i:end]).
						Order("user_id ASC").
						Find(&locked).Error; err != nil {
						return err
					}
				}
				if err := tx.Model(&model.UserResumeState{}).
					Where("user_id IN ?", users[i:end]).
					Updates(map[string]any{
						"dirty":      true,
						"generation": gorm.Expr("generation + 1"),
						"updated_at": now,
					}).Error; err != nil {
					return err
				}
			}
			for i := 0; i < len(clean); i += 500 {
				end := i + 500
				if end > len(clean) {
					end = len(clean)
				}
				if err := tx.Model(&model.UserSeriesProgress{}).
					Where("series_id IN ?", clean[i:end]).
					Update("rule_version", "dirty").Error; err != nil {
					return err
				}
			}
			for i := 0; i < len(users); i += 500 {
				end := i + 500
				if end > len(users) {
					end = len(users)
				}
				rev := fmt.Sprintf("%d", now.UnixNano()+int64(i))
				if err := tx.Model(&model.User{}).
					Where("id IN ?", users[i:end]).
					UpdateColumn("data_revision", rev).Error; err != nil {
					return err
				}
			}
		}
		// Publish the new library revision inside the SAME transaction as the
		// dirty-marking above (or alone, when no user has materialized this
		// series yet) so a concurrent build can never observe post-invalidation
		// rows while still reading the pre-invalidation library revision. That
		// gap previously let a stale rebuild commit a "no next episode" anchor
		// between invalidation and the revision bump.
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
		}).Create(&model.Setting{Key: "library_revision", Value: libRev, UpdatedAt: now}).Error; err != nil {
			return err
		}
		return nil
	})
	if err == nil {
		db.PublishLibraryRevision()
	}
	return err
}

// InvalidateForItemIDs resolves series keys for item ids (including
// soft-deleted rows) and marks their progress rows dirty. Queries only the
// changed ids, never all items.
func InvalidateForItemIDs(db *database.DB, itemIDs ...string) error {
	if db == nil || len(itemIDs) == 0 {
		return nil
	}
	keys := make([]string, 0, len(itemIDs))
	seasonIDs := map[string]bool{}
	itemsByID := map[string]model.Item{}
	for i := 0; i < len(itemIDs); i += 500 {
		end := i + 500
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		var its []model.Item
		if err := db.Read().Select("id, type, series_id, season_id").Where("id IN ?", itemIDs[i:end]).Find(&its).Error; err != nil {
			return err
		}
		for _, it := range its {
			itemsByID[it.ID] = it
		}
	}
	for _, it := range itemsByID {
		switch it.Type {
		case "Episode":
			if it.SeriesID != "" {
				keys = append(keys, it.SeriesID)
			} else if it.SeasonID != "" {
				seasonIDs[it.SeasonID] = true
				keys = append(keys, "season:"+it.SeasonID)
			}
		case "Series":
			keys = append(keys, it.ID)
		case "Season":
			if it.SeriesID != "" {
				keys = append(keys, it.SeriesID)
			} else if it.ID != "" {
				keys = append(keys, "season:"+it.ID)
			}
		}
	}
	if len(seasonIDs) > 0 {
		sl := make([]string, 0, len(seasonIDs))
		for id := range seasonIDs {
			sl = append(sl, id)
		}
		var seasons []model.Item
		if err := db.Read().Select("id, series_id").Where("id IN ?", sl).Find(&seasons).Error; err != nil {
			return err
		}
		for _, se := range seasons {
			if se.SeriesID != "" {
				keys = append(keys, se.SeriesID)
			}
		}
	}
	if len(keys) == 0 {
		// Every resolved item was a non-series type (e.g. a movie): there is
		// no per-user series state to invalidate, but the library revision
		// still needs to move so movie/list caches keyed on it refresh.
		return BumpLibraryRevision(db)
	}
	return InvalidateSeries(db, keys...)
}

// InvalidateForItems is the snapshot-friendly variant for scanner removed items.
func InvalidateForItems(db *database.DB, items []model.Item) error {
	keys := make([]string, 0, len(items))
	seasonIDs := map[string]bool{}
	for _, it := range items {
		switch it.Type {
		case "Episode":
			if it.SeriesID != "" {
				keys = append(keys, it.SeriesID)
			} else if it.SeasonID != "" {
				seasonIDs[it.SeasonID] = true
				keys = append(keys, "season:"+it.SeasonID)
			}
		case "Series":
			keys = append(keys, it.ID)
		case "Season":
			if it.SeriesID != "" {
				keys = append(keys, it.SeriesID)
			} else if it.ID != "" {
				keys = append(keys, "season:"+it.ID)
			}
		}
	}
	if len(seasonIDs) > 0 && db != nil {
		sl := make([]string, 0, len(seasonIDs))
		for id := range seasonIDs {
			sl = append(sl, id)
		}
		var seasons []model.Item
		if err := db.Read().Select("id, series_id").Where("id IN ?", sl).Find(&seasons).Error; err != nil {
			return err
		}
		for _, se := range seasons {
			if se.SeriesID != "" {
				keys = append(keys, se.SeriesID)
			}
		}
	}
	if len(keys) == 0 {
		// Every resolved item was a non-series type (e.g. a movie): there is
		// no per-user series state to invalidate, but the library revision
		// still needs to move so movie/list caches keyed on it refresh.
		if db == nil {
			return nil
		}
		return BumpLibraryRevision(db)
	}
	return InvalidateSeries(db, keys...)
}

// RecordPendingInvalidation durably records itemID for later invalidation in
// the SAME transaction as a caller's own write (e.g. a runtime_ticks
// update), so a later failure to invalidate immediately can always be
// retried from this durable row instead of depending on the original write
// being redone (which a "WHERE ... = 0"-style guard may never allow again).
func RecordPendingInvalidation(tx *gorm.DB, itemID, kind string) error {
	if tx == nil || strings.TrimSpace(itemID) == "" {
		return nil
	}
	return tx.Create(&model.ProgressPendingInvalidation{
		ItemID:    itemID,
		Kind:      kind,
		CreatedAt: time.Now().UTC(),
	}).Error
}

// FlushPendingInvalidations processes pending-invalidation rows in bounded
// batches, invalidates the affected items, and only then deletes exactly the
// rows it processed (by id, snapshotted per batch) -- rows appended
// concurrently are left for the next call, and a failed invalidation leaves
// every row of that batch in place for retry.
func FlushPendingInvalidations(db *database.DB) error {
	if db == nil {
		return nil
	}
	for {
		var rows []model.ProgressPendingInvalidation
		if err := db.Gorm.Order("id ASC").Limit(500).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		batchIDs := make([]int64, 0, len(rows))
		seen := map[string]bool{}
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			batchIDs = append(batchIDs, r.ID)
			if r.ItemID != "" && !seen[r.ItemID] {
				seen[r.ItemID] = true
				ids = append(ids, r.ItemID)
			}
		}
		if err := InvalidateForItemIDs(db, ids...); err != nil {
			return err
		}
		// Delete exactly the primary keys read into this batch -- never a
		// range (e.g. "id <= maxID"), since on PostgreSQL a lower sequence
		// value can still be committed by a concurrent transaction after
		// this batch's SELECT already ran, and a range delete would wipe
		// that still-unprocessed row out from under its own writer.
		if err := db.Gorm.Where("id IN ?", batchIDs).Delete(&model.ProgressPendingInvalidation{}).Error; err != nil {
			return err
		}
		if len(rows) < 500 {
			return nil
		}
	}
}

// ResetAll clears materialized progress for every user (used after migration,
// backup restore, and destructive merges). The next read lazily rebuilds.
func ResetAll(db *database.DB) error {
	if db == nil {
		return nil
	}
	rev := fmt.Sprintf("%d", time.Now().UnixNano())
	now := time.Now().UTC()
	err := db.Gorm.Transaction(func(tx *gorm.DB) error {
		// Bump the persisted global epoch first so any in-flight build that
		// started before this reset is rejected on commit, even if it recreates
		// the state row after we delete it. The epoch lives in settings and is
		// never deleted by ResetAll.
		if tx.Dialector.Name() == "postgres" {
			// Acquire the exclusive FOR UPDATE lock on the epoch row so this
			// global reset is strictly mutually exclusive with every ordinary
			// progress writer's shared FOR KEY SHARE lock (lockProgressBarrierTx /
			// lockProgressBarrier). The UPDATE below only touches the non-key
			// "value" column and would otherwise take just a FOR NO KEY UPDATE
			// tuple lock, which does not conflict with FOR KEY SHARE.
			var es model.Setting
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("key = ?", "progress_epoch").First(&es).Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
			}
		}
		res := tx.Exec(`UPDATE settings SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT), updated_at = ? WHERE key = ?`, now, "progress_epoch")
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			if err := tx.Exec(`INSERT INTO settings (key, value, encrypted, updated_at) VALUES (?, ?, ?, ?)`,
				"progress_epoch", "1", false, now).Error; err != nil {
				return err
			}
		}
		// Lock every user_resume_state row in stable primary-key order before
		// touching child tables so resets never form a reverse lock cycle.
		if tx.Dialector.Name() == "postgres" {
			var states []model.UserResumeState
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Select("user_id").
				Order("user_id ASC").
				Find(&states).Error; err != nil {
				return err
			}
		}
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.UserProgressDirty{}).Error; err != nil {
			return err
		}
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.UserSeriesProgress{}).Error; err != nil {
			return err
		}
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.UserResumeState{}).Error; err != nil {
			return err
		}
		return tx.Model(&model.User{}).Session(&gorm.Session{AllowGlobalUpdate: true}).
			UpdateColumn("data_revision", rev).Error
	})
	if err == nil {
		db.InvalidateSettingsCache()
	}
	return err
}

func DeleteUserState(db *database.DB, userID string) error {
	if db == nil || userID == "" {
		return nil
	}
	return db.Gorm.Transaction(func(tx *gorm.DB) error {
		if err := lockProgressBarrierTx(tx); err != nil {
			return err
		}
		if tx.Dialector.Name() == "postgres" {
			var state model.UserResumeState
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("user_id = ?", userID).
				Order("user_id ASC").
				First(&state).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		if err := tx.Where("user_id = ?", userID).Delete(&model.UserProgressDirty{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", userID).Delete(&model.UserSeriesProgress{}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", userID).Delete(&model.UserResumeState{}).Error
	})
}

var ErrNoState = errors.New("no progress state")
