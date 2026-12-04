package introskip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"
)

// STRMResolveFunc resolves a STRM media source into an HTTP(S) target URL + UA.
type STRMResolveFunc func(ctx context.Context, src *model.MediaSource) (targetURL, userAgent string, err error)

// ProgressFunc reports progress for background tasks.
type ProgressFunc func(progress, total int, msg string)

// MarkerUpdateHook receives notifications when intro/credits markers are written.
type MarkerUpdateHook func(ev MarkerUpdateEvent)

// Service orchestrates all intro/credits skip capabilities:
// - Embedded chapter keyword mapping & plain chapter filtering
// - IntroDB & TheIntroDB online lookup & scheduled sharing
// - Playback seek behavior auto-marking & season propagation
// - FFmpeg + pure-Go season audio fingerprint comparison engine
type Service struct {
	db        *database.DB
	dataDir   string
	ffmpegBin string

	mu           sync.RWMutex
	cfg          Config
	introKey     string
	theIntroKey  string
	hc           *http.Client
	strmResolver STRMResolveFunc
	fpSem        chan struct{}
	onUpdate     MarkerUpdateHook

	monitor *sessionMonitor
}

// NewService constructs the introskip service and loads persisted settings.
func NewService(db *database.DB, dataDir, ffmpegPath string) *Service {
	bin := strings.TrimSpace(ffmpegPath)
	if bin == "" {
		if found, err := exec.LookPath("ffmpeg"); err == nil {
			bin = found
		}
	}
	s := &Service{
		db:        db,
		dataDir:   dataDir,
		ffmpegBin: bin,
		cfg:       DefaultConfig(),
		hc:        &http.Client{Timeout: 12 * time.Second},
	}
	s.monitor = newSessionMonitor(s)
	s.Reload()
	return s
}

func (s *Service) HasFFmpeg() bool {
	return s.ffmpegBin != ""
}

func (s *Service) SetHTTPClient(c *http.Client) {
	if c == nil {
		return
	}
	s.mu.Lock()
	s.hc = c
	s.mu.Unlock()
}

func (s *Service) SetSTRMResolver(fn STRMResolveFunc) {
	s.mu.Lock()
	s.strmResolver = fn
	s.mu.Unlock()
}

func (s *Service) SetMarkerUpdateHook(fn MarkerUpdateHook) {
	s.mu.Lock()
	s.onUpdate = fn
	s.mu.Unlock()
}

func (s *Service) emitMarkerUpdate(ev MarkerUpdateEvent) {
	s.mu.RLock()
	fn := s.onUpdate
	s.mu.RUnlock()
	if fn != nil {
		fn(ev)
	}
}

func (s *Service) httpClient() *http.Client {
	s.mu.RLock()
	c := s.hc
	s.mu.RUnlock()
	if c == nil {
		return http.DefaultClient
	}
	return c
}

func (s *Service) secret() string {
	if s.db == nil {
		return "default-secret"
	}
	return s.db.GetSetting("image_secret", "default-secret")
}

func (s *Service) introDBAPIKey() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.introKey
}

func (s *Service) theIntroDBAPIKey() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.theIntroKey
}

// HasSubmitAPIKey reports whether either provider has a key for submissions.
// Lookups never need one, so this only gates sharing.
func (s *Service) HasSubmitAPIKey() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.introKey != "" || s.theIntroKey != ""
}

// Reload loads introskip.config from the settings table.
func (s *Service) Reload() {
	raw := ""
	if s.db != nil {
		raw = s.db.GetSetting(SettingConfigKey, "")
	}
	cfg := unmarshalConfig(raw)
	ik, _ := decryptSecret(s.secret(), cfg.IntroDBAPIKeyEnc)
	tik, _ := decryptSecret(s.secret(), cfg.TheIntroDBAPIKeyEnc)

	s.mu.Lock()
	s.cfg = cfg
	s.introKey = strings.TrimSpace(ik)
	s.theIntroKey = strings.TrimSpace(tik)
	s.fpSem = make(chan struct{}, cfg.IntroDetectionMaxConcurrentCount)
	s.mu.Unlock()
}

// GetConfig returns internal normalized config.
func (s *Service) GetConfig() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// GetPublicConfig returns admin-safe config without echoing API keys.
func (s *Service) GetPublicConfig() PublicConfig {
	return toPublicConfig(s.GetConfig())
}

