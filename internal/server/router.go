package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"emby-lite/internal/audit"
	"emby-lite/internal/auth"
	"emby-lite/internal/backup"
	"emby-lite/internal/cache"
	"emby-lite/internal/collections"
	"emby-lite/internal/config"
	"emby-lite/internal/cover"
	"emby-lite/internal/danmaku"
	"emby-lite/internal/database"
	"emby-lite/internal/discovery"
	"emby-lite/internal/emby"
	"emby-lite/internal/enhance"
	"emby-lite/internal/featuregate"
	"emby-lite/internal/files"
	imgpipe "emby-lite/internal/image"
	"emby-lite/internal/introskip"
	"emby-lite/internal/logging"
	"emby-lite/internal/mediainfo"
	"emby-lite/internal/metatube"
	"emby-lite/internal/migration"
	"emby-lite/internal/model"
	"emby-lite/internal/monitor"
	"emby-lite/internal/nativeprobe"
	"emby-lite/internal/netproxy"
	"emby-lite/internal/playback"
	"emby-lite/internal/plugin"
	"emby-lite/internal/scanner"
	"emby-lite/internal/scheduler"
	"emby-lite/internal/scraper"
	"emby-lite/internal/strm302"
	"emby-lite/internal/task"
	"emby-lite/internal/webhook"
	"emby-lite/web"

	"github.com/gin-gonic/gin"
)

type Server struct {
	Engine    *gin.Engine
	Handler   http.Handler
	DB        *database.DB
	Cache     cache.Store
	Cfg       *config.Config
	Auth      *auth.Service
	Scanner   *scanner.Service
	Playback  *playback.Service
	Tasks     *task.Queue
	Images    *imgpipe.Pipeline
	Covers    *cover.Service
	Scraper   *scraper.Service
	Monitor   *monitor.LibraryMonitor
	Scheduler *scheduler.Scheduler
	Webhooks  *webhook.Dispatcher
	STRM302   *strm302.Manager
	NetProxy  *netproxy.Manager
	MediaInfo *mediainfo.Service
	IntroSkip *introskip.Service
	Enhance   *enhance.Service
	Logging   *logging.Manager
	Danmaku   *danmaku.Service
	MetaTube  *metatube.Service
	Plugins   *plugin.Manager
	Discovery *discovery.Responder
	Emby      *emby.Handler
}

