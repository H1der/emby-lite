package scanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"
	"emby-lite/internal/progress"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ProgressFunc receives live scan/probe progress updates.
type ProgressFunc func(progress, total int, message string)

// ScanStats summarizes the outcome of a library scan.
type ScanStats struct {
	LibraryID         string    `json:"library_id"`
	RunID             string    `json:"run_id"`
	FilesFound        int       `json:"files_found"`
	ItemsAdded        int       `json:"items_added"`
	ItemsUpdated      int       `json:"items_updated"`
	ItemsMoved        int       `json:"items_moved"`
	ItemsSkipped      int       `json:"items_skipped"`
	ItemsRemoved      int       `json:"items_removed"`
	SeriesMerged      int       `json:"series_merged"`
	SeasonsMerged     int       `json:"seasons_merged"`
	MoviesMerged      int       `json:"movies_merged"`
	EpisodesMerged    int       `json:"episodes_merged"`
	DurationMs        int64     `json:"duration_ms"`
	StartedAt         time.Time `json:"started_at"`
	FinishedAt        time.Time `json:"finished_at"`
	Error             string    `json:"error,omitempty"`
	ReparentedFolders int       `json:"-"`
}

// RemovedItemSnapshot captures a media item's metadata before soft-deletion so
// downstream listeners (such as webhooks) retain its path and container details.
type RemovedItemSnapshot struct {
	Item      model.Item
	Path      string
	Container string
}

// LibraryChangeHook is invoked after a scan completes with newly added or removed items.
type LibraryChangeHook func(libraryID string, addedItemIDs []string, removed []RemovedItemSnapshot)

// STRMProbeResolveFunc resolves a STRM media source into a direct HTTP(S) target URL
// and matching User-Agent prior to bounded Range probing.
type STRMProbeResolveFunc func(ctx context.Context, src *model.MediaSource) (targetURL, userAgent string, err error)

// MediaInfoRestoreFunc attempts to restore MediaInfo from an existing -mediainfo.json
// during scanning before invoking local container probing or ffprobe.
type MediaInfoRestoreFunc func(filePath, itemType, tmdbID string) (*nativeprobe.Result, bool)

type Service struct {
	db                *database.DB
	prober            *nativeprobe.Prober
	concurrency       int
	mu                sync.Mutex
	running           map[string]bool
	libraryChange     LibraryChangeHook
	strmProbeResolver STRMProbeResolveFunc
	strmProbeConc     func() int
	mediaInfoRestore  MediaInfoRestoreFunc
	gateMu            sync.RWMutex
	enhanceGate       func() bool
}

func defaultScanConcurrency() int {
	n := runtime.NumCPU()
	if n < 4 {
		n = 4
	}
	if n > 12 {
		n = 12
	}
	return n
}

func NewService(db *database.DB, prober *nativeprobe.Prober) *Service {
	if prober == nil {
		prober = nativeprobe.New(nativeprobe.Options{EnableFFprobeFallback: true})
	}
	return &Service{
		db:          db,
		prober:      prober,
		concurrency: defaultScanConcurrency(),
		running:     make(map[string]bool),
	}
}

func (s *Service) SetConcurrency(n int) {
	if n <= 0 {
		return
	}
	if n > 32 {
		n = 32
	}
	s.concurrency = n
}

func (s *Service) Concurrency() int {
	if s.concurrency <= 0 {
		return defaultScanConcurrency()
	}
	return s.concurrency
}

func (s *Service) Prober() *nativeprobe.Prober {
	return s.prober
}

// SetSTRMProbeResolver attaches an optional STRM 302 resolver and concurrency limiter
// used only during explicit asynchronous ProbeLibrarySources(includeSTRM=true) runs.
func (s *Service) SetSTRMProbeResolver(fn STRMProbeResolveFunc, concurrencyFn func() int) {
	s.mu.Lock()
	s.strmProbeResolver = fn
	s.strmProbeConc = concurrencyFn
	s.mu.Unlock()
}

// SetMediaInfoRestoreFunc attaches a zero-probe -mediainfo.json restoration hook run during scans.
func (s *Service) SetMediaInfoRestoreFunc(fn MediaInfoRestoreFunc) {
	s.mu.Lock()
	s.mediaInfoRestore = fn
	s.mu.Unlock()
}

// SetLibraryChangeHook registers a callback notified after scans add or remove media items.
func (s *Service) SetLibraryChangeHook(fn LibraryChangeHook) {
	s.mu.Lock()
	s.libraryChange = fn
	s.mu.Unlock()
}

func (s *Service) emitLibraryChange(libraryID string, addedItemIDs []string, removed []RemovedItemSnapshot) {
	if len(addedItemIDs) == 0 && len(removed) == 0 {
		return
	}
	s.mu.Lock()
	fn := s.libraryChange
	s.mu.Unlock()
	if fn != nil {
		fn(libraryID, addedItemIDs, removed)
	}
}

func (s *Service) IsScanning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.running) > 0
}

func (s *Service) IsLibraryScanning(libraryID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[libraryID]
}

// ScanLibraryAsync starts a library scan in a background goroutine if not already running.
func (s *Service) ScanLibraryAsync(libraryID string) bool {
	s.mu.Lock()
	if s.running[libraryID] {
		s.mu.Unlock()
		return false
	}
	s.running[libraryID] = true
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.running, libraryID)
			s.mu.Unlock()
		}()
		if _, err := s.scanLibraryLocked(context.Background(), libraryID, nil); err != nil {
			slog.Error("library scan failed", "library_id", libraryID, "err", err)
		}
	}()
	return true
}

// ScanLibrary runs a synchronous scan of a library (used in tests, CLI, and task queue worker).
func (s *Service) ScanLibrary(ctx context.Context, libraryID string) (*ScanStats, error) {
	return s.ScanLibraryWithProgress(ctx, libraryID, nil)
}

func (s *Service) ScanLibraryWithProgress(ctx context.Context, libraryID string, report ProgressFunc) (*ScanStats, error) {
	s.mu.Lock()
	if s.running[libraryID] {
		s.mu.Unlock()
		return nil, errors.New("library scan already running")
	}
	s.running[libraryID] = true
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.running, libraryID)
		s.mu.Unlock()
	}()
	return s.scanLibraryLocked(ctx, libraryID, report)
}

// ScanAllAsync triggers scans for all configured libraries.
func (s *Service) ScanAllAsync() int {
	var libs []model.Library
	if err := s.db.Read().Find(&libs).Error; err != nil {
		return 0
	}
	started := 0
	for _, l := range libs {
		if s.ScanLibraryAsync(l.ID) {
			started++
		}
	}
	return started
}

// FormatDuration formats a task/scan duration in human-readable Chinese units up to hours.
func FormatDuration(d time.Duration) string {
	if d <= 0 {
		return "0ms"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < 10*time.Second {
		tenths := (d.Milliseconds() + 50) / 100
		if tenths%10 == 0 {
			return fmt.Sprintf("%d秒", tenths/10)
		}
		return fmt.Sprintf("%d.%d秒", tenths/10, tenths%10)
	}
	totalSecs := int64(d.Seconds())
	if totalSecs < 60 {
		return fmt.Sprintf("%d秒", totalSecs)
	}
	hours := totalSecs / 3600
	mins := (totalSecs % 3600) / 60
	secs := totalSecs % 60
	if hours == 0 {
		if secs == 0 {
			return fmt.Sprintf("%d分", mins)
		}
		return fmt.Sprintf("%d分%d秒", mins, secs)
	}
	if mins == 0 && secs == 0 {
		return fmt.Sprintf("%d小时", hours)
	}
	if secs == 0 {
		return fmt.Sprintf("%d小时%d分", hours, mins)
	}
	return fmt.Sprintf("%d小时%d分%d秒", hours, mins, secs)
}

// ProbeLibrarySources probes unprobed MediaSources (local + optional STRM via bounded HTTP Range) concurrently.
func (s *Service) ProbeLibrarySources(ctx context.Context, libraryID string, includeSTRM bool, report ProgressFunc) (int, error) {
	if err := progress.FlushPendingInvalidations(s.db); err != nil {
		return 0, err
	}
	startedAt := time.Now()
	libPrefix := ""
	var lib model.Library
	if err := s.db.Read().Select("name").Where("id = ?", libraryID).First(&lib).Error; err == nil && strings.TrimSpace(lib.Name) != "" {
		libPrefix = fmt.Sprintf("【%s】", strings.TrimSpace(lib.Name))
	}

	var sources []model.MediaSource
	q := s.db.Read().Table("media_sources").
		Joins("JOIN items ON items.id = media_sources.item_id").
		Where("items.library_id = ? AND items.soft_deleted_at IS NULL AND media_sources.probed_at IS NULL", libraryID)
	if !includeSTRM {
		q = q.Where("media_sources.source_type = ?", "local")
	}
	if err := q.Find(&sources).Error; err != nil {
		return 0, err
	}
	total := len(sources)
	if total == 0 {
		if report != nil {
			report(0, 0, libPrefix+"探测完成：无待探测条目")
		}
		return 0, nil
	}

	workers := s.Concurrency()
	if workers > 6 {
		workers = 6
	}
	if workers > total {
		workers = total
	}

	strmLimit := 2
	s.mu.Lock()
	concFn := s.strmProbeConc
	s.mu.Unlock()
	if concFn != nil {
		if v := concFn(); v > 0 {
			strmLimit = v
		}
	}
	strmSem := make(chan struct{}, strmLimit)

	type probeOutcome struct {
		src model.MediaSource
		res *nativeprobe.Result
	}
	jobs := make(chan model.MediaSource, total)
	results := make(chan probeOutcome, total)
	var wg sync.WaitGroup
	var doneCount atomic.Int64

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for src := range jobs {
				if ctx.Err() != nil {
					return
				}
				var res *nativeprobe.Result
				if src.SourceType == "strm" {
					select {
					case strmSem <- struct{}{}:
						res = s.probeSourceOnly(ctx, &src)
						<-strmSem
					case <-ctx.Done():
						return
					}
				} else {
					res = s.probeSourceOnly(ctx, &src)
				}
				n := int(doneCount.Add(1))
				if report != nil && (n == 1 || n%5 == 0 || n == total) {
					report(n, total, fmt.Sprintf("%s正在探测 (%d/%d): %s", libPrefix, n, total, filepath.Base(src.Path)))
				}
				if res != nil {
					results <- probeOutcome{src: src, res: res}
				}
			}
		}()
	}

	for _, src := range sources {
		jobs <- src
	}
	close(jobs)
	wg.Wait()
	close(results)

	var outcomes []probeOutcome
	for o := range results {
		outcomes = append(outcomes, o)
	}

	probed := 0
	const chunkSize = 50
	for start := 0; start < len(outcomes); start += chunkSize {
		end := start + chunkSize
		if end > len(outcomes) {
			end = len(outcomes)
		}
		chunk := outcomes[start:end]
		chunkProbed := 0
		txErr := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
			now := time.Now().UTC()
			for i := range chunk {
				src := chunk[i].src
				res := chunk[i].res
				src.Container = res.Container
				src.VideoCodec = res.VideoCodec
				src.Width = res.Width
				src.Height = res.Height
				src.HDRType = res.HDRType
				src.DurationSecs = res.DurationSecs
				src.Bitrate = res.Bitrate
				src.ProbeJSON = mustJSON(res.Streams)
				src.ProbedAt = &now
				if err := tx.Save(&src).Error; err != nil {
					return err
				}
				chunkProbed++
				if res.DurationSecs > 0 {
					ticks := int64(res.DurationSecs * 1e7)
					resUpd := tx.Model(&model.Item{}).
						Where("id = ? AND runtime_ticks = 0", src.ItemID).
						Update("runtime_ticks", ticks)
					if resUpd.Error != nil {
						return resUpd.Error
					}
					if resUpd.RowsAffected > 0 {
						// Record the pending invalidation in the SAME transaction as
						// the runtime_ticks write, so a later chunk's failure (which
						// aborts this function before any end-of-run bookkeeping) can
						// never silently drop it -- and a retry of this item can't
						// re-trigger it either, since runtime_ticks is no longer 0.
						if err := progress.RecordPendingInvalidation(tx, src.ItemID, "runtime"); err != nil {
							return err
						}
					}
				}
			}
			return nil
		})
		if txErr != nil {
			return probed, txErr
		}
		probed += chunkProbed
	}
	if len(outcomes) > 0 {
		if err := progress.FlushPendingInvalidations(s.db); err != nil {
			return probed, err
		}
	}

	if report != nil {
		report(total, total, fmt.Sprintf("%s探测完成（耗时 %s）：成功 %d / %d", libPrefix, FormatDuration(time.Since(startedAt)), probed, total))
	}
	return probed, ctx.Err()
}

