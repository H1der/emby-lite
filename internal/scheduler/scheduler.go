package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
	"emby-lite/internal/task"
)

const (
	RefreshLibraryTaskID  = "refresh-library"
	RefreshLibraryTaskKey = "RefreshLibrary"

	OrganizeMetadataTaskID  = "organize-metadata"
	OrganizeMetadataTaskKey = "OrganizeMetadata"

	TriggerInterval = "IntervalTrigger"
	TriggerDaily    = "DailyTrigger"
	TriggerWeekly   = "WeeklyTrigger"
	TriggerStartup  = "StartupTrigger"

	settingTriggersKey           = "scheduled_task:refresh-library:triggers"
	settingLastResultKey         = "scheduled_task:refresh-library:last_result"
	settingOrganizeTriggersKey   = "scheduled_task:organize-metadata:triggers"
	settingOrganizeLastResultKey = "scheduled_task:organize-metadata:last_result"
	settingOrganizePendingKey     = "scheduled_task:organize-metadata:pending_task"

	ticksPerSecond = int64(10_000_000)
	ticksPerHour   = 3600 * ticksPerSecond
	defaultTick    = 30 * time.Second
)

// TaskTriggerInfo mirrors Jellyfin's MediaBrowser.Model.Tasks.TaskTriggerInfo.
type TaskTriggerInfo struct {
	Type            string `json:"Type"`
	TimeOfDayTicks  *int64 `json:"TimeOfDayTicks,omitempty"`
	IntervalTicks   *int64 `json:"IntervalTicks,omitempty"`
	DayOfWeek       string `json:"DayOfWeek,omitempty"`
	MaxRuntimeTicks *int64 `json:"MaxRuntimeTicks,omitempty"`
}

// TaskResult mirrors Jellyfin's MediaBrowser.Model.Tasks.TaskResult.
type TaskResult struct {
	StartTimeUtc string `json:"StartTimeUtc"`
	EndTimeUtc   string `json:"EndTimeUtc"`
	Status       string `json:"Status"`
	Name         string `json:"Name"`
	Key          string `json:"Key"`
	Id           string `json:"Id"`
	ErrorMessage string `json:"ErrorMessage,omitempty"`
}

// TaskInfo mirrors Jellyfin's MediaBrowser.Model.Tasks.TaskInfo.
type TaskInfo struct {
	Name                      string            `json:"Name"`
	State                     string            `json:"State"`
	CurrentProgressPercentage *float64          `json:"CurrentProgressPercentage,omitempty"`
	Id                        string            `json:"Id"`
	LastExecutionResult       *TaskResult       `json:"LastExecutionResult,omitempty"`
	Triggers                  []TaskTriggerInfo `json:"Triggers"`
	Description               string            `json:"Description"`
	Category                  string            `json:"Category"`
	IsHidden                  bool              `json:"IsHidden"`
	Key                       string            `json:"Key"`
}

// Status summarizes the scheduler state for the admin UI.
type Status struct {
	Running               bool              `json:"running"`
	GlobalIntervalHours   int               `json:"global_interval_hours"`
	GlobalTriggers        []TaskTriggerInfo `json:"global_triggers"`
	LastGlobalRunAt       *time.Time        `json:"last_global_run_at,omitempty"`
	NextGlobalRunAt       *time.Time        `json:"next_global_run_at,omitempty"`
	ScheduledLibraryCount int               `json:"scheduled_library_count"`
}

// Scheduler drives both Jellyfin-compatible ScheduledTasks (RefreshMediaLibraryTask, default 12h)
// and per-library ScanSchedule intervals/daily/weekly rules.
type Scheduler struct {
	db      *database.DB
	tasks   *task.Queue
	scanner *scanner.Service

	mu            sync.Mutex
	startedAt     time.Time
	lastGlobalRun time.Time
	lastLibFired  map[string]time.Time
	startupRan    bool
	tickInterval  time.Duration
	stopCh        chan struct{}
	doneCh        chan struct{}
	running       bool
	disposed      bool

	organizeReady         bool
	organizeTaskType      string
	organizeSchedule      func() string
	organizeRunner        func(ctx context.Context, report func(progress, total int, message string)) error
	organizeGate          func() bool
	organizeIntervalHours func() int
	organizePending       map[string]time.Time
	organizeRunnerActive  int
	lastOrganizeRun       time.Time
}

func New(db *database.DB, tasks *task.Queue, scanSvc *scanner.Service) *Scheduler {
	s := &Scheduler{
		db:              db,
		tasks:           tasks,
		scanner:         scanSvc,
		startedAt:       time.Now(),
		lastLibFired:    make(map[string]time.Time),
		organizePending: make(map[string]time.Time),
		tickInterval:    defaultTick,
	}
	if res := s.loadLastResult(); res != nil {
		if t, err := time.Parse(time.RFC3339, res.EndTimeUtc); err == nil {
			s.lastGlobalRun = t
		}
	}
	if res := s.loadOrganizeLastResult(); res != nil {
		if t, err := time.Parse(time.RFC3339, res.EndTimeUtc); err == nil {
			s.lastOrganizeRun = t
		}
	}
	if tasks != nil {
		tasks.AddOnTaskFinished(s.handleOrganizeTaskFinished)
	}
	s.restoreOrganizePending()
	return s
}

