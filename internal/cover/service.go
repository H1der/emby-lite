package cover

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"emby-lite/internal/database"
	imgpipe "emby-lite/internal/image"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
)

// Stats summarizes the result of a cover extraction run.
type Stats struct {
	Total      int   `json:"total"`
	Candidates int   `json:"candidates"`
	Extracted  int   `json:"extracted"`
	Embedded   int   `json:"embedded"`
	Grabbed    int   `json:"grabbed"`
	Propagated int   `json:"propagated"`
	Skipped    int   `json:"skipped"`
	Failed     int   `json:"failed"`
	DurationMs int64 `json:"duration_ms"`
}

type extractFunc func(
	ctx context.Context,
	inputPath string,
	outputDir string,
	itemID string,
	isEpisode bool,
	knownDurationSecs float64,
	knownContainer string,
	knownHDRType string,
	wantedKinds map[string]bool,
	providerOrder []string,
) ([]imgpipe.ExtractedImage, error)

// Service orchestrates Jellyfin-style fallback cover extraction (Embedded Image Extractor + Screen Grabber)
// for media items that lack local sidecar artwork and internet metadata.
type Service struct {
	db          *database.DB
	extractor   *imgpipe.VideoExtractor
	outputDir   string
	autoEnabled bool
	extractFn   extractFunc
}

func NewService(db *database.DB, extractor *imgpipe.VideoExtractor, dataDir string, autoEnabled bool) *Service {
	outDir := filepath.Join(dataDir, "covers")
	svc := &Service{
		db:          db,
		extractor:   extractor,
		outputDir:   outDir,
		autoEnabled: autoEnabled,
	}
	if extractor != nil {
		svc.extractFn = extractor.ExtractCoversForMedia
	}
	return svc
}

func (s *Service) Available() bool {
	if s == nil {
		return false
	}
	if s.extractor != nil && s.extractor.Available() {
		return true
	}
	return s.extractFn != nil && s.extractor == nil
}

func (s *Service) AutoEnabled() bool {
	return s != nil && s.autoEnabled && s.Available()
}

func (s *Service) Concurrency() int {
	if s == nil || s.extractor == nil {
		return 1
	}
	return s.extractor.Concurrency()
}

func (s *Service) OutputDir() string {
	if s == nil {
		return ""
	}
	return s.outputDir
}