// Pending runtime-duration invalidations are now tracked durably in the
// progress_pending_invalidations table (see progress.RecordPendingInvalidation
// / progress.FlushPendingInvalidations) instead of a single settings blob, so
// concurrent writers and partial-batch failures can no longer overwrite or
// drop each other's pending items.

func (s *Service) probeSourceOnly(ctx context.Context, src *model.MediaSource) *nativeprobe.Result {
	var res *nativeprobe.Result
	var err error
	if src.SourceType == "strm" {
		targetURL := strings.TrimSpace(src.StrmURL)
		lower := strings.ToLower(targetURL)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			probeUA := ""
			s.mu.Lock()
			resolver := s.strmProbeResolver
			s.mu.Unlock()
			if resolver != nil {
				resolvedURL, resolvedUA, rErr := resolver(ctx, src)
				if rErr != nil {
					return nil
				}
				if resolvedURL != "" {
					targetURL = resolvedURL
				}
				probeUA = resolvedUA
			}
			res, err = s.prober.ProbeRemoteURLWithUA(ctx, targetURL, src.Container, probeUA)
		} else if targetURL != "" {
			res, err = s.prober.ProbeLocal(ctx, targetURL)
		}
	} else {
		res, err = s.prober.ProbeLocal(ctx, src.Path)
	}
	if err != nil {
		return nil
	}
	return res
}

// --- Single-Pass Directory Snapshot & Concurrent Walker ---

type fileMeta struct {
	name  string
	path  string
	size  int64
	mtime int64
}

type dirSnapshot struct {
	dir           string
	imagesByLower map[string]fileMeta
	nfosByLower   map[string]string
	subtitles     []fileMeta
	actorsByLower map[string]string
	depHash       string
}

type scanCandidate struct {
	root  string
	path  string
	dir   string
	name  string
	size  int64
	mtime int64
}

// IsIgnoredDirName reports whether a single directory name matches Emby's
// ignored-directory rules (scraper artefacts like "metadata", system folders,
// hidden dot-directories, trickplay caches, etc.).
func IsIgnoredDirName(name string) bool {
	return strings.HasPrefix(name, ".") ||
		strings.EqualFold(name, "@eaDir") ||
		strings.EqualFold(name, "eaDir") ||
		strings.EqualFold(name, "#recycle") ||
		strings.EqualFold(name, "@Recycle") ||
		strings.EqualFold(name, "$RECYCLE.BIN") ||
		strings.EqualFold(name, "System Volume Information") ||
		strings.EqualFold(name, "lost+found") ||
		strings.EqualFold(name, "extrafanart") ||
		strings.EqualFold(name, "extrathumbs") ||
		strings.EqualFold(name, "metadata") ||
		strings.EqualFold(name, "ps3_update") ||
		strings.EqualFold(name, "ps3_vprm") ||
		strings.EqualFold(name, "subs") ||
		strings.EqualFold(name, ".wd_tv") ||
		strings.EqualFold(name, ".snapshots") ||
		strings.EqualFold(name, ".snapshot") ||
		strings.EqualFold(name, "TempRec") ||
		strings.EqualFold(name, "TempSBE") ||
		strings.HasSuffix(strings.ToLower(name), ".trickplay")
}

// HasIgnoredDirSegment reports whether dir itself or any ancestor directory
// strictly below one of roots matches IsIgnoredDirName. Library roots themselves
// are not checked so a user-configured root path is never discarded.
func HasIgnoredDirSegment(dir string, roots []string) bool {
	normPath := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return ""
		}
		s := strings.ReplaceAll(raw, "\\", "/")
		for strings.Contains(s, "//") {
			s = strings.ReplaceAll(s, "//", "/")
		}
		if len(s) > 1 {
			s = strings.TrimRight(s, "/")
		}
		return s
	}
	clean := normPath(dir)
	if clean == "" || clean == "." {
		return false
	}
	rootSet := make(map[string]bool, len(roots))
	for _, r := range roots {
		if nr := normPath(r); nr != "" {
			rootSet[strings.ToLower(nr)] = true
		}
	}
	if rootSet[strings.ToLower(clean)] {
		return false
	}
	for p := clean; ; {
		if rootSet[strings.ToLower(p)] {
			return false
		}
		idx := strings.LastIndexByte(p, '/')
		base := p
		parent := ""
		if idx >= 0 {
			base = p[idx+1:]
			parent = p[:idx]
		}
		if base != "" && IsIgnoredDirName(base) {
			return true
		}
		if parent == "" || parent == p || strings.HasSuffix(parent, ":") {
			return false
		}
		p = parent
	}
}

func isIgnoredDirName(name string) bool {
	return IsIgnoredDirName(name)
}

// walkRootConcurrent traverses root using a bounded worker pool, calling os.ReadDir at most ONCE
// per directory and building a reusable dirSnapshot for NFOs, images, subtitles, and .actors/.
func walkRootConcurrent(ctx context.Context, absRoot string, workers int) ([]scanCandidate, map[string]*dirSnapshot, error) {
	return walkSubtreeConcurrent(ctx, absRoot, absRoot, workers)
}

// walkSubtreeConcurrent traverses startDir under libRoot (preserving cand.root = libRoot so TV
// series/season hierarchy resolution stays identical to a full library scan).
func walkSubtreeConcurrent(ctx context.Context, libRoot, startDir string, workers int) ([]scanCandidate, map[string]*dirSnapshot, error) {
	if workers < 1 {
		workers = 1
	}

	var (
		mu         sync.Mutex
		candidates []scanCandidate
		snapshots  = make(map[string]*dirSnapshot, 64)
		firstErr   error
	)

	// Work queue with WaitGroup tracking outstanding directory tasks.
	var wg sync.WaitGroup
	dirCh := make(chan string, 256)

	var enqueue func(string)
	enqueue = func(dir string) {
		wg.Add(1)
		select {
		case dirCh <- dir:
		default:
			// Avoid deadlock if channel fills on deep trees: spawn feeder goroutine.
			go func(d string) {
				dirCh <- d
			}(dir)
		}
	}

	processDir := func(dir string) {
		defer wg.Done()
		if ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}

		// Respect Jellyfin-style .ignore sentinel file: skip this directory and its subtree.
		for _, e := range entries {
			if !e.IsDir() && strings.EqualFold(e.Name(), ".ignore") {
				return
			}
		}

		snap := &dirSnapshot{
			dir:           dir,
			imagesByLower: make(map[string]fileMeta),
			nfosByLower:   make(map[string]string),
		}
		var depLines []string
		var localVideos []scanCandidate
		var subDirs []string
		hasActorsDir := false

		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				if strings.EqualFold(name, ".actors") {
					hasActorsDir = true
					continue
				}
				if isIgnoredDirName(name) {
					continue
				}
				subDirs = append(subDirs, filepath.Join(dir, name))
				continue
			}

			fullPath := filepath.Join(dir, name)
			ext := strings.ToLower(filepath.Ext(name))
			isVid := videoExts[ext]
			isNFO := ext == ".nfo"
			isImg := imageExts[ext]
			_, isSub := subtitleExts[ext]

			if !isVid && !isNFO && !isImg && !isSub {
				continue
			}

			fi, statErr := e.Info()
			if statErr != nil {
				continue
			}
			sz := fi.Size()
			mt := fi.ModTime().Unix()

			if isVid {
				localVideos = append(localVideos, scanCandidate{
					root:  libRoot,
					path:  fullPath,
					dir:   dir,
					name:  name,
					size:  sz,
					mtime: mt,
				})
				continue
			}

			lower := strings.ToLower(name)
			if isNFO {
				snap.nfosByLower[lower] = fullPath
			} else if isImg {
				snap.imagesByLower[lower] = fileMeta{name: name, path: fullPath, size: sz, mtime: mt}
			} else if isSub {
				snap.subtitles = append(snap.subtitles, fileMeta{name: name, path: fullPath, size: sz, mtime: mt})
			}
			depLines = append(depLines, fmt.Sprintf("%s|%d|%d\n", name, sz, mt))
		}

		if hasActorsDir {
			if aEntries, aErr := os.ReadDir(filepath.Join(dir, ".actors")); aErr == nil {
				snap.actorsByLower = make(map[string]string, len(aEntries))
				for _, ae := range aEntries {
					if !ae.IsDir() && IsImageFile(ae.Name()) {
						snap.actorsByLower[strings.ToLower(ae.Name())] = filepath.Join(dir, ".actors", ae.Name())
					}
				}
			}
		}

		if len(depLines) > 0 {
			sort.Strings(depLines)
			h := sha256.New()
			for _, line := range depLines {
				_, _ = h.Write([]byte(line))
			}
			snap.depHash = hex.EncodeToString(h.Sum(nil))[:16]
		}

		mu.Lock()
		snapshots[dir] = snap
		if len(localVideos) > 0 {
			candidates = append(candidates, localVideos...)
		}
		mu.Unlock()

		for _, sd := range subDirs {
			if ctx.Err() != nil {
				return
			}
			enqueue(sd)
		}
	}

	var workerWG sync.WaitGroup
	for i := 0; i < workers; i++ {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for dir := range dirCh {
				processDir(dir)
			}
		}()
	}

	enqueue(startDir)
	wg.Wait()
	close(dirCh)
	workerWG.Wait()

	if ctx.Err() != nil {
		firstErr = ctx.Err()
	}
	return candidates, snapshots, firstErr
}

func (snap *dirSnapshot) discoverImages(mediaStem string) map[string]fileMeta {
	found := map[string]fileMeta{}
	if snap == nil || len(snap.imagesByLower) == 0 {
		return found
	}
	pick := func(kind string, bases []string) {
		if _, ok := found[kind]; ok {
			return
		}
		for _, base := range bases {
			for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp"} {
				if fm, ok := snap.imagesByLower[strings.ToLower(base+ext)]; ok {
					found[kind] = fm
					return
				}
			}
		}
	}

	var primaryBases, backdropBases, thumbBases, logoBases, bannerBases []string
	if mediaStem != "" {
		primaryBases = append(primaryBases, mediaStem+"-poster", mediaStem+"-thumb", mediaStem)
		backdropBases = append(backdropBases, mediaStem+"-fanart", mediaStem+"-backdrop")
		thumbBases = append(thumbBases, mediaStem+"-thumb", mediaStem+"-landscape")
		logoBases = append(logoBases, mediaStem+"-clearlogo", mediaStem+"-logo")
		bannerBases = append(bannerBases, mediaStem+"-banner")
	}
	primaryBases = append(primaryBases, "poster", "folder", "cover", "movie", "show")
	backdropBases = append(backdropBases, "fanart", "backdrop", "backdrop1", "background")
	thumbBases = append(thumbBases, "thumb", "landscape")
	logoBases = append(logoBases, "clearlogo", "logo")
	bannerBases = append(bannerBases, "banner")

	pick("Primary", primaryBases)
	pick("Backdrop", backdropBases)
	pick("Thumb", thumbBases)
	pick("Logo", logoBases)
	pick("Banner", bannerBases)
	return found
}

func (snap *dirSnapshot) discoverEpisodeThumb(stem string) map[string]fileMeta {
	found := map[string]fileMeta{}
	if snap == nil || len(snap.imagesByLower) == 0 {
		return found
	}
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp"} {
		for _, base := range []string{stem + "-thumb", stem} {
			if fm, ok := snap.imagesByLower[strings.ToLower(base+ext)]; ok {
				found["Primary"] = fm
				found["Thumb"] = fm
				return found
			}
		}
	}
	return found
}