type organizePendingRecord struct {
	TaskID    string `json:"task_id"`
	StartedAt string `json:"started_at"`
}

func (s *Scheduler) saveOrganizePending(taskID string, startedAt time.Time) {
	if s.db == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	raw, err := json.Marshal(organizePendingRecord{TaskID: taskID, StartedAt: startedAt.UTC().Format(time.RFC3339)})
	if err != nil {
		return
	}
	_ = s.db.SetSetting(settingOrganizePendingKey, string(raw), false)
}

func (s *Scheduler) clearOrganizePending(taskID string) {
	if s.db == nil {
		return
	}
	raw := strings.TrimSpace(s.db.GetSetting(settingOrganizePendingKey, ""))
	if raw == "" {
		return
	}
	if taskID == "" {
		_ = s.db.SetSetting(settingOrganizePendingKey, "", false)
		return
	}
	var rec organizePendingRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil || strings.TrimSpace(rec.TaskID) == taskID {
		_ = s.db.SetSetting(settingOrganizePendingKey, "", false)
	}
}

func (s *Scheduler) restoreOrganizePending() {
	if s.db == nil {
		return
	}
	raw := strings.TrimSpace(s.db.GetSetting(settingOrganizePendingKey, ""))
	if raw == "" {
		return
	}
	var rec organizePendingRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil || strings.TrimSpace(rec.TaskID) == "" {
		_ = s.db.SetSetting(settingOrganizePendingKey, "", false)
		return
	}
	if s.tasks == nil {
		_ = s.db.SetSetting(settingOrganizePendingKey, "", false)
		return
	}
	t, err := s.tasks.Get(rec.TaskID)
	if err != nil || t == nil {
		_ = s.db.SetSetting(settingOrganizePendingKey, "", false)
		return
	}
	start, err := time.Parse(time.RFC3339, rec.StartedAt)
	if err != nil || start.IsZero() {
		if t.CreatedAt.IsZero() {
			start = time.Now().UTC()
		} else {
			start = t.CreatedAt.UTC()
		}
	}
	s.mu.Lock()
	if s.organizePending == nil {
		s.organizePending = make(map[string]time.Time)
	}
	s.organizePending[t.ID] = start
	s.mu.Unlock()
	if t.Status != task.StatusPending && t.Status != task.StatusRunning {
		s.handleOrganizeTaskFinished(*t)
	}
}

// DefaultRefreshTriggers matches Jellyfin's RefreshMediaLibraryTask.GetDefaultTriggers() (every 12 hours).
func DefaultRefreshTriggers() []TaskTriggerInfo {
	interval := 12 * ticksPerHour
	return []TaskTriggerInfo{
		{
			Type:          TriggerInterval,
			IntervalTicks: &interval,
		},
	}
}

// Start launches the background scheduling loop.
func (s *Scheduler) Start() {
	s.mu.Lock()
	if s.running || s.disposed {
		s.mu.Unlock()
		return
	}
	s.running = true
	s.startedAt = time.Now()
	s.stopCh = make(chan struct{})
	s.doneCh = make(chan struct{})
	stopCh := s.stopCh
	doneCh := s.doneCh
	interval := s.tickInterval
	s.mu.Unlock()

	// Handle StartupTrigger if configured.
	s.checkStartupTriggers()

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case now := <-ticker.C:
				s.Tick(now)
			}
		}
	}()
}

// Stop halts the background scheduling loop cleanly.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return
	}
	s.disposed = true
	wasRunning := s.running
	s.running = false
	stopCh := s.stopCh
	doneCh := s.doneCh
	s.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if wasRunning && doneCh != nil {
		<-doneCh
	}
}

func (s *Scheduler) checkStartupTriggers() {
	s.mu.Lock()
	if s.startupRan {
		s.mu.Unlock()
		return
	}
	s.startupRan = true
	s.mu.Unlock()

	for _, tr := range s.loadTriggers() {
		if strings.EqualFold(tr.Type, TriggerStartup) {
			slog.Info("executing startup scheduled library refresh")
			s.triggerGlobalRefresh(time.Now(), "启动定时刷新")
			break
		}
	}
	if s.organizeConfigured() && s.organizeAutoEnabled() {
		for _, tr := range s.loadOrganizeTriggers() {
			if strings.EqualFold(tr.Type, TriggerStartup) {
				slog.Info("executing startup scheduled metatube organize")
				s.triggerOrganizeMetadata(time.Now(), "启动时 MetaTube 本地整理")
				break
			}
		}
	}
}

// Tick evaluates global scheduled task triggers and per-library ScanSchedule rules for the given instant.
// Exported so unit tests can drive deterministic time progression without waiting real minutes/hours.
func (s *Scheduler) Tick(now time.Time) {
	s.evaluateGlobalTriggers(now)
	s.evaluateLibrarySchedules(now)
	s.evaluateOrganizeMetadata(now)
}