// SavePublicConfig validates, encrypts API keys, persists, and hot-applies config.
func (s *Service) SavePublicConfig(in PublicConfig) (PublicConfig, error) {
	s.mu.RLock()
	existing := s.cfg
	s.mu.RUnlock()

	next := Config{
		EnableIntroDB:                    in.EnableIntroDB,
		IntroDBBaseURL:                   in.IntroDBBaseURL,
		IntroDBAPIKeyEnc:                 existing.IntroDBAPIKeyEnc,
		EnableTheIntroDB:                 in.EnableTheIntroDB,
		TheIntroDBBaseURL:                in.TheIntroDBBaseURL,
		TheIntroDBAPIKeyEnc:              existing.TheIntroDBAPIKeyEnc,
		ScanIntroOnFavorite:              in.ScanIntroOnFavorite,
		FilterPlainChapters:              in.FilterPlainChapters,
		IntroDetectionFingerprintMinutes: in.IntroDetectionFingerprintMinutes,
		IntroDetectionMaxConcurrentCount: in.IntroDetectionMaxConcurrentCount,
		EnableIntroMarker:                in.EnableIntroMarker,
		IntroMarkerMode:                  in.IntroMarkerMode,
		EnableCreditsMarker:              in.EnableCreditsMarker,
		CreditsMarkerMode:                in.CreditsMarkerMode,
		MinOpeningPlotDurationSeconds:    in.MinOpeningPlotDurationSeconds,
		MaxIntroDurationSeconds:          in.MaxIntroDurationSeconds,
		MaxCreditsDurationSeconds:        in.MaxCreditsDurationSeconds,
		LibraryScope:                     in.LibraryScope,
		UserScope:                        in.UserScope,
		SubmitWindowDays:                 in.SubmitWindowDays,
		SubmitLibraryIDs:                 in.SubmitLibraryIDs,
	}

	if in.ClearIntroDBAPIKey {
		next.IntroDBAPIKeyEnc = ""
	} else if trimmed := strings.TrimSpace(in.IntroDBAPIKey); trimmed != "" {
		enc, err := encryptSecret(s.secret(), trimmed)
		if err != nil {
			return PublicConfig{}, err
		}
		next.IntroDBAPIKeyEnc = enc
	}
	if in.ClearTheIntroDBAPIKey {
		next.TheIntroDBAPIKeyEnc = ""
	} else if trimmed := strings.TrimSpace(in.TheIntroDBAPIKey); trimmed != "" {
		enc, err := encryptSecret(s.secret(), trimmed)
		if err != nil {
			return PublicConfig{}, err
		}
		next.TheIntroDBAPIKeyEnc = enc
	}

	next = next.Normalize()
	raw, err := json.Marshal(next)
	if err != nil {
		return PublicConfig{}, err
	}
	if s.db != nil {
		if err := s.db.SetSetting(SettingConfigKey, string(raw), true); err != nil {
			return PublicConfig{}, err
		}
	}
	s.Reload()
	return s.GetPublicConfig(), nil
}

// FilterChaptersIfEnabled strips generic auto-numbered chapters when FilterPlainChapters is active.
func (s *Service) FilterChaptersIfEnabled(chapters []model.ItemChapter) []model.ItemChapter {
	if !s.GetConfig().FilterPlainChapters {
		return chapters
	}
	return FilterPlainChapterRows(chapters)
}

// OnPlaybackEvent delegates Emby playback reports to the play-behavior auto-marker.
func (s *Service) OnPlaybackEvent(kind, eventName, playSessionID string, user *model.User, item *model.Item, posTicks int64, isPaused bool) {
	if s.monitor != nil {
		s.monitor.OnPlaybackEvent(kind, eventName, playSessionID, user, item, posTicks, isPaused)
	}
}

// ApplyEmbeddedChaptersForItem inspects an item's stored ItemChapters (or provided probe chapters)
// and writes chapter_map intro/credits markers if OP/ED/Intro/Credits keywords are matched.
func (s *Service) ApplyEmbeddedChaptersForItem(item *model.Item, probeChapters []nativeprobe.ChapterInfo) bool {
	if s.db == nil || item == nil {
		return false
	}
	chapters := probeChapters
	if len(chapters) == 0 {
		var rows []model.ItemChapter
		if err := s.db.Read().Where("item_id = ?", item.ID).Order("index_num ASC").Find(&rows).Error; err == nil {
			for _, r := range rows {
				chapters = append(chapters, nativeprobe.ChapterInfo{
					StartSecs: float64(r.StartTicks) / 1e7,
					Title:     r.Name,
				})
			}
		}
	}
	if len(chapters) == 0 {
		return false
	}
	introStart, introEnd, creditsStart, ok := ExtractMarkersFromChapters(chapters, float64(item.RuntimeTicks)/1e7)
	if !ok {
		return false
	}
	patch := MarkerPatch{
		ItemID:            item.ID,
		SeriesID:          item.SeriesID,
		SeasonNum:         item.SeasonNum,
		Source:            SourceChapterMap,
		Confidence:        0.95,
		AllowSamePriority: false,
	}
	if introEnd > introStart {
		patch.IntroStartTicks = &introStart
		patch.IntroEndTicks = &introEnd
	}
	if creditsStart > 0 {
		patch.CreditsStartTicks = &creditsStart
	}
	changed, err := UpsertItemMarker(s.db, patch)
	if err == nil && changed {
		s.db.BumpLibraryRevision()
		return true
	}
	return false
}