func New(cfg *config.Config, db *database.DB, cacheStore cache.Store) *Server {
	if cfg.Server.Mode == "debug" {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}

	netProxyMgr := netproxy.NewManager(db)
	prober := nativeprobe.New(nativeprobe.Options{
		EnableFFprobeFallback: true,
		FFprobePath:           cfg.Media.FFprobePath,
		HTTPClient:            netProxyMgr.NewHTTPClient(25 * time.Second),
		TempDir:               filepath.Join(cfg.Storage.CacheDir, "iso-probe"),
	})
	imgPipeline := imgpipe.NewPipeline(cfg.Storage.CacheDir)
	videoExtractor := imgpipe.NewVideoExtractor(imgpipe.ExtractorOptions{
		FFmpegPath:   cfg.Media.FFmpegPath,
		FFprobePath:  cfg.Media.FFprobePath,
		Concurrency:  cfg.Media.CoverConcurrency,
		TimeoutMs:    cfg.Media.CoverTimeoutMs,
		PerfTradeoff: cfg.Media.CoverPerfTradeoff,
	})
	coverSvc := cover.NewService(db, videoExtractor, cfg.Storage.DataDir, cfg.Media.AutoExtractCovers)
	authSvc := auth.NewService(db, cacheStore, cfg)
	scanSvc := scanner.NewService(db, prober)
	if cfg.Scanner.Concurrency > 0 {
		scanSvc.SetConcurrency(cfg.Scanner.Concurrency)
	}
	scanSvc.CleanupInvalidFolders()
	scanSvc.EnsureLibraryRootFolders()
	pbSvc := playback.NewService(db, authSvc, cfg)
	strmMgr := strm302.NewManager(db, cacheStore)
	pbSvc.SetSTRM302(strmMgr)
	strmProbeResolve := func(ctx context.Context, src *model.MediaSource) (string, string, error) {
		const probeUA = "Emby-Lite-Probe/1.0"
		// Disabled STRM 302 plugin: hand the raw target to the prober unchanged so
		// probe resolution never depends on a switched-off feature.
		if !strmMgr.Enabled() {
			return src.StrmURL, probeUA, nil
		}
		res, err := strmMgr.ResolveForProbe(ctx, src.StrmURL, probeUA)
		if err != nil {
			return "", probeUA, err
		}
		if res != nil && res.TargetURL != "" {
			return res.TargetURL, probeUA, nil
		}
		return src.StrmURL, probeUA, nil
	}
	scanSvc.SetSTRMProbeResolver(strmProbeResolve, strmMgr.ProbeConcurrency)
	mediaInfoSvc := mediainfo.NewService(db, prober, cfg.Storage.DataDir)
	mediaInfoSvc.SetSTRMResolver(strmProbeResolve)
	scanSvc.SetMediaInfoRestoreFunc(func(filePath, itemType, tmdbID string) (*nativeprobe.Result, bool) {
		res, _, ok := mediaInfoSvc.TryRestoreFromJSON(mediainfo.PathInput{
			MediaPath: filePath,
			ItemType:  itemType,
			TMDBID:    tmdbID,
		})
		return res, ok
	})
	scraperSvc := scraper.NewService(db)
	scraperSvc.SetNetProxy(netProxyMgr)
	scraperSvc.SetDataDir(cfg.Storage.DataDir)
	metatubeSvc := metatube.NewService(db, cfg.Storage.CacheDir)
	_ = scraperSvc.RegisterMetadataProvider(metatube.NewProvider(metatubeSvc))
	_ = scraperSvc.RegisterImageProvider(metatube.NewProvider(metatubeSvc))
	fileMgr := files.NewManager(db, cfg)
	backupSvc := backup.NewService(db, cfg.Storage.BackupDir)
	migSvc := migration.NewService(db)
	auditLog := audit.NewLogger(db)
	taskQueue := task.NewQueue(db)
	enhanceSvc := enhance.NewService(db)
	logMgr := logging.NewManager(db)
	webhookDisp := webhook.NewDispatcher(db, cfg)
	webhookDisp.SetHTTPClient(netProxyMgr.NewHTTPClient(10 * time.Second))
	webhookDisp.SetTakeOverLibraryNewFunc(func() bool {
		c := enhanceSvc.EffectiveConfig()
		return c.EnableNotificationEnhance && c.TakeOverSystemLibraryNew
	})

	introSkipSvc := introskip.NewService(db, cfg.Storage.DataDir, cfg.Media.FFmpegPath)
	introSkipSvc.SetHTTPClient(netProxyMgr.NewHTTPClient(12 * time.Second))
	introSkipSvc.SetSTRMResolver(strmProbeResolve)
	// All migrated feature runtime behavior follows MediaInfoKeeper's master switch.
	introSkipSvc.SetEnabledGate(mediaInfoSvc.Enabled)
	enhanceSvc.SetEnabledGate(mediaInfoSvc.Enabled)
	logMgr.SetEnabledGate(mediaInfoSvc.Enabled)
	scraperSvc.SetEnhanceEnabledGate(mediaInfoSvc.Enabled)
	scanSvc.SetEnhanceEnabledGate(mediaInfoSvc.Enabled)
	migSvc.SetEnhanceEnabledGate(mediaInfoSvc.Enabled)
	// On plugin disable, clear in-flight automatic playback-learning sessions and
	// throttles immediately so stop reports from the old epoch cannot write markers.
	mediaInfoSvc.SetEnabledChangeHook(func(enabled bool) {
		if !enabled {
			introSkipSvc.ClearRuntimeState()
		}
	})
	introSkipSvc.SetMarkerUpdateHook(func(ev introskip.MarkerUpdateEvent) {
		if !mediaInfoSvc.Enabled() || ev.Item == nil {
			return
		}
		title := fmt.Sprintf("片头片尾打标更新：%s", ev.Item.Name)
		desc := fmt.Sprintf("类型=%s，来源=%s，影响集数=%d", ev.Kind, ev.Source, ev.AffectedEpisodes)
		webhookDisp.EmitIntroSkipUpdate(ev.User, ev.Item, title, desc)
	})
	mediaInfoSvc.SetChaptersAppliedHook(func(item *model.Item, chapters []nativeprobe.ChapterInfo) {
		introSkipSvc.ApplyEmbeddedChaptersForItem(item, chapters)
	})

	scanSvc.SetLibraryChangeHook(func(libraryID string, addedItemIDs []string, removed []scanner.RemovedItemSnapshot) {
		if len(addedItemIDs) > 0 {
			webhookDisp.EmitLibraryAdded(libraryID, addedItemIDs)
			if enhanceSvc.EffectiveConfig().EnableNotificationEnhance {
				emitFavoritesUpdateForAddedEpisodes(db, webhookDisp, libraryID, addedItemIDs)
			}
			var lib model.Library
			if err := db.Read().Select("id, kind, metadata_options_json").Where("id = ?", libraryID).First(&lib).Error; err == nil && lib.Kind != "boxsets" {
				opts := lib.EffectiveMetadataOptions()
				// A disabled MediaInfoKeeper must not cost one HasValidMediaInfo
				// query per added item.
				if opts.IngestExtractMediaInfo && mediaInfoSvc.Enabled() {
					for _, id := range addedItemIDs {
						if !mediaInfoSvc.HasValidMediaInfo(id) {
							mediaInfoSvc.EnqueueExtractItem(id, "ingest", false)
						}
					}
				}
				if introSkipSvc.Enabled() && (opts.IngestScanIntro || introSkipSvc.GetConfig().ScanIntroOnFavorite) {
					var addedEps []model.Item
					_ = db.Read().Where("id IN ? AND type = 'Episode' AND soft_deleted_at IS NULL", addedItemIDs).Find(&addedEps).Error
					seenSeasons := make(map[string]bool)
					for _, ep := range addedEps {
						if ep.SeriesID == "" {
							continue
						}
						shouldScan := opts.IngestScanIntro
						if !shouldScan && introSkipSvc.GetConfig().ScanIntroOnFavorite {
							var favCount int64
							db.Read().Model(&model.UserData{}).
								Where("item_id IN ? AND is_favorite = ?", []string{ep.SeriesID, ep.ID}, true).
								Count(&favCount)
							if favCount > 0 {
								shouldScan = true
								if mediaInfoSvc.Enabled() && !mediaInfoSvc.HasValidMediaInfo(ep.ID) {
									mediaInfoSvc.EnqueueExtractItem(ep.ID, "favorite_ingest", false)
								}
							}
						}
						if shouldScan {
							key := fmt.Sprintf("%s:%d", ep.SeriesID, ep.SeasonNum)
							if !seenSeasons[key] {
								seenSeasons[key] = true
								_, _, _ = taskQueue.Enqueue("scan_intro", 4, map[string]any{
									"series_id":  ep.SeriesID,
									"season_num": ep.SeasonNum,
								}, fmt.Sprintf("新集入库扫描片头（S%02d）", ep.SeasonNum))
							}
						}
					}
				}
			}
		}
		if len(removed) > 0 {
			snaps := make([]webhook.DeletedItemSnapshot, len(removed))
			for i, r := range removed {
				snaps[i] = webhook.DeletedItemSnapshot{
					Item:      r.Item,
					Path:      r.Path,
					Container: r.Container,
				}
				mediaInfoSvc.OnItemRemoved(&r.Item, []string{r.Path})
			}
			webhookDisp.EmitLibraryDeleted(libraryID, snaps)
		}
	})
	taskQueue.SetOnTaskFinished(func(t model.BackgroundTask) {
		if t.Status == task.StatusCompleted {
			webhookDisp.EmitScheduledTask(true, &t)
		} else if t.Status == task.StatusFailed {
			webhookDisp.EmitScheduledTask(false, &t)
		}
	})

	enqueueAutoCovers := func(libraryID string) {
		if !coverSvc.AutoEnabled() || strings.TrimSpace(libraryID) == "" {
			return
		}
		var lib model.Library
		if err := db.Read().Select("id, name, kind, metadata_options_json").Where("id = ?", libraryID).First(&lib).Error; err != nil {
			return
		}
		if lib.Kind == "boxsets" || !lib.EffectiveMetadataOptions().HasDynamicCoverFetcher() {
			return
		}
		msg := "自动提取缺失影片封面"
		if name := strings.TrimSpace(lib.Name); name != "" {
			msg = "自动提取封面：" + name
		}
		_, _, _ = taskQueue.Enqueue("extract_covers", 3, map[string]any{
			"library_id": libraryID,
			"force":      false,
		}, msg)
	}

	autoCollect := func() {
		res, err := collections.AutoCollect(db)
		if err != nil {
			slog.Warn("auto collection warning", "err", err)
		}
		if res != nil && len(res.BoxSetIDs) > 0 {
			scraperSvc.RefreshBoxSets(context.Background(), res.BoxSetIDs)
			slog.Info("auto collections updated", "created", res.Created, "added", res.Added)
		}
	}

	enqueueAutoScrape := func(libraryID string) {
		if strings.TrimSpace(libraryID) == "" {
			return
		}
		var lib model.Library
		if err := db.Read().Select("id, name, kind, metadata_options_json").Where("id = ?", libraryID).First(&lib).Error; err != nil {
			return
		}
		opts := lib.EffectiveMetadataOptions()
		if lib.Kind == "boxsets" || (!opts.AutoScrapeOnScan && !opts.IngestRefreshMetadata) || !scraperSvc.CanScrapeLibrary(libraryID) {
			return
		}
		msg := "扫描后自动刮削"
		if name := strings.TrimSpace(lib.Name); name != "" {
			msg = "自动刮削：" + name
		}
		_, _, _ = taskQueue.Enqueue("scrape", 4, map[string]any{
			"library_id": libraryID,
			"force":      false,
		}, msg)
	}

	taskQueue.Register("scan", func(ctx context.Context, payload []byte, report task.ProgressReporter) error {
		var p struct {
			LibraryID string `json:"library_id"`
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		stats, err := scanSvc.ScanLibraryWithProgress(ctx, p.LibraryID, func(progress, total int, msg string) {
			report(progress, total, msg)
		})
		if err == nil && stats != nil && (stats.ItemsAdded > 0 || stats.ItemsUpdated > 0 || stats.ItemsMoved > 0) {
			enqueueAutoScrape(p.LibraryID)
			enqueueAutoCovers(p.LibraryID)
			autoCollect()
		}
		return err
	})
	taskQueue.Register("scan_paths", func(ctx context.Context, payload []byte, report task.ProgressReporter) error {
		var p struct {
			LibraryID string   `json:"library_id"`
			Paths     []string `json:"paths"`
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		stats, err := scanSvc.ScanPaths(ctx, p.LibraryID, p.Paths, func(progress, total int, msg string) {
			report(progress, total, msg)
		})
		if err == nil && stats != nil && (stats.ItemsAdded > 0 || stats.ItemsUpdated > 0 || stats.ItemsMoved > 0) {
			enqueueAutoScrape(p.LibraryID)
			enqueueAutoCovers(p.LibraryID)
			autoCollect()
		}
		return err
	})
	taskQueue.Register("probe", func(ctx context.Context, payload []byte, report task.ProgressReporter) error {
		var p struct {
			LibraryID   string `json:"library_id"`
			IncludeSTRM bool   `json:"include_strm"`
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		_, err := scanSvc.ProbeLibrarySources(ctx, p.LibraryID, p.IncludeSTRM, func(progress, total int, msg string) {
			report(progress, total, msg)
		})
		return err
	})
	taskQueue.Register("scrape", func(ctx context.Context, payload []byte, report task.ProgressReporter) error {
		var p struct {
			LibraryID string `json:"library_id"`
			Force     bool   `json:"force"`
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		_, err := scraperSvc.ScrapeLibrary(ctx, p.LibraryID, p.Force, func(progress, total int, msg string) {
			report(progress, total, msg)
		})
		if err == nil {
			autoCollect()
			enqueueAutoCovers(p.LibraryID)
		}
		return err
	})
	taskQueue.Register("extract_covers", func(ctx context.Context, payload []byte, report task.ProgressReporter) error {
		var p struct {
			LibraryID string `json:"library_id"`
			Force     bool   `json:"force"`
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		_, err := coverSvc.ExtractLibraryCovers(ctx, p.LibraryID, p.Force, func(progress, total int, msg string) {
			report(progress, total, msg)
		})
		return err
	})
	taskQueue.Register("migrate_emby", func(ctx context.Context, payload []byte, report task.ProgressReporter) error {
		var req migration.EmbyMigrationRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return err
		}
		// The wizard can take many minutes on a real library, so it always runs here
		// instead of inside the HTTP request: closing the browser tab cannot abort it,
		// and the admin page can reattach to the live progress at any time.
		lastProgress, lastTotal := 0, 0
		rep, err := migSvc.ImportWithProgress(ctx, req, func(progress, total int, msg string) {
			lastProgress, lastTotal = progress, total
			report(progress, total, msg)
		})
		if err != nil {
			return err
		}
		// Materialize physical root folders and repair nested folder parent chains right
		// away so freshly migrated libraries are immediately browsable without a restart.
		scanSvc.CleanupInvalidFolders()
		scanSvc.EnsureLibraryRootFolders()
		// Leave the final counts on the task row: the wizard and the 后台任务 tab both
		// render task.message when the run completes.
		summary := fmt.Sprintf(
			"迁移完成：媒体库 +%d（已存在 %d），条目 +%d（跳过 %d；标签 %d、章节 %d、媒体流 %d、合集 %d），用户 +%d（已存在 %d，设置 %d），观看记录 +%d（跳过 %d）",
			rep.LibrariesCreated, rep.LibrariesExisting, rep.ItemsImported, rep.ItemsSkipped,
			rep.TagsImported, rep.ChaptersImported, rep.StreamsImported, rep.BoxSetsImported,
			rep.UsersCreated, rep.UsersExisting, rep.SettingsImported,
			rep.WatchImported, rep.WatchSkipped,
		)
		if merged := rep.SeriesMerged + rep.MoviesMerged + rep.EpisodesMerged; merged > 0 {
			summary += fmt.Sprintf("，自动合并：剧集 %d、电影 %d、单集 %d", rep.SeriesMerged, rep.MoviesMerged, rep.EpisodesMerged)
		}
		if rep.SnapshotDir != "" {
			summary += fmt.Sprintf("，原始库快照：%s（%d 个文件）", rep.SnapshotDir, len(rep.SnapshotFiles))
		}
		if rep.ItemsFailed > 0 || rep.WatchFailed > 0 {
			// Batched writes report how many rows had to be dropped; surfacing them keeps a
			// silently lossy migration from looking like a clean one. The first error is
			// included because a bare count gives the admin nothing to act on.
			summary += fmt.Sprintf("，写入失败：条目 %d 条、观看记录 %d 条", rep.ItemsFailed, rep.WatchFailed)
			if len(rep.Warnings) > 0 {
				first := []rune(rep.Warnings[0])
				if len(first) > 160 {
					first = append(first[:160], '…')
				}
				summary += fmt.Sprintf("（首个错误：%s）", string(first))
			}
		}
		report(lastProgress, lastTotal, summary)
		if len(rep.Warnings) > 0 {
			slog.Warn("emby migration finished with warnings", "task", "migrate_emby", "warnings", rep.Warnings)
		}
		return nil
	})

	libMonitor := monitor.New(db, cfg.Scanner.LibraryMonitorDelay, func(libID string, paths []string) {
		libName := ""
		var lib model.Library
		if err := db.Read().Select("name").Where("id = ?", libID).First(&lib).Error; err == nil {
			libName = strings.TrimSpace(lib.Name)
		}
		msg := fmt.Sprintf("实时增量刷新（%d 处路径）", len(paths))
		if libName != "" {
			msg = fmt.Sprintf("实时增量刷新：%s（%d 处路径）", libName, len(paths))
		}
		_, _, _ = taskQueue.Enqueue("scan_paths", 12, map[string]any{
			"library_id": libID,
			"paths":      paths,
		}, msg)
	})
	if err := libMonitor.Start(); err != nil {
		slog.Warn("failed to start realtime library monitor", "err", err)
	}
	libMonitor.SetStrmChangeHook(mediaInfoSvc.OnStrmPathChanged)
	scraperSvc.SetFileChangeHooks(libMonitor.ReportFileSystemChangeBeginning, libMonitor.ReportFileSystemChangeComplete)

	metatubePlugin := metatube.NewPlugin(metatubeSvc)
	libScheduler := scheduler.New(db, taskQueue, scanSvc)
	libScheduler.SetOrganizeMetadataSource(metatube.TaskTypeOrganizeMetadata, func() string {
		return metatubeSvc.Config().OrganizeMetadataSchedule
	})
	libScheduler.SetOrganizeMetadataGate(func() bool {
		return metatubePlugin.Enabled() && metatubeSvc.Config().EnableOrganizeMetadata
	})
	libScheduler.SetOrganizeMetadataIntervalHours(func() int {
		return metatubeSvc.Config().OrganizeMetadataIntervalHours
	})
	_ = libScheduler.EnsureOrganizeMetadataTriggers()
	libScheduler.Start()

	embyHandler := emby.NewHandler(db, cacheStore, cfg, authSvc, scanSvc, pbSvc, imgPipeline, scraperSvc)
	embyHandler.SetAutomation(libMonitor, libScheduler, taskQueue)
	embyHandler.SetWebhooks(webhookDisp)
	embyHandler.SetMediaInfo(mediaInfoSvc)
	embyHandler.SetIntroSkip(introSkipSvc)
	embyHandler.SetEnhance(enhanceSvc)
	embyHandler.SetLogging(logMgr)
	embyHandler.SetNetProxy(netProxyMgr)
	adminHandler := NewAdminHandler(db, cacheStore, cfg, authSvc, scanSvc, pbSvc, taskQueue, imgPipeline, scraperSvc, fileMgr, backupSvc, migSvc, auditLog)
	adminHandler.SetAutomation(libMonitor, libScheduler)
	adminHandler.SetCoverService(coverSvc)
	adminHandler.SetWebhooks(webhookDisp)
	adminHandler.SetSTRM302(strmMgr)
	adminHandler.SetNetProxy(netProxyMgr)
	adminHandler.SetMediaInfo(mediaInfoSvc)
	adminHandler.SetIntroSkip(introSkipSvc)
	adminHandler.SetEnhance(enhanceSvc)
	adminHandler.SetLogging(logMgr)
	danmakuSvc := danmaku.NewService(db, netProxyMgr, cfg.Storage.CacheDir)
	adminHandler.SetDanmaku(danmakuSvc)
	adminHandler.SetMetaTube(metatubeSvc)
	adminHandler.SetCacheClearHook(embyHandler.ClearLocalCache)

	// Plugin framework: every optional feature is registered here, so its enable
	// state, admin routes, web routes and background tasks are wired through one
	// manager instead of being assembled ad hoc below.
	pluginMgr := plugin.NewManager(db)
	mediaInfoPlugin := mediainfo.NewPlugin(mediaInfoSvc)
	mediaInfoPlugin.SetExtraTasks([]mediainfo.ExtraTask{
		{
			Type:        "scan_intro",
			Description: "扫描片头片尾标记",
			Handler: func(ctx context.Context, payload []byte, report plugin.ProgressReporter) error {
				var p struct {
					ItemID     string   `json:"item_id"`
					SeriesID   string   `json:"series_id"`
					SeasonNum  *int     `json:"season_num"`
					LibraryID  string   `json:"library_id"`
					LibraryIDs []string `json:"library_ids"`
				}
				_ = json.Unmarshal(payload, &p)
				scanIntroLibraries := func(ctx context.Context, libIDs []string, report plugin.ProgressReporter) error {
					totalMatched := 0
					for li, libID := range libIDs {
						if err := ctx.Err(); err != nil {
							return err
						}
						if !introSkipSvc.Enabled() {
							return featuregate.ErrDisabled
						}
						var seriesIDs []string
						if err := db.Read().WithContext(ctx).Model(&model.Item{}).
							Where("library_id = ? AND type = 'Series' AND soft_deleted_at IS NULL", libID).
							Pluck("id", &seriesIDs).Error; err != nil {
							return err
						}
						for idx, sid := range seriesIDs {
							if err := ctx.Err(); err != nil {
								return err
							}
							if !introSkipSvc.Enabled() {
								return featuregate.ErrDisabled
							}
							m, err := introSkipSvc.ScanSeries(ctx, sid, nil)
							if err != nil {
								return err
							}
							totalMatched += m
							report(idx+1, len(seriesIDs), fmt.Sprintf("媒体库片头扫描：%d / %d 部剧（命中 %d 集）", idx+1, len(seriesIDs), totalMatched))
						}
						report(li+1, len(libIDs), fmt.Sprintf("媒体库片头扫描完成：%d / %d 个媒体库（命中 %d 集）", li+1, len(libIDs), totalMatched))
					}
					return nil
				}
				switch {
				case p.ItemID != "":
					matched, err := introSkipSvc.ScanItem(ctx, p.ItemID)
					if err == nil {
						if matched {
							report(1, 1, "单条目片头扫描完成：已更新标记")
						} else {
							report(1, 1, "单条目片头扫描完成：未发现新标记")
						}
					}
					return err
				case p.SeriesID != "" && p.SeasonNum != nil:
					st, err := introSkipSvc.ScanSeason(ctx, p.SeriesID, *p.SeasonNum, func(progress, total int, msg string) {
						report(progress, total, msg)
					})
					if err == nil && st != nil {
						report(st.EpisodesTotal, st.EpisodesTotal, fmt.Sprintf("季片头扫描完成：命中 %d 集（指纹 %d 集）", st.MatchedEpisodes, st.Fingerprinted))
					}
					return err
				case p.SeriesID != "":
					matched, err := introSkipSvc.ScanSeries(ctx, p.SeriesID, func(progress, total int, msg string) {
						report(progress, total, msg)
					})
					if err == nil {
						report(1, 1, fmt.Sprintf("剧集片头扫描完成：共命中 %d 集", matched))
					}
					return err
				case p.LibraryID != "":
					return scanIntroLibraries(ctx, []string{p.LibraryID}, report)
				case len(p.LibraryIDs) > 0:
					return scanIntroLibraries(ctx, p.LibraryIDs, report)
				default:
					return fmt.Errorf("no scan target provided")
				}
			},
		},
		{
			Type:        "submit_intro_markers",
			Description: "共享片头片尾到 IntroDB / TheIntroDB",
			Handler: func(ctx context.Context, payload []byte, report plugin.ProgressReporter) error {
				var p struct {
					Days       int      `json:"days"`
					LibraryIDs []string `json:"library_ids"`
				}
				_ = json.Unmarshal(payload, &p)
				st, err := introSkipSvc.SubmitRecentMarkers(ctx, p.Days, p.LibraryIDs, func(progress, total int, msg string) {
					report(progress, total, msg)
				})
				if err == nil && st != nil {
					report(st.Total, st.Total, fmt.Sprintf("片头片尾共享完成：已提交 %d，跳过 %d，失败 %d", st.Submitted, st.Skipped, st.Failed))
				}
				return err
			},
		},
		{
			Type:        "refresh_recent_metadata",
			Description: "刷新最近入库元数据",
			Handler: func(ctx context.Context, payload []byte, report plugin.ProgressReporter) error {
				opts := scraperSvc.GetRecentRefreshConfig()
				_ = json.Unmarshal(payload, &opts)
				st, err := scraperSvc.RefreshRecentMetadata(ctx, opts, func(progress, total int, msg string) {
					report(progress, total, msg)
				})
				if err == nil && st != nil {
					report(st.Total, st.Total, fmt.Sprintf("最近入库元数据刷新完成：刷新 %d，剧集 %d，跳过 %d，失败 %d", st.Refreshed, st.EpisodesRefreshed, st.Skipped, st.Failed))
				}
				return err
			},
		},
		{
			Type:        "maintain_database",
			Description: "一键数据库维护",
			Handler: func(ctx context.Context, payload []byte, report plugin.ProgressReporter) error {
				rep, err := enhanceSvc.MaintainDatabase(ctx, func(progress, total int, msg string) {
					report(progress, total, msg)
				})
				if err == nil && rep != nil {
					report(rep.ItemsProcessed, rep.ItemsProcessed, fmt.Sprintf("数据库维护完成：更新排序 %d，失效图片 %d，合并重复演职员 %d",
						rep.SortNamesUpdated, rep.BrokenImagesRemoved, rep.DuplicatePeopleRemoved))
				}
				return err
			},
		},
	})
	registerPlugin(pluginMgr, withRoutes(mediaInfoPlugin, adminHandler.registerMediaInfoAdminRoutes, nil))
	registerPlugin(pluginMgr, withRoutes(danmaku.NewPlugin(danmakuSvc), adminHandler.registerDanmakuAdminRoutes, adminHandler.registerDanmakuWebRoutes))
	registerPlugin(pluginMgr, withRoutes(strm302.NewPlugin(strmMgr), adminHandler.registerSTRM302AdminRoutes, nil))
	registerPlugin(pluginMgr, withRoutes(metatubePlugin, adminHandler.registerMetaTubeAdminRoutes, nil))
	pluginMgr.RegisterTasks(newQueueTaskRegistration(taskQueue))
	// Start workers only after every task handler (including plugin tasks) is
	// registered, so recovered pending/running tasks from a previous process can
	// never race ahead of their handler registration and fail with
	// "no handler registered".
	taskQueue.Start(2)
	adminHandler.SetPlugins(pluginMgr)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(corsMiddleware())
	r.Use(gzipMiddleware())

	// Public health check
	r.GET("/health", embyHandler.Health)

	// Register Emby API under root and /emby (normalized to lowercase static segments by middleware).
	registerEmbyRoutes(r, embyHandler)

	// Web helper APIs
	webAPI := r.Group("/api/web")
	{
		webAPI.GET("/bootstrap", adminHandler.Bootstrap)
		webAPI.POST("/setup", adminHandler.Setup)
		webAPI.GET("/home", embyHandler.RequireAuth(), embyHandler.WebHome)
		webAPI.GET("/home-settings", embyHandler.RequireAuth(), embyHandler.GetWebHomeSettings)
		webAPI.PUT("/home-settings", embyHandler.RequireAuth(), embyHandler.UpdateWebHomeSettings)
		webAPI.GET("/external-play/:itemId", adminHandler.ExternalPlay)
		webAPI.GET("/intro/:itemId", adminHandler.GetItemIntroWeb)
		webAPI.GET("/items/:itemId/missing-episodes", embyHandler.RequireAuth(), adminHandler.GetItemMissingEpisodesWeb)
		webAPI.GET("/plugins/enabled", embyHandler.RequireAuth(), adminHandler.EnabledPlugins)
		// Plugin-owned player APIs: authentication runs first, then the plugin
		// enable state, so an anonymous caller can never probe whether a plugin
		// is switched on.
		pluginMgr.SetWebGuards(embyHandler.RequireAuth())
		pluginMgr.RegisterWebRoutes(webAPI)
	}

	// Admin console APIs (strictly admin session only)
	adminAPI := r.Group("/api/admin", adminHandler.RequireAdmin())
	{
		// Plugin management lives above the individual feature route groups so the
		// admin console can toggle a feature even while it is disabled.
		adminAPI.GET("/plugins", adminHandler.ListPlugins)
		adminAPI.GET("/plugins/:id", adminHandler.GetPlugin)
		adminAPI.PUT("/plugins/:id/enabled", adminHandler.SetPluginEnabled)

		adminAPI.GET("/dashboard", adminHandler.Dashboard)
		adminAPI.GET("/directories", adminHandler.BrowseDirectories)
		adminAPI.GET("/libraries", adminHandler.ListLibraries)
		adminAPI.POST("/libraries", adminHandler.CreateLibrary)
		adminAPI.PUT("/libraries/reorder", adminHandler.ReorderLibraries)
		adminAPI.PUT("/libraries/:id", adminHandler.UpdateLibrary)
		adminAPI.DELETE("/libraries/:id", adminHandler.DeleteLibrary)
		adminAPI.POST("/libraries/:id/scan", adminHandler.ScanLibrary)
		adminAPI.POST("/libraries/:id/consolidate", adminHandler.ConsolidateLibrary)
		adminAPI.POST("/libraries/:id/probe", adminHandler.ProbeLibrary)
		adminAPI.POST("/libraries/:id/scrape", adminHandler.ScrapeLibrary)
		adminAPI.POST("/libraries/:id/covers/extract", adminHandler.ExtractLibraryCovers)
		adminAPI.POST("/libraries/:id/cover/generate", adminHandler.GenerateLibraryCover)
		adminAPI.POST("/libraries/:id/cover", adminHandler.UploadLibraryCover)
		adminAPI.DELETE("/libraries/:id/cover", adminHandler.DeleteLibraryCover)
		adminAPI.POST("/items/:id/scrape", adminHandler.ScrapeSingleItem)
		adminAPI.POST("/items/:id/cover/extract", adminHandler.ExtractItemCover)
		adminAPI.POST("/scan-all", adminHandler.ScanAll)

		adminAPI.GET("/virtual-libraries", adminHandler.ListVirtualLibraries)
		adminAPI.POST("/virtual-libraries", adminHandler.CreateVirtualLibrary)
		adminAPI.PUT("/virtual-libraries/:id", adminHandler.UpdateVirtualLibrary)
		adminAPI.DELETE("/virtual-libraries/:id", adminHandler.DeleteVirtualLibrary)

		adminAPI.GET("/intro-markers", adminHandler.ListIntroMarkers)
		adminAPI.GET("/intro-markers/targets", adminHandler.SearchIntroMarkerTargets)
		adminAPI.GET("/intro-markers/sources", adminHandler.ListIntroMarkerSources)
		adminAPI.GET("/intro-markers/seasons", adminHandler.ListIntroMarkerSeasons)
		adminAPI.PUT("/intro-markers", adminHandler.UpsertIntroMarker)
		adminAPI.DELETE("/intro-markers/:id", adminHandler.DeleteIntroMarker)

		adminAPI.GET("/devices", adminHandler.ListDevices)
		adminAPI.POST("/devices/:userId/:deviceId/block", adminHandler.ToggleBlockDevice)
		adminAPI.DELETE("/devices/:userId/:deviceId", adminHandler.DeleteDevice)
		adminAPI.GET("/sessions", adminHandler.ListActiveSessions)
		adminAPI.DELETE("/sessions/:sessionId", adminHandler.TerminateSession)

		adminAPI.GET("/tmdb", adminHandler.GetTMDBConfig)
		adminAPI.PUT("/tmdb", adminHandler.UpdateTMDBConfig)
		adminAPI.POST("/tmdb/test", adminHandler.TestTMDBConnection)
		adminAPI.GET("/scraper/queue", adminHandler.ListMatchQueue)
		adminAPI.POST("/scraper/search", adminHandler.ManualTMDBSearch)
		adminAPI.POST("/scraper/queue/:itemId/resolve", adminHandler.ResolveManualMatch)
		adminAPI.POST("/scraper/queue/:itemId/ignore", adminHandler.IgnoreManualMatch)
		adminAPI.GET("/scraper/enhance", adminHandler.GetScraperEnhanceConfig)
		adminAPI.PUT("/scraper/enhance", adminHandler.UpdateScraperEnhanceConfig)
		adminAPI.GET("/scraper/recent-refresh/config", adminHandler.GetRecentRefreshConfig)
		adminAPI.PUT("/scraper/recent-refresh/config", adminHandler.UpdateRecentRefreshConfig)
		adminAPI.POST("/scraper/recent-refresh/run", adminHandler.requireMediaInfoEnabled(), adminHandler.RunRecentMetadataRefresh)
		adminAPI.POST("/items/:id/scrape-episodes", adminHandler.ScrapeSeriesEpisodes)

		adminAPI.GET("/metadata/:itemId", adminHandler.GetItemMetadata)
		adminAPI.PUT("/metadata/:itemId", adminHandler.UpdateItemMetadata)

		adminAPI.GET("/tasks", adminHandler.ListTasks)
		adminAPI.GET("/tasks/events", adminHandler.TaskEventsSSE)
		adminAPI.GET("/tasks/:id", adminHandler.GetTask)
		adminAPI.POST("/tasks/:id/cancel", adminHandler.CancelTask)

		adminAPI.GET("/cache/stats", adminHandler.CacheStats)
		adminAPI.POST("/cache/clear", adminHandler.ClearCache)

		adminAPI.GET("/users", adminHandler.ListUsers)
		adminAPI.POST("/users", adminHandler.CreateUser)
		adminAPI.PUT("/users/:id", adminHandler.UpdateUser)
		adminAPI.DELETE("/users/:id", adminHandler.DeleteUser)
		adminAPI.GET("/permission-groups", adminHandler.ListPermissionGroupsFull)
		adminAPI.POST("/permission-groups", adminHandler.CreatePermissionGroup)
		adminAPI.PUT("/permission-groups/:id", adminHandler.UpdatePermissionGroup)
		adminAPI.DELETE("/permission-groups/:id", adminHandler.DeletePermissionGroup)

		adminAPI.GET("/settings", adminHandler.GetSettings)
		adminAPI.PUT("/settings", adminHandler.UpdateSettings)

		adminAPI.GET("/backups", adminHandler.ListBackups)
		adminAPI.POST("/backups", adminHandler.CreateBackup)
		adminAPI.GET("/backups/:filename/download", adminHandler.DownloadBackup)
		adminAPI.POST("/backups/:filename/restore", adminHandler.RestoreBackup)
		adminAPI.DELETE("/backups/:filename", adminHandler.DeleteBackup)

		adminAPI.POST("/migration/emby/preview", adminHandler.PreviewEmbyMigration)
		adminAPI.POST("/migration/emby/import", adminHandler.ImportEmbyMigration)

		adminAPI.GET("/keys", adminHandler.ListAPIKeys)
		adminAPI.POST("/keys", adminHandler.CreateAPIKey)
		adminAPI.DELETE("/keys/:id", adminHandler.DeleteAPIKey)
		adminAPI.GET("/audit-logs", adminHandler.ListAuditLogs)

		adminAPI.GET("/webhooks", adminHandler.ListWebhooks)
		adminAPI.POST("/webhooks", adminHandler.CreateWebhook)
		adminAPI.PUT("/webhooks/:id", adminHandler.UpdateWebhook)
		adminAPI.DELETE("/webhooks/:id", adminHandler.DeleteWebhook)
		adminAPI.POST("/webhooks/test", adminHandler.TestWebhook)
		adminAPI.GET("/webhooks/samples", adminHandler.WebhookSamples)

		adminAPI.GET("/netproxy/config", adminHandler.GetNetProxyConfig)
		adminAPI.PUT("/netproxy/config", adminHandler.UpdateNetProxyConfig)
		adminAPI.POST("/netproxy/test", adminHandler.TestNetProxy)
		adminAPI.GET("/introskip/config", adminHandler.GetIntroSkipConfig)
		adminAPI.PUT("/introskip/config", adminHandler.UpdateIntroSkipConfig)
		adminAPI.POST("/introskip/scan", adminHandler.requireMediaInfoEnabled(), adminHandler.ScanIntroSkip)
		adminAPI.POST("/introskip/submit", adminHandler.requireMediaInfoEnabled(), adminHandler.SubmitIntroSkipMarkers)
		adminAPI.POST("/items/:id/intro/set", adminHandler.SetItemIntroManual)
		adminAPI.DELETE("/items/:id/intro", adminHandler.ClearItemIntro)

		adminAPI.GET("/enhance/config", adminHandler.GetEnhanceConfig)
		adminAPI.PUT("/enhance/config", adminHandler.UpdateEnhanceConfig)
		adminAPI.PATCH("/enhance/config", adminHandler.PatchEnhanceConfig)
		adminAPI.GET("/logging/config", adminHandler.GetLoggingConfig)
		adminAPI.PUT("/logging/config", adminHandler.UpdateLoggingConfig)
		adminAPI.GET("/logging/entries", adminHandler.GetLoggingEntries)
		adminAPI.POST("/maintenance/run", adminHandler.requireMediaInfoEnabled(), adminHandler.RunDatabaseMaintenance)
		adminAPI.DELETE("/items/:id", adminHandler.DeleteAdminItem)

		// Plugin-owned admin APIs (config stays reachable while disabled).
		pluginMgr.RegisterAdminRoutes(adminAPI)
	}

	// Restricted Admin File Manager (/api/files/*)
	filesAPI := r.Group("/api/files", adminHandler.RequireAdmin())
	{
		filesAPI.GET("", adminHandler.FilesList)
		filesAPI.POST("/mkdir", adminHandler.FilesMkdir)
		filesAPI.POST("/rename", adminHandler.FilesRename)
		filesAPI.POST("/move", adminHandler.FilesMove)
		filesAPI.POST("/upload", adminHandler.FilesUpload)
		filesAPI.GET("/download", adminHandler.FilesDownload)
		filesAPI.HEAD("/download", adminHandler.FilesDownload)
		filesAPI.DELETE("", adminHandler.FilesDelete)
	}

	// Embedded Vue 3 SPA fallback
	attachSPA(r)

	return &Server{
		Engine:    r,
		Handler:   embyPathNormalizerHandler(r),
		DB:        db,
		Cache:     cacheStore,
		Cfg:       cfg,
		Auth:      authSvc,
		Scanner:   scanSvc,
		Playback:  pbSvc,
		Tasks:     taskQueue,
		Images:    imgPipeline,
		Covers:    coverSvc,
		Scraper:   scraperSvc,
		Monitor:   libMonitor,
		Scheduler: libScheduler,
		Webhooks:  webhookDisp,
		STRM302:   strmMgr,
		NetProxy:  netProxyMgr,
		MediaInfo: mediaInfoSvc,
		IntroSkip: introSkipSvc,
		Enhance:   enhanceSvc,
		Logging:   logMgr,
		Danmaku:   danmakuSvc,
		MetaTube:  metatubeSvc,
		Plugins:   pluginMgr,
		Emby:      embyHandler,
	}
}

// StartDiscovery binds the Emby UDP 7359 LAN server discovery responder.
func (s *Server) StartDiscovery(listenAddr string) error {
	httpPort := "8096"
	if addr := strings.TrimSpace(s.Cfg.Server.ListenAddr); addr != "" {
		if idx := strings.LastIndex(addr, ":"); idx >= 0 && idx+1 < len(addr) {
			httpPort = addr[idx+1:]
		}
	}
	resp := discovery.NewResponder(listenAddr, httpPort, func() (string, string, string) {
		sid := s.DB.GetSetting("server_id", "emby-lite-server")
		sname := s.DB.GetSetting("server_name", s.Cfg.Server.ServerName)
		custom := ""
		if s.NetProxy != nil {
			custom = s.NetProxy.CustomLocalDiscoveryAddress()
		}
		return sid, sname, custom
	})
	if err := resp.Start(); err != nil {
		return err
	}
	s.Discovery = resp
	return nil
}

func emitFavoritesUpdateForAddedEpisodes(db *database.DB, disp *webhook.Dispatcher, libraryID string, addedItemIDs []string) {
	if db == nil || disp == nil || len(addedItemIDs) == 0 {
		return
	}
	var addedEps []model.Item
	if err := db.Read().Where("id IN ? AND type = 'Episode' AND soft_deleted_at IS NULL AND series_id <> ''", addedItemIDs).Find(&addedEps).Error; err != nil || len(addedEps) == 0 {
		return
	}
	epsBySeries := make(map[string][]model.Item)
	seriesIDs := make([]string, 0)
	for _, ep := range addedEps {
		if _, exists := epsBySeries[ep.SeriesID]; !exists {
			seriesIDs = append(seriesIDs, ep.SeriesID)
		}
		epsBySeries[ep.SeriesID] = append(epsBySeries[ep.SeriesID], ep)
	}
	var favRows []model.UserData
	if err := db.Read().Where("item_id IN ? AND is_favorite = ?", seriesIDs, true).Find(&favRows).Error; err != nil || len(favRows) == 0 {
		return
	}
	var seriesRows []model.Item
	_ = db.Read().Where("id IN ? AND soft_deleted_at IS NULL", seriesIDs).Find(&seriesRows).Error
	seriesMap := make(map[string]model.Item, len(seriesRows))
	for _, s := range seriesRows {
		seriesMap[s.ID] = s
	}
	userIDSet := make(map[string]bool)
	userIDs := make([]string, 0, len(favRows))
	for _, fr := range favRows {
		if !userIDSet[fr.UserID] {
			userIDSet[fr.UserID] = true
			userIDs = append(userIDs, fr.UserID)
		}
	}
	var users []model.User
	_ = db.Read().Where("id IN ?", userIDs).Find(&users).Error
	userMap := make(map[string]model.User, len(users))
	for _, u := range users {
		userMap[u.ID] = u
	}
	for _, fr := range favRows {
		ser, okS := seriesMap[fr.ItemID]
		usr, okU := userMap[fr.UserID]
		if !okS || !okU {
			continue
		}
		disp.EmitFavoritesUpdate(libraryID, &usr, &ser, epsBySeries[fr.ItemID])
	}
}

func (s *Server) Close() {
	if s.Discovery != nil {
		s.Discovery.Stop()
	}
	if s.MediaInfo != nil {
		s.MediaInfo.Close()
	}
	if s.Scheduler != nil {
		s.Scheduler.Stop()
	}
	if s.Monitor != nil {
		s.Monitor.Stop()
	}
	if s.Tasks != nil {
		s.Tasks.Stop()
	}
	if s.Webhooks != nil {
		s.Webhooks.Close()
	}
	if s.Emby != nil {
		s.Emby.Close()
	}
}

func registerEmbyRoutes(r *gin.Engine, h *emby.Handler) {
	// Public Emby endpoints (static segments lowercase because normalizer folds Emby paths).
	r.GET("/emby-root", h.SystemInfoPublic)
	r.HEAD("/emby-root", h.SystemInfoPublic)
	r.GET("/system/ping", h.Ping)
	r.HEAD("/system/ping", h.Ping)
	r.POST("/system/ping", h.Ping)
	r.GET("/system/info/public", h.SystemInfoPublic)
	r.HEAD("/system/info/public", h.SystemInfoPublic)
	r.GET("/system/endpoint", h.SystemEndpoint)
	r.HEAD("/system/endpoint", h.SystemEndpoint)
	r.GET("/system/configuration/public", h.SystemConfigurationPublic)
	r.HEAD("/system/configuration/public", h.SystemConfigurationPublic)
	r.GET("/startup/configuration", h.SystemConfigurationPublic)
	r.HEAD("/startup/configuration", h.SystemConfigurationPublic)
	r.POST("/startup/complete", h.NoContent)
	r.GET("/quickconnect/enabled", h.QuickConnectEnabled)
	r.HEAD("/quickconnect/enabled", h.QuickConnectEnabled)
	r.GET("/branding/configuration", h.BrandingConfiguration)
	r.HEAD("/branding/configuration", h.BrandingConfiguration)
	r.GET("/branding/css", h.BrandingCSS)
	r.HEAD("/branding/css", h.BrandingCSS)
	r.GET("/branding/css.css", h.BrandingCSS)
	r.HEAD("/branding/css.css", h.BrandingCSS)
	r.GET("/localization/options", h.LocalizationOptions)
	r.GET("/localization/cultures", h.LocalizationCultures)
	r.GET("/localization/countries", h.LocalizationCountries)
	r.GET("/localization/parentalratings", h.EmptyArray)
	r.GET("/web/manifest.json", h.WebManifest)
	r.HEAD("/web/manifest.json", h.WebManifest)
	r.GET("/users/public", h.UsersPublic)
	r.POST("/users/authenticatebyname", h.AuthenticateByName)
	r.GET("/embywebsocket", h.EmbyWebSocket)
	r.HEAD("/embywebsocket", h.EmbyWebSocket)
	r.GET("/displaypreferences/:id", h.DisplayPreferences)
	r.POST("/displaypreferences/:id", h.SaveDisplayPreferences)

	// Images can authenticate via token OR signed tag (handled inside handler).
	r.GET("/items/:itemId/images/:type", h.GetItemImage)
	r.HEAD("/items/:itemId/images/:type", h.GetItemImage)
	r.GET("/items/:itemId/images/:type/:index", h.GetItemImage)
	r.HEAD("/items/:itemId/images/:type/:index", h.GetItemImage)
	r.GET("/items/:itemId/images/:type/:index/:tag", h.GetItemImage)
	r.HEAD("/items/:itemId/images/:type/:index/:tag", h.GetItemImage)
	r.GET("/persons/:personId/images/:type", h.GetPersonImage)
	r.HEAD("/persons/:personId/images/:type", h.GetPersonImage)
	r.GET("/persons/:personId/images/:type/:index", h.GetPersonImage)
	r.HEAD("/persons/:personId/images/:type/:index", h.GetPersonImage)
	r.GET("/persons/:personId/images/:type/:index/:tag", h.GetPersonImage)
	r.HEAD("/persons/:personId/images/:type/:index/:tag", h.GetPersonImage)
	r.GET("/users/:userId/images/:type", h.GetUserImage)
	r.HEAD("/users/:userId/images/:type", h.GetUserImage)
	r.GET("/users/:userId/images/:type/:index", h.GetUserImage)
	r.HEAD("/users/:userId/images/:type/:index", h.GetUserImage)

	// Authenticated Emby endpoints.
	authed := r.Group("", h.RequireAuth())
	{
		authed.GET("/system/info", h.SystemInfo)
		authed.HEAD("/system/info", h.SystemInfo)
		authed.GET("/system/configuration", h.SystemConfiguration)
		authed.GET("/system/wakeonlaninfo", h.EmptyArray)
		authed.GET("/system/activitylog/entries", h.EmptyItemsResult)
		authed.GET("/system/logs", h.GetSystemLogs)
		authed.GET("/system/logs/log", h.GetSystemLogFile)
		authed.GET("/system/logs/:name", h.GetSystemLogFile)
		authed.GET("/web/configurationpages", h.EmptyArray)
		authed.GET("/users/me", h.UserMe)
		authed.GET("/users/:userId", h.GetUser)
		authed.POST("/users/:userId/configuration", h.UpdateUserConfiguration)
		authed.POST("/sessions/logout", h.Logout)

		// Libraries, Views & Emby 4.10 Home Sections
		authed.GET("/users/:userId/views", h.UserViews)
		authed.GET("/users/:userId/homesections", h.GetHomeSections)
		authed.GET("/users/:userId/sections/:sectionName/items", h.GetSectionItems)
		authed.GET("/library/mediafolders", h.UserViews)
		authed.GET("/library/virtualfolders", h.VirtualFolders)
		authed.GET("/library/virtualfolders/query", h.VirtualFolders)
		authed.GET("/library/selectablemediafolders", h.SelectableMediaFolders)
		authed.GET("/users/:userId/items/root", h.RootItem)
		authed.GET("/users/:userId/groupingoptions", h.EmptyArray)

		// Items browsing, search & detail
		authed.GET("/items", h.GetItems)
		authed.GET("/users/:userId/items", h.GetItems)
		authed.GET("/items/:itemId/children", h.GetItems)
		authed.GET("/items/latest", h.GetLatest)
		authed.GET("/users/:userId/items/latest", h.GetLatest)
		authed.GET("/items/resume", h.GetResume)
		authed.GET("/users/:userId/items/resume", h.GetResume)
		authed.GET("/items/counts", h.GetCounts)
		authed.GET("/users/:userId/items/counts", h.GetCounts)
		authed.GET("/items/filters", h.GetFilters)
		authed.GET("/items/filters2", h.GetFilters)
		authed.GET("/items/:itemId", h.GetItemDetail)
		authed.GET("/users/:userId/items/:itemId", h.GetItemDetail)
		authed.GET("/items/:itemId/images", h.GetItemImagesList)
		authed.GET("/users/:userId/items/:itemId/images", h.GetItemImagesList)
		authed.GET("/items/:itemId/similar", h.GetSimilar)
		authed.GET("/users/:userId/items/:itemId/similar", h.GetSimilar)
		authed.GET("/shows/:seriesId/similar", h.GetSimilar)
		authed.GET("/users/:userId/shows/:seriesId/similar", h.GetSimilar)
		authed.GET("/movies/:itemId/similar", h.GetSimilar)
		authed.GET("/users/:userId/movies/:itemId/similar", h.GetSimilar)
		authed.GET("/items/:itemId/instantmix", h.GetInstantMix)
		authed.GET("/users/:userId/items/:itemId/instantmix", h.GetInstantMix)
		authed.GET("/shows/:seriesId/instantmix", h.GetInstantMix)
		authed.GET("/users/:userId/shows/:seriesId/instantmix", h.GetInstantMix)
		authed.GET("/movies/:itemId/instantmix", h.GetInstantMix)
		authed.GET("/users/:userId/movies/:itemId/instantmix", h.GetInstantMix)
		authed.GET("/items/:itemId/remoteimages", h.RemoteImagesCompat)
		authed.GET("/users/:userId/items/:itemId/remoteimages", h.RemoteImagesCompat)
		authed.GET("/items/:itemId/remoteimages/providers", h.RemoteImageProvidersCompat)
		authed.GET("/items/:itemId/specialfeatures", h.EmptyArray)
		authed.GET("/users/:userId/items/:itemId/specialfeatures", h.EmptyArray)
		authed.GET("/items/:itemId/intros", h.EmptyItemsResult)
		authed.GET("/users/:userId/items/:itemId/intros", h.EmptyItemsResult)
		authed.GET("/items/:itemId/localtrailers", h.EmptyArray)
		authed.GET("/users/:userId/items/:itemId/localtrailers", h.EmptyArray)
		authed.GET("/items/:itemId/thememedia", h.GetThemeMedia)
		authed.GET("/users/:userId/items/:itemId/thememedia", h.GetThemeMedia)
		authed.GET("/items/:itemId/themesongs", h.EmptyItemsResult)
		authed.GET("/users/:userId/items/:itemId/themesongs", h.EmptyItemsResult)
		authed.GET("/items/:itemId/themevideos", h.EmptyItemsResult)
		authed.GET("/users/:userId/items/:itemId/themevideos", h.EmptyItemsResult)
		authed.GET("/items/:itemId/thumbnailset", h.EmptyItemsResult)
		authed.GET("/users/:userId/items/:itemId/thumbnailset", h.EmptyItemsResult)
		authed.GET("/mediasegments/:itemId", h.GetMediaSegments)
		authed.GET("/users/:userId/mediasegments/:itemId", h.GetMediaSegments)
		authed.GET("/search/hints", h.SearchHints)
		authed.GET("/users/:userId/search/hints", h.SearchHints)

		// Collections (BoxSets) management
		authed.POST("/collections", h.CreateCollection)
		authed.POST("/collections/:collectionId/items", h.AddToCollection)
		authed.DELETE("/collections/:collectionId/items", h.RemoveFromCollection)

		// TV Shows, Genres, Tags, Studios, Persons
		authed.GET("/shows/:seriesId/seasons", h.GetSeasons)
		authed.GET("/users/:userId/shows/:seriesId/seasons", h.GetSeasons)
		authed.GET("/shows/:seriesId/episodes", h.GetEpisodes)
		authed.GET("/users/:userId/shows/:seriesId/episodes", h.GetEpisodes)
		authed.GET("/shows/nextup", h.GetNextUp)
		authed.GET("/users/:userId/shows/nextup", h.GetNextUp)
		authed.GET("/shows/missing", h.GetMissingEpisodes)
		authed.GET("/users/:userId/shows/missing", h.GetMissingEpisodes)
		authed.GET("/shows/upcoming", h.EmptyItemsResult)
		authed.GET("/users/:userId/shows/upcoming", h.EmptyItemsResult)
		authed.GET("/movies/recommendations", h.EmptyArray)
		authed.GET("/genres", h.GetGenres)
		authed.GET("/musicgenres", h.EmptyItemsResult)
		authed.GET("/tags", h.GetTags)
		authed.GET("/studios", h.GetStudios)
		authed.GET("/artists", h.EmptyItemsResult)
		authed.GET("/artists/albumartists", h.EmptyItemsResult)
		authed.GET("/livetv/recordings", h.EmptyItemsResult)
		authed.GET("/persons", h.GetPersons)
		authed.GET("/persons/:personId", h.GetPersonDetail)

		// Playback & Subtitles
		authed.GET("/items/:itemId/playbackinfo", h.PlaybackInfo)
		authed.POST("/items/:itemId/playbackinfo", h.PlaybackInfo)
		authed.GET("/users/:userId/items/:itemId/playbackinfo", h.PlaybackInfo)
		authed.POST("/users/:userId/items/:itemId/playbackinfo", h.PlaybackInfo)
		authed.GET("/videos/:itemId/additionalparts", h.EmptyItemsResult)
		authed.GET("/videos/:itemId/stream", h.StreamVideo)
		authed.HEAD("/videos/:itemId/stream", h.StreamVideo)
		authed.GET("/videos/:itemId/stream.:ext", h.StreamVideo)
		authed.HEAD("/videos/:itemId/stream.:ext", h.StreamVideo)
		authed.GET("/videos/:itemId/original", h.StreamVideo)
		authed.HEAD("/videos/:itemId/original", h.StreamVideo)
		authed.GET("/videos/:itemId/original.:ext", h.StreamVideo)
		authed.HEAD("/videos/:itemId/original.:ext", h.StreamVideo)
		authed.GET("/items/:itemId/download", h.DownloadVideo)
		authed.HEAD("/items/:itemId/download", h.DownloadVideo)
		authed.GET("/users/:userId/items/:itemId/download", h.DownloadVideo)
		authed.HEAD("/users/:userId/items/:itemId/download", h.DownloadVideo)
		authed.GET("/videos/:itemId/master.m3u8", h.RejectTranscode)
		authed.GET("/videos/:itemId/main.m3u8", h.RejectTranscode)
		authed.GET("/videos/:itemId/:sourceId/subtitles/:index/*subpath", h.GetSubtitleStream)
		authed.HEAD("/videos/:itemId/:sourceId/subtitles/:index/*subpath", h.GetSubtitleStream)

		// Playback progress & UserData
		authed.POST("/sessions/playing", h.ReportPlaying)
		authed.POST("/sessions/playing/progress", h.ReportProgress)
		authed.POST("/sessions/playing/stopped", h.ReportStopped)
		authed.POST("/sessions/capabilities", h.Capabilities)
		authed.POST("/sessions/capabilities/full", h.Capabilities)

		authed.GET("/users/:userId/items/:itemId/userdata", h.GetUserData)
		authed.POST("/users/:userId/items/:itemId/userdata", h.UpdateUserData)
		authed.POST("/users/:userId/playeditems/:itemId", h.SetPlayed(true))
		authed.DELETE("/users/:userId/playeditems/:itemId", h.SetPlayed(false))
		authed.POST("/users/:userId/playeditems/:itemId/delete", h.SetPlayed(false))
		authed.POST("/users/:userId/favoriteitems/:itemId", h.SetFavorite(true))
		authed.DELETE("/users/:userId/favoriteitems/:itemId", h.SetFavorite(false))
		authed.POST("/users/:userId/favoriteitems/:itemId/delete", h.SetFavorite(false))
		authed.POST("/users/:userId/items/:itemId/hidefromresume", h.HideFromResume)
		authed.DELETE("/items/:itemId/resume", h.ClearResume)
		authed.DELETE("/items/resume", h.ClearResume)

		// Standard Admin & Jellyfin/Emby Refresh / ScheduledTasks compat
		authed.GET("/users", h.ListUsersCompat)
		authed.GET("/users/query", h.ListUsersCompat)
		authed.GET("/sessions", h.ListSessionsCompat)
		authed.GET("/scheduledtasks", h.ScheduledTasksCompat)
		authed.GET("/scheduledtasks/:taskId", h.GetScheduledTaskCompat)
		authed.POST("/scheduledtasks/running/:taskId", h.StartScheduledTaskCompat)
		authed.DELETE("/scheduledtasks/running/:taskId", h.StopScheduledTaskCompat)
		authed.POST("/scheduledtasks/:taskId/triggers", h.UpdateScheduledTaskTriggersCompat)
		authed.GET("/library/physicalpaths", h.PhysicalPathsCompat)
		authed.POST("/library/refresh", h.RefreshLibraryCompat)
		authed.POST("/library/media/updated", h.PostUpdatedMediaCompat)
		authed.POST("/library/movies/added", h.PostUpdatedMoviesCompat)
		authed.POST("/library/movies/updated", h.PostUpdatedMoviesCompat)
		authed.POST("/library/series/added", h.PostUpdatedSeriesCompat)
		authed.POST("/library/series/updated", h.PostUpdatedSeriesCompat)
		authed.POST("/items/:itemId/refresh", h.RefreshLibraryCompat)
		authed.POST("/videos/mergeversions", h.MergeVersionsCompat)
		authed.DELETE("/videos/:itemId/alternatesources", h.SplitVersionsCompat)
		authed.POST("/notifications/admin", h.PostAdminNotification)
	}
}

func corsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin == "" {
			origin = "*"
		}
		c.Header("Access-Control-Allow-Origin", origin)
		c.Header("Access-Control-Allow-Credentials", "true")
		c.Header("Access-Control-Allow-Private-Network", "true")
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Accept, Accept-Language, Authorization, Cache-Control, Content-Type, If-Modified-Since, If-None-Match, Origin, Pragma, Range, X-Emby-Token, X-Emby-Authorization, X-Emby-Client, X-Emby-Client-Version, X-Emby-Device-Id, X-Emby-Device-Name, X-Emby-Language, X-Emby-Api-Key, X-MediaBrowser-Token, X-MediaBrowser-Authorization")
		c.Header("Access-Control-Expose-Headers", "Content-Length, Content-Range, Accept-Ranges, X-Next-Cursor")
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

type embyPrefixCtxKeyType struct{}

var embyPrefixCtxKey = embyPrefixCtxKeyType{}

// embyPathNormalizerMiddleware strips /emby prefix, collapses duplicate slashes and trailing slashes,
// and folds known Emby route keywords to lowercase while preserving dynamic IDs intact.
var embyKeywords = map[string]bool{
	"system": true, "ping": true, "info": true, "public": true, "endpoint": true, "configuration": true, "wakeonlaninfo": true, "activitylog": true, "entries": true, "logs": true, "log": true,
	"startup": true, "complete": true, "quickconnect": true, "enabled": true,
	"branding": true, "css": true, "css.css": true,
	"localization": true, "options": true, "cultures": true, "countries": true, "parentalratings": true,
	"web": true, "configurationpages": true, "manifest.json": true, "embywebsocket": true,
	"users": true, "authenticatebyname": true, "me": true, "views": true, "query": true, "homesections": true, "sections": true,
	"sessions": true, "logout": true, "playing": true, "progress": true, "stopped": true, "capabilities": true, "full": true,
	"library": true, "mediafolders": true, "virtualfolders": true, "selectablemediafolders": true, "physicalpaths": true, "refresh": true, "media": true, "updated": true, "added": true,
	"items": true, "root": true, "children": true, "latest": true, "resume": true, "counts": true,
	"filters": true, "filters2": true, "similar": true, "instantmix": true, "images": true, "playbackinfo": true, "download": true,
	"specialfeatures": true, "intros": true, "localtrailers": true, "thememedia": true, "themesongs": true, "themevideos": true, "thumbnailset": true,
	"remoteimages": true, "providers": true, "collections": true,
	"mediasegments": true, "search": true, "hints": true,
	"userdata": true, "playeditems": true, "favoriteitems": true, "delete": true, "hidefromresume": true, "groupingoptions": true,
	"shows": true, "series": true, "seasons": true, "episodes": true, "nextup": true, "upcoming": true, "missing": true,
	"movies": true, "recommendations": true, "genres": true, "musicgenres": true, "tags": true, "studios": true, "persons": true,
	"artists": true, "albumartists": true, "livetv": true, "recordings": true,
	"displaypreferences": true, "videos": true, "additionalparts": true, "subtitles": true, "scheduledtasks": true, "running": true, "triggers": true,
	"mergeversions": true, "alternatesources": true,
	"notifications": true, "admin": true,
	"stream": true, "original": true, "master.m3u8": true, "main.m3u8": true,
}

func embyPathNormalizerHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p := req.URL.Path
		// Do not touch /api/* or /assets/*
		if !strings.HasPrefix(p, "/api/") && !strings.HasPrefix(p, "/assets/") {
			orig := p
			for strings.Contains(p, "//") {
				p = strings.ReplaceAll(p, "//", "/")
			}
			if len(p) > 1 {
				p = strings.TrimRight(p, "/")
			}

			hasEmbyPrefix := false
			for {
				lower := strings.ToLower(p)
				if lower == "/emby" {
					hasEmbyPrefix = true
					p = "/emby-root"
					break
				}
				if strings.HasPrefix(lower, "/emby/") {
					hasEmbyPrefix = true
					p = p[5:]
					if len(p) > 1 {
						p = strings.TrimRight(p, "/")
					}
					continue
				}
				break
			}

			parts := strings.Split(p, "/")
			changed := p != orig
			for i, seg := range parts {
				if seg == "" {
					continue
				}
				ls := strings.ToLower(seg)
				if embyKeywords[ls] || strings.HasPrefix(ls, "stream.") || strings.HasPrefix(ls, "original.") {
					if seg != ls {
						parts[i] = ls
						changed = true
					}
				}
			}
			if changed {
				req.URL.Path = strings.Join(parts, "/")
			}
			if hasEmbyPrefix {
				req = req.WithContext(context.WithValue(req.Context(), embyPrefixCtxKey, true))
			}
		}
		next.ServeHTTP(w, req)
	})
}

func isEmbyAPIRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if v, ok := r.Context().Value(embyPrefixCtxKey).(bool); ok && v {
		return true
	}
	for _, h := range []string{"X-Emby-Token", "X-Emby-Authorization", "X-MediaBrowser-Token", "X-MediaBrowser-Authorization", "X-Emby-Client", "X-Emby-Device-Id", "X-Emby-Api-Key"} {
		if strings.TrimSpace(r.Header.Get(h)) != "" {
			return true
		}
	}
	for k := range r.URL.Query() {
		if strings.EqualFold(k, "api_key") || strings.EqualFold(k, "X-Emby-Token") || strings.EqualFold(k, "X-MediaBrowser-Token") {
			return true
		}
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html") {
		return true
	}
	return false
}