func (s *Scheduler) evaluateGlobalTriggers(now time.Time) {
	triggers := s.loadTriggers()
	if len(triggers) == 0 {
		return
	}

	s.mu.Lock()
	lastRun := s.lastGlobalRun
	startedAt := s.startedAt
	s.mu.Unlock()

	if lastRun.IsZero() {
		lastRun = startedAt
	}

	for _, tr := range triggers {
		if triggerDue(tr, lastRun, now) {
			slog.Info("scheduled refresh trigger fired", "type", tr.Type)
			s.triggerGlobalRefresh(now, "计划任务定时扫描")
			return
		}
	}
}

func (s *Scheduler) evaluateLibrarySchedules(now time.Time) {
	if s.db == nil {
		return
	}
	var libs []model.Library
	if err := s.db.Read().Where("kind <> ? AND scan_schedule <> ''", "boxsets").Find(&libs).Error; err != nil {
		return
	}

	for _, lib := range libs {
		expr := strings.TrimSpace(lib.ScanSchedule)
		if expr == "" || strings.EqualFold(expr, "off") || strings.EqualFold(expr, "disabled") {
			continue
		}
		s.mu.Lock()
		last := s.lastLibFired[lib.ID]
		startedAt := s.startedAt
		s.mu.Unlock()

		if lib.LastScannedAt != nil && lib.LastScannedAt.After(last) {
			last = *lib.LastScannedAt
		}
		if last.IsZero() {
			last = startedAt
		}

		if libraryScheduleDue(expr, last, now) {
			s.mu.Lock()
			s.lastLibFired[lib.ID] = now
			s.mu.Unlock()

			slog.Info("per-library scheduled scan triggered", "library", lib.Name, "schedule", expr)
			s.enqueueLibraryScan(lib, "定时扫描："+lib.Name)
		}
	}
}

func (s *Scheduler) triggerGlobalRefresh(now time.Time, reason string) int {
	s.mu.Lock()
	s.lastGlobalRun = now
	s.mu.Unlock()

	queued := 0
	if s.db != nil {
		var libs []model.Library
		if err := s.db.Read().Where("kind <> ?", "boxsets").Find(&libs).Error; err == nil {
			for _, lib := range libs {
				if s.enqueueLibraryScan(lib, reason+"："+lib.Name) {
					queued++
				}
			}
		}
	}
	end := time.Now().UTC()
	s.saveLastResult(&TaskResult{
		StartTimeUtc: now.UTC().Format(time.RFC3339),
		EndTimeUtc:   end.Format(time.RFC3339),
		Status:       "Completed",
		Name:         "Scan media library",
		Key:          RefreshLibraryTaskKey,
		Id:           RefreshLibraryTaskID,
	})
	return queued
}

func (s *Scheduler) enqueueLibraryScan(lib model.Library, message string) bool {
	if s.tasks != nil {
		_, created, err := s.tasks.Enqueue("scan", 8, map[string]string{"library_id": lib.ID}, message)
		return err == nil && created
	}
	if s.scanner != nil {
		return s.scanner.ScanLibraryAsync(lib.ID)
	}
	return false
}

// ListTasks implements Jellyfin's GET /ScheduledTasks.
func (s *Scheduler) ListTasks() []TaskInfo {
	tasks := []TaskInfo{s.buildRefreshTaskInfo()}
	if s.organizeConfigured() {
		tasks = append(tasks, s.buildOrganizeTaskInfo())
	}
	return tasks
}

func isRefreshTaskID(taskID string) bool {
	id := strings.TrimSpace(taskID)
	return strings.EqualFold(id, RefreshLibraryTaskID) || strings.EqualFold(id, RefreshLibraryTaskKey)
}

func isOrganizeTaskID(taskID string) bool {
	id := strings.TrimSpace(taskID)
	return strings.EqualFold(id, OrganizeMetadataTaskID) || strings.EqualFold(id, OrganizeMetadataTaskKey)
}

// GetTask implements Jellyfin's GET /ScheduledTasks/{taskId}.
func (s *Scheduler) GetTask(taskID string) (*TaskInfo, bool) {
	if isRefreshTaskID(taskID) {
		info := s.buildRefreshTaskInfo()
		return &info, true
	}
	if isOrganizeTaskID(taskID) && s.organizeConfigured() {
		info := s.buildOrganizeTaskInfo()
		return &info, true
	}
	return nil, false
}

// StartTask implements Jellyfin's POST /ScheduledTasks/Running/{taskId}.
func (s *Scheduler) StartTask(taskID string) bool {
	if isRefreshTaskID(taskID) {
		s.triggerGlobalRefresh(time.Now(), "计划任务手动触发")
		return true
	}
	if isOrganizeTaskID(taskID) && s.organizeConfigured() {
		return s.triggerOrganizeMetadata(time.Now(), "计划任务手动触发")
	}
	return false
}

