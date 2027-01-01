package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

const (
	protocolVersion  = "4.10.2.0"
	defaultTimeout   = 10 * time.Second
	defaultQueueSize = 1024
	defaultWorkers   = 2
)

type compiledRule struct {
	id            string
	name          string
	url           string
	contentType   string
	enabled       bool
	groupBySeries bool
	events        map[string]bool
	userIDs       map[string]bool
	libraryIDs    map[string]bool
	deviceIDs     map[string]bool
}

type eventScope struct {
	subKey             string
	userID             string
	libraryID          string
	deviceID           string
	isUserEvent        bool
	isLibraryItemEvent bool
	isDeviceEvent      bool
}

type deliveryJob struct {
	ruleID      string
	ruleName    string
	url         string
	contentType string
	event       string
	payload     Payload
}

// Dispatcher loads enabled NotificationWebhook rules and asynchronously delivers Emby-compatible payloads.
type Dispatcher struct {
	db  *database.DB
	cfg *config.Config

	clientMu sync.RWMutex
	client   *http.Client

	rulesMu sync.RWMutex
	rules   []compiledRule

	takeOverMu           sync.RWMutex
	takeOverLibraryNewFn func() bool

	queue   chan deliveryJob
	stopCh  chan struct{}
	closeMu sync.Mutex
	closed  bool
	wg      sync.WaitGroup
}

func NewDispatcher(db *database.DB, cfg *config.Config) *Dispatcher {
	d := &Dispatcher{
		db:  db,
		cfg: cfg,
		client: &http.Client{
			Timeout: defaultTimeout,
		},
		queue:  make(chan deliveryJob, defaultQueueSize),
		stopCh: make(chan struct{}),
	}
	d.Reload()
	for i := 0; i < defaultWorkers; i++ {
		d.wg.Add(1)
		go d.worker()
	}
	return d
}

// SetHTTPClient replaces the HTTP client (primarily for tests).
func (d *Dispatcher) SetHTTPClient(c *http.Client) {
	if c == nil {
		return
	}
	d.clientMu.Lock()
	d.client = c
	d.clientMu.Unlock()
}

func (d *Dispatcher) httpClient() *http.Client {
	d.clientMu.RLock()
	c := d.client
	d.clientMu.RUnlock()
	return c
}

// SetTakeOverLibraryNewFunc installs a predicate controlling whether favorited series updates
// take over the system library.new event (suppressing generic library.new dispatches).
func (d *Dispatcher) SetTakeOverLibraryNewFunc(fn func() bool) {
	if d == nil {
		return
	}
	d.takeOverMu.Lock()
	d.takeOverLibraryNewFn = fn
	d.takeOverMu.Unlock()
}

func (d *Dispatcher) shouldTakeOverLibraryNew() bool {
	if d == nil {
		return false
	}
	d.takeOverMu.RLock()
	fn := d.takeOverLibraryNewFn
	d.takeOverMu.RUnlock()
	return fn != nil && fn()
}

// Close flushes queued webhook deliveries and stops background workers.
func (d *Dispatcher) Close() {
	d.closeMu.Lock()
	if d.closed {
		d.closeMu.Unlock()
		return
	}
	d.closed = true
	close(d.queue)
	close(d.stopCh)
	d.closeMu.Unlock()
	d.wg.Wait()
}

// Reload refreshes the in-memory compiled webhook rule cache from the database.
func (d *Dispatcher) Reload() {
	if d == nil || d.db == nil {
		return
	}
	var rows []model.NotificationWebhook
	if err := d.db.Read().Where("enabled = ?", true).Order("created_at ASC").Find(&rows).Error; err != nil {
		slog.Warn("failed to load webhook rules", "err", err)
		return
	}
	compiled := make([]compiledRule, 0, len(rows))
	for _, row := range rows {
		u := strings.TrimSpace(row.URL)
		if u == "" {
			continue
		}
		dto := ModelToDTO(row)
		rule := compiledRule{
			id:            dto.ID,
			name:          dto.Name,
			url:           u,
			contentType:   dto.ContentType,
			enabled:       dto.Enabled,
			groupBySeries: dto.GroupBySeries,
			events:        toSet(dto.Events),
			userIDs:       toSet(dto.UserIDs),
			libraryIDs:    toSet(dto.LibraryIDs),
			deviceIDs:     toSet(dto.DeviceIDs),
		}
		if len(rule.events) == 0 {
			continue
		}
		compiled = append(compiled, rule)
	}
	d.rulesMu.Lock()
	d.rules = compiled
	d.rulesMu.Unlock()
}

func (d *Dispatcher) snapshotRules() []compiledRule {
	if d == nil {
		return nil
	}
	d.rulesMu.RLock()
	out := make([]compiledRule, len(d.rules))
	copy(out, d.rules)
	d.rulesMu.RUnlock()
	return out
}

func (d *Dispatcher) hasSubscribers(subKey string) bool {
	if d == nil {
		return false
	}
	d.rulesMu.RLock()
	defer d.rulesMu.RUnlock()
	for _, r := range d.rules {
		if r.enabled && r.events[subKey] {
			return true
		}
	}
	return false
}

func matchesRule(rule compiledRule, scope eventScope) bool {
	if !rule.enabled || !rule.events[scope.subKey] {
		return false
	}
	if len(rule.userIDs) > 0 && (scope.isUserEvent || scope.userID != "") {
		if scope.userID == "" || !rule.userIDs[scope.userID] {
			return false
		}
	}
	if len(rule.libraryIDs) > 0 && (scope.isLibraryItemEvent || scope.libraryID != "") {
		if scope.libraryID == "" || !rule.libraryIDs[scope.libraryID] {
			return false
		}
	}
	if len(rule.deviceIDs) > 0 && (scope.isDeviceEvent || scope.deviceID != "") {
		if scope.deviceID == "" || !rule.deviceIDs[scope.deviceID] {
			return false
		}
	}
	return true
}