// ScanItem runs embedded-chapter mapping and online IntroDB/TheIntroDB lookup for a single Movie or Episode.
func (s *Service) ScanItem(ctx context.Context, itemID string) (bool, error) {
	if s.db == nil {
		return false, errors.New("database unavailable")
	}
	var item model.Item
	if err := s.db.Read().Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		return false, err
	}
	changed := s.ApplyEmbeddedChaptersForItem(&item, nil)
	if _, ok := s.LookupOnlineMarkers(ctx, &item); ok {
		changed = true
	}
	return changed, nil
}

// ScanSeason runs chapter mapping, online IntroDB/TheIntroDB lookup, and FFmpeg audio fingerprint
// pairwise matching across all episodes in a single TV season.
func (s *Service) ScanSeason(ctx context.Context, seriesID string, seasonNum int, report ProgressFunc) (*SeasonScanStats, error) {
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}
	var episodes []model.Item
	if err := s.db.Read().
		Where("series_id = ? AND season_num = ? AND type = 'Episode' AND soft_deleted_at IS NULL", seriesID, seasonNum).
		Order("episode_num ASC").
		Find(&episodes).Error; err != nil {
		return nil, err
	}
	stats := &SeasonScanStats{
		SeriesID:      seriesID,
		SeasonNum:     seasonNum,
		EpisodesTotal: len(episodes),
	}
	if len(episodes) == 0 {
		return stats, nil
	}

	// Step 1: Fast chapter mapping + online DB lookup first.
	for i := range episodes {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		ep := &episodes[i]
		if s.ApplyEmbeddedChaptersForItem(ep, nil) {
			stats.MatchedEpisodes++
		}
		if _, ok := s.LookupOnlineMarkers(ctx, ep); ok {
			stats.MatchedEpisodes++
		}
	}

	// Step 2: Audio fingerprinting across episodes in the season (requires >= 2 episodes & ffmpeg).
	if len(episodes) < 2 {
		stats.SkippedReason = "season has fewer than 2 episodes for fingerprinting"
		return stats, nil
	}
	if !s.HasFFmpeg() {
		stats.SkippedReason = "ffmpeg not available"
		return stats, nil
	}

	cfg := s.GetConfig()
	fps := make([][]uint32, len(episodes))
	for i := range episodes {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		var src model.MediaSource
		if err := s.db.Read().Where("item_id = ?", episodes[i].ID).Order("height DESC, id ASC").First(&src).Error; err != nil {
			continue
		}
		fp, err := s.extractEpisodeFingerprint(ctx, &src, cfg.IntroDetectionFingerprintMinutes)
		if err != nil {
			slog.Debug("episode audio fingerprint skipped", "episode", episodes[i].Name, "err", err)
			continue
		}
		fps[i] = fp
		stats.Fingerprinted++
		if report != nil {
			report(i+1, len(episodes), fmt.Sprintf("音频指纹提取 S%02d：%d / %d", seasonNum, i+1, len(episodes)))
		}
	}

	if stats.Fingerprinted < 2 {
		return stats, nil
	}

	// Pairwise cross-voting across up to 6 reference episodes to keep large seasons fast.
	type vote struct {
		startSecs float64
		endSecs   float64
		conf      float64
	}
	votes := make([][]vote, len(episodes))
	maxRefs := 6
	refIdxs := make([]int, 0, maxRefs)
	for i := range fps {
		if len(fps[i]) > 0 {
			refIdxs = append(refIdxs, i)
			if len(refIdxs) >= maxRefs {
				break
			}
		}
	}

	for i := range episodes {
		if len(fps[i]) == 0 {
			continue
		}
		for _, j := range refIdxs {
			if i == j || len(fps[j]) == 0 {
				continue
			}
			m, ok := FindCommonIntroSegment(fps[i], fps[j], fpMinIntroSecs, float64(cfg.MaxIntroDurationSeconds))
			if ok {
				votes[i] = append(votes[i], vote{
					startSecs: m.StartA,
					endSecs:   m.EndA,
					conf:      m.Confidence,
				})
			}
		}
	}

	fpMatched := 0
	for i := range episodes {
		if len(votes[i]) == 0 {
			continue
		}
		// Pick highest-confidence consensus vote.
		best := votes[i][0]
		for _, v := range votes[i][1:] {
			if v.conf > best.conf {
				best = v
			}
		}
		startTicks := int64(best.startSecs * 1e7)
		endTicks := int64(best.endSecs * 1e7)
		changed, err := UpsertItemMarker(s.db, MarkerPatch{
			ItemID:            episodes[i].ID,
			SeriesID:          episodes[i].SeriesID,
			SeasonNum:         episodes[i].SeasonNum,
			IntroStartTicks:   &startTicks,
			IntroEndTicks:     &endTicks,
			Source:            SourceAudioFingerprint,
			Confidence:        best.conf,
			AllowSamePriority: true,
		})
		if err == nil && changed {
			fpMatched++
		}
	}
	if fpMatched > 0 {
		stats.MatchedEpisodes += fpMatched
		s.db.BumpLibraryRevision()
		slog.Info("season audio fingerprint scan matched intros",
			"series_id", seriesID, "season", seasonNum, "matched", fpMatched, "fingerprinted", stats.Fingerprinted)
	}
	return stats, nil
}

