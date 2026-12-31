package model

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PermissionGroup defines reusable user access policies.
type PermissionGroup struct {
	ID                   string    `gorm:"primaryKey;size:64" json:"id"`
	Name                 string    `gorm:"uniqueIndex;size:128;not null" json:"name"`
	Description          string    `gorm:"size:512" json:"description"`
	AllowPlayback        bool      `gorm:"default:true;not null" json:"allow_playback"`
	AllowDownload        bool      `gorm:"default:false;not null" json:"allow_download"`
	MaxDevices           int       `gorm:"default:0;not null" json:"max_devices"`            // 0 = unlimited
	MaxConcurrentStreams int       `gorm:"default:0;not null" json:"max_concurrent_streams"` // 0 = unlimited
	CanViewHidden        bool      `gorm:"default:false;not null" json:"can_view_hidden"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// User represents an Emby-compatible user account.
type User struct {
	ID                string     `gorm:"primaryKey;size:64" json:"id"`
	Username          string     `gorm:"uniqueIndex;size:128;not null" json:"username"`
	DisplayName       string     `gorm:"size:128" json:"display_name"`
	PasswordHash      string     `gorm:"size:512;not null" json:"-"`
	IsAdmin           bool       `gorm:"default:false;not null" json:"is_admin"`
	IsPrimaryAdmin    bool       `gorm:"default:false;not null" json:"is_primary_admin"`
	PermissionGroupID string     `gorm:"size:64;index" json:"permission_group_id"`
	AllowPlayback     *bool      `json:"allow_playback"`
	CanDownload       *bool      `json:"can_download"`
	MaxDevices        int        `gorm:"default:0;not null" json:"max_devices"`
	CanViewHidden     *bool      `json:"can_view_hidden"`
	Disabled          bool       `gorm:"default:false;not null" json:"disabled"`
	ExpiresAt         *time.Time `json:"expires_at"`
	LastLoginAt       *time.Time `json:"last_login_at"`
	DataRevision      string     `gorm:"size:64;default:''" json:"-"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

type GroupLibrary struct {
	GroupID   string `gorm:"primaryKey;size:64"`
	LibraryID string `gorm:"primaryKey;size:64"`
}

type UserLibrary struct {
	UserID    string `gorm:"primaryKey;size:64"`
	LibraryID string `gorm:"primaryKey;size:64"`
}

type Token struct {
	ID         string    `gorm:"primaryKey;size:64"`
	TokenHash  string    `gorm:"uniqueIndex;size:128;not null"`
	UserID     string    `gorm:"size:64;index;not null"`
	DeviceID   string    `gorm:"size:128;index"`
	DeviceName string    `gorm:"size:128"`
	Client     string    `gorm:"size:128"`
	Version    string    `gorm:"size:64"`
	IP         string    `gorm:"size:64"`
	ExpiresAt  time.Time `gorm:"index;not null"`
	LastUsedAt time.Time
	CreatedAt  time.Time
}

type APIKey struct {
	ID        string    `gorm:"primaryKey;size:64" json:"id"`
	Name      string    `gorm:"size:128;not null" json:"name"`
	KeyHash   string    `gorm:"uniqueIndex;size:128;not null" json:"-"`
	CreatedBy string    `gorm:"size:64" json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

type UserDevice struct {
	UserID      string    `gorm:"primaryKey;size:64" json:"user_id"`
	DeviceID    string    `gorm:"primaryKey;size:128" json:"device_id"`
	DeviceName  string    `gorm:"size:128" json:"device_name"`
	Client      string    `gorm:"size:128" json:"client"`
	IP          string    `gorm:"size:64" json:"ip"`
	Blocked     bool      `gorm:"default:false;not null" json:"blocked"`
	FirstSeenAt time.Time `json:"first_seen_at"`
	LastSeenAt  time.Time `json:"last_seen_at"`
}

type UserAvatar struct {
	UserID    string `gorm:"primaryKey;size:64"`
	Mime      string `gorm:"size:64;not null"`
	Data      []byte `gorm:"not null"`
	Revision  string `gorm:"size:64"`
	UpdatedAt time.Time
}

// Library represents a physical media library with one or more root paths.
type Library struct {
	ID                    string     `gorm:"primaryKey;size:64" json:"id"`
	Name                  string     `gorm:"size:128;not null" json:"name"`
	Kind                  string     `gorm:"size:32;not null" json:"kind"` // movies | tvshows | mixed | boxsets
	PathsJSON             string     `gorm:"type:text;not null" json:"-"`
	Hidden                bool       `gorm:"default:false;not null" json:"hidden"`
	ShowInMyMedia         bool       `gorm:"default:true;not null" json:"show_in_my_media"`
	ShowInResume          bool       `gorm:"default:true;not null" json:"show_in_resume"`
	ShowInNextUp          bool       `gorm:"default:true;not null" json:"show_in_next_up"`
	ShowInSidebar         bool       `gorm:"default:true;not null" json:"show_in_sidebar"`
	ShowInLatest          bool       `gorm:"default:true;not null" json:"show_in_latest"`
	AutoMergeVersions     bool       `gorm:"default:true;not null" json:"auto_merge_versions"`
	AutoGroupSeries       bool       `gorm:"default:true;not null" json:"auto_group_series"`
	SortOrder             int        `gorm:"default:0;not null" json:"sort_order"`
	EnableRealtimeMonitor bool       `gorm:"default:true;not null" json:"enable_realtime_monitor"`
	ScanSchedule          string     `gorm:"size:64" json:"scan_schedule"`
	MetadataOptionsJSON   string     `gorm:"type:text" json:"-"`
	CoverRevision         string     `gorm:"size:64" json:"cover_revision"`
	Status                string     `gorm:"size:32;default:idle" json:"status"`
	LastError             string     `gorm:"type:text" json:"last_error"`
	ItemCount             int64      `gorm:"default:0" json:"item_count"`
	LastScannedAt         *time.Time `json:"last_scanned_at"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

type VirtualLibrary struct {
	ID            string    `gorm:"primaryKey;size:64" json:"id"`
	Name          string    `gorm:"size:128;not null" json:"name"`
	RuleJSON      string    `gorm:"type:text;not null" json:"rule_json"`
	SortOrder     int       `gorm:"default:0;not null" json:"sort_order"`
	Enabled       bool      `gorm:"default:true;not null" json:"enabled"`
	CoverRevision string    `gorm:"size:64" json:"cover_revision"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type LibraryCover struct {
	LibraryID  string    `gorm:"primaryKey;size:64"`
	Kind       string    `gorm:"size:32;not null"` // custom | collage
	Mime       string    `gorm:"size:64;not null"`
	Data       []byte    `gorm:"not null"`
	Revision   string    `gorm:"size:64;not null"`
	SourceHash string    `gorm:"size:64"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Item represents a Movie, Series, Season, Episode, or Folder.
type Item struct {
	ID                      string     `gorm:"primaryKey;size:64" json:"id"`
	LibraryID               string     `gorm:"size:64;index:idx_items_lib_type;not null" json:"library_id"`
	ParentID                string     `gorm:"size:64;index" json:"parent_id"`
	SeriesID                string     `gorm:"size:64;index" json:"series_id"`
	SeasonID                string     `gorm:"size:64;index" json:"season_id"`
	Type                    string     `gorm:"size:32;index:idx_items_lib_type;not null" json:"type"` // Movie | Series | Season | Episode | Folder | BoxSet
	Name                    string     `gorm:"size:512;index;not null" json:"name"`
	OriginalName            string     `gorm:"size:512" json:"original_name"`
	SortName                string     `gorm:"size:512;index" json:"sort_name"`
	PinyinInitials          string     `gorm:"size:256;index" json:"pinyin_initials"`
	Overview                string     `gorm:"type:text" json:"overview"`
	Tagline                 string     `gorm:"size:512" json:"tagline"`
	Year                    int        `gorm:"index" json:"year"`
	PremiereDate            string     `gorm:"size:32" json:"premiere_date"` // YYYY-MM-DD
	SeasonNum               int        `gorm:"index" json:"season_num"`
	EpisodeNum              int        `gorm:"index" json:"episode_num"`
	CommunityRating         float64    `json:"community_rating"`
	OfficialRating          string     `gorm:"size:32" json:"official_rating"`
	RuntimeTicks            int64      `json:"runtime_ticks"`
	CriticRating            float64    `json:"critic_rating"`
	CustomRating            string     `gorm:"size:64" json:"custom_rating"`
	ProductionLocationsJSON string     `gorm:"type:text" json:"-"`
	Status                  string     `gorm:"size:32" json:"status"`
	DisplayOrder            int        `gorm:"default:0" json:"display_order"`
	IsFolder                bool       `gorm:"default:false;not null" json:"is_folder"`
	ProviderIDsJSON         string     `gorm:"type:text" json:"provider_ids_json"`
	StudiosJSON             string     `gorm:"type:text" json:"studios_json"`
	DirPath                 string     `gorm:"size:1024;index" json:"dir_path"`
	ScanKey                 string     `gorm:"size:1024;uniqueIndex" json:"scan_key"`
	RandomKey               string     `gorm:"size:32;index" json:"random_key"`
	DisableAutoMerge        bool       `gorm:"default:false;not null" json:"disable_auto_merge"`
	CollectionName          string     `gorm:"size:512" json:"collection_name"`
	CollectionTmdbID        string     `gorm:"column:collection_tmdb_id;size:32" json:"collection_tmdb_id"`
	AddedAt                 time.Time  `gorm:"index;not null" json:"added_at"`
	SoftDeletedAt           *time.Time `gorm:"index" json:"soft_deleted_at"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

// MediaSource represents a concrete playable media file or STRM source for an Item (supports multi-version).
type MediaSource struct {
	ID           string     `gorm:"primaryKey;size:64" json:"id"`
	ItemID       string     `gorm:"size:64;index;not null" json:"item_id"`
	SourceType   string     `gorm:"size:16;not null" json:"source_type"` // local | strm
	Path         string     `gorm:"size:1024;index;not null" json:"path"`
	StrmURL      string     `gorm:"type:text" json:"strm_url"`
	FileSize     int64      `json:"file_size"`
	FileMtime    int64      `json:"file_mtime"`
	Fingerprint  string     `gorm:"size:128;index" json:"fingerprint"`
	VersionLabel string     `gorm:"size:128" json:"version_label"`
	Container    string     `gorm:"size:32" json:"container"`
	VideoCodec   string     `gorm:"size:32" json:"video_codec"`
	Width        int        `json:"width"`
	Height       int        `json:"height"`
	HDRType      string     `gorm:"size:32" json:"hdr_type"`
	DurationSecs float64    `json:"duration_secs"`
	Bitrate      int64      `json:"bitrate"`
	ProbeJSON    string     `gorm:"type:text" json:"probe_json"`
	ProbedAt     *time.Time `json:"probed_at"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type MediaSubtitle struct {
	ID            string    `gorm:"primaryKey;size:64" json:"id"`
	MediaSourceID string    `gorm:"size:64;index;not null" json:"media_source_id"`
	ItemID        string    `gorm:"size:64;index;not null" json:"item_id"`
	StreamIndex   int       `json:"stream_index"`
	IsExternal    bool      `gorm:"default:true;not null" json:"is_external"`
	Path          string    `gorm:"size:1024" json:"path"`
	Language      string    `gorm:"size:32" json:"language"`
	Title         string    `gorm:"size:128" json:"title"`
	Codec         string    `gorm:"size:32" json:"codec"`
	IsDefault     bool      `gorm:"default:false" json:"is_default"`
	IsForced      bool      `gorm:"default:false" json:"is_forced"`
	CreatedAt     time.Time `json:"created_at"`
}

type ItemGenre struct {
	ItemID string `gorm:"primaryKey;size:64"`
	Genre  string `gorm:"primaryKey;size:128;index"`
}

type ItemTag struct {
	ItemID string `gorm:"primaryKey;size:64"`
	Tag    string `gorm:"primaryKey;size:128;index"`
}

type Person struct {
	ID                      string    `gorm:"primaryKey;size:64" json:"id"`
	Name                    string    `gorm:"size:256;index;not null" json:"name"`
	TMDBID                  string    `gorm:"size:64;index" json:"tmdb_id"`
	ThumbPath               string    `gorm:"size:1024" json:"thumb_path"`
	Overview                string    `gorm:"column:overview;type:text" json:"overview"`
	PremiereDate            string    `gorm:"column:premiere_date;size:64" json:"premiere_date"`
	ProductionLocationsJSON string    `gorm:"column:production_locations_json;type:text" json:"production_locations_json"`
	ProviderIDsJSON         string    `gorm:"column:provider_ids_json;type:text" json:"provider_ids_json"`
	MetadataSource          string    `gorm:"column:metadata_source;size:64" json:"metadata_source"`
	UpdatedAt               time.Time `json:"updated_at"`
}

type ItemPerson struct {
	ItemID   string `gorm:"primaryKey;size:64"`
	PersonID string `gorm:"primaryKey;size:64;index"`
	RoleType string `gorm:"primaryKey;size:32"` // Actor | Director | Writer | Producer | GuestStar | Composer | ...
	RoleName string `gorm:"size:256"`
	SortIdx  int    `gorm:"default:0"`
}

type ItemImage struct {
	ID         string `gorm:"primaryKey;size:64"`
	ItemID     string `gorm:"size:64;index:idx_item_images_lookup;not null"`
	Kind       string `gorm:"size:32;index:idx_item_images_lookup;not null"` // Primary | Backdrop | Thumb | Logo | Banner
	IndexNum   int    `gorm:"default:0;not null"`
	SourceType string `gorm:"size:16;not null"` // local | remote | upload | extracted
	SourceRef  string `gorm:"size:1024;not null"`
	Tag        string `gorm:"size:64;not null"`
	Width      int
	Height     int
	UpdatedAt  time.Time
}

type ItemMetadataLock struct {
	ItemID           string    `gorm:"primaryKey;size:64"`
	LockedFieldsJSON string    `gorm:"type:text;not null"`
	OverrideJSON     string    `gorm:"type:text"`
	Revision         int64     `gorm:"default:1"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type ScrapeMatchQueue struct {
	ID             string    `gorm:"primaryKey;size:64" json:"id"`
	ItemID         string    `gorm:"uniqueIndex;size:64;not null" json:"item_id"`
	LibraryID      string    `gorm:"size:64;index;not null" json:"library_id"`
	ItemType       string    `gorm:"size:32;not null" json:"item_type"`
	ItemName       string    `gorm:"size:512;not null" json:"item_name"`
	ItemYear       int       `json:"item_year"`
	Status         string    `gorm:"size:32;index;not null" json:"status"` // pending | resolved | ignored
	Provider       string    `gorm:"size:32;index" json:"provider,omitempty"`
	ExternalID     string    `gorm:"size:256" json:"external_id,omitempty"`
	BestScore      float64   `json:"best_score"`
	CandidatesJSON string    `gorm:"type:text;not null" json:"-"`
	UpdatedAt      time.Time `json:"updated_at"`
	CreatedAt      time.Time `json:"created_at"`
}

type UserData struct {
	UserID         string     `gorm:"primaryKey;size:64" json:"user_id"`
	ItemID         string     `gorm:"primaryKey;size:64;index" json:"item_id"`
	Played         bool       `gorm:"default:false;not null" json:"played"`
	PositionTicks  int64      `gorm:"default:0;not null" json:"position_ticks"`
	PlayCount      int        `gorm:"default:0;not null" json:"play_count"`
	IsFavorite     bool       `gorm:"default:false;not null" json:"is_favorite"`
	HideFromResume bool       `gorm:"default:false;not null" json:"hide_from_resume"`
	LastPlayedAt   *time.Time `gorm:"index" json:"last_played_at"`
	LastActivityAt *time.Time `json:"last_activity_at,omitempty"`
	UpdatedAt      time.Time  `gorm:"autoUpdateTime:false" json:"updated_at"`
}

// Save must persist the exact UpdatedAt used here. GORM's automatic update
// timestamp would replace it after this hook. Map updates set both columns.
func (u *UserData) BeforeSave(_ *gorm.DB) error {
	now := time.Now().UTC()
	if u.UpdatedAt.IsZero() {
		u.UpdatedAt = now
	}
	act := u.UpdatedAt
	if u.LastPlayedAt != nil && !u.LastPlayedAt.IsZero() {
		act = *u.LastPlayedAt
	}
	a := act
	u.LastActivityAt = &a
	return nil
}

// AfterSave/AfterDelete advance the authoritative per-user data generation and
// mark materialized progress dirty in the same transaction as the write.
func (u *UserData) AfterSave(tx *gorm.DB) error {
	return BumpUserGenerationDirtyItem(tx, u.UserID, u.ItemID)
}

func (u *UserData) AfterDelete(tx *gorm.DB) error {
	return BumpUserGenerationDirtyItem(tx, u.UserID, u.ItemID)
}

// BumpUserGenerationDirty upserts the user's resume state row, increments its
// generation and marks the whole user's materialized progress dirty atomically.
func BumpUserGenerationDirty(tx *gorm.DB, userID string) error {
	return bumpUserGeneration(tx, userID, "", true)
}

// BumpUserGenerationDirtyItem marks the affected series row/key dirty in the
// same transaction as the write. Lock order is always user_resume_state first,
// then dependent progress/dirty rows. Non-episode writes (e.g. movie playback
// heartbeats) only advance generation and the data revision; they never mark
// the user's episode materialization dirty.
// lockProgressBarrier acquires the single global barrier shared by every
// progress-table writer (bumps, rebuilds, resets). On PostgreSQL it locks the
// persisted progress_epoch settings row FOR UPDATE; SQLite serializes writers
// through its single-writer connection already.
func lockProgressBarrier(tx *gorm.DB) error {
	if tx == nil || tx.Dialector.Name() != "postgres" {
		return nil
	}
	// Shared lock only: ordinary per-user progress writers must never
	// serialize against each other, only against ResetAll's explicit
	// FOR UPDATE on this same row.
	var s Setting
	err := tx.Clauses(clause.Locking{Strength: "KEY SHARE"}).Where("key = ?", "progress_epoch").First(&s).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	return err
}

func BumpUserGenerationDirtyItem(tx *gorm.DB, userID, itemID string) error {
	if tx == nil || userID == "" {
		return nil
	}
	key, err := resolveUserDataSeriesKey(tx, itemID)
	if err != nil {
		return err
	}
	if key == "" {
		// Non-episode / non-series writes (e.g. movie playback heartbeats) only
		// advance DataRevision; they never touch progress_epoch or the episode
		// materialization tables, so concurrent movie heartbeats across
		// different users never serialize on the shared progress barrier.
		rev := fmt.Sprintf("%d", time.Now().UTC().UnixNano())
		return tx.Exec(`UPDATE users SET data_revision = ? WHERE id = ?`, rev, userID).Error
	}
	return bumpUserGeneration(tx, userID, key, false)
}

// BumpUserGenerationDirtySeries marks one explicit series key dirty for a user.
func BumpUserGenerationDirtySeries(tx *gorm.DB, userID, seriesKey string) error {
	if tx == nil || userID == "" {
		return nil
	}
	return bumpUserGeneration(tx, userID, seriesKey, false)
}

func resolveUserDataSeriesKey(tx *gorm.DB, itemID string) (string, error) {
	if tx == nil || itemID == "" {
		return "", nil
	}
	var it struct {
		Type     string
		SeriesID string
		SeasonID string
	}
	err := tx.Table("items").Select("type, series_id, season_id").Where("id = ?", itemID).Take(&it).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return "", nil
		}
		return "", err
	}
	switch it.Type {
	case "Episode":
		if it.SeriesID != "" {
			return it.SeriesID, nil
		}
		if it.SeasonID != "" {
			var season struct{ SeriesID string }
			if err := tx.Table("items").Select("series_id").Where("id = ?", it.SeasonID).Take(&season).Error; err == nil && season.SeriesID != "" {
				return season.SeriesID, nil
			}
			return "season:" + it.SeasonID, nil
		}
	case "Season":
		if it.SeriesID != "" {
			return it.SeriesID, nil
		}
		return "season:" + itemID, nil
	case "Series":
		return itemID, nil
	}
	return "", nil
}

func bumpUserGeneration(tx *gorm.DB, userID, seriesKey string, fullDirty bool) error {
	if tx == nil || userID == "" {
		return nil
	}
	if err := lockProgressBarrier(tx); err != nil {
		return err
	}
	now := time.Now().UTC()
	// Always lock/upsert the per-user state row first (stable lock order).
	if err := tx.Exec(`INSERT INTO user_resume_state (user_id, rule_version, dirty, full_dirty, generation, built_at, updated_at)
		VALUES (?, '', ?, ?, 1, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET
			dirty = CASE WHEN ? THEN ? ELSE user_resume_state.dirty END,
			full_dirty = CASE WHEN ? THEN ? ELSE user_resume_state.full_dirty END,
			generation = user_resume_state.generation + 1,
			updated_at = ?`,
		userID, fullDirty, fullDirty, now, now,
		fullDirty, true,
		fullDirty, true,
		now).Error; err != nil {
		return err
	}
	if seriesKey != "" {
		if err := tx.Exec(`INSERT INTO user_progress_dirty (user_id, series_id, created_at)
			VALUES (?, ?, ?)
			ON CONFLICT (user_id, series_id) DO NOTHING`, userID, seriesKey, now).Error; err != nil {
			return err
		}
		if err := tx.Table("user_series_progress").
			Where("user_id = ? AND series_id = ?", userID, seriesKey).
			Update("rule_version", "dirty").Error; err != nil {
			return err
		}
	}
	rev := fmt.Sprintf("%d", now.UnixNano())
	return tx.Exec(`UPDATE users SET data_revision = ? WHERE id = ?`, rev, userID).Error
}

// BumpUserGenerationOnly increments the generation of an existing state row
// without marking the whole user dirty (used by targeted series invalidation).
func BumpUserGenerationOnly(tx *gorm.DB, userID string) error {
	if tx == nil || userID == "" {
		return nil
	}
	if err := lockProgressBarrier(tx); err != nil {
		return err
	}
	return tx.Model(&UserResumeState{}).
		Where("user_id = ?", userID).
		Updates(map[string]any{"generation": gorm.Expr("generation + 1"), "updated_at": time.Now().UTC()}).Error
}

// UserSeriesProgress materializes the heavy Continue Watching / Next Up state
// per (user, series key). SeriesID stores the same key shape as
// buildResumeDTOsMerged: real series id or "season:<seasonId>" for episodes
// whose series cannot be resolved.
type UserSeriesProgress struct {
	UserID                string     `gorm:"primaryKey;size:64" json:"user_id"`
	SeriesID              string     `gorm:"primaryKey;size:96" json:"series_id"`
	LibraryID             string     `gorm:"size:64" json:"library_id"`
	NextUpLibraryID       string     `gorm:"size:64" json:"next_up_library_id"`
	SeriesLibrariesJSON   string     `gorm:"type:text" json:"-"`
	ResumeItemID          string     `gorm:"size:64" json:"resume_item_id"`
	ResumeKind            string     `gorm:"size:16" json:"resume_kind"` // in_progress | next_up
	ResumeActivityAt      *time.Time `json:"resume_activity_at"`
	ResumeOrderActivityAt *time.Time `json:"resume_order_activity_at"`
	ResumeUpdatedAt       *time.Time `json:"resume_updated_at"`
	ResumeSeasonNum       int        `json:"resume_season_num"`
	ResumeEpisodeNum      int        `json:"resume_episode_num"`
	ResumeOrderItemID     string     `gorm:"size:64" json:"resume_order_item_id"`
	NextUpItemID          string     `gorm:"size:64" json:"next_up_item_id"`
	NextUpActivityAt      *time.Time `json:"next_up_activity_at"`
	NextUpUpdatedAt       *time.Time `json:"next_up_updated_at"`
	HideFromResume        bool       `gorm:"default:false;not null" json:"hide_from_resume"`
	RuleVersion           string     `gorm:"size:64;not null" json:"rule_version"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

func (UserSeriesProgress) TableName() string { return "user_series_progress" }

// UserResumeState tracks whether a user's materialized series progress is
// current for the active resume rule version.
type UserResumeState struct {
	UserID        string    `gorm:"primaryKey;size:64" json:"user_id"`
	RuleVersion   string    `gorm:"size:64;not null" json:"rule_version"`
	Dirty         bool      `gorm:"default:false;not null" json:"dirty"`
	FullDirty     bool      `gorm:"default:false;not null" json:"full_dirty"`
	Generation    int64     `gorm:"default:0;not null" json:"generation"`
	ProgressEpoch int64     `gorm:"column:progress_epoch;default:0;not null" json:"progress_epoch"`
	BuiltAt       time.Time `json:"built_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (UserResumeState) TableName() string { return "user_resume_state" }

// UserProgressDirty records the exact set of series keys invalidated for a user
// so newly created series (never previously materialized) are not lost when key
// writes find no existing progress row. Rows are always locked after the owning
// user_resume_state row to keep the global lock order stable.
type UserProgressDirty struct {
	UserID    string    `gorm:"primaryKey;size:64"`
	SeriesID  string    `gorm:"primaryKey;size:96"`
	CreatedAt time.Time `json:"created_at"`
}

func (UserProgressDirty) TableName() string { return "user_progress_dirty" }

type PlaybackLease struct {
	PlaySessionID string    `gorm:"primaryKey;size:64" json:"play_session_id"`
	UserID        string    `gorm:"size:64;index;not null" json:"user_id"`
	DeviceID      string    `gorm:"size:128;index;not null" json:"device_id"`
	DeviceName    string    `gorm:"size:128" json:"device_name"`
	Client        string    `gorm:"size:128" json:"client"`
	ItemID        string    `gorm:"size:64;index;not null" json:"item_id"`
	MediaSourceID string    `gorm:"size:64" json:"media_source_id"`
	PositionTicks int64     `json:"position_ticks"`
	IsPaused      bool      `json:"is_paused"`
	ExpiresAt     time.Time `gorm:"index;not null" json:"expires_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type IntroMarker struct {
	ID                    string     `gorm:"primaryKey;size:64" json:"id"`
	SeriesID              string     `gorm:"size:64;index" json:"series_id"`
	SeasonNum             int        `gorm:"index" json:"season_num"`
	ItemID                string     `gorm:"size:64;index" json:"item_id"`
	IntroStartTicks       int64      `json:"intro_start_ticks"`
	IntroEndTicks         int64      `json:"intro_end_ticks"`
	CreditsStartTicks     int64      `json:"credits_start_ticks"`
	Source                string     `gorm:"size:32" json:"source"` // manual | audio_fingerprint | chapter_map | theintrodb | introdb | play_behavior
	Confidence            float64    `json:"confidence"`
	SubmittedIntroDBAt    *time.Time `json:"submitted_introdb_at,omitempty"`
	SubmittedTheIntroDBAt *time.Time `json:"submitted_theintrodb_at,omitempty"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

// ItemChapter stores the chapter markers embedded in a media file.
type ItemChapter struct {
	ItemID     string `gorm:"primaryKey;size:64"`
	IndexNum   int    `gorm:"primaryKey"`
	StartTicks int64  `json:"start_ticks"`
	Name       string `gorm:"size:512" json:"name"`
	MarkerType int    `json:"marker_type"`
	ImagePath  string `gorm:"size:1024" json:"-"`
}

// BoxSet mirrors an Emby collection (MediaItems.type=9).
type BoxSet struct {
	ID              string    `gorm:"primaryKey;size:64" json:"id"`
	LibraryID       string    `gorm:"size:64;index" json:"library_id"`
	Name            string    `gorm:"size:512;not null" json:"name"`
	SortName        string    `gorm:"size:512" json:"sort_name"`
	Overview        string    `gorm:"type:text" json:"overview"`
	ProviderIDsJSON string    `gorm:"type:text" json:"-"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type BoxSetItem struct {
	BoxSetID string `gorm:"primaryKey;size:64"`
	ItemID   string `gorm:"primaryKey;size:64;index"`
	SortIdx  int    `gorm:"default:0"`
}

// UserSetting stores a raw Emby user preference blob (usersettings, usernotifications, ...).
type UserSetting struct {
	UserID    string    `gorm:"primaryKey;size:64" json:"user_id"`
	Key       string    `gorm:"primaryKey;size:128" json:"key"`
	Value     string    `gorm:"type:text;not null" json:"value"`
	UpdatedAt time.Time `json:"updated_at"`
}

type ScanFile struct {
	LibraryID   string `gorm:"primaryKey;size:64"`
	Path        string `gorm:"primaryKey;size:1024"`
	DirPath     string `gorm:"size:1024;index"`
	Size        int64
	Mtime       int64
	Fingerprint string `gorm:"size:128;index"`
	DepHash     string `gorm:"size:64"`
	ItemID      string `gorm:"size:64;index"`
	LastScanRun string `gorm:"size:64;index"`
}

type BackgroundTask struct {
	ID          string     `gorm:"primaryKey;size:64" json:"id"`
	Type        string     `gorm:"size:32;index;not null" json:"type"`
	Status      string     `gorm:"size:32;index;not null" json:"status"` // pending | running | completed | failed | cancelled
	Priority    int        `gorm:"default:0;index" json:"priority"`
	PayloadJSON string     `gorm:"type:text" json:"payload_json"`
	Progress    int        `json:"progress"`
	Total       int        `json:"total"`
	Message     string     `gorm:"size:512" json:"message"`
	Error       string     `gorm:"type:text" json:"error"`
	CreatedAt   time.Time  `gorm:"index" json:"created_at"`
	StartedAt   *time.Time `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at"`
}

type ProviderCache struct {
	Provider    string    `gorm:"primaryKey;size:32"`
	CacheKey    string    `gorm:"primaryKey;size:256"`
	PayloadJSON string    `gorm:"type:text;not null"`
	ExpiresAt   time.Time `gorm:"index"`
	UpdatedAt   time.Time
}

type Setting struct {
	Key       string    `gorm:"primaryKey;size:128" json:"key"`
	Value     string    `gorm:"type:text;not null" json:"value"`
	Encrypted bool      `gorm:"default:false;not null" json:"encrypted"`
	UpdatedAt time.Time `json:"updated_at"`
}

type AuditLog struct {
	ID         string    `gorm:"primaryKey;size:64" json:"id"`
	UserID     string    `gorm:"size:64;index" json:"user_id"`
	Action     string    `gorm:"size:64;index;not null" json:"action"`
	TargetType string    `gorm:"size:64" json:"target_type"`
	TargetID   string    `gorm:"size:64" json:"target_id"`
	DetailJSON string    `gorm:"type:text" json:"detail_json"`
	IP         string    `gorm:"size:64" json:"ip"`
	CreatedAt  time.Time `gorm:"index" json:"created_at"`
}

// NotificationWebhook stores an Emby-compatible outbound webhook notification rule.
type NotificationWebhook struct {
	ID             string    `gorm:"primaryKey;size:64" json:"id"`
	Name           string    `gorm:"size:128;not null" json:"name"`
	URL            string    `gorm:"type:text;not null" json:"url"`
	ContentType    string    `gorm:"size:64;default:multipart/form-data;not null" json:"content_type"` // multipart/form-data | application/json
	Enabled        bool      `gorm:"not null" json:"enabled"`
	EventsJSON     string    `gorm:"type:text;not null" json:"-"`
	GroupBySeries  bool      `gorm:"not null" json:"group_by_series"`
	UserIDsJSON    string    `gorm:"type:text;not null" json:"-"`
	LibraryIDsJSON string    `gorm:"type:text;not null" json:"-"`
	DeviceIDsJSON  string    `gorm:"type:text;not null" json:"-"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// DanmakuBinding stores manual danmaku episode or season-level anime bindings.
type DanmakuBinding struct {
	ID           string    `gorm:"primaryKey;size:64" json:"id"`
	Scope        string    `gorm:"size:16;index;not null" json:"scope"` // item | season
	ItemID       string    `gorm:"size:64;index" json:"item_id"`
	SeriesID     string    `gorm:"size:64;index" json:"series_id"`
	SeasonNum    int       `gorm:"index" json:"season_num"`
	AnimeID      int64     `json:"anime_id"`
	AnimeTitle   string    `gorm:"size:512" json:"anime_title"`
	EpisodeID    int64     `json:"episode_id"`
	EpisodeTitle string    `gorm:"size:512" json:"episode_title"`
	UpdatedBy    string    `gorm:"size:64" json:"updated_by"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// ProgressPendingInvalidation durably records an item whose runtime duration
// changed, written in the same transaction as the runtime_ticks update, so a
// crash or a later batch's failure can never silently drop the invalidation
// for an already-committed duration change. Multiple concurrent writers
// append without colliding; a consumer only needs to track the max id it has
// already processed.
type ProgressPendingInvalidation struct {
	ID        int64     `gorm:"primaryKey;autoIncrement" json:"id"`
	ItemID    string    `gorm:"size:64;not null;index" json:"item_id"`
	Kind      string    `gorm:"size:32;not null" json:"kind"`
	CreatedAt time.Time `gorm:"index" json:"created_at"`
}

// AllModels returns all GORM entity models in migration order.
func AllModels() []any {
	return []any{
		&PermissionGroup{},
		&User{},
		&GroupLibrary{},
		&UserLibrary{},
		&Token{},
		&APIKey{},
		&UserDevice{},
		&UserAvatar{},
		&Library{},
		&VirtualLibrary{},
		&LibraryCover{},
		&Item{},
		&MediaSource{},
		&MediaSubtitle{},
		&ItemGenre{},
		&ItemTag{},
		&Person{},
		&ItemPerson{},
		&ItemImage{},
		&ItemMetadataLock{},
		&ScrapeMatchQueue{},
		&UserData{},
		&UserSeriesProgress{},
		&UserResumeState{},
		&UserProgressDirty{},
		&ProgressPendingInvalidation{},
		&PlaybackLease{},
		&IntroMarker{},
		&ItemChapter{},
		&BoxSet{},
		&BoxSetItem{},
		&UserSetting{},
		&ScanFile{},
		&BackgroundTask{},
		&ProviderCache{},
		&Setting{},
		&AuditLog{},
		&NotificationWebhook{},
		&DanmakuBinding{},
	}
}