func (d *Dispatcher) enqueue(rule compiledRule, payload Payload) {
	d.closeMu.Lock()
	defer d.closeMu.Unlock()
	if d.closed {
		return
	}
	job := deliveryJob{
		ruleID:      rule.id,
		ruleName:    rule.name,
		url:         rule.url,
		contentType: rule.contentType,
		event:       payload.Event,
		payload:     payload,
	}
	select {
	case d.queue <- job:
	default:
		slog.Warn("webhook queue full, dropping event", "rule", rule.name, "event", payload.Event)
	}
}

func (d *Dispatcher) dispatch(scope eventScope, buildPayload func() Payload) {
	if d == nil {
		return
	}
	rules := d.snapshotRules()
	var matched []compiledRule
	for _, r := range rules {
		if matchesRule(r, scope) {
			matched = append(matched, r)
		}
	}
	if len(matched) == 0 {
		return
	}
	payload := buildPayload()
	for _, r := range matched {
		d.enqueue(r, payload)
	}
}

func (d *Dispatcher) worker() {
	defer d.wg.Done()
	for job := range d.queue {
		ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
		statusCode, _, err := d.sendOnce(ctx, job.url, job.contentType, job.payload)
		cancel()
		if err != nil {
			slog.Warn("webhook delivery failed",
				"rule", job.ruleName,
				"event", job.event,
				"host", redactURLHost(job.url),
				"status", statusCode,
				"err", err,
			)
		} else {
			slog.Info("webhook delivered",
				"rule", job.ruleName,
				"event", job.event,
				"host", redactURLHost(job.url),
				"status", statusCode,
			)
		}
	}
}

// ValidateWebhookURL checks that the webhook URL uses http or https with a non-empty host.
func ValidateWebhookURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("webhook URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid webhook URL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return errors.New("webhook URL must start with http:// or https:// and include a valid host")
	}
	return nil
}

// SendTest synchronously sends a system.notificationtest webhook and reports full delivery status.
func (d *Dispatcher) SendTest(ctx context.Context, targetURL, contentType string) TestResult {
	srv := d.serverInfo()
	payload := Payload{
		Title:       fmt.Sprintf("%s 测试通知", srv.Name),
		Description: "这是一条来自 emby-lite 的 Webhook 测试通知。",
		Date:        nowUTC(),
		Event:       WireEventNotificationTest,
		Server:      srv,
	}
	res := TestResult{Payload: payload}
	if err := ValidateWebhookURL(targetURL); err != nil {
		res.Error = err.Error()
		return res
	}
	start := time.Now()
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), defaultTimeout)
		defer cancel()
	}
	statusCode, body, err := d.sendOnce(ctx, strings.TrimSpace(targetURL), NormalizeContentType(contentType), payload)
	res.LatencyMs = time.Since(start).Milliseconds()
	res.StatusCode = statusCode
	if statusCode > 0 {
		res.Status = fmt.Sprintf("%d %s", statusCode, http.StatusText(statusCode))
	}
	res.ResponseBody = body
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Success = true
	return res
}