func discoverSeasonPosterFromSnapshots(seasonSnap, seriesSnap *dirSnapshot, seasonNum int) *fileMeta {
	if seasonSnap != nil {
		imgs := seasonSnap.discoverImages("")
		if fm, ok := imgs["Primary"]; ok {
			return &fm
		}
	}
	if seriesSnap == nil || len(seriesSnap.imagesByLower) == 0 {
		return nil
	}
	var names []string
	if seasonNum == 0 {
		names = []string{"season-specials-poster", "season00-poster"}
	} else {
		names = []string{
			"season" + pad2(seasonNum) + "-poster",
			"season" + strconv.Itoa(seasonNum) + "-poster",
		}
	}
	for _, want := range names {
		for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp"} {
			if fm, ok := seriesSnap.imagesByLower[want+ext]; ok {
				cp := fm
				return &cp
			}
		}
	}
	return nil
}

func (snap *dirSnapshot) readNFO(lowerNames ...string) (*NFO, bool) {
	if snap == nil || len(snap.nfosByLower) == 0 {
		return nil, false
	}
	var paths []string
	for _, ln := range lowerNames {
		if p, ok := snap.nfosByLower[strings.ToLower(ln)]; ok {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return nil, false
	}
	return ReadFirstNFO(paths...)
}

func (snap *dirSnapshot) findSidecarSubtitles(mediaStem string) []fileMeta {
	if snap == nil || len(snap.subtitles) == 0 {
		return nil
	}
	lowerStem := strings.ToLower(mediaStem)
	var out []fileMeta
	for _, sub := range snap.subtitles {
		lowerName := strings.ToLower(sub.name)
		if !strings.HasPrefix(lowerName, lowerStem) {
			continue
		}
		rest := lowerName[len(lowerStem):]
		if len(rest) > 0 && rest[0] != '.' && rest[0] != '_' && rest[0] != '-' && rest[0] != ' ' {
			continue
		}
		out = append(out, sub)
	}
	return out
}

func (snap *dirSnapshot) findLocalActorThumb(name string) string {
	if snap == nil || len(snap.actorsByLower) == 0 {
		return ""
	}
	for _, variant := range []string{strings.ReplaceAll(name, " ", "_"), name} {
		lv := strings.ToLower(variant)
		for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp"} {
			if p, ok := snap.actorsByLower[lv+ext]; ok {
				return p
			}
		}
	}
	return ""
}

// --- Prepared Ingest Payload (Computed Concurrently Without DB Lock) ---

type preparedMediaSource struct {
	sourceType   string
	strmURL      string
	container    string
	videoCodec   string
	hdrType      string
	width        int
	height       int
	durationSecs float64
	bitrate      int64
	probeJSON    string
	probedAt     *time.Time
	versionLabel string
}

type preparedIngest struct {
	cand           scanCandidate
	depHash        string
	isTV           bool
	seriesDir      string
	seasonDir      string
	seasonNum      int
	episodeNum     int
	stem           string
	title          string
	origTitle      string
	sortTitle      string
	pinyin         string
	overview       string
	tagline        string
	year           int
	premiereDate   string
	rating         float64
	officialRat    string
	runtimeTicks   int64
	providerIDs    map[string]string
	studios        []string
	genres         []string
	tags           []string
	nfo            *NFO
	hasNFO         bool
	images         map[string]fileMeta
	subtitles      []fileMeta
	snap           *dirSnapshot
	mediaSource    preparedMediaSource
	collectionName string
}

type preparedSeries struct {
	dir          string
	title        string
	origTitle    string
	sortTitle    string
	pinyin       string
	overview     string
	tagline      string
	year         int
	premiereDate string
	rating       float64
	officialRat  string
	providerIDs  map[string]string
	studios      []string
	genres       []string
	tags         []string
	nfo          *NFO
	hasNFO       bool
	images       map[string]fileMeta
	snap         *dirSnapshot
	addedAt      time.Time
}

type preparedSeason struct {
	seriesDir string
	seasonDir string
	seasonNum int
	name      string
	overview  string
	poster    *fileMeta
	addedAt   time.Time
}

func earliestMtimeTime(mtime int64, fallbackDir string) time.Time {
	if mtime > 0 {
		return time.Unix(mtime, 0).UTC()
	}
	if fallbackDir != "" {
		if fi, err := os.Stat(fallbackDir); err == nil && !fi.ModTime().IsZero() {
			return fi.ModTime().UTC()
		}
	}
	return time.Time{}
}