// ScanSeries scans all seasons of a series (chapter map + online DB + audio fingerprint).
func (s *Service) ScanSeries(ctx context.Context, seriesID string, report ProgressFunc) (int, error) {
	if s.db == nil {
		return 0, errors.New("database unavailable")
	}
	var seasonNums []int
	if err := s.db.Read().Model(&model.Item{}).
		Where("series_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL", seriesID).
		Distinct("season_num").
		Order("season_num ASC").
		Pluck("season_num", &seasonNums).Error; err != nil {
		return 0, err
	}
	totalMatched := 0
	for idx, sn := range seasonNums {
		if ctx.Err() != nil {
			return totalMatched, ctx.Err()
		}
		st, err := s.ScanSeason(ctx, seriesID, sn, nil)
		if err == nil && st != nil {
			totalMatched += st.MatchedEpisodes
		}
		if report != nil {
			report(idx+1, len(seasonNums), fmt.Sprintf("扫描剧集片头：第 %d / %d 季（已命中 %d 集）", idx+1, len(seasonNums), totalMatched))
		}
	}
	return totalMatched, nil
}

// SetManualIntro writes a manual (highest-priority) IntroMarker for an item.
func (s *Service) SetManualIntro(itemID string, introStartTicks, introEndTicks, creditsStartTicks int64) (*model.IntroMarker, error) {
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}
	var item model.Item
	if err := s.db.Read().Where("id = ?", itemID).First(&item).Error; err != nil {
		return nil, err
	}
	patch := MarkerPatch{
		ItemID:            item.ID,
		SeriesID:          item.SeriesID,
		SeasonNum:         item.SeasonNum,
		Source:            SourceManual,
		Confidence:        1.0,
		AllowSamePriority: true,
	}
	if introEndTicks > introStartTicks {
		patch.IntroStartTicks = &introStartTicks
		patch.IntroEndTicks = &introEndTicks
	}
	if creditsStartTicks > 0 {
		patch.CreditsStartTicks = &creditsStartTicks
	}
	if _, err := UpsertItemMarker(s.db, patch); err != nil {
		return nil, err
	}
	s.db.BumpLibraryRevision()
	var mk model.IntroMarker
	_ = s.db.Read().Where("item_id = ?", item.ID).First(&mk).Error
	return &mk, nil
}

// ClearItemIntro deletes any IntroMarker rows associated with an item (or all episodes of a series/season).
func (s *Service) ClearItemIntro(itemID string) (int64, error) {
	if s.db == nil {
		return 0, errors.New("database unavailable")
	}
	var item model.Item
	if err := s.db.Read().Where("id = ?", itemID).First(&item).Error; err != nil {
		return 0, err
	}
	var res int64
	switch item.Type {
	case "Series":
		tx := s.db.Gorm.Where("series_id = ?", item.ID).Delete(&model.IntroMarker{})
		res = tx.RowsAffected
	case "Season":
		tx := s.db.Gorm.Where("series_id = ? AND season_num = ?", item.SeriesID, item.SeasonNum).Delete(&model.IntroMarker{})
		res = tx.RowsAffected
	default:
		tx := s.db.Gorm.Where("item_id = ?", item.ID).Delete(&model.IntroMarker{})
		res = tx.RowsAffected
	}
	if res > 0 {
		s.db.BumpLibraryRevision()
	}
	return res, nil
}