// StopTask implements Jellyfin's DELETE /ScheduledTasks/Running/{taskId}.
func (s *Scheduler) StopTask(taskID string) bool {
	if isRefreshTaskID(taskID) {
		s.cancelTaskTypes([]string{"scan", "scan_paths"})
		return true
	}
	if isOrganizeTaskID(taskID) && s.organizeConfigured() {
		s.cancelTaskTypes([]string{s.organizeTaskTypeOrDefault()})
		return true
	}
	return false
}

func (s *Scheduler) cancelTaskTypes(types []string) {
	if s.tasks == nil || s.db == nil {
		return
	}
	var active []model.BackgroundTask
	_ = s.db.Read().
		Where("type IN ? AND status IN ?", types, []string{task.StatusPending, task.StatusRunning}).
		Find(&active).Error
	for _, t := range active {
		_ = s.tasks.Cancel(t.ID)
	}
}

// UpdateTriggers implements Jellyfin's POST /ScheduledTasks/{taskId}/Triggers.
func (s *Scheduler) UpdateTriggers(taskID string, triggers []TaskTriggerInfo) error {
	settingKey := settingTriggersKey
	if isOrganizeTaskID(taskID) {
		if !s.organizeConfigured() {
			return errors.New("scheduled task not found")
		}
		settingKey = settingOrganizeTriggersKey
	} else if !isRefreshTaskID(taskID) {
		return errors.New("scheduled task not found")
	}
	if triggers == nil {
		triggers = []TaskTriggerInfo{}
	}
	for _, tr := range triggers {
		if err := validateTrigger(tr); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(triggers)
	if err != nil {
		return err
	}
	if s.db != nil {
		if err := s.db.SetSetting(settingKey, string(raw), false); err != nil {
			return err
		}
	}
	return nil
}

func (s *Scheduler) organizeConfigured() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.organizeReady
}

func (s *Scheduler) organizeTaskTypeOrDefault() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := strings.TrimSpace(s.organizeTaskType)
	if t == "" {
		t = "metatube_organize"
	}
	return t
}

// SetOrganizeMetadataSource wires the MetaTube organize task into the scheduler.
// The schedule callback returns the configured OrganizeMetadataSchedule expression
// (empty/off disables automatic runs).
func (s *Scheduler) SetOrganizeMetadataSource(taskType string, schedule func() string) {
	if s == nil {
		return
	}
	if strings.TrimSpace(taskType) == "" {
		taskType = "metatube_organize"
	}
	s.mu.Lock()
	s.organizeTaskType = taskType
	s.organizeSchedule = schedule
	s.organizeReady = true
	s.mu.Unlock()
}

// SetOrganizeMetadataRunner optionally supplies a direct runner used when no
// task queue is available (tests or standalone scheduler use).
func (s *Scheduler) SetOrganizeMetadataRunner(fn func(ctx context.Context, report func(progress, total int, message string)) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.organizeRunner = fn
	s.mu.Unlock()
}

// SetOrganizeMetadataGate supplies the runtime enable predicate for automatic
// OrganizeMetadata scheduling (plugin enabled AND feature switch enabled).
func (s *Scheduler) SetOrganizeMetadataGate(fn func() bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.organizeGate = fn
	s.mu.Unlock()
}

// SetOrganizeMetadataIntervalHours supplies the fallback interval used when the
// schedule expression is empty.
func (s *Scheduler) SetOrganizeMetadataIntervalHours(fn func() int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.organizeIntervalHours = fn
	s.mu.Unlock()
}

// SyncOrganizeMetadataTriggers refreshes the stored ScheduledTasks triggers from
// the current MetaTube config schedule expression.
func (s *Scheduler) SyncOrganizeMetadataTriggers() error {
	if !s.organizeConfigured() {
		return nil
	}
	triggers := s.derivedOrganizeTriggers()
	raw, err := json.Marshal(triggers)
	if err != nil {
		return err
	}
	if s.db != nil {
		return s.db.SetSetting(settingOrganizeTriggersKey, string(raw), false)
	}
	return nil
}

// EnsureOrganizeMetadataTriggers initializes default triggers on startup only
// when no persisted trigger configuration exists yet. Existing triggers (even a
// user-cleared empty list) are treated as authoritative.
func (s *Scheduler) EnsureOrganizeMetadataTriggers() error {
	if !s.organizeConfigured() {
		return nil
	}
	if s.db != nil {
		if raw := strings.TrimSpace(s.db.GetSetting(settingOrganizeTriggersKey, "")); raw != "" {
			var triggers []TaskTriggerInfo
			if err := json.Unmarshal([]byte(raw), &triggers); err == nil {
				return nil
			}
		}
	}
	return s.SyncOrganizeMetadataTriggers()
}