func (s *Service) scanLibraryLocked(ctx context.Context, libraryID string, report ProgressFunc) (*ScanStats, error) {
	var lib model.Library
	if err := s.db.Read().Where("id = ?", libraryID).First(&lib).Error; err != nil {
		return nil, err
	}

	var paths []string
	_ = json.Unmarshal([]byte(lib.PathsJSON), &paths)
	if lib.Kind == "boxsets" {
		// Collections are materialized by the Emby migration and have no
		// filesystem paths, so there is nothing to scan.
		return &ScanStats{LibraryID: libraryID, StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC()}, nil
	}
	if len(paths) == 0 {
		return nil, errors.New("library has no paths configured")
	}

	runID := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	stats := &ScanStats{
		LibraryID: libraryID,
		RunID:     runID,
		StartedAt: time.Now().UTC(),
	}

	_ = s.db.Gorm.Model(&lib).Updates(map[string]any{
		"status":     "scanning",
		"last_error": "",
	}).Error

	if report != nil {
		report(0, 0, fmt.Sprintf("开始并发扫描媒体库：%s", lib.Name))
	}

	// Stage 1: Concurrent single-pass directory walk + directory snapshot cache.
	workers := s.Concurrency()
	var candidates []scanCandidate
	allSnapshots := make(map[string]*dirSnapshot, 128)
	seenPaths := make(map[string]bool, 256)
	videoCounts := make(map[string]int, 128)
	absRoots := make([]string, 0, len(paths))
	var scanErr error

	for _, root := range paths {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			scanErr = err
			continue
		}
		info, err := os.Stat(absRoot)
		if err != nil || !info.IsDir() {
			scanErr = fmt.Errorf("library root inaccessible: %s", absRoot)
			continue
		}

		cands, snaps, walkErr := walkRootConcurrent(ctx, absRoot, workers)
		if walkErr != nil && scanErr == nil {
			scanErr = walkErr
		}
		absRoots = append(absRoots, absRoot)
		for k, v := range snaps {
			allSnapshots[k] = v
		}
		for _, c := range cands {
			seenPaths[c.path] = true
			videoCounts[c.dir]++
			candidates = append(candidates, c)
		}
	}

	// Deterministic ordering for reproducible scan behavior.
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].path < candidates[j].path
	})

	// Stage 2: Preload existing ScanFiles and Item ancestor map ONCE into memory!
	scanFileByPath := make(map[string]model.ScanFile, len(candidates))
	movedCandidates := make(map[string]model.ScanFile)
	var existingScanFiles []model.ScanFile
	if err := s.db.Read().Where("library_id = ?", lib.ID).Find(&existingScanFiles).Error; err == nil {
		for _, sf := range existingScanFiles {
			scanFileByPath[sf.Path] = sf
			if !seenPaths[sf.Path] && sf.Fingerprint != "" && sf.ItemID != "" {
				movedCandidates[sf.Fingerprint] = sf
			}
		}
	}

	type ancestorRow struct {
		ID       string
		ParentID string
		SeriesID string
		SeasonID string
	}
	ancestorsByID := make(map[string]ancestorRow, len(existingScanFiles))
	var ancRows []ancestorRow
	_ = s.db.Read().Table("items").
		Select("id, parent_id, series_id, season_id").
		Where("library_id = ? AND soft_deleted_at IS NULL", lib.ID).
		Scan(&ancRows).Error
	for _, ar := range ancRows {
		ancestorsByID[ar.ID] = ar
	}

	markAncestorsMem := func(itemID string, seen map[string]bool) {
		if ar, ok := ancestorsByID[itemID]; ok {
			if ar.ParentID != "" {
				seen[ar.ParentID] = true
			}
			if ar.SeriesID != "" {
				seen[ar.SeriesID] = true
			}
			if ar.SeasonID != "" {
				seen[ar.SeasonID] = true
			}
		}
	}

	stats.FilesFound = len(candidates)
	seenItems := make(map[string]bool, len(candidates))

	// Stage 3: Fast-skip unchanged files in memory (ZERO DB writes!) and separate moves vs ingests.
	type moveJob struct {
		cand    scanCandidate
		oldSF   model.ScanFile
		depHash string
	}
	var toMove []moveJob
	var toIngest []scanCandidate

	for _, cand := range candidates {
		if ctx.Err() != nil {
			scanErr = ctx.Err()
			break
		}
		depHash := ""
		if snap := allSnapshots[cand.dir]; snap != nil {
			depHash = snap.depHash
		}
		if existingScan, ok := scanFileByPath[cand.path]; ok {
			if existingScan.Size == cand.size &&
				existingScan.Mtime == cand.mtime &&
				existingScan.DepHash == depHash &&
				existingScan.ItemID != "" {
				seenItems[existingScan.ItemID] = true
				markAncestorsMem(existingScan.ItemID, seenItems)
				stats.ItemsSkipped++
				continue
			}
		} else {
			fp := Fingerprint(cand.path, cand.size)
			if oldSF, ok := movedCandidates[fp]; ok {
				delete(movedCandidates, fp)
				toMove = append(toMove, moveJob{cand: cand, oldSF: oldSF, depHash: depHash})
				continue
			}
		}
		toIngest = append(toIngest, cand)
	}

	if report != nil && stats.ItemsSkipped > 0 {
		report(stats.ItemsSkipped, len(candidates), fmt.Sprintf("【%s】快速跳过 %d 个未变更文件，准备处理 %d 个变更...", lib.Name, stats.ItemsSkipped, len(toMove)+len(toIngest)))
	}

	var addedItemIDs []string
	var changedItemIDs []string
	var removedSnaps []RemovedItemSnapshot

	// Stage 4: Relocate moved items (batch transaction with per-item fallback for PostgreSQL safety).
	if len(toMove) > 0 && ctx.Err() == nil {
		var batchSeen []string
		var batchFallback []scanCandidate
		batchMoved := 0
		batchErr := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
			for _, mj := range toMove {
				relocated, err := s.relocateMovedItemTx(tx, &lib, &mj.oldSF, mj.cand, allSnapshots[mj.cand.dir], mj.depHash, runID)
				if err != nil {
					return err
				}
				if relocated {
					batchSeen = append(batchSeen, mj.oldSF.ItemID)
					batchMoved++
				} else {
					batchFallback = append(batchFallback, mj.cand)
				}
			}
			return nil
		})
		if batchErr == nil {
			for _, id := range batchSeen {
				seenItems[id] = true
				markAncestorsMem(id, seenItems)
				changedItemIDs = append(changedItemIDs, id)
			}
			stats.ItemsMoved += batchMoved
			toIngest = append(toIngest, batchFallback...)
		} else {
			for _, mj := range toMove {
				relocated := false
				_ = s.db.Gorm.Transaction(func(tx *gorm.DB) error {
					ok, err := s.relocateMovedItemTx(tx, &lib, &mj.oldSF, mj.cand, allSnapshots[mj.cand.dir], mj.depHash, runID)
					if err != nil {
						return err
					}
					relocated = ok
					return nil
				})
				if relocated {
					seenItems[mj.oldSF.ItemID] = true
					markAncestorsMem(mj.oldSF.ItemID, seenItems)
					stats.ItemsMoved++
					changedItemIDs = append(changedItemIDs, mj.oldSF.ItemID)
				} else {
					toIngest = append(toIngest, mj.cand)
				}
			}
		}
	}

	// Stage 4c: Materialize directory entries (Emby Folder items) so that browsing a
	// folder returns that folder's own children instead of the library listing. This
	// runs even when no media file changed, because directory-only changes (a folder
	// added or emptied) still need to be reflected.
	var plan *folderPlan
	folderChanged := false
	if scanErr == nil && ctx.Err() == nil {
		metaOpts := lib.EffectiveMetadataOptions()
		readImages := metaOpts.HasImageFetcher(model.FetcherLocalImages)
		skipDirs := tvContainerDirs(&lib, candidates)
		plan = buildFolderPlan(lib.ID, absRoots, allSnapshots, skipDirs, videoCounts, s.loadExistingFolders(lib.ID))
		newFolders := 0
		for _, node := range plan.nodes {
			if _, ok := plan.known[node.dir]; !ok {
				newFolders++
			}
		}
		if len(plan.nodes) > 0 {
			folderErr := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
				return s.ensureFoldersTx(tx, &lib, plan, readImages, time.Now().UTC())
			})
			if folderErr != nil {
				slog.Warn("failed to write folder items", "library", lib.Name, "err", folderErr)
			} else {
				for _, node := range plan.nodes {
					if id, ok := plan.byDir[node.dir]; ok {
						seenItems[id] = true
					}
				}
			}
		}
		if plan != nil {
			if moved := s.reparentExistingItems(&lib, plan, seenItems); moved > 0 {
				slog.Info("reparented items into folder entries", "library", lib.Name, "items", moved)
				folderChanged = true
			}
		}
		if newFolders > 0 {
			folderChanged = true
		}
	}

	isInitialScan := lib.LastScannedAt == nil

	// Stage 5: Concurrent I/O preparation (NFO parsing, pure-Go native header probing, image/sub discovery).
	if len(toIngest) > 0 && ctx.Err() == nil {
		prepared := make([]*preparedIngest, len(toIngest))
		seriesDirs := make(map[string]bool)
		seriesMinMtime := make(map[string]int64)
		type seasonKey struct {
			seriesDir string
			seasonDir string
			seasonNum int
		}
		seasonKeys := make(map[seasonKey]bool)
		seasonMinMtime := make(map[seasonKey]int64)
		var metaMu sync.Mutex

		var prepDone atomic.Int64
		jobCh := make(chan int, len(toIngest))
		for i := range toIngest {
			jobCh <- i
		}
		close(jobCh)

		prepWorkers := workers
		if prepWorkers > len(toIngest) {
			prepWorkers = len(toIngest)
		}
		var prepWG sync.WaitGroup
		for w := 0; w < prepWorkers; w++ {
			prepWG.Add(1)
			go func() {
				defer prepWG.Done()
				for idx := range jobCh {
					if ctx.Err() != nil {
						return
					}
					cand := toIngest[idx]
					snap := allSnapshots[cand.dir]
					p := s.prepareCandidate(ctx, &lib, cand, snap)
					prepared[idx] = p
					if p.isTV {
						sk := seasonKey{seriesDir: p.seriesDir, seasonDir: p.seasonDir, seasonNum: p.seasonNum}
						metaMu.Lock()
						seriesDirs[p.seriesDir] = true
						seasonKeys[sk] = true
						if cand.mtime > 0 {
							if cur, ok := seriesMinMtime[p.seriesDir]; !ok || cand.mtime < cur {
								seriesMinMtime[p.seriesDir] = cand.mtime
							}
							if cur, ok := seasonMinMtime[sk]; !ok || cand.mtime < cur {
								seasonMinMtime[sk] = cand.mtime
							}
						}
						metaMu.Unlock()
					}
					done := int(prepDone.Add(1))
					if report != nil && (done == 1 || done%10 == 0 || done == len(toIngest)) {
						overall := stats.ItemsSkipped + stats.ItemsMoved + done/2
						report(overall, len(candidates), fmt.Sprintf("并发解析 %s (%d/%d)", lib.Name, done, len(toIngest)))
					}
				}
			}()
		}
		prepWG.Wait()

		// Prepare unique Series & Seasons ONCE (instead of once per episode!).
		metaOpts := lib.EffectiveMetadataOptions()
		readNFO := metaOpts.HasMetadataFetcher(model.FetcherLocalNFO)
		readImages := metaOpts.HasImageFetcher(model.FetcherLocalImages)
		sortedSeriesDirs := make([]string, 0, len(seriesDirs))
		for sdir := range seriesDirs {
			sortedSeriesDirs = append(sortedSeriesDirs, sdir)
		}
		sort.Strings(sortedSeriesDirs)
		preparedSeriesMap := make(map[string]*preparedSeries, len(sortedSeriesDirs))
		for _, sdir := range sortedSeriesDirs {
			snap := allSnapshots[sdir]
			if snap == nil {
				// Series dir might have had no direct videos; build a quick snapshot if needed.
				snap = snapshotSingleDir(sdir)
				allSnapshots[sdir] = snap
			}
			ps := prepareSeriesData(sdir, snap, readNFO, readImages)
			ps.addedAt = earliestMtimeTime(seriesMinMtime[sdir], sdir)
			preparedSeriesMap[sdir] = ps
		}
		sortedSeasonKeys := make([]seasonKey, 0, len(seasonKeys))
		for sk := range seasonKeys {
			sortedSeasonKeys = append(sortedSeasonKeys, sk)
		}
		sort.Slice(sortedSeasonKeys, func(i, j int) bool {
			if sortedSeasonKeys[i].seriesDir != sortedSeasonKeys[j].seriesDir {
				return sortedSeasonKeys[i].seriesDir < sortedSeasonKeys[j].seriesDir
			}
			if sortedSeasonKeys[i].seasonNum != sortedSeasonKeys[j].seasonNum {
				return sortedSeasonKeys[i].seasonNum < sortedSeasonKeys[j].seasonNum
			}
			return sortedSeasonKeys[i].seasonDir < sortedSeasonKeys[j].seasonDir
		})
		preparedSeasonMap := make(map[seasonKey]*preparedSeason, len(sortedSeasonKeys))
		for _, sk := range sortedSeasonKeys {
			seasonSnap := allSnapshots[sk.seasonDir]
			seriesSnap := allSnapshots[sk.seriesDir]
			pSeas := prepareSeasonData(sk.seriesDir, sk.seasonDir, sk.seasonNum, seasonSnap, seriesSnap, readNFO, readImages)
			pSeas.addedAt = earliestMtimeTime(seasonMinMtime[sk], sk.seasonDir)
			preparedSeasonMap[sk] = pSeas
		}

		// Stage 6: Batched transactional DB writer!
		ensuredSeries := make(map[string]*model.Item, len(sortedSeriesDirs))
		ensuredSeasons := make(map[seasonKey]*model.Item, len(sortedSeasonKeys))
		personCache := make(map[string]string, 128)

		// Pre-commit all unique Series & Seasons in a single transaction first; fall back to
		// per-item transactions on error so one bad row never aborts the whole batch in PostgreSQL.
		if len(preparedSeriesMap) > 0 && ctx.Err() == nil {
			batchSeries := make(map[string]*model.Item, len(preparedSeriesMap))
			batchSeasons := make(map[seasonKey]*model.Item, len(preparedSeasonMap))
			batchPeople := cloneStringMap(personCache)
			batchErr := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
				for _, sdir := range sortedSeriesDirs {
					ps := preparedSeriesMap[sdir]
					seriesItem, err := s.ensureSeriesTx(tx, &lib, ps, batchPeople, plan)
					if err != nil {
						return err
					}
					if seriesItem != nil {
						batchSeries[sdir] = seriesItem
					}
				}
				for _, sk := range sortedSeasonKeys {
					pSeas := preparedSeasonMap[sk]
					seriesItem := batchSeries[sk.seriesDir]
					if seriesItem == nil {
						continue
					}
					seasonItem, err := s.ensureSeasonTx(tx, &lib, seriesItem, pSeas)
					if err != nil {
						return err
					}
					if seasonItem != nil {
						batchSeasons[sk] = seasonItem
					}
				}
				return nil
			})
			if batchErr == nil {
				for sdir, item := range batchSeries {
					ensuredSeries[sdir] = item
					seenItems[item.ID] = true
				}
				for sk, item := range batchSeasons {
					ensuredSeasons[sk] = item
					seenItems[item.ID] = true
				}
				personCache = batchPeople
			} else {
				slog.Warn("batch series/season pre-commit failed, falling back to per-item transactions", "library", lib.Name, "err", batchErr)
				for _, sdir := range sortedSeriesDirs {
					ps := preparedSeriesMap[sdir]
					itemPeople := cloneStringMap(personCache)
					var seriesItem *model.Item
					err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
						var txErr error
						seriesItem, txErr = s.ensureSeriesTx(tx, &lib, ps, itemPeople, plan)
						return txErr
					})
					if err != nil {
						slog.Warn("failed to ensure series", "dir", sdir, "err", err)
						continue
					}
					if seriesItem != nil {
						ensuredSeries[sdir] = seriesItem
						seenItems[seriesItem.ID] = true
						personCache = itemPeople
					}
				}
				for _, sk := range sortedSeasonKeys {
					pSeas := preparedSeasonMap[sk]
					seriesItem := ensuredSeries[sk.seriesDir]
					if seriesItem == nil {
						continue
					}
					var seasonItem *model.Item
					err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
						var txErr error
						seasonItem, txErr = s.ensureSeasonTx(tx, &lib, seriesItem, pSeas)
						return txErr
					})
					if err != nil {
						slog.Warn("failed to ensure season", "dir", sk.seasonDir, "season", sk.seasonNum, "err", err)
						continue
					}
					if seasonItem != nil {
						ensuredSeasons[sk] = seasonItem
						seenItems[seasonItem.ID] = true
					}
				}
			}
		}

		writePreparedOne := func(tx *gorm.DB, p *preparedIngest, pCache map[string]string) (string, bool, error) {
			if p.isTV {
				seriesItem := ensuredSeries[p.seriesDir]
				seasonItem := ensuredSeasons[seasonKey{seriesDir: p.seriesDir, seasonDir: p.seasonDir, seasonNum: p.seasonNum}]
				if seriesItem == nil || seasonItem == nil {
					return "", false, nil
				}
				return s.writeEpisodeTx(tx, &lib, seriesItem, seasonItem, p, runID)
			}
			return s.writeMovieTx(tx, &lib, p, runID, pCache, plan)
		}

		const batchSize = 64
		written := 0
		for start := 0; start < len(prepared); start += batchSize {
			if ctx.Err() != nil {
				scanErr = ctx.Err()
				break
			}
			end := start + batchSize
			if end > len(prepared) {
				end = len(prepared)
			}
			chunk := prepared[start:end]

			// Commit the chunk in one transaction for throughput. In PostgreSQL, any single SQL
			// error aborts the entire transaction (SQLSTATE 25P02), so return the error immediately
			// to roll back cleanly and retry each item in its own transaction instead of losing
			// the other 63 items in the batch.
			batchAdded := 0
			batchUpdated := 0
			batchSeen := make([]string, 0, len(chunk))
			batchAddedIDs := make([]string, 0, len(chunk))
			batchPeople := cloneStringMap(personCache)
			batchErr := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
				for _, p := range chunk {
					if p == nil {
						continue
					}
					itemID, added, err := writePreparedOne(tx, p, batchPeople)
					if err != nil {
						return err
					}
					if itemID == "" {
						continue
					}
					if added {
						batchAdded++
						batchAddedIDs = append(batchAddedIDs, itemID)
					} else {
						batchUpdated++
					}
					batchSeen = append(batchSeen, itemID)
				}
				return nil
			})
			if batchErr == nil {
				stats.ItemsAdded += batchAdded
				stats.ItemsUpdated += batchUpdated
				written += batchAdded + batchUpdated
				addedItemIDs = append(addedItemIDs, batchAddedIDs...)
				for _, id := range batchSeen {
					seenItems[id] = true
					changedItemIDs = append(changedItemIDs, id)
				}
				personCache = batchPeople
			} else {
				slog.Warn("batch ingest transaction rolled back, retrying items individually", "library", lib.Name, "batch_size", len(chunk), "err", batchErr)
				for _, p := range chunk {
					if p == nil {
						continue
					}
					if ctx.Err() != nil {
						scanErr = ctx.Err()
						break
					}
					itemPeople := cloneStringMap(personCache)
					var itemID string
					var added bool
					err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
						var txErr error
						itemID, added, txErr = writePreparedOne(tx, p, itemPeople)
						return txErr
					})
					if err != nil {
						slog.Warn("failed to ingest media file", "path", p.cand.path, "err", err)
						continue
					}
					if itemID == "" {
						continue
					}
					changedItemIDs = append(changedItemIDs, itemID)
					if added {
						stats.ItemsAdded++
						addedItemIDs = append(addedItemIDs, itemID)
					} else {
						stats.ItemsUpdated++
					}
					seenItems[itemID] = true
					personCache = itemPeople
					written++
				}
			}
			if report != nil {
				overall := stats.ItemsSkipped + stats.ItemsMoved + written
				if overall > len(candidates) {
					overall = len(candidates)
				}
				report(overall, len(candidates), fmt.Sprintf("批量入库 %s (%d/%d)", lib.Name, overall, len(candidates)))
			}
		}
	}

	// Stage 7: Soft-delete items whose files truly disappeared (batched in transaction).
	if scanErr == nil {
		removed, snaps := s.cleanupMissing(&lib, existingScanFiles, seenPaths, seenItems)
		stats.ItemsRemoved = removed
		removedSnaps = snaps
		if plan != nil {
			stats.ItemsRemoved += s.cleanupStaleFolders(&lib, plan, seenItems)
		}
	}

	// Stage 8: Auto-group cross-folder TV series & auto-merge multi-version movies/episodes.
	mergedTotal := 0
	if scanErr == nil && (lib.AutoMergeVersions || lib.AutoGroupSeries) && (stats.ItemsAdded > 0 || stats.ItemsUpdated > 0 || stats.ItemsMoved > 0 || stats.ItemsRemoved > 0 || folderChanged || lib.LastScannedAt == nil) {
		if cStats, cErr := s.consolidateLibrary(lib.ID); cErr != nil {
			slog.Warn("library consolidation warning", "library", lib.Name, "err", cErr)
		} else if cStats != nil {
			stats.SeriesMerged = cStats.SeriesMerged
			stats.SeasonsMerged = cStats.SeasonsMerged
			stats.MoviesMerged = cStats.MoviesMerged
			stats.EpisodesMerged = cStats.EpisodesMerged
			mergedTotal = cStats.TotalMerged()
		}
	}

	var totalCount int64
	countErr := s.db.Read().Model(&model.Item{}).
		Where("library_id = ? AND soft_deleted_at IS NULL AND type IN ?", lib.ID, []string{"Movie", "Series"}).
		Count(&totalCount).Error
	if countErr != nil && scanErr == nil {
		scanErr = countErr
	}
	countChanged := countErr == nil && totalCount != int64(lib.ItemCount)

	now := time.Now().UTC()
	stats.FinishedAt = now
	stats.DurationMs = now.Sub(stats.StartedAt).Milliseconds()
	updates := map[string]any{
		"status": "idle",
	}
	if countErr == nil {
		updates["item_count"] = totalCount
	}
	if scanErr == nil {
		updates["last_scanned_at"] = now
	} else {
		stats.Error = scanErr.Error()
		updates["status"] = "error"
		updates["last_error"] = scanErr.Error()
	}
	if err := s.db.Gorm.Model(&lib).Updates(updates).Error; err != nil && scanErr == nil {
		scanErr = err
	}
	// Only bump library revision after progress invalidation has been persisted.
	if stats.ItemsAdded > 0 || stats.ItemsUpdated > 0 || stats.ItemsMoved > 0 || stats.ItemsRemoved > 0 || mergedTotal > 0 || countChanged || folderChanged {
		invErr := error(nil)
		invoked := false
		if len(changedItemIDs) > 0 {
			invoked = true
			invErr = progress.InvalidateForItemIDs(s.db, changedItemIDs...)
		}
		if invErr == nil && len(removedSnaps) > 0 {
			invoked = true
			removedItems := make([]model.Item, 0, len(removedSnaps))
			for _, r := range removedSnaps {
				removedItems = append(removedItems, r.Item)
			}
			invErr = progress.InvalidateForItems(s.db, removedItems)
		}
		if invErr != nil {
			slog.Warn("scan progress invalidation failed", "library", lib.Name, "err", invErr)
			if scanErr == nil {
				scanErr = invErr
			}
		} else if !invoked {
			// No item-level invalidation ran (pure folder/count change): the
			// invalidation path above didn't run, so it never published a new
			// library revision either. Bump it here instead.
			s.db.BumpLibraryRevision()
		}
		// When invoked is true and invErr == nil, InvalidateForItemIDs/
		// InvalidateForItems already published the new library revision in the
		// same transaction as the dirty-marking (see progress.InvalidateSeries),
		// closing the window between invalidation and the revision bump.
	}

	if report != nil {
		msg := fmt.Sprintf("【%s】扫描完成（耗时 %s）：新增 %d，移动 %d，更新 %d，跳过 %d，移除 %d",
			lib.Name, FormatDuration(time.Duration(stats.DurationMs)*time.Millisecond),
			stats.ItemsAdded, stats.ItemsMoved, stats.ItemsUpdated, stats.ItemsSkipped, stats.ItemsRemoved)
		if mergedTotal > 0 {
			msg += fmt.Sprintf("，自动合并 %d", mergedTotal)
		}
		report(len(candidates), len(candidates), msg)
	}

	if scanErr == nil {
		var addedToEmit []string
		if !isInitialScan {
			addedToEmit = addedItemIDs
		}
		s.emitLibraryChange(lib.ID, addedToEmit, removedSnaps)
	}

	slog.Info("library scan finished",
		"library", lib.Name,
		"workers", workers,
		"files", stats.FilesFound,
		"added", stats.ItemsAdded,
		"moved", stats.ItemsMoved,
		"updated", stats.ItemsUpdated,
		"skipped", stats.ItemsSkipped,
		"removed", stats.ItemsRemoved,
		"ms", stats.DurationMs,
	)
	return stats, scanErr
}