// ExtractLibraryCovers extracts missing covers for Movies and Episodes in a library
// using EmbeddedImageProvider (Order 99) -> VideoImageProvider / Screen Grabber (Order 100),
// then propagates extracted covers to parent Seasons/Series that still lack a Primary cover.
func (s *Service) ExtractLibraryCovers(
	ctx context.Context,
	libraryID string,
	force bool,
	report func(progress, total int, msg string),
) (*Stats, error) {
	startedAt := time.Now()
	if !s.Available() {
		return nil, errors.New("未检测到可用的 ffmpeg，无法提取影片封面")
	}

	var lib model.Library
	if err := s.db.Read().Where("id = ?", libraryID).First(&lib).Error; err != nil {
		return nil, err
	}
	if lib.Kind == "boxsets" {
		return &Stats{}, nil
	}
	providerOrder := lib.EffectiveMetadataOptions().OrderedDynamicImageFetchers()
	if len(providerOrder) == 0 {
		return nil, errors.New("该媒体库未启用内嵌图像提取或视频截帧，请先在「编辑媒体库 → 元数据与图片获取源」中开启")
	}
	libPrefix := ""
	if name := strings.TrimSpace(lib.Name); name != "" {
		libPrefix = fmt.Sprintf("【%s】", name)
	}

	var items []model.Item
	if err := s.db.Read().
		Where("library_id = ? AND soft_deleted_at IS NULL AND type IN ?", libraryID, []string{"Movie", "Episode"}).
		Order("added_at DESC").
		Find(&items).Error; err != nil {
		return nil, err
	}

	stats := &Stats{Total: len(items)}
	if len(items) == 0 {
		if report != nil {
			report(0, 0, libPrefix+"封面提取完成：媒体库暂无可处理视频")
		}
		return stats, nil
	}

	itemIDs := make([]string, len(items))
	for i := range items {
		itemIDs[i] = items[i].ID
	}

	// Batch load existing images to avoid N+1 queries.
	existingImgs := s.loadImagesByItem(itemIDs)

	// Batch load local media sources (skip .strm / remote shortcuts, matching Jellyfin IsFileProtocol).
	localSources := s.loadPrimaryLocalSources(itemIDs)

	type job struct {
		item        model.Item
		src         model.MediaSource
		wantedKinds map[string]bool
	}
	var jobs []job
	for _, it := range items {
		src, hasLocal := localSources[it.ID]
		if !hasLocal {
			stats.Skipped++
			continue
		}
		imgs := existingImgs[it.ID]
		if !needsPrimaryExtraction(imgs["Primary"], force) {
			stats.Skipped++
			continue
		}
		wanted := computeWantedKinds(it.Type == "Episode", imgs, force)
		if len(wanted) == 0 {
			stats.Skipped++
			continue
		}
		jobs = append(jobs, job{item: it, src: src, wantedKinds: wanted})
	}

	stats.Candidates = len(jobs)
	if len(jobs) == 0 {
		propagated := s.propagateToSeriesAndSeasons(libraryID)
		stats.Propagated = propagated
		if propagated > 0 {
			s.db.BumpLibraryRevision()
		}
		stats.DurationMs = time.Since(startedAt).Milliseconds()
		if report != nil {
			report(stats.Total, stats.Total, fmt.Sprintf("%s封面提取完成（耗时 %s）：所有本地视频已有封面，补全剧集/季封面 %d",
				libPrefix, scanner.FormatDuration(time.Since(startedAt)), propagated))
		}
		return stats, nil
	}

	if report != nil {
		report(0, len(jobs), fmt.Sprintf("%s准备提取 %d 个无封面视频...", libPrefix, len(jobs)))
	}

	workers := s.Concurrency()
	if workers < 1 {
		workers = 1
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}

	jobCh := make(chan job, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	var (
		doneCount      atomic.Int64
		extractedCount atomic.Int64
		embeddedCount  atomic.Int64
		grabbedCount   atomic.Int64
		failedCount    atomic.Int64
		wg             sync.WaitGroup
	)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				if ctx.Err() != nil {
					return
				}
				durSecs := j.src.DurationSecs
				if durSecs <= 0 && j.item.RuntimeTicks > 0 {
					durSecs = float64(j.item.RuntimeTicks) / 1e7
				}
				results, err := s.extractFn(
					ctx,
					j.src.Path,
					s.outputDir,
					j.item.ID,
					j.item.Type == "Episode",
					durSecs,
					j.src.Container,
					j.src.HDRType,
					j.wantedKinds,
					providerOrder,
				)
				if err != nil || len(results) == 0 {
					failedCount.Add(1)
				} else {
					savedAny := false
					for _, res := range results {
						if s.upsertExtractedImage(j.item.ID, res) {
							savedAny = true
							if res.Kind == "Primary" {
								if res.Method == "screen_grab" {
									grabbedCount.Add(1)
								} else {
									embeddedCount.Add(1)
								}
							}
						}
					}
					if savedAny {
						extractedCount.Add(1)
					}
				}

				done := int(doneCount.Add(1))
				if report != nil && (done == 1 || done%5 == 0 || done == len(jobs)) {
					report(done, len(jobs), fmt.Sprintf("%s提取封面 (%d/%d): %s", libPrefix, done, len(jobs), j.item.Name))
				}
			}
		}()
	}
	wg.Wait()

	stats.Extracted = int(extractedCount.Load())
	stats.Embedded = int(embeddedCount.Load())
	stats.Grabbed = int(grabbedCount.Load())
	stats.Failed = int(failedCount.Load())

	if ctx.Err() == nil {
		stats.Propagated = s.propagateToSeriesAndSeasons(libraryID)
	}
	if stats.Extracted > 0 || stats.Propagated > 0 {
		s.db.BumpLibraryRevision()
	}

	stats.DurationMs = time.Since(startedAt).Milliseconds()
	if report != nil {
		report(len(jobs), len(jobs), fmt.Sprintf("%s封面提取完成（耗时 %s）：成功 %d（内嵌 %d、截帧 %d，剧集/季补全 %d），跳过 %d，失败 %d",
			libPrefix, scanner.FormatDuration(time.Since(startedAt)),
			stats.Extracted, stats.Embedded, stats.Grabbed, stats.Propagated, stats.Skipped, stats.Failed))
	}
	return stats, ctx.Err()
}