func (s *Scheduler) derivedOrganizeTriggers() []TaskTriggerInfo {
	s.mu.Lock()
	fn := s.organizeSchedule
	intervalFn := s.organizeIntervalHours
	s.mu.Unlock()
	if fn == nil {
		return nil
	}
	expr := strings.TrimSpace(fn())
	if expr == "" {
		if intervalFn != nil {
			if hours := intervalFn(); hours > 0 {
				ticks := int64(hours) * ticksPerHour
				return []TaskTriggerInfo{{Type: TriggerInterval, IntervalTicks: &ticks}}
			}
		}
		return nil
	}
	if strings.EqualFold(expr, "off") || strings.EqualFold(expr, "disabled") {
		return nil
	}
	lower := strings.ToLower(expr)
	if strings.HasPrefix(lower, "daily:") {
		h, m, err := parseHHMM(expr[len("daily:"):])
		if err != nil {
			return nil
		}
		ticks := int64(h*3600+m*60) * ticksPerSecond
		return []TaskTriggerInfo{{Type: TriggerDaily, TimeOfDayTicks: &ticks}}
	}
	if strings.HasPrefix(lower, "weekly:") {
		parts := strings.SplitN(expr[len("weekly:"):], ":", 2)
		if len(parts) != 2 {
			return nil
		}
		if _, ok := parseWeekday(parts[0]); !ok {
			return nil
		}
		h, m, err := parseHHMM(parts[1])
		if err != nil {
			return nil
		}
		ticks := int64(h*3600+m*60) * ticksPerSecond
		return []TaskTriggerInfo{{Type: TriggerWeekly, DayOfWeek: strings.TrimSpace(parts[0]), TimeOfDayTicks: &ticks}}
	}
	d, err := time.ParseDuration(expr)
	if err != nil || d <= 0 {
		return nil
	}
	ticks := int64(d / (100 * time.Nanosecond))
	return []TaskTriggerInfo{{Type: TriggerInterval, IntervalTicks: &ticks}}
}

func (s *Scheduler) loadOrganizeTriggers() []TaskTriggerInfo {
	if s.db != nil {
		if raw := strings.TrimSpace(s.db.GetSetting(settingOrganizeTriggersKey, "")); raw != "" {
			var triggers []TaskTriggerInfo
			if err := json.Unmarshal([]byte(raw), &triggers); err == nil {
				return triggers
			}
		}
	}
	return s.derivedOrganizeTriggers()
}

func (s *Scheduler) evaluateOrganizeMetadata(now time.Time) {
	if !s.organizeAutoEnabled() {
		return
	}
	triggers := s.loadOrganizeTriggers()
	if len(triggers) == 0 {
		return
	}
	s.mu.Lock()
	lastRun := s.lastOrganizeRun
	startedAt := s.startedAt
	s.mu.Unlock()
	if lastRun.IsZero() {
		lastRun = startedAt
	}
	for _, tr := range triggers {
		if triggerDue(tr, lastRun, now) {
			slog.Info("scheduled metatube organize trigger fired", "type", tr.Type)
			s.triggerOrganizeMetadata(now, "MetaTube 计划任务定时整理")
			return
		}
	}
}

func (s *Scheduler) organizeAutoEnabled() bool {
	if !s.organizeConfigured() {
		return false
	}
	s.mu.Lock()
	gate := s.organizeGate
	s.mu.Unlock()
	return gate == nil || gate()
}

func (s *Scheduler) triggerOrganizeMetadata(now time.Time, reason string) bool {
	s.mu.Lock()
	runner := s.organizeRunner
	s.mu.Unlock()

	if s.tasks != nil {
		taskType := s.organizeTaskTypeOrDefault()
		t, created, err := s.tasks.Enqueue(taskType, 4, map[string]any{}, reason)
		if err != nil || !created || t == nil {
			return false
		}
		s.mu.Lock()
		if s.organizePending == nil {
			s.organizePending = make(map[string]time.Time)
		}
		s.organizePending[t.ID] = now
		s.mu.Unlock()
		s.saveOrganizePending(t.ID, now)
		// The worker may finish the task before the pending entry is stored.
		if cur, getErr := s.tasks.Get(t.ID); getErr == nil && cur != nil &&
			cur.Status != task.StatusPending && cur.Status != task.StatusRunning {
			s.handleOrganizeTaskFinished(*cur)
		}
		return true
	}

	if runner != nil {
		s.mu.Lock()
		s.organizeRunnerActive++
		s.mu.Unlock()
		go func() {
			err := runner(context.Background(), func(progress, total int, message string) {})
			s.mu.Lock()
			if s.organizeRunnerActive > 0 {
				s.organizeRunnerActive--
			}
			s.mu.Unlock()
			status := "Completed"
			errMsg := ""
			if err != nil {
				if errors.Is(err, context.Canceled) {
					status = "Cancelled"
				} else {
					status = "Failed"
					errMsg = err.Error()
				}
			}
			s.finalizeOrganizeRun(now, status, errMsg, time.Now().UTC())
		}()
		return true
	}
	return false
}

