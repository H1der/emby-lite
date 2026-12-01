package emby

import (
	"encoding/json"
	"net/http"
	"strings"

	"emby-lite/internal/model"
	"emby-lite/internal/scheduler"

	"github.com/gin-gonic/gin"
)

func requireAdminOrAPIKey(c *gin.Context) bool {
	p := getPrincipal(c)
	if p == nil || (!p.IsAPIKey && (p.User == nil || !p.User.IsAdmin)) {
		jsonErr(c, http.StatusForbidden, "admin required")
		return false
	}
	return true
}

// --- ScheduledTasks (Jellyfin ScheduledTasksController compat) ---

// ScheduledTasksCompat implements GET /ScheduledTasks.
func (h *Handler) ScheduledTasksCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	if h.scheduler != nil {
		tasks := h.scheduler.ListTasks()
		// Optional Jellyfin query filters: isHidden, isEnabled
		isHiddenRaw := strings.TrimSpace(queryCI(c, "isHidden"))
		isEnabledRaw := strings.TrimSpace(queryCI(c, "isEnabled"))
		if isHiddenRaw != "" || isEnabledRaw != "" {
			wantHidden := strings.EqualFold(isHiddenRaw, "true")
			wantEnabled := strings.EqualFold(isEnabledRaw, "true")
			filtered := make([]scheduler.TaskInfo, 0, len(tasks))
			for _, t := range tasks {
				if isHiddenRaw != "" && t.IsHidden != wantHidden {
					continue
				}
				if isEnabledRaw != "" && !wantEnabled {
					continue
				}
				filtered = append(filtered, t)
			}
			tasks = filtered
		}
		c.JSON(http.StatusOK, tasks)
		return
	}
	state := "Idle"
	if h.scanner.IsScanning() {
		state = "Running"
	}
	c.JSON(http.StatusOK, []gin.H{
		{
			"Name":        "Scan media library",
			"Key":         scheduler.RefreshLibraryTaskKey,
			"Id":          scheduler.RefreshLibraryTaskID,
			"State":       state,
			"Description": "Scans all media libraries for new and updated files.",
			"Category":    "Library",
			"IsHidden":    false,
			"Triggers":    scheduler.DefaultRefreshTriggers(),
		},
	})
}

// GetScheduledTaskCompat implements GET /ScheduledTasks/{taskId}.
func (h *Handler) GetScheduledTaskCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	taskID := c.Param("taskId")
	if h.scheduler != nil {
		if info, ok := h.scheduler.GetTask(taskID); ok {
			c.JSON(http.StatusOK, info)
			return
		}
	}
	jsonErr(c, http.StatusNotFound, "scheduled task not found")
}

// StartScheduledTaskCompat implements POST /ScheduledTasks/Running/{taskId}.
func (h *Handler) StartScheduledTaskCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	taskID := c.Param("taskId")
	if h.scheduler != nil && h.scheduler.StartTask(taskID) {
		c.Status(http.StatusNoContent)
		return
	}
	jsonErr(c, http.StatusNotFound, "scheduled task not found")
}

// StopScheduledTaskCompat implements DELETE /ScheduledTasks/Running/{taskId}.
func (h *Handler) StopScheduledTaskCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	taskID := c.Param("taskId")
	if h.scheduler != nil && h.scheduler.StopTask(taskID) {
		c.Status(http.StatusNoContent)
		return
	}
	jsonErr(c, http.StatusNotFound, "scheduled task not found")
}

// UpdateScheduledTaskTriggersCompat implements POST /ScheduledTasks/{taskId}/Triggers.
func (h *Handler) UpdateScheduledTaskTriggersCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	taskID := c.Param("taskId")
	var triggers []scheduler.TaskTriggerInfo
	if err := c.ShouldBindJSON(&triggers); err != nil {
		jsonErr(c, http.StatusBadRequest, err.Error())
		return
	}
	if h.scheduler == nil {
		jsonErr(c, http.StatusNotFound, "scheduled task not found")
		return
	}
	if err := h.scheduler.UpdateTriggers(taskID, triggers); err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonErr(c, http.StatusNotFound, err.Error())
		} else {
			jsonErr(c, http.StatusBadRequest, err.Error())
		}
		return
	}
	c.Status(http.StatusNoContent)
}