func snapshotSingleDir(dir string) *dirSnapshot {
	snap := &dirSnapshot{
		dir:           dir,
		imagesByLower: make(map[string]fileMeta),
		nfosByLower:   make(map[string]string),
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return snap
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			if strings.EqualFold(name, ".actors") {
				if aEntries, aErr := os.ReadDir(filepath.Join(dir, ".actors")); aErr == nil {
					snap.actorsByLower = make(map[string]string, len(aEntries))
					for _, ae := range aEntries {
						if !ae.IsDir() && IsImageFile(ae.Name()) {
							snap.actorsByLower[strings.ToLower(ae.Name())] = filepath.Join(dir, ".actors", ae.Name())
						}
					}
				}
			}
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		fullPath := filepath.Join(dir, name)
		if ext == ".nfo" {
			snap.nfosByLower[strings.ToLower(name)] = fullPath
		} else if imageExts[ext] {
			if fi, err := e.Info(); err == nil {
				snap.imagesByLower[strings.ToLower(name)] = fileMeta{
					name: name, path: fullPath, size: fi.Size(), mtime: fi.ModTime().Unix(),
				}
			}
		}
	}
	return snap
}

func (s *Service) prepareCandidate(ctx context.Context, lib *model.Library, cand scanCandidate, snap *dirSnapshot) *preparedIngest {
	dir := cand.dir
	fileName := cand.name
	stem := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	parentName := filepath.Base(dir)

	depHash := ""
	if snap != nil {
		depHash = snap.depHash
	}

	isTV := false
	switch lib.Kind {
	case "tvshows":
		isTV = true
	case "mixed":
		ep := ParseEpisodeName(fileName, parentName)
		if ep.Found || ParseSeasonDir(parentName) >= 0 {
			isTV = true
		}
	}

	p := &preparedIngest{
		cand:        cand,
		depHash:     depHash,
		isTV:        isTV,
		stem:        stem,
		snap:        snap,
		providerIDs: map[string]string{},
	}

	metaOpts := lib.EffectiveMetadataOptions()
	readNFO := metaOpts.HasMetadataFetcher(model.FetcherLocalNFO)
	readImages := metaOpts.HasImageFetcher(model.FetcherLocalImages)

	if isTV {
		seasonNum := ParseSeasonDir(parentName)
		var seriesDir, seasonDir string
		if seasonNum >= 0 {
			seasonDir = dir
			seriesDir = filepath.Dir(dir)
		} else {
			seriesDir = dir
			seasonDir = dir
		}
		if !isSubPath(cand.root, seriesDir) || filepath.Clean(seriesDir) == filepath.Clean(cand.root) {
			seriesDir = dir
			seasonDir = dir
		}
		p.seriesDir = seriesDir
		p.seasonDir = seasonDir

		parsed := ParseEpisodeName(fileName, parentName)
		var epNFO *NFO
		var hasEpNFO bool
		if readNFO {
			epNFO, hasEpNFO = snap.readNFO(stem + ".nfo")
		}
		if hasEpNFO {
			if epNFO.Season > 0 || (epNFO.Season == 0 && seasonNum == 0) {
				parsed.Season = epNFO.Season
			}
			if epNFO.Episode > 0 {
				parsed.Episode = epNFO.Episode
			}
		}
		if !parsed.Found && seasonNum >= 0 {
			parsed.Season = seasonNum
		}
		if parsed.Season < 0 {
			parsed.Season = 1
		}
		p.seasonNum = parsed.Season
		p.episodeNum = parsed.Episode
		p.nfo = epNFO
		p.hasNFO = hasEpNFO

		epTitle := parsed.Title
		if hasEpNFO && strings.TrimSpace(epNFO.Title) != "" {
			epTitle = strings.TrimSpace(epNFO.Title)
		}
		if epTitle == "" {
			if parsed.Episode > 0 {
				epTitle = fmt.Sprintf("第 %d 集", parsed.Episode)
			} else {
				epTitle = stem
			}
		}
		p.title = TruncateRunes(epTitle, 512)
		p.sortTitle = TruncateRunes(fmt.Sprintf("%03d-%04d-%s", parsed.Season, parsed.Episode, BuildSortName(p.title)), 512)
		p.pinyin = PinyinInitials(p.title)
		if hasEpNFO {
			p.overview = SanitizeUTF8(epNFO.EffectivePlot())
			p.premiereDate = TruncateRunes(epNFO.EffectivePremiereDate(), 32)
			p.rating = epNFO.EffectiveRating()
			if secs := epNFO.EffectiveDurationSeconds(); secs > 0 {
				p.runtimeTicks = int64(secs * 1e7)
			}
			p.providerIDs = epNFO.ProviderIDs()
		}
		if readImages {
			p.images = snap.discoverEpisodeThumb(stem)
		}
		p.subtitles = snap.findSidecarSubtitles(stem)
		epTMDB := ""
		if p.providerIDs != nil {
			epTMDB = p.providerIDs["Tmdb"]
		}
		p.mediaSource = s.prepareMediaSource(ctx, cand.path, "", "Episode", epTMDB, epNFO)
		if p.runtimeTicks == 0 && p.mediaSource.durationSecs > 0 {
			p.runtimeTicks = int64(p.mediaSource.durationSecs * 1e7)
		}
		return p
	}

	// Movie branch
	parsed := ParseMovieName(fileName, parentName)
	var nfo *NFO
	var hasNFO bool
	if readNFO {
		nfo, hasNFO = snap.readNFO(stem+".nfo", "movie.nfo")
	}
	p.nfo = nfo
	p.hasNFO = hasNFO
	p.title = parsed.Title
	p.year = parsed.Year
	if hasNFO {
		if t := strings.TrimSpace(nfo.Title); t != "" {
			p.title = t
		}
		p.origTitle = strings.TrimSpace(nfo.OriginalTitle)
		p.sortTitle = strings.TrimSpace(nfo.SortTitle)
		p.overview = SanitizeUTF8(nfo.EffectivePlot())
		p.tagline = strings.TrimSpace(nfo.Tagline)
		if y := nfo.EffectiveYear(); y > 0 {
			p.year = y
		}
		p.premiereDate = TruncateRunes(nfo.EffectivePremiereDate(), 32)
		p.rating = nfo.EffectiveRating()
		p.officialRat = TruncateRunes(strings.TrimSpace(nfo.MPAA), 32)
		if secs := nfo.EffectiveDurationSeconds(); secs > 0 {
			p.runtimeTicks = int64(secs * 1e7)
		}
		p.providerIDs = nfo.ProviderIDs()
		p.studios = nfo.Studios
		p.genres = nfo.Genres
		p.tags = nfo.Tags
		p.collectionName = TruncateRunes(nfo.EffectiveCollectionName(), 512)
	}
	p.title = TruncateRunes(p.title, 512)
	p.origTitle = TruncateRunes(p.origTitle, 512)
	p.tagline = TruncateRunes(p.tagline, 512)
	if p.sortTitle == "" {
		p.sortTitle = s.buildSortNameForConfig(p.title)
	}
	p.sortTitle = TruncateRunes(p.sortTitle, 512)
	p.pinyin = PinyinInitials(p.title + " " + p.origTitle)
	if readImages {
		p.images = snap.discoverImages(stem)
	}
	p.subtitles = snap.findSidecarSubtitles(stem)
	itemType := "Movie"
	if p.isTV {
		itemType = "Episode"
	}
	tmdbID := ""
	if p.providerIDs != nil {
		tmdbID = p.providerIDs["Tmdb"]
	}
	p.mediaSource = s.prepareMediaSource(ctx, cand.path, parsed.VersionLabel, itemType, tmdbID, nfo)
	if p.runtimeTicks == 0 && p.mediaSource.durationSecs > 0 {
		p.runtimeTicks = int64(p.mediaSource.durationSecs * 1e7)
	}
	return p
}