func (s *Scheduler) handleOrganizeTaskFinished(t model.BackgroundTask) {
	if t.Type != s.organizeTaskTypeOrDefault() {
		return
	}
	s.mu.Lock()
	start, ok := s.organizePending[t.ID]
	if ok {
		delete(s.organizePending, t.ID)
	}
	s.mu.Unlock()
	if !ok {
		if s.db != nil {
			raw := strings.TrimSpace(s.db.GetSetting(settingOrganizePendingKey, ""))
			var rec organizePendingRecord
			if raw != "" && json.Unmarshal([]byte(raw), &rec) == nil &&
				strings.TrimSpace(rec.TaskID) == t.ID {
				if parsed, err := time.Parse(time.RFC3339, rec.StartedAt); err == nil {
					start = parsed
				} else if !t.CreatedAt.IsZero() {
					start = t.CreatedAt.UTC()
				}
				ok = true
			}
		}
	}
	if !ok {
		return
	}
	s.clearOrganizePending(t.ID)
	status := "Failed"
	errMsg := strings.TrimSpace(t.Error)
	switch t.Status {
	case task.StatusCompleted:
		status = "Completed"
	case task.StatusFailed:
		status = "Failed"
	case task.StatusCancelled:
		status = "Cancelled"
	}
	end := time.Now().UTC()
	if t.FinishedAt != nil {
		end = t.FinishedAt.UTC()
	}
	s.finalizeOrganizeRun(start, status, errMsg, end)
}

func (s *Scheduler) finalizeOrganizeRun(start time.Time, status, errMsg string, end time.Time) {
	if end.IsZero() {
		end = time.Now().UTC()
	}
	s.mu.Lock()
	s.lastOrganizeRun = end
	s.mu.Unlock()
	s.saveOrganizeLastResult(&TaskResult{
		StartTimeUtc: start.UTC().Format(time.RFC3339),
		EndTimeUtc:   end.UTC().Format(time.RFC3339),
		Status:       status,
		ErrorMessage: errMsg,
		Name:         "Organize metadata",
		Key:          OrganizeMetadataTaskKey,
		Id:           OrganizeMetadataTaskID,
	})
}

func (s *Scheduler) buildOrganizeTaskInfo() TaskInfo {
	taskType := s.organizeTaskTypeOrDefault()
	state := "Idle"
	var progressPtr *float64
	s.mu.Lock()
	runnerActive := s.organizeRunnerActive > 0
	s.mu.Unlock()
	if (s.tasks != nil && s.tasks.HasActive(taskType)) || runnerActive {
		state = "Running"
		if s.tasks != nil && s.db != nil {
			var t model.BackgroundTask
			if err := s.db.Read().
				Where("type = ? AND status = ?", taskType, task.StatusRunning).
				Order("started_at DESC").First(&t).Error; err == nil && t.Total > 0 {
				pct := float64(t.Progress) * 100.0 / float64(t.Total)
				if pct > 100 {
					pct = 100
				}
				progressPtr = &pct
			}
		}
	}
	return TaskInfo{
		Name:                      "Organize metadata",
		State:                     state,
		CurrentProgressPercentage: progressPtr,
		Id:                        OrganizeMetadataTaskID,
		LastExecutionResult:       s.loadOrganizeLastResult(),
		Triggers:                  s.loadOrganizeTriggers(),
		Description:               "Applies MetaTube substitution tables to existing library metadata locally without remote scraping.",
		Category:                  "Metadata",
		IsHidden:                  false,
		Key:                       OrganizeMetadataTaskKey,
	}
}

func (s *Scheduler) loadOrganizeLastResult() *TaskResult {
	if s.db == nil {
		return nil
	}
	raw := strings.TrimSpace(s.db.GetSetting(settingOrganizeLastResultKey, ""))
	if raw == "" {
		return nil
	}
	var res TaskResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return nil
	}
	return &res
}

func (s *Scheduler) saveOrganizeLastResult(res *TaskResult) {
	if s.db == nil || res == nil {
		return
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return
	}
	_ = s.db.SetSetting(settingOrganizeLastResultKey, string(raw), false)
}

// SetGlobalIntervalHours is a convenience helper for the Admin UI settings page:
// hours <= 0 disables the global interval trigger; hours > 0 sets a single IntervalTrigger.
func (s *Scheduler) SetGlobalIntervalHours(hours int) error {
	if hours <= 0 {
		return s.UpdateTriggers(RefreshLibraryTaskID, []TaskTriggerInfo{})
	}
	if hours > 24*30 {
		return errors.New("interval hours out of range")
	}
	ticks := int64(hours) * ticksPerHour
	return s.UpdateTriggers(RefreshLibraryTaskID, []TaskTriggerInfo{
		{
			Type:          TriggerInterval,
			IntervalTicks: &ticks,
		},
	})
}