func (d *Dispatcher) sendOnce(ctx context.Context, targetURL, contentType string, payload Payload) (int, string, error) {
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		return 0, "", err
	}

	var reqBody io.Reader
	var headerCT string
	if NormalizeContentType(contentType) == ContentTypeJSON {
		reqBody = bytes.NewReader(rawJSON)
		headerCT = "application/json; charset=utf-8"
	} else {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, err := mw.CreateFormField("data")
		if err != nil {
			return 0, "", err
		}
		if _, err := fw.Write(rawJSON); err != nil {
			return 0, "", err
		}
		if err := mw.Close(); err != nil {
			return 0, "", err
		}
		reqBody = &buf
		headerCT = mw.FormDataContentType()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, reqBody)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", headerCT)
	req.Header.Set("User-Agent", "Emby-Server/"+protocolVersion+" (emby-lite)")

	resp, err := d.httpClient().Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	respText := strings.TrimSpace(string(respBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, respText, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	return resp.StatusCode, respText, nil
}

// --- High-level Event Emitters ---

func (d *Dispatcher) EmitServerStartup() {
	if !d.hasSubscribers(EventServerStartup) {
		return
	}
	srv := d.serverInfo()
	d.dispatch(eventScope{subKey: EventServerStartup}, func() Payload {
		return Payload{
			Title:       fmt.Sprintf("%s 已启动", srv.Name),
			Description: fmt.Sprintf("服务器 %s (v%s) 已完成初始化并开始提供服务。", srv.Name, srv.Version),
			Date:        nowUTC(),
			Event:       EventServerStartup,
			Server:      srv,
		}
	})
}

func (d *Dispatcher) EmitBackupCompleted(filename, format string, size int64) {
	if !d.hasSubscribers(EventBackupCompleted) {
		return
	}
	srv := d.serverInfo()
	d.dispatch(eventScope{subKey: EventBackupCompleted}, func() Payload {
		return Payload{
			Title:       fmt.Sprintf("%s 备份已完成", srv.Name),
			Description: fmt.Sprintf("已生成备份文件 %s（格式：%s，大小：%d 字节）。", filename, format, size),
			Date:        nowUTC(),
			Event:       EventBackupCompleted,
			Server:      srv,
		}
	})
}

func (d *Dispatcher) EmitBackupFailed(format, errMsg string) {
	if !d.hasSubscribers(EventBackupFailed) {
		return
	}
	srv := d.serverInfo()
	d.dispatch(eventScope{subKey: EventBackupFailed}, func() Payload {
		return Payload{
			Title:       fmt.Sprintf("%s 备份失败", srv.Name),
			Description: fmt.Sprintf("备份创建失败（格式：%s）：%s", format, errMsg),
			Date:        nowUTC(),
			Event:       EventBackupFailed,
			Severity:    "Error",
			Server:      srv,
		}
	})
}

// EmitLibraryAdded dispatches library.new notifications for newly added Movie/Episode item IDs.
func (d *Dispatcher) EmitLibraryAdded(libraryID string, itemIDs []string) {
	if d.shouldTakeOverLibraryNew() {
		slog.Info("library.new suppressed by take_over_system_library_new policy", "library_id", libraryID, "items", len(itemIDs))
		return
	}
	if !d.hasSubscribers(EventLibraryNew) || len(itemIDs) == 0 {
		return
	}
	rules := d.matchingLibraryRules(EventLibraryNew, libraryID)
	if len(rules) == 0 {
		return
	}
	uniqueIDs := SanitizeIDs(itemIDs)
	if len(uniqueIDs) == 0 {
		return
	}

	var items []model.Item
	if err := d.db.Read().Where("id IN ? AND soft_deleted_at IS NULL", uniqueIDs).Find(&items).Error; err != nil || len(items) == 0 {
		return
	}
	// Filter to media leaf items (Movie / Episode).
	mediaItems := make([]model.Item, 0, len(items))
	for _, it := range items {
		if it.Type == "Movie" || it.Type == "Episode" {
			mediaItems = append(mediaItems, it)
		}
	}
	if len(mediaItems) == 0 {
		return
	}

	d.dispatchLibraryBatch(rules, EventLibraryNew, mediaItems, nil)
}

// EmitLibraryDeleted dispatches library.deleted notifications for removed Movie/Episode snapshots.
func (d *Dispatcher) EmitLibraryDeleted(libraryID string, snapshots []DeletedItemSnapshot) {
	if !d.hasSubscribers(EventLibraryDeleted) || len(snapshots) == 0 {
		return
	}
	rules := d.matchingLibraryRules(EventLibraryDeleted, libraryID)
	if len(rules) == 0 {
		return
	}
	mediaItems := make([]model.Item, 0, len(snapshots))
	pathByItem := make(map[string]mediaPathMeta, len(snapshots))
	for _, snap := range snapshots {
		if snap.Item.Type != "Movie" && snap.Item.Type != "Episode" {
			continue
		}
		mediaItems = append(mediaItems, snap.Item)
		if snap.Path != "" || snap.Container != "" {
			pathByItem[snap.Item.ID] = mediaPathMeta{path: snap.Path, container: snap.Container}
		}
	}
	if len(mediaItems) == 0 {
		return
	}
	d.dispatchLibraryBatch(rules, EventLibraryDeleted, mediaItems, pathByItem)
}

type mediaPathMeta struct {
	path      string
	container string
}

func (d *Dispatcher) matchingLibraryRules(subKey, libraryID string) []compiledRule {
	all := d.snapshotRules()
	out := make([]compiledRule, 0, len(all))
	scope := eventScope{
		subKey:             subKey,
		libraryID:          libraryID,
		isLibraryItemEvent: true,
	}
	for _, r := range all {
		if matchesRule(r, scope) {
			out = append(out, r)
		}
	}
	return out
}

func (d *Dispatcher) dispatchLibraryBatch(rules []compiledRule, eventKey string, items []model.Item, presetPaths map[string]mediaPathMeta) {
	srv := d.serverInfo()

	// Collect series/season parent IDs & media sources in batched queries.
	parentIDSet := make(map[string]bool)
	itemIDs := make([]string, 0, len(items))
	for _, it := range items {
		itemIDs = append(itemIDs, it.ID)
		if it.SeriesID != "" {
			parentIDSet[it.SeriesID] = true
		}
		if it.SeasonID != "" {
			parentIDSet[it.SeasonID] = true
		}
	}

	parentMap := make(map[string]model.Item, len(parentIDSet))
	if len(parentIDSet) > 0 {
		pids := make([]string, 0, len(parentIDSet))
		for id := range parentIDSet {
			pids = append(pids, id)
		}
		var parents []model.Item
		_ = d.db.Read().Where("id IN ?", pids).Find(&parents).Error
		for _, p := range parents {
			parentMap[p.ID] = p
		}
	}

	pathMap := make(map[string]mediaPathMeta, len(items))
	for k, v := range presetPaths {
		pathMap[k] = v
	}
	var sources []model.MediaSource
	_ = d.db.Read().Where("item_id IN ?", itemIDs).Order("height DESC, file_size DESC, id ASC").Find(&sources).Error
	for _, src := range sources {
		if _, exists := pathMap[src.ItemID]; !exists {
			pathMap[src.ItemID] = mediaPathMeta{path: src.Path, container: src.Container}
		}
	}

	genreLookupIDs := make([]string, 0, len(itemIDs)+len(parentIDSet))
	genreLookupIDs = append(genreLookupIDs, itemIDs...)
	for pid := range parentIDSet {
		genreLookupIDs = append(genreLookupIDs, pid)
	}
	genreMap := d.loadGenresMap(genreLookupIDs)

	// Sort deterministically: movies by name, episodes by series + season + episode.
	sort.Slice(items, func(i, j int) bool {
		if items[i].SeriesID != items[j].SeriesID {
			return items[i].SeriesID < items[j].SeriesID
		}
		if items[i].SeasonNum != items[j].SeasonNum {
			return items[i].SeasonNum < items[j].SeasonNum
		}
		if items[i].EpisodeNum != items[j].EpisodeNum {
			return items[i].EpisodeNum < items[j].EpisodeNum
		}
		return items[i].Name < items[j].Name
	})

	actionWord := "已添加"
	if eventKey == EventLibraryDeleted {
		actionWord = "已移除"
	}

	buildSinglePayload := func(it model.Item) Payload {
		info := d.buildItemInfo(&it, parentMap, pathMap, genreMap, nil)
		title := formatLibrarySingleTitle(info, actionWord)
		return Payload{
			Title:       title,
			Description: strings.TrimSpace(it.Overview),
			Date:        nowUTC(),
			Event:       eventKey,
			Item:        info,
			Server:      srv,
		}
	}

	// Partition rules into grouped vs ungrouped.
	var ungroupedRules, groupedRules []compiledRule
	for _, r := range rules {
		if r.groupBySeries {
			groupedRules = append(groupedRules, r)
		} else {
			ungroupedRules = append(ungroupedRules, r)
		}
	}

	if len(ungroupedRules) > 0 {
		for _, it := range items {
			p := buildSinglePayload(it)
			for _, r := range ungroupedRules {
				d.enqueue(r, p)
			}
		}
	}

	if len(groupedRules) > 0 {
		var movies []model.Item
		epsBySeries := make(map[string][]model.Item)
		seriesOrder := make([]string, 0)
		for _, it := range items {
			if it.Type == "Episode" && it.SeriesID != "" {
				if _, ok := epsBySeries[it.SeriesID]; !ok {
					seriesOrder = append(seriesOrder, it.SeriesID)
				}
				epsBySeries[it.SeriesID] = append(epsBySeries[it.SeriesID], it)
			} else {
				movies = append(movies, it)
			}
		}
		for _, mv := range movies {
			p := buildSinglePayload(mv)
			for _, r := range groupedRules {
				d.enqueue(r, p)
			}
		}
		for _, sid := range seriesOrder {
			eps := epsBySeries[sid]
			if len(eps) == 1 {
				// Single episode: keep full Episode payload (MoviePilot gets exact SxxExx & SeriesId).
				p := buildSinglePayload(eps[0])
				for _, r := range groupedRules {
					d.enqueue(r, p)
				}
				continue
			}
			// >= 2 episodes: group into 1 Series-level notification.
			seriesItem, ok := parentMap[sid]
			if !ok {
				// Fallback if parent series row is missing.
				for _, ep := range eps {
					p := buildSinglePayload(ep)
					for _, r := range groupedRules {
						d.enqueue(r, p)
					}
				}
				continue
			}
			info := d.buildItemInfo(&seriesItem, parentMap, pathMap, genreMap, nil)
			// Populate SeriesId on Series payloads as well so MoviePilot can fetch Series backdrop via SeriesId.
			if info.SeriesId == "" {
				info.SeriesId = seriesItem.ID
			}
			if info.SeriesName == "" {
				info.SeriesName = seriesItem.Name
			}
			rangeDesc := formatEpisodeBatchSummary(eps)
			title := fmt.Sprintf("%s %s %d 集", seriesItem.Name, actionWord, len(eps))
			desc := fmt.Sprintf("%s：%s", actionWord, rangeDesc)
			if ov := strings.TrimSpace(seriesItem.Overview); ov != "" {
				desc = desc + "\n" + ov
			}
			p := Payload{
				Title:       title,
				Description: desc,
				Date:        nowUTC(),
				Event:       eventKey,
				Item:        info,
				Server:      srv,
			}
			for _, r := range groupedRules {
				d.enqueue(r, p)
			}
		}
	}
}

func (d *Dispatcher) EmitPlayback(subKey string, user *model.User, item *model.Item, sess SessionInput, pb PlaybackInput) {
	if !d.hasSubscribers(subKey) || item == nil {
		return
	}
	userID := ""
	userName := ""
	if user != nil {
		userID = user.ID
		userName = user.Username
	}
	scope := eventScope{
		subKey:             subKey,
		userID:             userID,
		libraryID:          item.LibraryID,
		deviceID:           sess.DeviceID,
		isUserEvent:        true,
		isLibraryItemEvent: true,
		isDeviceEvent:      true,
	}
	d.dispatch(scope, func() Payload {
		srv := d.serverInfo()
		itemInfo := d.buildSingleItemInfo(item, nil)
		pbInfo := &PlaybackInfo{
			PlayedToCompletion: pb.PlayedToCompletion,
			PositionTicks:      pb.PositionTicks,
			PlaySessionId:      pb.PlaySessionID,
		}
		if pb.MediaSourceID != "" {
			var src model.MediaSource
			if d.db.Read().Where("id = ?", pb.MediaSourceID).First(&src).Error == nil {
				rt := item.RuntimeTicks
				if rt == 0 && src.DurationSecs > 0 {
					rt = int64(src.DurationSecs * 1e7)
				}
				pbInfo.MediaSource = &MediaSourceInfo{
					Id:           src.ID,
					Name:         item.Name,
					Path:         src.Path,
					Container:    src.Container,
					RunTimeTicks: rt,
				}
			}
		}
		verb := map[string]string{
			EventPlaybackStart:   "正在播放",
			EventPlaybackPause:   "已暂停播放",
			EventPlaybackUnpause: "已恢复播放",
			EventPlaybackStop:    "已停止播放",
		}[subKey]
		title := fmt.Sprintf("%s %s %s", fallbackStr(userName, "用户"), verb, formatItemLabel(itemInfo))
		if sess.DeviceName != "" {
			title = fmt.Sprintf("%s（%s）", title, sess.DeviceName)
		}
		return Payload{
			Title:        title,
			Date:         nowUTC(),
			Event:        subKey,
			User:         buildUserInfo(user, srv.Id),
			Item:         itemInfo,
			Server:       srv,
			Session:      buildSessionInfo(sess, user),
			PlaybackInfo: pbInfo,
		}
	})
}

func (d *Dispatcher) EmitFavorite(added bool, user *model.User, item *model.Item, ud *model.UserData, sess SessionInput) {
	subKey := EventFavoriteRemove
	verb := "移出收藏"
	if added {
		subKey = EventFavoriteAdd
		verb = "添加到收藏"
	}
	if !d.hasSubscribers(subKey) || item == nil {
		return
	}
	userID := ""
	userName := ""
	if user != nil {
		userID = user.ID
		userName = user.Username
	}
	scope := eventScope{
		subKey:             subKey,
		userID:             userID,
		libraryID:          item.LibraryID,
		deviceID:           sess.DeviceID,
		isUserEvent:        true,
		isLibraryItemEvent: true,
		isDeviceEvent:      sess.DeviceID != "",
	}
	d.dispatch(scope, func() Payload {
		srv := d.serverInfo()
		udInfo := buildUserDataInfo(ud)
		if udInfo == nil {
			udInfo = &UserDataInfo{IsFavorite: added}
		} else {
			udInfo.IsFavorite = added
		}
		itemInfo := d.buildSingleItemInfo(item, udInfo)
		return Payload{
			Title:   fmt.Sprintf("%s 将 %s %s", fallbackStr(userName, "用户"), formatItemLabel(itemInfo), verb),
			Date:    nowUTC(),
			Event:   WireEventItemRate,
			User:    buildUserInfo(user, srv.Id),
			Item:    itemInfo,
			Server:  srv,
			Session: buildSessionInfo(sess, user),
		}
	})
}

func (d *Dispatcher) EmitPlayedStatus(played bool, user *model.User, item *model.Item, ud *model.UserData, sess SessionInput) {
	subKey := EventMarkUnplayed
	verb := "标记为未播放"
	if played {
		subKey = EventMarkPlayed
		verb = "标记为已播放"
	}
	if !d.hasSubscribers(subKey) || item == nil {
		return
	}
	userID := ""
	userName := ""
	if user != nil {
		userID = user.ID
		userName = user.Username
	}
	scope := eventScope{
		subKey:             subKey,
		userID:             userID,
		libraryID:          item.LibraryID,
		deviceID:           sess.DeviceID,
		isUserEvent:        true,
		isLibraryItemEvent: true,
		isDeviceEvent:      sess.DeviceID != "",
	}
	d.dispatch(scope, func() Payload {
		srv := d.serverInfo()
		udInfo := buildUserDataInfo(ud)
		if udInfo == nil {
			udInfo = &UserDataInfo{Played: played}
		} else {
			udInfo.Played = played
		}
		itemInfo := d.buildSingleItemInfo(item, udInfo)
		return Payload{
			Title:   fmt.Sprintf("%s 将 %s %s", fallbackStr(userName, "用户"), formatItemLabel(itemInfo), verb),
			Date:    nowUTC(),
			Event:   subKey,
			User:    buildUserInfo(user, srv.Id),
			Item:    itemInfo,
			Server:  srv,
			Session: buildSessionInfo(sess, user),
		}
	})
}

func (d *Dispatcher) EmitUserAuth(subKey, username string, user *model.User, sess SessionInput, reason string) {
	if !d.hasSubscribers(subKey) {
		return
	}
	userID := ""
	if user != nil {
		userID = user.ID
		if username == "" {
			username = user.Username
		}
	}
	scope := eventScope{
		subKey:        subKey,
		userID:        userID,
		deviceID:      sess.DeviceID,
		isUserEvent:   true,
		isDeviceEvent: sess.DeviceID != "",
	}
	d.dispatch(scope, func() Payload {
		srv := d.serverInfo()
		uInfo := buildUserInfo(user, srv.Id)
		if uInfo == nil && strings.TrimSpace(username) != "" {
			uInfo = &UserInfo{Name: strings.TrimSpace(username), ServerId: srv.Id}
		}
		sInfo := buildSessionInfo(sess, user)
		if sInfo != nil && sInfo.UserName == "" && strings.TrimSpace(username) != "" {
			sInfo.UserName = strings.TrimSpace(username)
		}
		title := ""
		severity := ""
		switch subKey {
		case EventUserAuthenticated:
			title = fmt.Sprintf("用户 %s 登录成功", fallbackStr(username, "未知用户"))
		case EventUserAuthFailed:
			title = fmt.Sprintf("用户 %s 验证身份失败", fallbackStr(username, "未知用户"))
			severity = "Warn"
		case EventUserLockedOut:
			title = fmt.Sprintf("用户 %s 已被锁定", fallbackStr(username, "未知用户"))
			severity = "Warn"
		}
		if sess.DeviceName != "" {
			title = fmt.Sprintf("%s（%s）", title, sess.DeviceName)
		}
		return Payload{
			Title:       title,
			Description: strings.TrimSpace(reason),
			Date:        nowUTC(),
			Event:       subKey,
			Severity:    severity,
			User:        uInfo,
			Server:      srv,
			Session:     sInfo,
		}
	})
}

func (d *Dispatcher) EmitUserAdmin(subKey string, user *model.User, detail string) {
	if !d.hasSubscribers(subKey) || user == nil {
		return
	}
	scope := eventScope{
		subKey:      subKey,
		userID:      user.ID,
		isUserEvent: true,
	}
	d.dispatch(scope, func() Payload {
		srv := d.serverInfo()
		title := map[string]string{
			EventUserCreated:         fmt.Sprintf("已创建用户 %s", user.Username),
			EventUserDeleted:         fmt.Sprintf("已删除用户 %s", user.Username),
			EventUserPasswordChanged: fmt.Sprintf("用户 %s 的密码已更改", user.Username),
			EventUserPolicyUpdated:   fmt.Sprintf("用户 %s 的策略已更新", user.Username),
			EventUserLockedOut:       fmt.Sprintf("用户 %s 已被禁用/锁定", user.Username),
		}[subKey]
		return Payload{
			Title:       title,
			Description: strings.TrimSpace(detail),
			Date:        nowUTC(),
			Event:       subKey,
			User:        buildUserInfo(user, srv.Id),
			Server:      srv,
		}
	})
}

func (d *Dispatcher) EmitScheduledTask(completed bool, t *model.BackgroundTask) {
	if t == nil {
		return
	}
	subKey := EventScheduledTaskFailed
	if completed {
		subKey = EventScheduledTaskCompleted
	}
	if !d.hasSubscribers(subKey) {
		return
	}
	d.dispatch(eventScope{subKey: subKey}, func() Payload {
		srv := d.serverInfo()
		taskLabel := taskTypeLabel(t.Type)
		title := fmt.Sprintf("计划任务「%s」已完成", taskLabel)
		desc := strings.TrimSpace(t.Message)
		severity := ""
		if !completed {
			title = fmt.Sprintf("计划任务「%s」失败", taskLabel)
			severity = "Error"
			if strings.TrimSpace(t.Error) != "" {
				if desc != "" {
					desc += "：" + strings.TrimSpace(t.Error)
				} else {
					desc = strings.TrimSpace(t.Error)
				}
			}
		}
		return Payload{
			Title:       title,
			Description: desc,
			Date:        nowUTC(),
			Event:       subKey,
			Severity:    severity,
			Server:      srv,
		}
	})
}

func (d *Dispatcher) EmitExternalNotification(title, description, level string) {
	if !d.hasSubscribers(EventExternalNotification) {
		return
	}
	d.dispatch(eventScope{subKey: EventExternalNotification}, func() Payload {
		srv := d.serverInfo()
		t := strings.TrimSpace(title)
		if t == "" {
			t = fmt.Sprintf("%s 外部通知", srv.Name)
		}
		return Payload{
			Title:       t,
			Description: strings.TrimSpace(description),
			Date:        nowUTC(),
			Event:       EventExternalNotification,
			Severity:    strings.TrimSpace(level),
			Server:      srv,
		}
	})
}

// EmitIntroSkipUpdate notifies subscribed webhooks when intro/credits markers are automatically updated.
func (d *Dispatcher) EmitIntroSkipUpdate(user *model.User, item *model.Item, title, description string) {
	if !d.hasSubscribers(EventIntroSkipUpdate) || item == nil {
		return
	}
	scope := eventScope{
		subKey:             EventIntroSkipUpdate,
		libraryID:          item.LibraryID,
		isLibraryItemEvent: true,
	}
	if user != nil {
		scope.userID = user.ID
		scope.isUserEvent = true
	}
	d.dispatch(scope, func() Payload {
		srv := d.serverInfo()
		p := Payload{
			Title:       strings.TrimSpace(title),
			Description: strings.TrimSpace(description),
			Date:        nowUTC(),
			Event:       EventIntroSkipUpdate,
			Server:      srv,
		}
		if p.Title == "" {
			p.Title = fmt.Sprintf("片头片尾打标更新：%s", item.Name)
		}
		if user != nil {
			p.User = &UserInfo{Id: user.ID, Name: user.Username}
		}
		return p
	})
}

// EmitFavoritesUpdate notifies subscribed webhooks when a user's favorited series receives new episodes.
// When TakeOverSystemLibraryNew is enabled, it emits using EventLibraryNew; otherwise EventFavoritesUpdate.
func (d *Dispatcher) EmitFavoritesUpdate(libraryID string, user *model.User, series *model.Item, episodes []model.Item) {
	if series == nil || len(episodes) == 0 {
		return
	}
	subKey := EventFavoritesUpdate
	if d.shouldTakeOverLibraryNew() {
		subKey = EventLibraryNew
	}
	if !d.hasSubscribers(subKey) {
		return
	}
	scope := eventScope{
		subKey:             subKey,
		libraryID:          libraryID,
		isLibraryItemEvent: true,
	}
	if user != nil {
		scope.userID = user.ID
		scope.isUserEvent = true
	}
	d.dispatch(scope, func() Payload {
		srv := d.serverInfo()
		summary := formatEpisodeBatchSummary(episodes)
		title := fmt.Sprintf("收藏剧集更新：%s %s", series.Name, summary)
		desc := fmt.Sprintf("剧集《%s》新增 %d 集（%s）", series.Name, len(episodes), summary)
		if user != nil {
			desc = fmt.Sprintf("收藏用户：%s；%s", user.Username, desc)
		}
		p := Payload{
			Title:       title,
			Description: desc,
			Date:        nowUTC(),
			Event:       subKey,
			Item:        d.buildSingleItemInfo(series, nil),
			Server:      srv,
		}
		if user != nil {
			p.User = buildUserInfo(user, srv.Id)
		}
		return p
	})
}

// EmitDeepDelete notifies subscribed webhooks when an administrator runs controlled DeepDelete.
func (d *Dispatcher) EmitDeepDelete(user *model.User, item *model.Item, deletedFiles, deletedDirs, rejectedPaths int) {
	if item == nil || !d.hasSubscribers(EventDeepDelete) {
		return
	}
	scope := eventScope{
		subKey:             EventDeepDelete,
		libraryID:          item.LibraryID,
		isLibraryItemEvent: true,
	}
	if user != nil {
		scope.userID = user.ID
		scope.isUserEvent = true
	}
	d.dispatch(scope, func() Payload {
		srv := d.serverInfo()
		desc := fmt.Sprintf("已删除文件 %d 个，清理空目录 %d 个", deletedFiles, deletedDirs)
		if rejectedPaths > 0 {
			desc += fmt.Sprintf("，安全拦截越界路径 %d 个", rejectedPaths)
		}
		p := Payload{
			Title:       fmt.Sprintf("深度删除：%s", item.Name),
			Description: desc,
			Date:        nowUTC(),
			Event:       EventDeepDelete,
			Item:        d.buildSingleItemInfo(item, nil),
			Server:      srv,
		}
		if user != nil {
			p.User = buildUserInfo(user, srv.Id)
		}
		return p
	})
}

// SamplePayloads builds example Emby 4.8+ payloads for the UI "查看示例 Webhook 负载" modal.
func (d *Dispatcher) SamplePayloads() []SampleItem {
	srv := d.serverInfo()
	now := nowUTC()
	return []SampleItem{
		{
			Key:   EventLibraryNew,
			Label: "媒体库：已添加新媒体 (library.new)",
			Payload: Payload{
				Title:       "已添加新媒体：星际穿越 (2014)",
				Description: "近未来的地球黄沙遍野，小麦、秋葵等基础农作物相继因枯萎病灭绝……",
				Date:        now,
				Event:       EventLibraryNew,
				Server:      srv,
				Item: &ItemInfo{
					Name:           "星际穿越",
					OriginalTitle:  "Interstellar",
					ServerId:       srv.Id,
					Id:             "sample-movie-001",
					DateCreated:    now,
					Container:      "mkv",
					PremiereDate:   "2014-11-07",
					Overview:       "近未来的地球黄沙遍野，小麦、秋葵等基础农作物相继因枯萎病灭绝……",
					ProductionYear: 2014,
					ProviderIds:    map[string]string{"Tmdb": "157336", "Imdb": "tt0816692"},
					IsFolder:       false,
					Type:           "Movie",
					Path:           "/media/movies/Interstellar (2014)/Interstellar.2014.2160p.mkv",
					FileName:       "Interstellar.2014.2160p.mkv",
					RunTimeTicks:   101400000000,
					MediaType:      "Video",
				},
			},
		},
		{
			Key:   EventPlaybackStart,
			Label: "播放：开始播放剧集 (playback.start)",
			Payload: Payload{
				Title:  "admin 正在播放 绝命毒师 S01E01 试播集（Apple TV）",
				Date:   now,
				Event:  EventPlaybackStart,
				Server: srv,
				User: &UserInfo{
					Name:     "admin",
					Id:       "sample-user-001",
					ServerId: srv.Id,
				},
				Item: &ItemInfo{
					Name:              "试播集",
					ServerId:          srv.Id,
					Id:                "sample-ep-001",
					DateCreated:       now,
					Container:         "mkv",
					ProductionYear:    2008,
					ParentIndexNumber: 1,
					IndexNumber:       1,
					ProviderIds:       map[string]string{"Tmdb": "62085"},
					IsFolder:          false,
					Type:              "Episode",
					SeriesName:        "绝命毒师",
					SeriesId:          "sample-series-001",
					SeasonId:          "sample-season-001",
					SeasonName:        "第 1 季",
					Path:              "/media/tv/Breaking Bad/Season 01/Breaking.Bad.S01E01.mkv",
					FileName:          "Breaking.Bad.S01E01.mkv",
					RunTimeTicks:      34800000000,
					MediaType:         "Video",
				},
				Session: &SessionInfo{
					RemoteEndPoint:     "192.168.1.50",
					Client:             "Infuse",
					DeviceName:         "Apple TV",
					DeviceId:           "sample-device-001",
					ApplicationVersion: "8.0",
					UserId:             "sample-user-001",
					UserName:           "admin",
				},
				PlaybackInfo: &PlaybackInfo{
					PlayedToCompletion: false,
					PositionTicks:      0,
					PlaySessionId:      "sample-session-001",
				},
			},
		},
		{
			Key:   EventPlaybackStop,
			Label: "播放：停止播放 (playback.stop)",
			Payload: Payload{
				Title:  "admin 已停止播放 星际穿越 (2014)（Apple TV）",
				Date:   now,
				Event:  EventPlaybackStop,
				Server: srv,
				User: &UserInfo{
					Name:     "admin",
					Id:       "sample-user-001",
					ServerId: srv.Id,
				},
				Item: &ItemInfo{
					Name:           "星际穿越",
					ServerId:       srv.Id,
					Id:             "sample-movie-001",
					ProductionYear: 2014,
					ProviderIds:    map[string]string{"Tmdb": "157336"},
					Type:           "Movie",
					RunTimeTicks:   101400000000,
					MediaType:      "Video",
				},
				Session: &SessionInfo{
					RemoteEndPoint: "192.168.1.50",
					Client:         "Infuse",
					DeviceName:     "Apple TV",
					DeviceId:       "sample-device-001",
					UserId:         "sample-user-001",
					UserName:       "admin",
				},
				PlaybackInfo: &PlaybackInfo{
					PlayedToCompletion: true,
					PositionTicks:      98000000000,
					PlaySessionId:      "sample-session-001",
				},
			},
		},
		{
			Key:   WireEventNotificationTest,
			Label: "测试通知 (system.notificationtest)",
			Payload: Payload{
				Title:       fmt.Sprintf("%s 测试通知", srv.Name),
				Description: "这是一条来自 emby-lite 的 Webhook 测试通知。",
				Date:        now,
				Event:       WireEventNotificationTest,
				Server:      srv,
			},
		},
	}
}

// --- Internal Helpers ---

func (d *Dispatcher) serverInfo() ServerInfo {
	name := "Emby Lite"
	if d != nil && d.cfg != nil && strings.TrimSpace(d.cfg.Server.ServerName) != "" {
		name = strings.TrimSpace(d.cfg.Server.ServerName)
	}
	id := "emby-lite"
	if d != nil && d.db != nil {
		name = d.db.GetSetting("server_name", name)
		id = d.db.GetSetting("server_id", id)
	}
	return ServerInfo{
		Name:    name,
		Id:      id,
		Version: protocolVersion,
	}
}

func (d *Dispatcher) loadGenresMap(ids []string) map[string][]string {
	out := make(map[string][]string)
	if d == nil || d.db == nil || len(ids) == 0 {
		return out
	}
	var rows []model.ItemGenre
	if err := d.db.Read().Where("item_id IN ?", ids).Order("item_id ASC, genre ASC").Find(&rows).Error; err != nil {
		return out
	}
	for _, row := range rows {
		g := strings.TrimSpace(row.Genre)
		if g == "" {
			continue
		}
		out[row.ItemID] = append(out[row.ItemID], g)
	}
	return out
}

func (d *Dispatcher) buildSingleItemInfo(item *model.Item, ud *UserDataInfo) *ItemInfo {
	parentMap := make(map[string]model.Item)
	pids := make([]string, 0, 2)
	if item.SeriesID != "" {
		pids = append(pids, item.SeriesID)
	}
	if item.SeasonID != "" {
		pids = append(pids, item.SeasonID)
	}
	if len(pids) > 0 {
		var parents []model.Item
		_ = d.db.Read().Where("id IN ?", pids).Find(&parents).Error
		for _, p := range parents {
			parentMap[p.ID] = p
		}
	}
	pathMap := make(map[string]mediaPathMeta, 1)
	var src model.MediaSource
	if d.db.Read().Where("item_id = ?", item.ID).Order("height DESC, file_size DESC, id ASC").First(&src).Error == nil {
		pathMap[item.ID] = mediaPathMeta{path: src.Path, container: src.Container}
	}
	genreIDs := make([]string, 0, 1+len(pids))
	genreIDs = append(genreIDs, item.ID)
	genreIDs = append(genreIDs, pids...)
	genreMap := d.loadGenresMap(genreIDs)
	return d.buildItemInfo(item, parentMap, pathMap, genreMap, ud)
}

func (d *Dispatcher) buildItemInfo(item *model.Item, parentMap map[string]model.Item, pathMap map[string]mediaPathMeta, genreMap map[string][]string, ud *UserDataInfo) *ItemInfo {
	srv := d.serverInfo()
	info := &ItemInfo{
		Name:            item.Name,
		OriginalTitle:   item.OriginalName,
		SortName:        item.SortName,
		ServerId:        srv.Id,
		Id:              item.ID,
		ParentId:        item.ParentID,
		PremiereDate:    item.PremiereDate,
		Overview:        item.Overview,
		ProductionYear:  item.Year,
		CommunityRating: item.CommunityRating,
		OfficialRating:  item.OfficialRating,
		IsFolder:        item.IsFolder,
		Type:            item.Type,
		RunTimeTicks:    item.RuntimeTicks,
		UserData:        ud,
	}
	if !item.AddedAt.IsZero() {
		info.DateCreated = item.AddedAt.UTC().Format("2006-01-02T15:04:05.0000000Z")
	}
	if gs := genreMap[item.ID]; len(gs) > 0 {
		info.Genres = gs
	} else if item.SeriesID != "" {
		if gs := genreMap[item.SeriesID]; len(gs) > 0 {
			info.Genres = gs
		}
	}
	if item.Type == "Movie" || item.Type == "Episode" {
		info.MediaType = "Video"
	}
	if item.Type == "Episode" {
		if item.SeasonNum > 0 {
			info.ParentIndexNumber = item.SeasonNum
		}
		if item.EpisodeNum > 0 {
			info.IndexNumber = item.EpisodeNum
		}
		if item.SeriesID != "" {
			info.SeriesId = item.SeriesID
			if series, ok := parentMap[item.SeriesID]; ok {
				info.SeriesName = series.Name
			}
		}
		if item.SeasonID != "" {
			info.SeasonId = item.SeasonID
			if season, ok := parentMap[item.SeasonID]; ok {
				info.SeasonName = season.Name
			}
		}
	} else if item.Type == "Season" {
		if item.SeasonNum > 0 {
			info.IndexNumber = item.SeasonNum
		}
		if item.SeriesID != "" {
			info.SeriesId = item.SeriesID
			if series, ok := parentMap[item.SeriesID]; ok {
				info.SeriesName = series.Name
			}
		}
	}

	if item.ProviderIDsJSON != "" && item.ProviderIDsJSON != "{}" {
		var raw map[string]string
		if json.Unmarshal([]byte(item.ProviderIDsJSON), &raw) == nil && len(raw) > 0 {
			pids := make(map[string]string, len(raw))
			for k, v := range raw {
				if strings.TrimSpace(v) == "" {
					continue
				}
				pids[normalizeProviderKey(k)] = strings.TrimSpace(v)
			}
			if len(pids) > 0 {
				info.ProviderIds = pids
			}
		}
	}

	if pm, ok := pathMap[item.ID]; ok && pm.path != "" {
		info.Path = pm.path
		info.FileName = filepath.Base(pm.path)
		info.Container = pm.container
	} else if item.DirPath != "" {
		info.Path = item.DirPath
	}

	return info
}

func normalizeProviderKey(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "tmdb":
		return "Tmdb"
	case "imdb":
		return "Imdb"
	case "tvdb":
		return "Tvdb"
	default:
		return strings.TrimSpace(k)
	}
}