func (s *Service) prepareMediaSource(ctx context.Context, filePath, versionLabel, itemType, tmdbID string, nfo *NFO) preparedMediaSource {
	ms := preparedMediaSource{
		sourceType:   "local",
		versionLabel: versionLabel,
	}
	if IsSTRMFile(filePath) {
		ms.sourceType = "strm"
		ms.strmURL = ReadSTRMTarget(filePath)
	}
	ms.container = ContainerFromPath(filePath, ms.strmURL)

	// 1. Prefer instant restoration from existing -mediainfo.json (zero network / zero ffprobe).
	s.mu.Lock()
	restoreFn := s.mediaInfoRestore
	s.mu.Unlock()
	if restoreFn != nil {
		if res, ok := restoreFn(filePath, itemType, tmdbID); ok && res != nil && len(res.Streams) > 0 {
			now := time.Now().UTC()
			if res.Container != "" {
				ms.container = res.Container
			}
			ms.videoCodec = res.VideoCodec
			ms.hdrType = res.HDRType
			ms.width = res.Width
			ms.height = res.Height
			ms.durationSecs = res.DurationSecs
			ms.bitrate = res.Bitrate
			ms.probeJSON = mustJSON(res.Streams)
			ms.probedAt = &now
			return ms
		}
	}

	// 2. Fast pure-Go container header probe only during scan (never spawns slow external ffprobe).
	if ms.sourceType == "local" && s.prober != nil {
		if res, err := s.prober.ProbeLocalNativeOnly(ctx, filePath); err == nil && res != nil {
			now := time.Now().UTC()
			ms.container = res.Container
			ms.videoCodec = res.VideoCodec
			ms.hdrType = res.HDRType
			ms.width = res.Width
			ms.height = res.Height
			ms.durationSecs = res.DurationSecs
			ms.bitrate = res.Bitrate
			ms.probeJSON = mustJSON(res.Streams)
			ms.probedAt = &now
		}
	}

	if ms.probeJSON == "" && nfo != nil {
		sd := nfo.FileInfo.StreamDetails
		var probeStreams []map[string]any
		idx := 0
		for i, v := range sd.Video {
			if ms.videoCodec == "" {
				ms.videoCodec = v.Codec
				ms.width = v.Width
				ms.height = v.Height
			}
			if v.Duration > 0 && ms.durationSecs == 0 {
				ms.durationSecs = v.Duration
			}
			probeStreams = append(probeStreams, map[string]any{
				"Type": "Video", "Index": idx, "Codec": v.Codec,
				"Width": v.Width, "Height": v.Height, "AspectRatio": v.Aspect,
				"IsDefault": i == 0, "IsForced": false, "IsExternal": false,
				"IsInterlaced": false, "IsHearingImpaired": false,
				"IsTextSubtitleStream": false, "SupportsExternalStream": false,
			})
			idx++
		}
		for i, a := range sd.Audio {
			probeStreams = append(probeStreams, map[string]any{
				"Type": "Audio", "Index": idx, "Codec": a.Codec,
				"Language": a.Language, "Channels": a.Channels,
				"IsDefault": i == 0, "IsForced": false, "IsExternal": false,
				"IsInterlaced": false, "IsHearingImpaired": false,
				"IsTextSubtitleStream": false, "SupportsExternalStream": false,
			})
			idx++
		}
		for _, sub := range sd.Subtitle {
			probeStreams = append(probeStreams, map[string]any{
				"Type": "Subtitle", "Index": idx, "Codec": sub.Codec,
				"Language":  sub.Language,
				"IsDefault": false, "IsForced": false, "IsExternal": false,
				"IsInterlaced": false, "IsHearingImpaired": false,
				"IsTextSubtitleStream": true, "SupportsExternalStream": false,
			})
			idx++
		}
		if ms.durationSecs == 0 {
			ms.durationSecs = nfo.EffectiveDurationSeconds()
		}
		if len(probeStreams) > 0 {
			ms.probeJSON = mustJSON(probeStreams)
		}
	}
	return ms
}

func prepareSeriesData(seriesDir string, snap *dirSnapshot, readNFO, readImages bool) *preparedSeries {
	dirName := filepath.Base(seriesDir)
	title, year := extractTitleAndYear(dirName)
	if title == "" {
		title = dirName
	}
	var nfo *NFO
	var hasNFO bool
	if readNFO {
		nfo, hasNFO = snap.readNFO("tvshow.nfo")
	}
	ps := &preparedSeries{
		dir:         seriesDir,
		title:       title,
		year:        year,
		providerIDs: map[string]string{},
		nfo:         nfo,
		hasNFO:      hasNFO,
		snap:        snap,
	}
	if hasNFO {
		if t := strings.TrimSpace(nfo.Title); t != "" {
			ps.title = t
		}
		ps.origTitle = strings.TrimSpace(nfo.OriginalTitle)
		ps.sortTitle = strings.TrimSpace(nfo.SortTitle)
		ps.overview = SanitizeUTF8(nfo.EffectivePlot())
		ps.tagline = strings.TrimSpace(nfo.Tagline)
		if y := nfo.EffectiveYear(); y > 0 {
			ps.year = y
		}
		ps.premiereDate = TruncateRunes(nfo.EffectivePremiereDate(), 32)
		ps.rating = nfo.EffectiveRating()
		ps.officialRat = TruncateRunes(strings.TrimSpace(nfo.MPAA), 32)
		ps.providerIDs = nfo.ProviderIDs()
		ps.studios = nfo.Studios
		ps.genres = nfo.Genres
		ps.tags = nfo.Tags
	}
	ps.title = TruncateRunes(ps.title, 512)
	ps.origTitle = TruncateRunes(ps.origTitle, 512)
	ps.tagline = TruncateRunes(ps.tagline, 512)
	if ps.sortTitle == "" {
		ps.sortTitle = BuildSortName(ps.title)
	}
	ps.sortTitle = TruncateRunes(ps.sortTitle, 512)
	ps.pinyin = PinyinInitials(ps.title + " " + ps.origTitle)
	if readImages {
		ps.images = snap.discoverImages("")
	}
	return ps
}

func prepareSeasonData(seriesDir, seasonDir string, seasonNum int, seasonSnap, seriesSnap *dirSnapshot, readNFO, readImages bool) *preparedSeason {
	name := fmt.Sprintf("第 %d 季", seasonNum)
	if seasonNum == 0 {
		name = "特别篇"
	}
	overview := ""
	if readNFO {
		if nfo, ok := seasonSnap.readNFO("season.nfo"); ok {
			if t := strings.TrimSpace(nfo.Title); t != "" {
				name = t
			}
			overview = SanitizeUTF8(nfo.EffectivePlot())
		}
	}
	var poster *fileMeta
	if readImages {
		poster = discoverSeasonPosterFromSnapshots(seasonSnap, seriesSnap, seasonNum)
	}
	return &preparedSeason{
		seriesDir: seriesDir,
		seasonDir: seasonDir,
		seasonNum: seasonNum,
		name:      TruncateRunes(name, 512),
		overview:  overview,
		poster:    poster,
	}
}

// --- Transactional DB Writers ---

func cloneStringMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (s *Service) relocateMovedItemTx(tx *gorm.DB, lib *model.Library, oldSF *model.ScanFile, cand scanCandidate, snap *dirSnapshot, depHash, runID string) (bool, error) {
	var item model.Item
	if err := tx.Where("id = ?", oldSF.ItemID).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	var srcCount int64
	if err := tx.Model(&model.MediaSource{}).Where("item_id = ?", item.ID).Count(&srcCount).Error; err != nil {
		return false, err
	}
	prefix := "movie"
	if item.Type == "Episode" {
		prefix = "episode"
	}
	updates := map[string]any{"soft_deleted_at": nil}
	if srcCount <= 1 || item.ScanKey == fmt.Sprintf("%s:%s:%s", prefix, lib.ID, filepath.Clean(oldSF.Path)) {
		updates["scan_key"] = fmt.Sprintf("%s:%s:%s", prefix, lib.ID, filepath.Clean(cand.path))
		updates["dir_path"] = cand.dir
	}
	if err := tx.Model(&item).Updates(updates).Error; err != nil {
		return false, err
	}

	var src model.MediaSource
	if err := tx.Where("item_id = ? AND path = ?", item.ID, oldSF.Path).First(&src).Error; err == nil {
		src.Path = cand.path
		src.FileMtime = cand.mtime
		if IsSTRMFile(cand.path) {
			src.StrmURL = ReadSTRMTarget(cand.path)
		}
		if err := tx.Save(&src).Error; err != nil {
			return false, err
		}
		stem := strings.TrimSuffix(cand.name, filepath.Ext(cand.name))
		if err := s.syncSidecarSubtitlesTx(tx, item.ID, src.ID, stem, snap.findSidecarSubtitles(stem)); err != nil {
			return false, err
		}
		if item.Type == "Movie" && lib.EffectiveMetadataOptions().HasImageFetcher(model.FetcherLocalImages) {
			if err := s.syncImagesTx(tx, item.ID, snap.discoverImages(stem)); err != nil {
				return false, err
			}
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return false, err
	}

	if err := tx.Where("library_id = ? AND path = ?", lib.ID, oldSF.Path).Delete(&model.ScanFile{}).Error; err != nil {
		return false, err
	}
	if err := s.upsertScanFileTx(tx, lib.ID, cand, depHash, item.ID, runID); err != nil {
		return false, err
	}
	slog.Info("detected moved media file, preserved item id", "item_id", item.ID, "from", oldSF.Path, "to", cand.path)
	return true, nil
}

func (s *Service) ensureSeriesTx(tx *gorm.DB, lib *model.Library, ps *preparedSeries, personCache map[string]string, plan *folderPlan) (*model.Item, error) {
	scanKey := fmt.Sprintf("series:%s:%s", lib.ID, filepath.Clean(ps.dir))
	id := StableID("item", scanKey)
	now := time.Now().UTC()
	addedAt := ps.addedAt
	if addedAt.IsZero() {
		addedAt = earliestMtimeTime(0, ps.dir)
	}
	if addedAt.IsZero() {
		addedAt = now
	}

	var existing model.Item
	err := tx.Where("scan_key = ?", scanKey).First(&existing).Error
	series := model.Item{
		ID:              id,
		LibraryID:       lib.ID,
		ParentID:        plan.parentItemID(lib, ps.dir),
		Type:            "Series",
		IsFolder:        true,
		Name:            ps.title,
		OriginalName:    ps.origTitle,
		SortName:        s.seriesSortName(ps),
		PinyinInitials:  ps.pinyin,
		Overview:        ps.overview,
		Tagline:         ps.tagline,
		Year:            ps.year,
		PremiereDate:    ps.premiereDate,
		CommunityRating: ps.rating,
		OfficialRating:  ps.officialRat,
		ProviderIDsJSON: mustJSON(ps.providerIDs),
		StudiosJSON:     mustJSON(ps.studios),
		DirPath:         ps.dir,
		ScanKey:         scanKey,
		RandomKey:       StableID("rnd", scanKey)[:12],
		AddedAt:         addedAt,
		SoftDeletedAt:   nil,
	}
	if err == nil {
		series.ID = existing.ID
		if existing.SoftDeletedAt == nil && !existing.AddedAt.IsZero() {
			series.AddedAt = existing.AddedAt
		}
		series.CreatedAt = existing.CreatedAt
		series.RandomKey = existing.RandomKey
		s.applyLockedFieldsTx(tx, &series, &existing)
	} else {
		series.CreatedAt = now
	}

	if err := tx.Save(&series).Error; err != nil {
		return nil, err
	}
	s.syncFTSTx(tx, &series)
	if err := s.syncImagesTx(tx, series.ID, ps.images); err != nil {
		return nil, err
	}
	locks := s.loadLockedFieldsTx(tx, series.ID)
	if !locks["genres"] {
		if err := s.syncGenresAndTagsTx(tx, series.ID, ps.genres, ps.tags); err != nil {
			return nil, err
		}
	}
	if ps.hasNFO {
		if err := s.syncPeopleTx(tx, series.ID, ps.dir, ps.snap, ps.nfo, personCache); err != nil {
			return nil, err
		}
	}
	return &series, nil
}

func (s *Service) ensureSeasonTx(tx *gorm.DB, lib *model.Library, series *model.Item, pSeas *preparedSeason) (*model.Item, error) {
	scanKey := fmt.Sprintf("season:%s:%s:%d", lib.ID, series.ID, pSeas.seasonNum)
	id := StableID("item", scanKey)
	now := time.Now().UTC()
	addedAt := pSeas.addedAt
	if addedAt.IsZero() {
		addedAt = earliestMtimeTime(0, pSeas.seasonDir)
	}
	if addedAt.IsZero() && series != nil && !series.AddedAt.IsZero() {
		addedAt = series.AddedAt
	}
	if addedAt.IsZero() {
		addedAt = now
	}

	var existing model.Item
	err := tx.Where("scan_key = ?", scanKey).First(&existing).Error
	season := model.Item{
		ID:            id,
		LibraryID:     lib.ID,
		ParentID:      series.ID,
		SeriesID:      series.ID,
		Type:          "Season",
		IsFolder:      true,
		Name:          pSeas.name,
		SortName:      fmt.Sprintf("%03d", pSeas.seasonNum),
		Overview:      pSeas.overview,
		Year:          series.Year,
		SeasonNum:     pSeas.seasonNum,
		DirPath:       pSeas.seasonDir,
		ScanKey:       scanKey,
		RandomKey:     StableID("rnd", scanKey)[:12],
		AddedAt:       addedAt,
		SoftDeletedAt: nil,
	}
	if err == nil {
		season.ID = existing.ID
		if existing.SoftDeletedAt == nil && !existing.AddedAt.IsZero() {
			season.AddedAt = existing.AddedAt
		}
		season.CreatedAt = existing.CreatedAt
		season.RandomKey = existing.RandomKey
	} else {
		season.CreatedAt = now
	}
	if err := tx.Save(&season).Error; err != nil {
		return nil, err
	}
	if pSeas.poster != nil {
		if err := s.syncImagesTx(tx, season.ID, map[string]fileMeta{"Primary": *pSeas.poster}); err != nil {
			return nil, err
		}
	}
	return &season, nil
}

// rescanAddedAt returns the AddedAt value for an existing item. A normal
// rescan keeps the original AddedAt so re-scanning never rewrites dates. If
// the underlying video file actually changed (size or mtime differs from the
// stored media source), AddedAt is refreshed to the file's current mtime,
// matching the value used when a new item is first indexed.
func rescanAddedAt(tx *gorm.DB, itemID string, cand scanCandidate, current time.Time) time.Time {
	var src model.MediaSource
	if err := tx.Where("item_id = ? AND path = ?", itemID, TruncateRunes(cand.path, 1024)).First(&src).Error; err != nil {
		return current
	}
	if src.FileMtime > 0 && (src.FileMtime != cand.mtime || src.FileSize != cand.size) {
		return time.Unix(cand.mtime, 0).UTC()
	}
	return current
}

func (s *Service) writeMovieTx(tx *gorm.DB, lib *model.Library, p *preparedIngest, runID string, personCache map[string]string, plan *folderPlan) (string, bool, error) {
	scanKey := fmt.Sprintf("movie:%s:%s", lib.ID, filepath.Clean(p.cand.path))
	itemID := StableID("item", scanKey)
	now := time.Now().UTC()

	var existing model.Item
	err := tx.Where("scan_key = ?", scanKey).First(&existing).Error
	found := err == nil
	added := !found || existing.SoftDeletedAt != nil

	item := model.Item{
		ID:              itemID,
		LibraryID:       lib.ID,
		ParentID:        plan.itemParentID(lib, p.cand.dir),
		Type:            "Movie",
		Name:            p.title,
		OriginalName:    p.origTitle,
		SortName:        p.sortTitle,
		PinyinInitials:  p.pinyin,
		Overview:        p.overview,
		Tagline:         p.tagline,
		Year:            p.year,
		PremiereDate:    p.premiereDate,
		CommunityRating: p.rating,
		OfficialRating:  p.officialRat,
		RuntimeTicks:    p.runtimeTicks,
		ProviderIDsJSON: mustJSON(p.providerIDs),
		StudiosJSON:     mustJSON(p.studios),
		CollectionName:  p.collectionName,
		DirPath:         p.cand.dir,
		ScanKey:         scanKey,
		RandomKey:       StableID("rnd", scanKey)[:12],
		AddedAt:         time.Unix(p.cand.mtime, 0).UTC(),
		SoftDeletedAt:   nil,
	}
	if found {
		item.ID = existing.ID
		if existing.SoftDeletedAt == nil {
			item.AddedAt = rescanAddedAt(tx, existing.ID, p.cand, existing.AddedAt)
		}
		item.CreatedAt = existing.CreatedAt
		item.RandomKey = existing.RandomKey
		if item.CollectionName == "" {
			item.CollectionName = existing.CollectionName
			item.CollectionTmdbID = existing.CollectionTmdbID
		} else if item.CollectionName == existing.CollectionName {
			item.CollectionTmdbID = existing.CollectionTmdbID
		}
		s.applyLockedFieldsTx(tx, &item, &existing)
	} else {
		item.CreatedAt = now
	}

	if err := tx.Save(&item).Error; err != nil {
		return "", false, err
	}

	s.syncFTSTx(tx, &item)
	sourceID, err := s.saveMediaSourceTx(tx, &item, p.cand, p.mediaSource)
	if err != nil {
		return "", false, err
	}
	if err := s.syncSidecarSubtitlesTx(tx, item.ID, sourceID, p.stem, p.subtitles); err != nil {
		return "", false, err
	}
	if err := s.syncImagesTx(tx, item.ID, p.images); err != nil {
		return "", false, err
	}
	locks := s.loadLockedFieldsTx(tx, item.ID)
	if !locks["genres"] {
		if err := s.syncGenresAndTagsTx(tx, item.ID, p.genres, p.tags); err != nil {
			return "", false, err
		}
	}
	if p.hasNFO {
		if err := s.syncPeopleTx(tx, item.ID, p.cand.dir, p.snap, p.nfo, personCache); err != nil {
			return "", false, err
		}
	}
	if err := s.upsertScanFileTx(tx, lib.ID, p.cand, p.depHash, item.ID, runID); err != nil {
		return "", false, err
	}
	return item.ID, added, nil
}

func (s *Service) writeEpisodeTx(tx *gorm.DB, lib *model.Library, seriesItem, seasonItem *model.Item, p *preparedIngest, runID string) (string, bool, error) {
	scanKey := fmt.Sprintf("episode:%s:%s", lib.ID, filepath.Clean(p.cand.path))
	itemID := StableID("item", scanKey)
	now := time.Now().UTC()

	var existing model.Item
	err := tx.Where("scan_key = ?", scanKey).First(&existing).Error
	found := err == nil
	added := !found || existing.SoftDeletedAt != nil

	epItem := model.Item{
		ID:              itemID,
		LibraryID:       lib.ID,
		ParentID:        seasonItem.ID,
		SeriesID:        seriesItem.ID,
		SeasonID:        seasonItem.ID,
		Type:            "Episode",
		Name:            p.title,
		SortName:        p.sortTitle,
		PinyinInitials:  p.pinyin,
		Overview:        p.overview,
		Year:            seriesItem.Year,
		PremiereDate:    p.premiereDate,
		SeasonNum:       p.seasonNum,
		EpisodeNum:      p.episodeNum,
		CommunityRating: p.rating,
		RuntimeTicks:    p.runtimeTicks,
		ProviderIDsJSON: mustJSON(p.providerIDs),
		DirPath:         p.cand.dir,
		ScanKey:         scanKey,
		RandomKey:       StableID("rnd", scanKey)[:12],
		AddedAt:         time.Unix(p.cand.mtime, 0).UTC(),
		SoftDeletedAt:   nil,
	}
	if found {
		epItem.ID = existing.ID
		if existing.SoftDeletedAt == nil {
			epItem.AddedAt = rescanAddedAt(tx, existing.ID, p.cand, existing.AddedAt)
		}
		epItem.CreatedAt = existing.CreatedAt
		epItem.RandomKey = existing.RandomKey
	} else {
		epItem.CreatedAt = now
	}

	if err := tx.Save(&epItem).Error; err != nil {
		return "", false, err
	}

	s.syncFTSTx(tx, &epItem)
	sourceID, err := s.saveMediaSourceTx(tx, &epItem, p.cand, p.mediaSource)
	if err != nil {
		return "", false, err
	}
	if err := s.syncSidecarSubtitlesTx(tx, epItem.ID, sourceID, p.stem, p.subtitles); err != nil {
		return "", false, err
	}
	if err := s.syncImagesTx(tx, epItem.ID, p.images); err != nil {
		return "", false, err
	}
	if err := s.upsertScanFileTx(tx, lib.ID, p.cand, p.depHash, epItem.ID, runID); err != nil {
		return "", false, err
	}
	return epItem.ID, added, nil
}

func (s *Service) saveMediaSourceTx(tx *gorm.DB, item *model.Item, cand scanCandidate, ms preparedMediaSource) (string, error) {
	sourceID := StableID("src", cand.path)
	src := model.MediaSource{
		ID:           sourceID,
		ItemID:       item.ID,
		SourceType:   ms.sourceType,
		Path:         TruncateRunes(cand.path, 1024),
		StrmURL:      SanitizeUTF8(ms.strmURL),
		FileSize:     cand.size,
		FileMtime:    cand.mtime,
		Fingerprint:  Fingerprint(cand.path, cand.size),
		VersionLabel: TruncateRunes(ms.versionLabel, 128),
		Container:    TruncateRunes(ms.container, 32),
		VideoCodec:   TruncateRunes(ms.videoCodec, 32),
		Width:        ms.width,
		Height:       ms.height,
		HDRType:      TruncateRunes(ms.hdrType, 32),
		DurationSecs: ms.durationSecs,
		Bitrate:      ms.bitrate,
		ProbeJSON:    SanitizeUTF8(ms.probeJSON),
		ProbedAt:     ms.probedAt,
	}
	if err := tx.Save(&src).Error; err != nil {
		return "", err
	}
	return sourceID, nil
}

func (s *Service) syncSidecarSubtitlesTx(tx *gorm.DB, itemID, sourceID, mediaStem string, subs []fileMeta) error {
	if err := tx.Where("media_source_id = ? AND is_external = ?", sourceID, true).Delete(&model.MediaSubtitle{}).Error; err != nil {
		return err
	}
	if len(subs) == 0 {
		return nil
	}
	idx := 100
	batch := make([]model.MediaSubtitle, 0, len(subs))
	for _, sub := range subs {
		codec, ok := SubtitleCodec(sub.name)
		if !ok {
			continue
		}
		lang, title, isDef, isForced := ParseSubtitleMeta(mediaStem, sub.name)
		batch = append(batch, model.MediaSubtitle{
			ID:            StableID("sub", sub.path),
			MediaSourceID: sourceID,
			ItemID:        itemID,
			StreamIndex:   idx,
			IsExternal:    true,
			Path:          TruncateRunes(sub.path, 1024),
			Language:      TruncateRunes(lang, 32),
			Title:         TruncateRunes(title, 128),
			Codec:         TruncateRunes(codec, 32),
			IsDefault:     isDef,
			IsForced:      isForced,
		})
		idx++
	}
	if len(batch) > 0 {
		return tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&batch).Error
	}
	return nil
}