// ExtractItemCover extracts a fallback cover for a single Movie, Episode, or Series item.
func (s *Service) ExtractItemCover(ctx context.Context, itemID string, force bool) (*Stats, error) {
	startedAt := time.Now()
	if !s.Available() {
		return nil, errors.New("未检测到可用的 ffmpeg，无法提取影片封面")
	}

	var item model.Item
	if err := s.db.Read().Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		return nil, err
	}

	var lib model.Library
	if err := s.db.Read().Where("id = ?", item.LibraryID).First(&lib).Error; err != nil {
		return nil, err
	}
	providerOrder := lib.EffectiveMetadataOptions().OrderedDynamicImageFetchers()
	if len(providerOrder) == 0 {
		return nil, errors.New("所属媒体库未启用内嵌图像提取或视频截帧，请先在「编辑媒体库 → 元数据与图片获取源」中开启")
	}

	stats := &Stats{Total: 1}
	targetItem := item
	if item.Type == "Series" || item.Type == "Season" {
		// Find first local episode under this Series/Season.
		var ep model.Item
		q := s.db.Read().Where("soft_deleted_at IS NULL AND type = ?", "Episode")
		if item.Type == "Series" {
			q = q.Where("series_id = ?", item.ID)
		} else {
			q = q.Where("season_id = ?", item.ID)
		}
		if err := q.Order("season_num ASC, episode_num ASC, added_at ASC").First(&ep).Error; err != nil {
			stats.Skipped = 1
			stats.DurationMs = time.Since(startedAt).Milliseconds()
			return stats, nil
		}
		targetItem = ep
	} else if item.Type != "Movie" && item.Type != "Episode" {
		stats.Skipped = 1
		stats.DurationMs = time.Since(startedAt).Milliseconds()
		return stats, nil
	}

	imgs := s.loadImagesByItem([]string{item.ID})[item.ID]
	if !needsPrimaryExtraction(imgs["Primary"], force) {
		stats.Skipped = 1
		stats.DurationMs = time.Since(startedAt).Milliseconds()
		return stats, nil
	}

	localSources := s.loadPrimaryLocalSources([]string{targetItem.ID})
	src, ok := localSources[targetItem.ID]
	if !ok {
		stats.Skipped = 1
		stats.DurationMs = time.Since(startedAt).Milliseconds()
		return stats, nil
	}

	wanted := computeWantedKinds(item.Type == "Episode", imgs, force)
	if len(wanted) == 0 {
		stats.Skipped = 1
		stats.DurationMs = time.Since(startedAt).Milliseconds()
		return stats, nil
	}

	stats.Candidates = 1
	durSecs := src.DurationSecs
	if durSecs <= 0 && targetItem.RuntimeTicks > 0 {
		durSecs = float64(targetItem.RuntimeTicks) / 1e7
	}
	results, err := s.extractFn(
		ctx,
		src.Path,
		s.outputDir,
		item.ID,
		item.Type == "Episode",
		durSecs,
		src.Container,
		src.HDRType,
		wanted,
		providerOrder,
	)
	if err != nil {
		stats.Failed = 1
		stats.DurationMs = time.Since(startedAt).Milliseconds()
		return stats, err
	}
	for _, res := range results {
		if s.upsertExtractedImage(item.ID, res) {
			stats.Extracted = 1
			if res.Kind == "Primary" {
				if res.Method == "screen_grab" {
					stats.Grabbed++
				} else {
					stats.Embedded++
				}
			}
		}
	}
	if stats.Extracted > 0 {
		s.db.BumpLibraryRevision()
	}
	stats.DurationMs = time.Since(startedAt).Milliseconds()
	return stats, nil
}

func needsPrimaryExtraction(existing *model.ItemImage, force bool) bool {
	if existing == nil {
		return true
	}
	// Never overwrite higher-priority artwork (local sidecar, manual upload, or online TMDB).
	switch existing.SourceType {
	case "local", "upload", "remote":
		return false
	case "extracted":
		if force {
			return true
		}
		// Self-heal if the previously extracted file was deleted from disk.
		fi, err := os.Stat(existing.SourceRef)
		return err != nil || !fi.Mode().IsRegular() || fi.Size() == 0
	default:
		return false
	}
}

func computeWantedKinds(isEpisode bool, existing map[string]*model.ItemImage, force bool) map[string]bool {
	kinds := []string{"Primary", "Backdrop", "Logo"}
	if isEpisode {
		kinds = []string{"Primary"}
	}
	wanted := make(map[string]bool)
	for _, k := range kinds {
		if needsPrimaryExtraction(existing[k], force) {
			wanted[k] = true
		}
	}
	return wanted
}