func attachSPA(r *gin.Engine) {
	distFS, err := fs.Sub(web.DistFS, "dist")
	if err != nil {
		return
	}
	fileServer := http.FileServer(http.FS(distFS))

	r.NoRoute(func(c *gin.Context) {
		p := strings.TrimPrefix(c.Request.URL.Path, "/")
		if (c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead) || strings.HasPrefix(p, "api/") || isEmbyAPIRequest(c.Request) {
			c.JSON(http.StatusNotFound, gin.H{"error": "endpoint not found", "Message": "endpoint not found"})
			return
		}
		// Serve static asset if it exists in embedded dist.
		if p != "" {
			if f, err := distFS.Open(p); err == nil {
				_ = f.Close()
				if strings.HasPrefix(p, "assets/") {
					c.Header("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					c.Header("Cache-Control", "public, max-age=3600")
				}
				fileServer.ServeHTTP(c.Writer, c.Request)
				return
			}
		}
		// Fallback to SPA index.html.
		f, err := distFS.Open("index.html")
		if err != nil {
			c.String(http.StatusNotFound, "Frontend bundle not found")
			return
		}
		defer f.Close()
		data, err := io.ReadAll(f)
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Header("Cache-Control", "no-cache")
		c.Data(http.StatusOK, "text/html; charset=utf-8", data)
	})
}