func (s *Service) syncImagesTx(tx *gorm.DB, itemID string, images map[string]fileMeta) error {
	if len(images) == 0 {
		return nil
	}
	now := time.Now().UTC()
	for kind, fm := range images {
		tag := StableID("imgtag", fmt.Sprintf("%s|%d|%d", fm.path, fm.size, fm.mtime))[:16]
		img := model.ItemImage{
			ID:         StableID("img", itemID+"|"+kind+"|0"),
			ItemID:     itemID,
			Kind:       kind,
			IndexNum:   0,
			SourceType: "local",
			SourceRef:  TruncateRunes(fm.path, 1024),
			Tag:        tag,
			UpdatedAt:  now,
		}
		if err := tx.Save(&img).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) syncGenresAndTagsTx(tx *gorm.DB, itemID string, genres, tags []string) error {
	if err := tx.Where("item_id = ?", itemID).Delete(&model.ItemGenre{}).Error; err != nil {
		return err
	}
	if len(genres) > 0 {
		seenG := make(map[string]bool, len(genres))
		batchG := make([]model.ItemGenre, 0, len(genres))
		for _, g := range genres {
			g = TruncateRunes(strings.TrimSpace(g), 128)
			if g == "" || seenG[g] {
				continue
			}
			seenG[g] = true
			batchG = append(batchG, model.ItemGenre{ItemID: itemID, Genre: g})
		}
		if len(batchG) > 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&batchG).Error; err != nil {
				return err
			}
		}
	}

	if err := tx.Where("item_id = ?", itemID).Delete(&model.ItemTag{}).Error; err != nil {
		return err
	}
	if len(tags) > 0 {
		seenT := make(map[string]bool, len(tags))
		batchT := make([]model.ItemTag, 0, len(tags))
		for _, t := range tags {
			t = TruncateRunes(strings.TrimSpace(t), 128)
			if t == "" || seenT[t] {
				continue
			}
			seenT[t] = true
			batchT = append(batchT, model.ItemTag{ItemID: itemID, Tag: t})
		}
		if len(batchT) > 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&batchT).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) syncPeopleTx(tx *gorm.DB, itemID, dir string, snap *dirSnapshot, nfo *NFO, personCache map[string]string) error {
	if err := tx.Where("item_id = ?", itemID).Delete(&model.ItemPerson{}).Error; err != nil {
		return err
	}
	if nfo == nil || (len(nfo.Actors) == 0 && len(nfo.Directors) == 0) {
		return nil
	}

	now := time.Now().UTC()
	upsertPerson := func(name, rawThumb string) (string, error) {
		pid := StableID("person", strings.ToLower(name))
		thumb := strings.TrimSpace(SanitizeUTF8(rawThumb))
		if thumb != "" && !strings.HasPrefix(strings.ToLower(thumb), "http://") && !strings.HasPrefix(strings.ToLower(thumb), "https://") && !filepath.IsAbs(thumb) {
			cand := filepath.Join(dir, thumb)
			if _, err := os.Stat(cand); err == nil {
				thumb = cand
			} else {
				thumb = ""
			}
		}
		if localActor := snap.findLocalActorThumb(name); localActor != "" {
			thumb = localActor
		}
		thumb = TruncateRunes(thumb, 1024)

		// Skip redundant DB write if we already synced this person in this scan run with no better thumb.
		if cachedThumb, ok := personCache[pid]; ok {
			if thumb == "" || cachedThumb == thumb || (cachedThumb != "" && !filepath.IsAbs(thumb)) {
				return pid, nil
			}
		}

		var existing model.Person
		err := tx.Where("id = ?", pid).First(&existing).Error
		if err == nil {
			updates := map[string]any{"name": name, "updated_at": now}
			finalThumb := existing.ThumbPath
			if thumb != "" && (existing.ThumbPath == "" || filepath.IsAbs(thumb)) {
				updates["thumb_path"] = thumb
				finalThumb = thumb
			}
			if err := tx.Model(&existing).Updates(updates).Error; err != nil {
				return "", err
			}
			personCache[pid] = finalThumb
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			pRow := model.Person{
				ID:        pid,
				Name:      name,
				ThumbPath: thumb,
				UpdatedAt: now,
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "id"}},
				DoUpdates: clause.Assignments(map[string]any{
					"name":       name,
					"updated_at": now,
				}),
			}).Create(&pRow).Error; err != nil {
				return "", err
			}
			personCache[pid] = thumb
		} else {
			return "", err
		}
		return pid, nil
	}

	seenLink := map[string]bool{}
	idx := 0
	for _, a := range nfo.Actors {
		name := TruncateRunes(strings.TrimSpace(a.Name), 256)
		if name == "" {
			continue
		}
		pid, err := upsertPerson(name, a.Thumb)
		if err != nil {
			return err
		}
		k := pid + "|Actor"
		if seenLink[k] {
			continue
		}
		seenLink[k] = true
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&model.ItemPerson{
			ItemID:   itemID,
			PersonID: pid,
			RoleType: "Actor",
			RoleName: TruncateRunes(strings.TrimSpace(a.Role), 256),
			SortIdx:  idx,
		}).Error; err != nil {
			return err
		}
		idx++
	}
	for _, d := range nfo.Directors {
		name := TruncateRunes(strings.TrimSpace(d), 256)
		if name == "" {
			continue
		}
		pid, err := upsertPerson(name, "")
		if err != nil {
			return err
		}
		k := pid + "|Director"
		if seenLink[k] {
			continue
		}
		seenLink[k] = true
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&model.ItemPerson{
			ItemID:   itemID,
			PersonID: pid,
			RoleType: "Director",
			SortIdx:  idx,
		}).Error; err != nil {
			return err
		}
		idx++
	}
	return nil
}

func (s *Service) syncFTSTx(tx *gorm.DB, item *model.Item) {
	if !s.db.HasFTS5 {
		return
	}
	_ = tx.Exec("DELETE FROM items_fts WHERE item_id = ?", item.ID).Error
	_ = tx.Exec("INSERT INTO items_fts(item_id, name, original_name, pinyin_initials) VALUES (?, ?, ?, ?)",
		item.ID, item.Name, item.OriginalName, item.PinyinInitials).Error
}

func (s *Service) upsertScanFileTx(tx *gorm.DB, libID string, cand scanCandidate, depHash, itemID, runID string) error {
	return tx.Save(&model.ScanFile{
		LibraryID:   libID,
		Path:        TruncateRunes(cand.path, 1024),
		DirPath:     TruncateRunes(cand.dir, 1024),
		Size:        cand.size,
		Mtime:       cand.mtime,
		Fingerprint: Fingerprint(cand.path, cand.size),
		DepHash:     depHash,
		ItemID:      itemID,
		LastScanRun: runID,
	}).Error
}

func (s *Service) cleanupMissing(lib *model.Library, oldFiles []model.ScanFile, seenPaths, seenItems map[string]bool) (int, []RemovedItemSnapshot) {
	var vanished []model.ScanFile
	for _, sf := range oldFiles {
		if !seenPaths[sf.Path] {
			vanished = append(vanished, sf)
		}
	}
	if len(vanished) == 0 {
		return 0, nil
	}
	removed := 0
	var removedSnaps []RemovedItemSnapshot
	removedSeen := make(map[string]bool)
	now := time.Now().UTC()
	_ = s.db.Gorm.Transaction(func(tx *gorm.DB) error {
		for _, sf := range vanished {
			_ = tx.Where("library_id = ? AND path = ?", lib.ID, sf.Path).Delete(&model.ScanFile{}).Error
			var deadSrcs []model.MediaSource
			container := ""
			if tx.Where("path = ?", sf.Path).Find(&deadSrcs).Error == nil && len(deadSrcs) > 0 {
				container = deadSrcs[0].Container
				deadIDs := make([]string, len(deadSrcs))
				for i, ds := range deadSrcs {
					deadIDs[i] = ds.ID
				}
				_ = tx.Where("media_source_id IN ?", deadIDs).Delete(&model.MediaSubtitle{}).Error
			}
			_ = tx.Where("path = ?", sf.Path).Delete(&model.MediaSource{}).Error
			if sf.ItemID != "" && !seenItems[sf.ItemID] {
				if !removedSeen[sf.ItemID] {
					var it model.Item
					if tx.Where("id = ? AND soft_deleted_at IS NULL", sf.ItemID).First(&it).Error == nil {
						if it.Type == "Movie" || it.Type == "Episode" {
							removedSnaps = append(removedSnaps, RemovedItemSnapshot{
								Item:      it,
								Path:      sf.Path,
								Container: container,
							})
						}
					}
					removedSeen[sf.ItemID] = true
				}
				_ = tx.Model(&model.Item{}).Where("id = ?", sf.ItemID).Update("soft_deleted_at", now).Error
				removed++
			}
		}
		return nil
	})
	return removed, removedSnaps
}

func isSubPath(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func (s *Service) loadLockedFieldsTx(tx *gorm.DB, itemID string) map[string]bool {
	out := map[string]bool{}
	var lock model.ItemMetadataLock
	if err := tx.Where("item_id = ?", itemID).First(&lock).Error; err != nil {
		return out
	}
	var fields []string
	if json.Unmarshal([]byte(lock.LockedFieldsJSON), &fields) == nil {
		for _, f := range fields {
			out[strings.ToLower(strings.TrimSpace(f))] = true
		}
	}
	return out
}

func (s *Service) applyLockedFieldsTx(tx *gorm.DB, next, existing *model.Item) {
	locks := s.loadLockedFieldsTx(tx, existing.ID)
	if len(locks) == 0 {
		return
	}
	if locks["name"] {
		next.Name = existing.Name
		next.PinyinInitials = existing.PinyinInitials
	}
	if locks["original_name"] {
		next.OriginalName = existing.OriginalName
	}
	if locks["sort_name"] {
		next.SortName = existing.SortName
	}
	if locks["overview"] {
		next.Overview = existing.Overview
	}
	if locks["tagline"] {
		next.Tagline = existing.Tagline
	}
	if locks["year"] {
		next.Year = existing.Year
	}
	if locks["premiere_date"] {
		next.PremiereDate = existing.PremiereDate
	}
	if locks["community_rating"] {
		next.CommunityRating = existing.CommunityRating
	}
	if locks["official_rating"] {
		next.OfficialRating = existing.OfficialRating
	}
}

func (s *Service) isPinyinSortEnabled() bool {
	if s == nil || s.db == nil || !s.enhanceEnabled() {
		return false
	}
	raw := strings.TrimSpace(s.db.GetSetting("enhance.config", ""))
	if raw == "" {
		return false
	}
	var cfg struct {
		EnablePinyinSortName bool `json:"enable_pinyin_sort_name"`
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil {
		return false
	}
	return cfg.EnablePinyinSortName
}

func (s *Service) buildSortNameForConfig(title string) string {
	if s.isPinyinSortEnabled() {
		if py := PinyinInitials(title); py != "" {
			return TruncateRunes(py, 512)
		}
	}
	return BuildSortName(title)
}

func (s *Service) seriesSortName(ps *preparedSeries) string {
	if ps.hasNFO && ps.nfo != nil && strings.TrimSpace(ps.nfo.SortTitle) != "" {
		return ps.sortTitle
	}
	return TruncateRunes(s.buildSortNameForConfig(ps.title), 512)
}