func (s *Service) loadImagesByItem(itemIDs []string) map[string]map[string]*model.ItemImage {
	out := make(map[string]map[string]*model.ItemImage, len(itemIDs))
	if len(itemIDs) == 0 {
		return out
	}
	const chunkSize = 500
	for start := 0; start < len(itemIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		var rows []model.ItemImage
		_ = s.db.Read().
			Where("item_id IN ? AND index_num = 0", itemIDs[start:end]).
			Find(&rows).Error
		for i := range rows {
			r := rows[i]
			if out[r.ItemID] == nil {
				out[r.ItemID] = make(map[string]*model.ItemImage)
			}
			out[r.ItemID][r.Kind] = &r
		}
	}
	return out
}

func (s *Service) loadPrimaryLocalSources(itemIDs []string) map[string]model.MediaSource {
	out := make(map[string]model.MediaSource, len(itemIDs))
	if len(itemIDs) == 0 {
		return out
	}
	const chunkSize = 500
	for start := 0; start < len(itemIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		var rows []model.MediaSource
		_ = s.db.Read().
			Where("item_id IN ? AND source_type = ?", itemIDs[start:end], "local").
			Order("file_size DESC, id ASC").
			Find(&rows).Error
		for _, r := range rows {
			if _, exists := out[r.ItemID]; !exists && strings.TrimSpace(r.Path) != "" {
				out[r.ItemID] = r
			}
		}
	}
	return out
}

func (s *Service) upsertExtractedImage(itemID string, img imgpipe.ExtractedImage) bool {
	if strings.TrimSpace(img.Path) == "" {
		return false
	}
	fi, err := os.Stat(img.Path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return false
	}

	// Re-check before write so concurrent scan/scrape with higher-priority artwork is never overwritten.
	var existing model.ItemImage
	if err := s.db.Gorm.Where("item_id = ? AND kind = ? AND index_num = 0", itemID, img.Kind).First(&existing).Error; err == nil {
		if existing.SourceType == "local" || existing.SourceType == "upload" || existing.SourceType == "remote" {
			return false
		}
	}

	tag := scanner.StableID("imgtag", fmt.Sprintf("%s|%d|%d", img.Path, fi.Size(), fi.ModTime().UnixNano()))[:16]
	row := model.ItemImage{
		ID:         scanner.StableID("img", itemID+"|"+img.Kind+"|0"),
		ItemID:     itemID,
		Kind:       img.Kind,
		IndexNum:   0,
		SourceType: "extracted",
		SourceRef:  scanner.TruncateRunes(img.Path, 1024),
		Tag:        tag,
		Width:      img.Width,
		Height:     img.Height,
		UpdatedAt:  time.Now().UTC(),
	}
	return s.db.Gorm.Save(&row).Error == nil
}

// propagateToSeriesAndSeasons assigns the first available Episode cover as an "extracted" Primary cover
// for any Season or Series in the library that still has no Primary image at all.
func (s *Service) propagateToSeriesAndSeasons(libraryID string) int {
	var containers []model.Item
	if err := s.db.Read().
		Where("library_id = ? AND soft_deleted_at IS NULL AND type IN ?", libraryID, []string{"Series", "Season"}).
		Find(&containers).Error; err != nil || len(containers) == 0 {
		return 0
	}

	ids := make([]string, len(containers))
	for i := range containers {
		ids[i] = containers[i].ID
	}
	existing := s.loadImagesByItem(ids)

	propagated := 0
	for _, c := range containers {
		if !needsPrimaryExtraction(existing[c.ID]["Primary"], false) {
			continue
		}
		var epImg model.ItemImage
		q := s.db.Read().Table("item_images").
			Joins("JOIN items ON items.id = item_images.item_id").
			Where("items.library_id = ? AND items.soft_deleted_at IS NULL AND items.type = ? AND item_images.kind = ? AND item_images.index_num = 0 AND item_images.source_type IN ?",
				libraryID, "Episode", "Primary", []string{"local", "extracted", "upload"})
		if c.Type == "Series" {
			q = q.Where("items.series_id = ?", c.ID)
		} else {
			q = q.Where("items.season_id = ?", c.ID)
		}
		if err := q.Order("items.season_num ASC, items.episode_num ASC, items.added_at ASC").First(&epImg).Error; err != nil {
			continue
		}
		if s.upsertExtractedImage(c.ID, imgpipe.ExtractedImage{
			Kind:   "Primary",
			Path:   epImg.SourceRef,
			Width:  epImg.Width,
			Height: epImg.Height,
			Method: "propagated",
		}) {
			propagated++
		}
	}
	return propagated
}