// --- Library Refresh & Webhook Notifications (Jellyfin LibraryController compat) ---

// RefreshLibraryCompat implements POST /Library/Refresh and POST /Items/{itemId}/Refresh.
func (h *Handler) RefreshLibraryCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	if itemID := c.Param("itemId"); itemID != "" {
		var lib model.Library
		if err := h.db.Read().Where("id = ?", itemID).First(&lib).Error; err == nil {
			h.enqueueOrScanLibrary(lib.ID, lib.Name)
			c.Status(http.StatusNoContent)
			return
		}
		if item := h.getItemByID(itemID); item != nil {
			if item.DirPath != "" && h.monitor != nil {
				h.monitor.ReportFileSystemChanged(item.DirPath)
			} else {
				h.enqueueOrScanLibrary(item.LibraryID, "")
			}
			c.Status(http.StatusNoContent)
			return
		}
		jsonErr(c, http.StatusNotFound, "item not found")
		return
	}
	h.enqueueOrScanAllLibraries("")
	c.Status(http.StatusNoContent)
}

// PhysicalPathsCompat implements GET /Library/PhysicalPaths.
func (h *Handler) PhysicalPathsCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	var libs []model.Library
	_ = h.db.Read().Where("kind <> ?", "boxsets").Order("sort_order ASC, name ASC").Find(&libs).Error
	out := make([]string, 0, len(libs))
	for _, l := range libs {
		var paths []string
		_ = json.Unmarshal([]byte(l.PathsJSON), &paths)
		for _, p := range paths {
			if t := strings.TrimSpace(p); t != "" {
				out = append(out, t)
			}
		}
	}
	c.JSON(http.StatusOK, out)
}

type mediaUpdateInfoPathDTO struct {
	Path       string `json:"Path"`
	PathLower  string `json:"path"`
	UpdateType string `json:"UpdateType"`
}

type mediaUpdateInfoDTO struct {
	Updates      []mediaUpdateInfoPathDTO `json:"Updates"`
	UpdatesLower []mediaUpdateInfoPathDTO `json:"updates"`
}

// PostUpdatedMediaCompat implements Jellyfin's POST /Library/Media/Updated.
// Accepts { "Updates": [{ "Path": "/media/...", "UpdateType": "Created|Modified|Deleted" }] }.
func (h *Handler) PostUpdatedMediaCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	var dto mediaUpdateInfoDTO
	if err := c.ShouldBindJSON(&dto); err != nil {
		jsonErr(c, http.StatusBadRequest, err.Error())
		return
	}
	updates := dto.Updates
	if len(updates) == 0 {
		updates = dto.UpdatesLower
	}
	if len(updates) == 0 {
		c.Status(http.StatusNoContent)
		return
	}

	reported := 0
	for _, u := range updates {
		p := strings.TrimSpace(u.Path)
		if p == "" {
			p = strings.TrimSpace(u.PathLower)
		}
		if p == "" {
			continue
		}
		if h.monitor != nil {
			h.monitor.ReportFileSystemChanged(p)
			reported++
		}
	}
	if reported == 0 && h.monitor == nil {
		h.enqueueOrScanAllLibraries("")
	}
	c.Status(http.StatusNoContent)
}