// Status returns a summary of the scheduler for the admin UI.
func (s *Scheduler) Status() Status {
	triggers := s.loadTriggers()
	hours := 0
	for _, tr := range triggers {
		if strings.EqualFold(tr.Type, TriggerInterval) && tr.IntervalTicks != nil && *tr.IntervalTicks > 0 {
			hours = int(*tr.IntervalTicks / ticksPerHour)
			break
		}
	}
	s.mu.Lock()
	running := s.running && !s.disposed
	lastRun := s.lastGlobalRun
	startedAt := s.startedAt
	s.mu.Unlock()

	var lastPtr *time.Time
	if !lastRun.IsZero() {
		u := lastRun.UTC()
		lastPtr = &u
	}
	refBase := lastRun
	if refBase.IsZero() {
		refBase = startedAt
	}
	nextPtr := computeNextGlobalRun(triggers, refBase, time.Now())

	var libCount int64
	if s.db != nil {
		s.db.Read().Model(&model.Library{}).
			Where("kind <> ? AND scan_schedule <> '' AND scan_schedule <> 'off'", "boxsets").
			Count(&libCount)
	}
	return Status{
		Running:               running,
		GlobalIntervalHours:   hours,
		GlobalTriggers:        triggers,
		LastGlobalRunAt:       lastPtr,
		NextGlobalRunAt:       nextPtr,
		ScheduledLibraryCount: int(libCount),
	}
}

func (s *Scheduler) buildRefreshTaskInfo() TaskInfo {
	state := "Idle"
	var progressPtr *float64
	if (s.scanner != nil && s.scanner.IsScanning()) || (s.tasks != nil && (s.tasks.HasActive("scan") || s.tasks.HasActive("scan_paths"))) {
		state = "Running"
		if s.db != nil {
			var t model.BackgroundTask
			if err := s.db.Read().
				Where("type IN ? AND status = ?", []string{"scan", "scan_paths"}, task.StatusRunning).
				Order("started_at DESC").First(&t).Error; err == nil && t.Total > 0 {
				pct := float64(t.Progress) * 100.0 / float64(t.Total)
				if pct > 100 {
					pct = 100
				}
				progressPtr = &pct
			}
		}
	}
	return TaskInfo{
		Name:                      "Scan media library",
		State:                     state,
		CurrentProgressPercentage: progressPtr,
		Id:                        RefreshLibraryTaskID,
		LastExecutionResult:       s.loadLastResult(),
		Triggers:                  s.loadTriggers(),
		Description:               "Scans all media libraries for new and updated files.",
		Category:                  "Library",
		IsHidden:                  false,
		Key:                       RefreshLibraryTaskKey,
	}
}

func (s *Scheduler) loadTriggers() []TaskTriggerInfo {
	if s.db == nil {
		return DefaultRefreshTriggers()
	}
	raw := strings.TrimSpace(s.db.GetSetting(settingTriggersKey, ""))
	if raw == "" {
		return DefaultRefreshTriggers()
	}
	var triggers []TaskTriggerInfo
	if err := json.Unmarshal([]byte(raw), &triggers); err != nil {
		return DefaultRefreshTriggers()
	}
	return triggers
}

func (s *Scheduler) loadLastResult() *TaskResult {
	if s.db == nil {
		return nil
	}
	raw := strings.TrimSpace(s.db.GetSetting(settingLastResultKey, ""))
	if raw == "" {
		return nil
	}
	var res TaskResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return nil
	}
	return &res
}

func (s *Scheduler) saveLastResult(res *TaskResult) {
	if s.db == nil || res == nil {
		return
	}
	if raw, err := json.Marshal(res); err == nil {
		_ = s.db.SetSetting(settingLastResultKey, string(raw), false)
	}
}

func validateTrigger(tr TaskTriggerInfo) error {
	switch tr.Type {
	case TriggerInterval:
		if tr.IntervalTicks == nil || *tr.IntervalTicks < 60*ticksPerSecond {
			return errors.New("IntervalTrigger requires IntervalTicks >= 60s")
		}
	case TriggerDaily:
		if tr.TimeOfDayTicks == nil || *tr.TimeOfDayTicks < 0 || *tr.TimeOfDayTicks >= 24*ticksPerHour {
			return errors.New("DailyTrigger requires valid TimeOfDayTicks (0..24h)")
		}
	case TriggerWeekly:
		if tr.TimeOfDayTicks == nil || *tr.TimeOfDayTicks < 0 || *tr.TimeOfDayTicks >= 24*ticksPerHour {
			return errors.New("WeeklyTrigger requires valid TimeOfDayTicks (0..24h)")
		}
		if _, ok := parseWeekday(tr.DayOfWeek); !ok {
			return errors.New("WeeklyTrigger requires valid DayOfWeek")
		}
	case TriggerStartup:
		return nil
	default:
		return fmt.Errorf("unsupported trigger type: %s", tr.Type)
	}
	return nil
}

func triggerDue(tr TaskTriggerInfo, lastRun, now time.Time) bool {
	switch tr.Type {
	case TriggerInterval:
		if tr.IntervalTicks == nil || *tr.IntervalTicks <= 0 {
			return false
		}
		interval := time.Duration(*tr.IntervalTicks) * 100 * time.Nanosecond
		return !now.Before(lastRun.Add(interval))
	case TriggerDaily:
		if tr.TimeOfDayTicks == nil {
			return false
		}
		targetToday := dayTimeOfDay(now, *tr.TimeOfDayTicks)
		return !now.Before(targetToday) && lastRun.Before(targetToday)
	case TriggerWeekly:
		if tr.TimeOfDayTicks == nil {
			return false
		}
		wd, ok := parseWeekday(tr.DayOfWeek)
		if !ok || now.Weekday() != wd {
			return false
		}
		targetToday := dayTimeOfDay(now, *tr.TimeOfDayTicks)
		return !now.Before(targetToday) && lastRun.Before(targetToday)
	default:
		return false
	}
}

