package scraper

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"emby-lite/internal/featuregate"
	"emby-lite/internal/model"
)

// RecentRefreshStats summarizes a "Refresh Recent Metadata" batch run.
type RecentRefreshStats struct {
	Total             int `json:"total"`
	Refreshed         int `json:"refreshed"`
	EpisodesRefreshed int `json:"episodes_refreshed"`
	Skipped           int `json:"skipped"`
	Failed            int `json:"failed"`
}

// RefreshRecentMetadata refreshes metadata for recently ingested items within opts.Days,
// honoring premiere date filtering, Fill/Replace modes, image replacement, and completed-series
// full-episode refresh (aligned with MediaInfoKeeper's RefreshRecentMetadataTask).
func (s *Service) RefreshRecentMetadata(ctx context.Context, opts RecentRefreshConfig, report ProgressFunc) (*RecentRefreshStats, error) {
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}
	if !s.EnhanceEnabled() {
		return nil, featuregate.ErrDisabled
	}
	if !s.Client().HasCredentials() {
		return nil, errors.New("TMDB credentials not configured")
	}

	opts = opts.Normalize()
	enh := s.EffectiveEnhanceConfig()

	q := s.db.Read().WithContext(ctx).Where("soft_deleted_at IS NULL AND type IN ?", []string{"Movie", "Series"})
	var cutoff time.Time
	var cutoffDate string
	if opts.Days > 0 {
		cutoff = time.Now().UTC().AddDate(0, 0, -opts.Days)
		cutoffDate = cutoff.Format("2006-01-02")
		q = q.Where("added_at >= ?", cutoff)
	}
	if len(opts.LibraryIDs) > 0 {
		q = q.Where("library_id IN ?", opts.LibraryIDs)
	}

	var candidates []model.Item
	if err := q.Order("added_at DESC").Find(&candidates).Error; err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Filter out items with premiere date older than cutoff window when EnablePremiereDateFilter is on.
	filtered := make([]model.Item, 0, len(candidates))
	skippedPremiere := 0
	for _, it := range candidates {
		if opts.EnablePremiereDateFilter && cutoffDate != "" && len(it.PremiereDate) >= 10 && it.PremiereDate[:10] < cutoffDate {
			skippedPremiere++
			continue
		}
		filtered = append(filtered, it)
	}

	stats := &RecentRefreshStats{
		Total:   len(candidates),
		Skipped: skippedPremiere,
	}
	if len(filtered) == 0 {
		if report != nil {
			report(stats.Total, stats.Total, fmt.Sprintf("最近入库元数据刷新完成：无可刷新条目（跳过 %d）", stats.Skipped))
		}
		return stats, nil
	}

	workers := enh.MaxConcurrentCount
	if workers < 1 {
		workers = 1
	}
	if workers > len(filtered) {
		workers = len(filtered)
	}

	jobs := make(chan model.Item, len(filtered))
	for _, it := range filtered {
		jobs <- it
	}
	var doneCount, refreshedCount, epRefreshedCount, skippedCount, failedCount atomic.Int32
	abortCh := make(chan error, 1)
	recordAbort := func(err error) {
		select {
		case abortCh <- err:
		default:
		}
	}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range jobs {
				if ctxErr := ctx.Err(); ctxErr != nil {
					recordAbort(ctxErr)
					return
				}
				if !s.EnhanceEnabled() {
					recordAbort(featuregate.ErrDisabled)
					return
				}
				force := opts.Mode == RefreshModeReplace
				if !force && s.hasCompleteMetadata(&it) {
					skippedCount.Add(1)
					doneCount.Add(1)
					continue
				}
				prevStatus := strings.ToLower(strings.TrimSpace(it.Status))
				if opts.ReplaceExistingImages {
					if ctxErr := ctx.Err(); ctxErr != nil {
						recordAbort(ctxErr)
						return
					}
					if err := s.db.Gorm.WithContext(ctx).Where("item_id = ? AND source_type = 'remote'", it.ID).Delete(&model.ItemImage{}).Error; err != nil {
						if ctxErr := ctx.Err(); ctxErr != nil {
							recordAbort(ctxErr)
							return
						}
					}
				}
				if ctxErr := ctx.Err(); ctxErr != nil {
					recordAbort(ctxErr)
					return
				}
				outcome, err := s.ScrapeItem(ctx, it.ID, force)
				if ctxErr := ctx.Err(); ctxErr != nil {
					recordAbort(ctxErr)
					return
				}
				if err != nil {
					if errors.Is(err, featuregate.ErrDisabled) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
						recordAbort(err)
						return
					}
					failedCount.Add(1)
				} else if outcome == "matched" {
					refreshedCount.Add(1)
					if it.Type == "Series" {
						var fresh model.Item
						if s.db.Read().WithContext(ctx).Where("id = ?", it.ID).First(&fresh).Error == nil {
							newStatus := strings.ToLower(strings.TrimSpace(fresh.Status))
							shouldRefreshEps := opts.RefreshCompletedSeriesEpisodes &&
								(newStatus == "ended" || newStatus == "canceled") &&
								(prevStatus != newStatus || force)
							if shouldRefreshEps || opts.Mode == RefreshModeReplace {
								n, epErr := s.ScrapeSeriesEpisodes(ctx, &fresh, opts.ReplaceExistingImages || opts.ReplaceExistingThumbnails)
								if ctxErr := ctx.Err(); ctxErr != nil {
									recordAbort(ctxErr)
									return
								}
								if epErr != nil {
									if errors.Is(epErr, featuregate.ErrDisabled) || errors.Is(epErr, context.Canceled) || errors.Is(epErr, context.DeadlineExceeded) {
										recordAbort(epErr)
										return
									}
								} else {
									epRefreshedCount.Add(int32(n))
								}
							}
						}
					}
				} else {
					skippedCount.Add(1)
				}
				cur := int(doneCount.Add(1))
				if report != nil && (cur%5 == 0 || cur == len(filtered)) {
					report(cur+skippedPremiere, stats.Total,
						fmt.Sprintf("刷新最近入库元数据：%d / %d（刷新 %d，剧集 %d，跳过 %d）",
							cur+skippedPremiere, stats.Total, refreshedCount.Load(), epRefreshedCount.Load(), int(skippedCount.Load())+skippedPremiere))
				}
			}
		}()
	}
	close(jobs)
	wg.Wait()

	stats.Refreshed = int(refreshedCount.Load())
	stats.EpisodesRefreshed = int(epRefreshedCount.Load())
	stats.Skipped += int(skippedCount.Load())
	stats.Failed = int(failedCount.Load())
	select {
	case err := <-abortCh:
		return stats, err
	default:
	}
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	if stats.Refreshed > 0 || stats.EpisodesRefreshed > 0 {
		s.db.BumpLibraryRevision()
	}
	return stats, nil
}