func buildUserInfo(u *model.User, serverID string) *UserInfo {
	if u == nil {
		return nil
	}
	return &UserInfo{
		Name:     u.Username,
		Id:       u.ID,
		ServerId: serverID,
	}
}

func buildUserDataInfo(ud *model.UserData) *UserDataInfo {
	if ud == nil {
		return nil
	}
	return &UserDataInfo{
		PlaybackPositionTicks: ud.PositionTicks,
		PlayCount:             ud.PlayCount,
		IsFavorite:            ud.IsFavorite,
		Played:                ud.Played,
	}
}

func buildSessionInfo(sess SessionInput, u *model.User) *SessionInfo {
	if sess.RemoteAddr == "" && sess.Client == "" && sess.DeviceName == "" && sess.DeviceID == "" {
		return nil
	}
	si := &SessionInfo{
		RemoteEndPoint:     sess.RemoteAddr,
		Client:             sess.Client,
		DeviceName:         sess.DeviceName,
		DeviceId:           sess.DeviceID,
		ApplicationVersion: sess.Version,
	}
	if u != nil {
		si.UserId = u.ID
		si.UserName = u.Username
	}
	return si
}

func formatItemLabel(info *ItemInfo) string {
	if info == nil {
		return ""
	}
	if info.Type == "Episode" {
		code := ""
		if info.ParentIndexNumber > 0 || info.IndexNumber > 0 {
			code = fmt.Sprintf("S%02dE%02d", info.ParentIndexNumber, info.IndexNumber)
		}
		parts := make([]string, 0, 3)
		if info.SeriesName != "" {
			parts = append(parts, info.SeriesName)
		}
		if code != "" {
			parts = append(parts, code)
		}
		if info.Name != "" {
			parts = append(parts, info.Name)
		}
		return strings.Join(parts, " ")
	}
	if info.ProductionYear > 0 {
		return fmt.Sprintf("%s (%d)", info.Name, info.ProductionYear)
	}
	return info.Name
}