// PostUpdatedMoviesCompat implements Jellyfin's POST /Library/Movies/Added and /Library/Movies/Updated.
func (h *Handler) PostUpdatedMoviesCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	tmdbID := strings.TrimSpace(queryCI(c, "tmdbId"))
	imdbID := strings.TrimSpace(queryCI(c, "imdbId"))

	matchedPaths := h.findItemPathsByProviderID("Movie", map[string]string{
		"imdb": imdbID,
		"tmdb": tmdbID,
	})
	if len(matchedPaths) > 0 && h.monitor != nil {
		for _, p := range matchedPaths {
			h.monitor.ReportFileSystemChanged(p)
		}
		c.Status(http.StatusNoContent)
		return
	}
	// If the movie is brand new (not in DB yet) or no ID matched, trigger movie/mixed libraries.
	h.enqueueOrScanAllLibraries("movies")
	c.Status(http.StatusNoContent)
}

// PostUpdatedSeriesCompat implements Jellyfin's POST /Library/Series/Added and /Library/Series/Updated.
func (h *Handler) PostUpdatedSeriesCompat(c *gin.Context) {
	if !requireAdminOrAPIKey(c) {
		return
	}
	tvdbID := strings.TrimSpace(queryCI(c, "tvdbId"))
	tmdbID := strings.TrimSpace(queryCI(c, "tmdbId"))

	matchedPaths := h.findItemPathsByProviderID("Series", map[string]string{
		"tvdb": tvdbID,
		"tmdb": tmdbID,
	})
	if len(matchedPaths) > 0 && h.monitor != nil {
		for _, p := range matchedPaths {
			h.monitor.ReportFileSystemChanged(p)
		}
		c.Status(http.StatusNoContent)
		return
	}
	// If the series is brand new or no ID matched, trigger tvshows/mixed libraries.
	h.enqueueOrScanAllLibraries("tvshows")
	c.Status(http.StatusNoContent)
}

func (h *Handler) findItemPathsByProviderID(itemType string, want map[string]string) []string {
	hasWant := false
	for _, v := range want {
		if v != "" {
			hasWant = true
			break
		}
	}
	if !hasWant {
		return nil
	}
	var items []model.Item
	if err := h.db.Read().
		Select("id, dir_path, provider_ids_json").
		Where("type = ? AND soft_deleted_at IS NULL AND provider_ids_json <> ''", itemType).
		Find(&items).Error; err != nil {
		return nil
	}
	var paths []string
	seen := make(map[string]bool)
	for _, it := range items {
		if it.DirPath == "" {
			continue
		}
		var pids map[string]string
		if json.Unmarshal([]byte(it.ProviderIDsJSON), &pids) != nil {
			continue
		}
		matched := false
		for k, val := range pids {
			lk := strings.ToLower(strings.TrimSpace(k))
			if w := want[lk]; w != "" && strings.EqualFold(strings.TrimSpace(val), w) {
				matched = true
				break
			}
		}
		if matched && !seen[it.DirPath] {
			seen[it.DirPath] = true
			paths = append(paths, it.DirPath)
		}
	}
	return paths
}

func (h *Handler) enqueueOrScanLibrary(libraryID, libraryName string) {
	if h.tasks != nil {
		msg := "等待扫描媒体库"
		if strings.TrimSpace(libraryName) != "" {
			msg = "等待扫描：" + strings.TrimSpace(libraryName)
		}
		_, _, _ = h.tasks.Enqueue("scan", 10, map[string]string{"library_id": libraryID}, msg)
		return
	}
	h.scanner.ScanLibraryAsync(libraryID)
}

func (h *Handler) enqueueOrScanAllLibraries(kindFilter string) {
	var libs []model.Library
	q := h.db.Read().Where("kind <> ?", "boxsets")
	if kindFilter == "movies" {
		q = q.Where("kind IN ?", []string{"movies", "mixed"})
	} else if kindFilter == "tvshows" {
		q = q.Where("kind IN ?", []string{"tvshows", "mixed"})
	}
	if err := q.Find(&libs).Error; err != nil {
		return
	}
	for _, l := range libs {
		h.enqueueOrScanLibrary(l.ID, l.Name)
	}
}