func computeNextGlobalRun(triggers []TaskTriggerInfo, lastRun, now time.Time) *time.Time {
	var earliest time.Time
	for _, tr := range triggers {
		var cand time.Time
		switch tr.Type {
		case TriggerInterval:
			if tr.IntervalTicks == nil || *tr.IntervalTicks <= 0 {
				continue
			}
			interval := time.Duration(*tr.IntervalTicks) * 100 * time.Nanosecond
			cand = lastRun.Add(interval)
			if cand.Before(now) {
				cand = now
			}
		case TriggerDaily:
			if tr.TimeOfDayTicks == nil {
				continue
			}
			cand = dayTimeOfDay(now, *tr.TimeOfDayTicks)
			if !cand.After(now) {
				cand = cand.AddDate(0, 0, 1)
			}
		case TriggerWeekly:
			if tr.TimeOfDayTicks == nil {
				continue
			}
			wd, ok := parseWeekday(tr.DayOfWeek)
			if !ok {
				continue
			}
			daysAhead := (int(wd) - int(now.Weekday()) + 7) % 7
			cand = dayTimeOfDay(now.AddDate(0, 0, daysAhead), *tr.TimeOfDayTicks)
			if !cand.After(now) {
				cand = cand.AddDate(0, 0, 7)
			}
		default:
			continue
		}
		if !cand.IsZero() && (earliest.IsZero() || cand.Before(earliest)) {
			earliest = cand
		}
	}
	if earliest.IsZero() {
		return nil
	}
	u := earliest.UTC()
	return &u
}

// ValidateSchedule checks whether a per-library ScanSchedule string is valid.
// Supported formats: "", "off", "15m", "1h", "6h", "12h", "24h", "daily:03:00", "weekly:Sun:04:00".
func ValidateSchedule(expr string) error {
	s := strings.TrimSpace(expr)
	if s == "" || strings.EqualFold(s, "off") || strings.EqualFold(s, "disabled") {
		return nil
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "daily:") {
		_, _, err := parseHHMM(s[len("daily:"):])
		return err
	}
	if strings.HasPrefix(lower, "weekly:") {
		parts := strings.SplitN(s[len("weekly:"):], ":", 2)
		if len(parts) != 2 {
			return errors.New("weekly schedule must be weekly:Day:HH:MM")
		}
		if _, ok := parseWeekday(parts[0]); !ok {
			return fmt.Errorf("invalid weekday: %s", parts[0])
		}
		_, _, err := parseHHMM(parts[1])
		return err
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid scan_schedule %q: expected duration (e.g. 1h, 6h) or daily:HH:MM", expr)
	}
	if d < 5*time.Minute {
		return errors.New("scan_schedule interval must be at least 5m")
	}
	return nil
}

func libraryScheduleDue(expr string, lastRun, now time.Time) bool {
	s := strings.TrimSpace(expr)
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "daily:") {
		h, m, err := parseHHMM(s[len("daily:"):])
		if err != nil {
			return false
		}
		target := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
		return !now.Before(target) && lastRun.Before(target)
	}
	if strings.HasPrefix(lower, "weekly:") {
		parts := strings.SplitN(s[len("weekly:"):], ":", 2)
		if len(parts) != 2 {
			return false
		}
		wd, ok := parseWeekday(parts[0])
		if !ok || now.Weekday() != wd {
			return false
		}
		h, m, err := parseHHMM(parts[1])
		if err != nil {
			return false
		}
		target := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
		return !now.Before(target) && lastRun.Before(target)
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return false
	}
	return !now.Before(lastRun.Add(d))
}

func dayTimeOfDay(ref time.Time, ticks int64) time.Time {
	secs := ticks / ticksPerSecond
	h := int(secs / 3600)
	m := int((secs % 3600) / 60)
	sec := int(secs % 60)
	return time.Date(ref.Year(), ref.Month(), ref.Day(), h, m, sec, 0, ref.Location())
}

func parseHHMM(v string) (int, int, error) {
	parts := strings.Split(strings.TrimSpace(v), ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid time %q, expected HH:MM", v)
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("invalid time %q, expected 00:00..23:59", v)
	}
	return h, m, nil
}

func parseWeekday(s string) (time.Weekday, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "sun", "sunday":
		return time.Sunday, true
	case "mon", "monday":
		return time.Monday, true
	case "tue", "tues", "tuesday":
		return time.Tuesday, true
	case "wed", "wednesday":
		return time.Wednesday, true
	case "thu", "thur", "thurs", "thursday":
		return time.Thursday, true
	case "fri", "friday":
		return time.Friday, true
	case "sat", "saturday":
		return time.Saturday, true
	default:
		return time.Sunday, false
	}
}