func formatLibrarySingleTitle(info *ItemInfo, actionWord string) string {
	return fmt.Sprintf("%s：%s", actionWord, formatItemLabel(info))
}

func formatEpisodeBatchSummary(eps []model.Item) string {
	if len(eps) == 0 {
		return ""
	}
	first := eps[0]
	last := eps[len(eps)-1]
	firstCode := fmt.Sprintf("S%02dE%02d", first.SeasonNum, first.EpisodeNum)
	lastCode := fmt.Sprintf("S%02dE%02d", last.SeasonNum, last.EpisodeNum)
	if len(eps) <= 5 {
		codes := make([]string, 0, len(eps))
		for _, ep := range eps {
			codes = append(codes, fmt.Sprintf("S%02dE%02d", ep.SeasonNum, ep.EpisodeNum))
		}
		return strings.Join(codes, ", ")
	}
	return fmt.Sprintf("%s - %s（共 %d 集）", firstCode, lastCode, len(eps))
}

func taskTypeLabel(taskType string) string {
	switch taskType {
	case "scan":
		return "扫描媒体库"
	case "scan_paths":
		return "局部增量刷新"
	case "probe":
		return "媒体流探测"
	case "scrape":
		return "TMDB 刮削"
	case "extract_covers":
		return "提取影片封面"
	case "migrate_emby":
		return "Emby 数据迁移"
	case "export_mediainfo":
		return "备份媒体信息"
	case "restore_mediainfo":
		return "恢复媒体信息"
	case "scan_intro":
		return "扫描片头片尾"
	case "submit_intro_markers":
		return "共享片头片尾"
	case "refresh_recent_metadata":
		return "刷新最近入库元数据"
	case "maintain_database":
		return "数据库维护"
	default:
		return taskType
	}
}

func nowUTC() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.0000000Z")
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s != "" {
			m[s] = true
		}
	}
	return m
}

func fallbackStr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return strings.TrimSpace(s)
}

func redactURLHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return "redacted"
	}
	return u.Host
}
