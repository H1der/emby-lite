package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type DB struct {
	Gorm     *gorm.DB
	ReadGorm *gorm.DB
	SQL      *sql.DB
	ReadSQL  *sql.DB
	Dialect  string // "sqlite" | "postgres"
	Path     string // sqlite database path (empty for in-memory)
	HasTrgm  bool
	HasFTS5  bool

	settingsMu      sync.RWMutex
	settingsCache   map[string]string
	settingsExp     map[string]time.Time
	settingsMissing map[string]time.Time
	settingsSeq     uint64

	libRevMu  sync.RWMutex
	libRevVal string
	libRevExp time.Time
	libRevSeq uint64
}

// Read returns the read-optimized GORM handle (concurrent reader pool in SQLite WAL mode).
func (d *DB) Read() *gorm.DB {
	if d.ReadGorm != nil {
		return d.ReadGorm
	}
	return d.Gorm
}

func Open(cfg *config.Config) (*DB, error) {
	gormCfg := &gorm.Config{
		Logger:      logger.Default.LogMode(logger.Silent),
		PrepareStmt: true,
	}

	var gdb *gorm.DB
	var readGdb *gorm.DB
	var err error
	dialect := strings.ToLower(cfg.Database.Type)
	if dialect == "" {
		dialect = "sqlite"
	}

	switch dialect {
	case "sqlite":
		dir := filepath.Dir(cfg.Database.SQLitePath)
		if dir != "" && dir != "." && cfg.Database.SQLitePath != ":memory:" && !strings.HasPrefix(cfg.Database.SQLitePath, "file:") {
			if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
				return nil, fmt.Errorf("create sqlite directory: %w", mkErr)
			}
		}
		rawPath := cfg.Database.SQLitePath
		isMem := rawPath == ":memory:" || strings.HasPrefix(rawPath, "file::memory:")
		dsn := rawPath
		if !isMem && !strings.Contains(dsn, "?") {
			dsn += "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-32000)&_pragma=mmap_size(134217728)"
		}
		gdb, err = gorm.Open(sqlite.Open(dsn), gormCfg)
		if err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}

		// Open a separate read-only connection pool for file-backed SQLite in WAL mode
		// so concurrent UI/Emby reads never block behind background scan writes.
		if !isMem && !strings.Contains(rawPath, "?") {
			readDSN := rawPath + "?_pragma=busy_timeout(10000)&_pragma=query_only(ON)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-32000)&_pragma=mmap_size(134217728)"
			if rg, rErr := gorm.Open(sqlite.Open(readDSN), gormCfg); rErr == nil {
				readGdb = rg
			} else {
				slog.Warn("failed to open sqlite read pool, falling back to shared handle", "err", rErr)
			}
		}
	case "postgres", "postgresql":
		dialect = "postgres"
		if cfg.Database.DSN == "" {
			return nil, fmt.Errorf("postgres database selected but DSN is empty")
		}
		gdb, err = gorm.Open(postgres.Open(cfg.Database.DSN), gormCfg)
		if err != nil {
			return nil, fmt.Errorf("open postgres: %w", err)
		}
	default:
		return nil, fmt.Errorf("unsupported database type: %s", dialect)
	}

	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, fmt.Errorf("unwrap sql.DB: %w", err)
	}

	var readSQL *sql.DB
	if dialect == "sqlite" {
		// Single writer connection prevents SQLITE_BUSY under concurrent scans/requests.
		sqlDB.SetMaxOpenConns(1)
		sqlDB.SetMaxIdleConns(1)
		if readGdb != nil {
			if rsql, rErr := readGdb.DB(); rErr == nil {
				readConns := runtime.NumCPU()
				if readConns < 4 {
					readConns = 4
				}
				if readConns > 16 {
					readConns = 16
				}
				rsql.SetMaxOpenConns(readConns)
				rsql.SetMaxIdleConns(readConns)
				rsql.SetConnMaxLifetime(30 * time.Minute)
				readSQL = rsql
			}
		}
	} else {
		sqlDB.SetMaxOpenConns(cfg.Database.MaxOpenConns)
		sqlDB.SetMaxIdleConns(cfg.Database.MaxIdleConns)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
	}

	if readGdb == nil {
		readGdb = gdb
		readSQL = sqlDB
	}

	db := &DB{
		Gorm:          gdb,
		ReadGorm:      readGdb,
		SQL:           sqlDB,
		ReadSQL:       readSQL,
		Dialect:       dialect,
		Path:          cfg.Database.SQLitePath,
		settingsCache: make(map[string]string, 16),
	}

	if err := db.Migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := db.SeedDefaults(cfg); err != nil {
		_ = db.Close()
		return nil, err
	}

	return db, nil
}

func (d *DB) Migrate() error {
	if err := d.Gorm.AutoMigrate(model.AllModels()...); err != nil {
		return fmt.Errorf("auto migrate: %w", err)
	}
	if err := d.migratePeopleColumns(); err != nil {
		return fmt.Errorf("migrate people columns: %w", err)
	}
	if err := d.migrateUserDataActivity(); err != nil {
		return fmt.Errorf("migrate user_data activity: %w", err)
	}
	if err := d.migrateProgressSchema(); err != nil {
		return fmt.Errorf("migrate progress schema: %w", err)
	}
	if err := d.migrateSeriesAddedAt(); err != nil {
		return fmt.Errorf("migrate series added_at: %w", err)
	}

	// Composite indexes for hot Emby browsing, sorting, resume, and batch DTO preloading.
	compositeIndexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_items_browse_added ON items (library_id, soft_deleted_at, type, added_at DESC, id ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_items_browse_sort ON items (library_id, soft_deleted_at, type, sort_name ASC, id ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_items_browse_rating ON items (library_id, soft_deleted_at, type, community_rating DESC, id ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_items_browse_year ON items (library_id, soft_deleted_at, type, year DESC, id ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_items_parent_active ON items (parent_id, soft_deleted_at, sort_name ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_items_series_season_ep ON items (series_id, type, soft_deleted_at, season_num ASC, episode_num ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_items_season_ep ON items (season_id, type, soft_deleted_at, episode_num ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_items_ep_lib_series_added ON items (library_id, type, soft_deleted_at, series_id, added_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_data_resume ON user_data (user_id, played, hide_from_resume, position_ticks, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_data_user_played_item ON user_data (user_id, played, item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_user_data_fav ON user_data (user_id, is_favorite, item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_user_data_last_activity ON user_data (user_id, hide_from_resume, last_activity_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_data_played_activity ON user_data (user_id, played, last_activity_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_data_activity_effective ON user_data (user_id, hide_from_resume, (COALESCE(last_played_at, updated_at)) DESC, updated_at DESC, item_id ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_data_played_activity_effective ON user_data (user_id, played, (COALESCE(last_played_at, updated_at)) DESC, updated_at DESC, item_id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_items_lib_added_pick ON items (library_id, soft_deleted_at, added_at DESC, id ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_items_validate_cover ON items (id, type, library_id, soft_deleted_at, series_id, season_id)`,
		`CREATE INDEX IF NOT EXISTS idx_items_lib_year ON items (library_id, soft_deleted_at, year)`,
		`CREATE INDEX IF NOT EXISTS idx_items_lib_rating ON items (library_id, soft_deleted_at, official_rating)`,
		`CREATE INDEX IF NOT EXISTS idx_user_series_progress_resume ON user_series_progress (user_id, hide_from_resume, resume_activity_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_series_progress_topk_v2 ON user_series_progress (user_id, hide_from_resume, resume_activity_at DESC, (COALESCE(resume_order_activity_at, resume_activity_at)) DESC, (CASE WHEN resume_updated_at IS NULL THEN 1 ELSE 0 END) ASC, resume_updated_at DESC, resume_season_num DESC, resume_episode_num DESC, (COALESCE(NULLIF(resume_order_item_id, ''), resume_item_id)) ASC, series_id ASC, resume_item_id, resume_kind, library_id)`,
		`CREATE INDEX IF NOT EXISTS idx_user_series_progress_dirty_rule ON user_series_progress (user_id, rule_version, series_id)`,
		`CREATE INDEX IF NOT EXISTS idx_user_series_progress_nextup ON user_series_progress (user_id, next_up_activity_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_series_progress_anomaly ON user_series_progress (user_id, resume_kind, resume_activity_at, resume_item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_item_images_item_kind_idx ON item_images (item_id, kind, index_num)`,
		`CREATE INDEX IF NOT EXISTS idx_item_people_item_sort ON item_people (item_id, sort_idx ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_item_people_person_role_item ON item_people (person_id, role_type, item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_item_tags_tag_item ON item_tags (tag, item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_item_genres_genre_item ON item_genres (genre, item_id)`,
	}
	for _, stmt := range compositeIndexes {
		if err := d.ensureIndexStmt(stmt); err != nil {
			return fmt.Errorf("create index: %w (sql=%s)", err, stmt)
		}
	}
	// Retire indexes superseded by the effective-expression and complete-order
	// indexes; older builds may still carry them after an in-place upgrade.
	for _, dropStmt := range []string{
		`DROP INDEX IF EXISTS idx_items_lib_active`,
		`DROP INDEX IF EXISTS idx_items_updated_at`,
		`DROP INDEX IF EXISTS idx_user_data_played_activity_order`,
		`DROP INDEX IF EXISTS idx_user_data_activity_expr`,
		`DROP INDEX IF EXISTS idx_user_data_played_activity_expr`,
		`DROP INDEX IF EXISTS idx_user_series_progress_topk`,
	} {
		if err := d.Gorm.Exec(dropStmt).Error; err != nil {
			slog.Warn("drop redundant index warning", "sql", dropStmt, "err", err)
		}
	}

	// Dialect-specific search acceleration (best-effort, degrades cleanly).
	if d.Dialect == "postgres" {
		if err := d.Gorm.Exec("CREATE EXTENSION IF NOT EXISTS pg_trgm").Error; err == nil {
			d.HasTrgm = true
			if err := d.ensureIndexStmt("CREATE INDEX IF NOT EXISTS idx_items_name_trgm ON items USING gin (name gin_trgm_ops)"); err != nil {
				slog.Warn("create name trgm index warning", "err", err)
			}
			if err := d.ensureIndexStmt("CREATE INDEX IF NOT EXISTS idx_items_orig_name_trgm ON items USING gin (original_name gin_trgm_ops)"); err != nil {
				slog.Warn("create original_name trgm index warning", "err", err)
			}
		} else {
			slog.Warn("pg_trgm extension unavailable, falling back to ILIKE search", "err", err)
		}
		if err := d.ensureIndexStmt(`CREATE INDEX IF NOT EXISTS idx_items_browse_sort_lower_c ON items (library_id, soft_deleted_at, type, (LOWER(sort_name) COLLATE "C"), id)`); err != nil {
			return fmt.Errorf("create sort_lower_c index: %w", err)
		}
	} else if d.Dialect == "sqlite" {
		if err := d.Gorm.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS items_fts USING fts5(item_id UNINDEXED, name, original_name, pinyin_initials)`).Error; err == nil {
			d.HasFTS5 = true
		} else {
			slog.Warn("sqlite FTS5 unavailable, falling back to LIKE search", "err", err)
		}
	}

	return nil
}

// migratePeopleColumns idempotently adds metadata columns introduced for
// enriched Person records (MetaTube/TMDB providers) so legacy databases keep
// their existing rows while gaining the new fields.
func (d *DB) migratePeopleColumns() error {
	if !d.Gorm.Migrator().HasTable(&model.Person{}) {
		return nil
	}
	columns := []struct {
		name string
		ddl  string
	}{
		{"overview", `ALTER TABLE people ADD COLUMN overview TEXT`},
		{"premiere_date", `ALTER TABLE people ADD COLUMN premiere_date VARCHAR(64) DEFAULT ''`},
		{"production_locations_json", `ALTER TABLE people ADD COLUMN production_locations_json TEXT`},
		{"provider_ids_json", `ALTER TABLE people ADD COLUMN provider_ids_json TEXT`},
		{"metadata_source", `ALTER TABLE people ADD COLUMN metadata_source VARCHAR(64) DEFAULT ''`},
	}
	for _, col := range columns {
		if d.Gorm.Migrator().HasColumn(&model.Person{}, col.name) {
			continue
		}
		if err := d.Gorm.Exec(col.ddl).Error; err != nil {
			return fmt.Errorf("add column people.%s: %w", col.name, err)
		}
	}
	return nil
}

// migrateSeriesAddedAt performs a one-time startup repair for legacy databases
// where Series and Season items received scan-time time.Now() as AddedAt instead
// of their earliest episode timestamp. Any Series/Season whose AddedAt is zero or
// strictly after its earliest active Episode's AddedAt is repaired to that earliest
// episode timestamp while preserving earlier Emby-migrated DateCreated values.
func (d *DB) migrateSeriesAddedAt() error {
	return d.migrateSeriesAddedAtWithBatchSize(5000)
}

func (d *DB) migrateSeriesAddedAtWithBatchSize(batchSize int) error {
	const flagKey = "migration.series_added_at_v1"
	if d.GetSetting(flagKey, "") == "1" {
		return nil
	}
	if !d.Gorm.Migrator().HasTable(&model.Item{}) {
		return nil
	}
	if batchSize <= 0 {
		batchSize = 5000
	}

	type containerRow struct {
		ID      string
		Type    string
		AddedAt time.Time
	}
	var containers []containerRow
	if err := d.Gorm.Table("items").
		Select("id, type, added_at").
		Where("soft_deleted_at IS NULL AND type IN ?", []string{"Series", "Season"}).
		Find(&containers).Error; err != nil {
		return err
	}
	if len(containers) == 0 {
		return d.SetSetting(flagKey, "1", false)
	}

	type epRow struct {
		ID       string `gorm:"column:id;primaryKey"`
		SeriesID string `gorm:"column:series_id"`
		SeasonID string `gorm:"column:season_id"`
		AddedAt  time.Time
	}
	minSeries := make(map[string]time.Time)
	minSeason := make(map[string]time.Time)
	var batch []epRow
	if err := d.Gorm.Table("items").
		Select("id, series_id, season_id, added_at").
		Where("soft_deleted_at IS NULL AND type = ?", "Episode").
		FindInBatches(&batch, batchSize, func(_ *gorm.DB, _ int) error {
			for _, ep := range batch {
				if ep.AddedAt.IsZero() {
					continue
				}
				t := ep.AddedAt.UTC()
				if ep.SeriesID != "" {
					if cur, ok := minSeries[ep.SeriesID]; !ok || t.Before(cur) {
						minSeries[ep.SeriesID] = t
					}
				}
				if ep.SeasonID != "" {
					if cur, ok := minSeason[ep.SeasonID]; !ok || t.Before(cur) {
						minSeason[ep.SeasonID] = t
					}
				}
			}
			return nil
		}).Error; err != nil {
		return err
	}

	type fixItem struct {
		id      string
		addedAt time.Time
	}
	var toFix []fixItem
	for _, c := range containers {
		var earliest time.Time
		var ok bool
		if c.Type == "Series" {
			earliest, ok = minSeries[c.ID]
		} else {
			earliest, ok = minSeason[c.ID]
		}
		if !ok || earliest.IsZero() {
			continue
		}
		if c.AddedAt.IsZero() || c.AddedAt.UTC().After(earliest) {
			toFix = append(toFix, fixItem{id: c.ID, addedAt: earliest})
		}
	}

	if len(toFix) > 0 {
		const chunkSize = 500
		for i := 0; i < len(toFix); i += chunkSize {
			end := i + chunkSize
			if end > len(toFix) {
				end = len(toFix)
			}
			chunk := toFix[i:end]
			if err := d.Gorm.Transaction(func(tx *gorm.DB) error {
				for _, f := range chunk {
					if err := tx.Model(&model.Item{}).
						Where("id = ?", f.id).
						UpdateColumn("added_at", f.addedAt).Error; err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		slog.Info("repaired legacy Series/Season AddedAt from earliest episode timestamps", "updated", len(toFix))
		d.BumpLibraryRevision()
	}

	return d.SetSetting(flagKey, "1", false)
}

// migrateUserDataActivity repairs the activity column before the indexes are built.
func (d *DB) migrateUserDataActivity() error {
	_, err := d.migrateUserDataActivityRows()
	return err
}

func (d *DB) migrateUserDataActivityRows() (int64, error) {
	if !d.Gorm.Migrator().HasColumn(&model.UserData{}, "last_activity_at") {
		return 0, nil
	}
	// Give all source-less rows one stable timestamp, including rows in later
	// batches. Each phase removes its own matches before the next statement.
	fixedNow := time.Now().UTC()
	rowID := "rowid"
	if d.Dialect == "postgres" {
		rowID = "ctid"
	}
	var written int64
	repair := func(set, predicate string, args ...any) error {
		// The row locator is only used within the statement that selected it.
		stmt := `UPDATE user_data SET ` + set + ` WHERE ` + rowID + ` IN (
			SELECT ` + rowID + ` FROM user_data WHERE ` + predicate + ` LIMIT 5000
		)`
		for {
			res := d.Gorm.Exec(stmt, args...)
			if res.Error != nil {
				return res.Error
			}
			written += res.RowsAffected
			if res.RowsAffected == 0 {
				return nil
			}
		}
	}
	if err := repair("updated_at = ?, last_activity_at = ?",
		"last_played_at IS NULL AND updated_at IS NULL", fixedNow, fixedNow); err != nil {
		return written, err
	}
	err := repair("last_activity_at = COALESCE(last_played_at, updated_at)",
		"last_activity_at IS NULL OR last_activity_at <> COALESCE(last_played_at, updated_at)")
	return written, err
}

// ensureIndexStmt creates indexes with CONCURRENTLY on PostgreSQL (outside any
// transaction) and validates that an existing index is valid on retry; SQLite
// uses the normal CREATE INDEX path.
func (d *DB) ensureIndexStmt(stmt string) error {
	if d.Dialect != "postgres" {
		return d.Gorm.Exec(stmt).Error
	}
	name := ""
	if i := strings.Index(stmt, "EXISTS "); i >= 0 {
		rest := stmt[i+7:]
		if j := strings.Index(rest, " ON "); j > 0 {
			name = strings.TrimSpace(rest[:j])
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	indexState := func() (exists, valid bool, err error) {
		if name == "" {
			return false, false, nil
		}
		var ex, val sql.NullBool
		qerr := d.SQL.QueryRowContext(ctx, `SELECT
			EXISTS (SELECT 1 FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = $1),
			COALESCE((SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = $1), false)`, name).Scan(&ex, &val)
		if qerr != nil {
			return false, false, qerr
		}
		return ex.Bool, val.Bool, nil
	}
	create := func() error {
		cstmt := strings.Replace(stmt, "CREATE INDEX IF NOT EXISTS", "CREATE INDEX CONCURRENTLY IF NOT EXISTS", 1)
		_, err := d.SQL.ExecContext(ctx, cstmt)
		return err
	}
	dropInvalid := func() error {
		if name == "" {
			return fmt.Errorf("postgres index statement missing index name: %s", stmt)
		}
		if _, err := d.SQL.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS "`+strings.ReplaceAll(name, `"`, `""`)+`"`); err != nil {
			return fmt.Errorf("drop invalid index %s: %w", name, err)
		}
		return nil
	}
	verify := func() error {
		exists, valid, qerr := indexState()
		if qerr != nil {
			return fmt.Errorf("query index state %s: %w", name, qerr)
		}
		if !exists {
			return fmt.Errorf("index %s does not exist", name)
		}
		if !valid {
			return fmt.Errorf("index %s exists but is not valid", name)
		}
		return nil
	}

	err := create()
	if err == nil {
		if verr := verify(); verr == nil {
			return nil
		} else {
			err = verr
		}
	}
	if name != "" {
		exists, valid, qerr := indexState()
		if qerr != nil {
			return fmt.Errorf("query index state %s after create failure (%v): %w", name, err, qerr)
		}
		if exists && valid {
			return nil
		}
		if exists && !valid {
			if derr := dropInvalid(); derr != nil {
				return fmt.Errorf("index %s invalid after create (%v): %w", name, err, derr)
			}
			retryErr := create()
			if retryErr != nil {
				return fmt.Errorf("recreate index %s failed (initial=%v): %w", name, err, retryErr)
			}
			if verr := verify(); verr != nil {
				return fmt.Errorf("index %s still invalid after recreate: %w", name, verr)
			}
			return nil
		}
		return fmt.Errorf("index %s create failed: %w", name, err)
	}
	return fmt.Errorf("create index failed (missing name): %w", err)
}

func (d *DB) migrateProgressSchema() error {
	if d.Dialect != "postgres" {
		return nil
	}
	if !d.Gorm.Migrator().HasTable(&model.UserSeriesProgress{}) {
		return nil
	}
	var maxLen sql.NullInt64
	err := d.SQL.QueryRowContext(context.Background(), `SELECT character_maximum_length
		FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'user_series_progress' AND column_name = 'series_id'`).Scan(&maxLen)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if !maxLen.Valid || maxLen.Int64 < 96 {
		if _, err := d.SQL.ExecContext(context.Background(), `ALTER TABLE user_series_progress ALTER COLUMN series_id TYPE varchar(96)`); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) SeedDefaults(cfg *config.Config) error {
	if err := d.ensureSetting("server_id", randomHex(16)); err != nil {
		return err
	}
	if err := d.ensureSetting("server_name", cfg.Server.ServerName); err != nil {
		return err
	}
	secret := cfg.Auth.ImageSecretOverride
	if secret == "" {
		secret = randomHex(32)
	}
	if err := d.ensureSetting("image_secret", secret); err != nil {
		return err
	}
	if err := d.ensureSetting("library_revision", "1"); err != nil {
		return err
	}
	if err := d.ensureSetting("progress_epoch", "1"); err != nil {
		return err
	}

	// Seed default permission group templates if none exist.
	var count int64
	if err := d.Gorm.Model(&model.PermissionGroup{}).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		defaults := []model.PermissionGroup{
			{
				ID:                   "group-standard",
				Name:                 "标准用户",
				Description:          "允许直连播放所有非隐藏媒体库，默认禁止下载",
				AllowPlayback:        true,
				AllowDownload:        false,
				MaxDevices:           5,
				MaxConcurrentStreams: 3,
				CanViewHidden:        false,
			},
			{
				ID:                   "group-family",
				Name:                 "家庭成员",
				Description:          "允许播放与离线下载，支持多设备同时观看",
				AllowPlayback:        true,
				AllowDownload:        true,
				MaxDevices:           10,
				MaxConcurrentStreams: 5,
				CanViewHidden:        false,
			},
		}
		for _, g := range defaults {
			if err := d.Gorm.Create(&g).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *DB) ensureSetting(key, value string) error {
	var existing model.Setting
	err := d.Gorm.Where("key = ?", key).First(&existing).Error
	if err == nil {
		d.cacheSetting(key, existing.Value)
		return nil
	}
	if err != gorm.ErrRecordNotFound {
		return err
	}
	if err := d.Gorm.Create(&model.Setting{
		Key:       key,
		Value:     value,
		UpdatedAt: time.Now().UTC(),
	}).Error; err != nil {
		return err
	}
	d.cacheSetting(key, value)
	return nil
}

func (d *DB) cacheSetting(key, value string) {
	d.CacheSetting(key, value)
}

// CacheSetting updates the in-memory settings cache without touching the DB.
func (d *DB) CacheSetting(key, value string) {
	d.settingsMu.Lock()
	if d.settingsCache == nil {
		d.settingsCache = make(map[string]string, 16)
	}
	if d.settingsExp == nil {
		d.settingsExp = make(map[string]time.Time, 16)
	}
	d.settingsCache[key] = value
	d.settingsExp[key] = time.Now().Add(settingsCacheTTL)
	delete(d.settingsMissing, key)
	d.settingsSeq++
	d.settingsMu.Unlock()
}

func (d *DB) cacheSettingIfSeq(key, value string, seq uint64) {
	d.settingsMu.Lock()
	if d.settingsSeq == seq {
		if d.settingsCache == nil {
			d.settingsCache = make(map[string]string, 16)
		}
		if d.settingsExp == nil {
			d.settingsExp = make(map[string]time.Time, 16)
		}
		d.settingsCache[key] = value
		d.settingsExp[key] = time.Now().Add(settingsCacheTTL)
		delete(d.settingsMissing, key)
	}
	d.settingsMu.Unlock()
}

func (d *DB) cacheSettingMissingIfSeq(key string, seq uint64) {
	d.settingsMu.Lock()
	if d.settingsSeq == seq {
		if d.settingsMissing == nil {
			d.settingsMissing = make(map[string]time.Time, 16)
		}
		delete(d.settingsCache, key)
		delete(d.settingsExp, key)
		d.settingsMissing[key] = time.Now().Add(settingsCacheTTL)
	}
	d.settingsMu.Unlock()
}

func (d *DB) InvalidateSettingsCache() {
	d.settingsMu.Lock()
	d.settingsCache = make(map[string]string, 16)
	d.settingsExp = make(map[string]time.Time, 16)
	d.settingsMissing = make(map[string]time.Time, 16)
	d.settingsSeq++
	d.settingsMu.Unlock()
}

// settingsCacheTTL bounds cross-process visibility of settings reads (e.g.
// resume-rule thresholds read via GetSetting/LoadRule): within one process a
// write refreshes the cache immediately via cacheSetting; another instance's
// write becomes visible here after at most this TTL via a re-read from the
// database.
const settingsCacheTTL = 2 * time.Second

func (d *DB) GetSetting(key, fallback string) string {
	return d.GetSettingCtx(context.Background(), key, fallback)
}

func (d *DB) GetSettingCtx(ctx context.Context, key, fallback string) string {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	d.settingsMu.RLock()
	v, ok := d.settingsCache[key]
	exp, hasExp := d.settingsExp[key]
	fresh := ok && (!hasExp || now.Before(exp))
	missExp, hasMiss := d.settingsMissing[key]
	freshMiss := !ok && hasMiss && now.Before(missExp)
	seq := d.settingsSeq
	d.settingsMu.RUnlock()
	if fresh {
		return v
	}
	if freshMiss {
		return fallback
	}
	if ctx.Err() != nil {
		if ok {
			return v
		}
		return fallback
	}

	var s model.Setting
	if err := d.Read().WithContext(ctx).Where("key = ?", key).First(&s).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			d.cacheSettingMissingIfSeq(key, seq)
			return fallback
		}
		if ok {
			// Stale-but-present cache entry beats a fallback on a transient
			// read failure.
			return v
		}
		return fallback
	}
	d.cacheSettingIfSeq(key, s.Value, seq)
	return s.Value
}

// GetSettingStrictCtx reads a setting while surfacing database errors instead
// of collapsing them into a fallback value (used by security-sensitive paths
// like STRM 302 configuration that must fail closed on read failures). When
// forceFresh is true it bypasses the in-process settings cache.
func (d *DB) GetSettingStrictCtx(ctx context.Context, key string, forceFresh bool) (val string, found bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	d.settingsMu.RLock()
	v, ok := d.settingsCache[key]
	exp, hasExp := d.settingsExp[key]
	fresh := !forceFresh && ok && (!hasExp || now.Before(exp))
	missExp, hasMiss := d.settingsMissing[key]
	freshMiss := !forceFresh && !ok && hasMiss && now.Before(missExp)
	seq := d.settingsSeq
	d.settingsMu.RUnlock()
	if fresh {
		return v, true, nil
	}
	if freshMiss {
		return "", false, nil
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}

	var s model.Setting
	if err := d.Read().WithContext(ctx).Where("key = ?", key).First(&s).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			d.cacheSettingMissingIfSeq(key, seq)
			return "", false, nil
		}
		return "", false, err
	}
	d.cacheSettingIfSeq(key, s.Value, seq)
	return s.Value, true, nil
}

func (d *DB) SetSetting(key, value string, encrypted bool) error {
	if err := d.Gorm.Save(&model.Setting{
		Key:       key,
		Value:     value,
		Encrypted: encrypted,
		UpdatedAt: time.Now().UTC(),
	}).Error; err != nil {
		return err
	}
	d.cacheSetting(key, value)
	return nil
}

// libraryRevisionTTL bounds cross-process visibility of library_revision updates.
// Within one process BumpLibraryRevision refreshes the cache immediately; other
// instances observe changes after at most this TTL by re-reading the settings row.
const libraryRevisionTTL = 500 * time.Millisecond

// GetLibraryRevision returns the current library revision with a short-lived
// cache so changes made by another process (or DB writer) become visible quickly.
func (d *DB) GetLibraryRevision() string {
	rev, err := d.GetLibraryRevisionErr()
	if err != nil {
		return ""
	}
	return rev
}

// GetLibraryRevisionErr is the error-aware revision reader used by cache key
// resolution. A failed database read must never be papered over with a fixed
// "1" revision: callers bypass shared caches instead of serving stale entries.
func (d *DB) GetLibraryRevisionErr() (string, error) {
	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		now := time.Now()
		d.libRevMu.RLock()
		if d.libRevVal != "" && now.Before(d.libRevExp) {
			v := d.libRevVal
			d.libRevMu.RUnlock()
			return v, nil
		}
		seq := d.libRevSeq
		d.libRevMu.RUnlock()
		rev, err := readLibraryRevisionFn(d)
		if err != nil {
			return "", err
		}
		d.libRevMu.Lock()
		if d.libRevSeq == seq {
			d.libRevVal = rev
			d.libRevExp = now.Add(libraryRevisionTTL)
			d.libRevMu.Unlock()
			return rev, nil
		}
		// A publish (or another bump) committed while this read was in
		// flight and invalidated the cache (libRevSeq moved past seq). The
		// value we just read was captured before that change and must never
		// be written back into the cache or returned as authoritative --
		// doing so is exactly how a slow reader could resurrect a revision
		// that was already superseded before this read even started.
		if d.libRevVal != "" {
			// Another goroutine already refilled the cache with a newer value
			// by the time we re-acquired the lock; that is authoritative.
			v := d.libRevVal
			d.libRevMu.Unlock()
			return v, nil
		}
		d.libRevMu.Unlock()
		// Cache is still empty and our read is stale: loop and re-read the
		// authoritative value from the database instead of serving or
		// caching this one.
	}
	return "", fmt.Errorf("library revision read conflicted with a concurrent publish %d times", maxAttempts)
}

var readLibraryRevisionFn = func(d *DB) (string, error) { return d.readLibraryRevisionFromDB() }

func (d *DB) readLibraryRevisionFromDB() (string, error) {
	if d.Gorm == nil {
		return "", fmt.Errorf("database unavailable")
	}
	var s model.Setting
	if err := d.Read().Where("key = ?", "library_revision").First(&s).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return "1", nil
		}
		return "", err
	}
	if strings.TrimSpace(s.Value) == "" {
		return "1", nil
	}
	return s.Value, nil
}

func (d *DB) BumpLibraryRevision() {
	if err := d.BumpLibraryRevisionErr(); err != nil {
		slog.Warn("bump library revision failed", "err", err)
	}
}

func (d *DB) BumpLibraryRevisionErr() error {
	// The DB write and the local cache publish must be one atomic unit:
	// otherwise a slower bump that committed first in the DB can resume
	// after a faster concurrent bump already published its newer value
	// locally, overwriting the cache with the older revision and bumping
	// the sequence past it so the stale value looks authoritative.
	d.libRevMu.Lock()
	defer d.libRevMu.Unlock()
	now := fmt.Sprintf("%d", time.Now().UnixNano())
	if err := d.SetSetting("library_revision", now, false); err != nil {
		return err
	}
	d.libRevVal = now
	d.libRevExp = time.Now().Add(libraryRevisionTTL)
	d.libRevSeq++
	return nil
}

// PublishLibraryRevision invalidates the in-process library revision cache
// after a caller has durably committed a new value to the library_revision
// setting as part of its own transaction (see progress.InvalidateSeries). It
// must only be called after that transaction has committed successfully.
//
// It deliberately never writes the caller's value directly into the cache:
// two InvalidateSeries calls (or one racing with BumpLibraryRevisionErr) can
// commit out of order, so a caller that learned "I committed RA" after the
// fact could still overwrite an already-newer value a concurrent publisher
// wrote first (A commits RA, pauses, B commits RB and publishes it, A
// resumes and would unconditionally overwrite with RA -- a regression).
// Instead this clears the cache and bumps the sequence so the next read
// re-fetches the authoritative value from the database.
func (d *DB) PublishLibraryRevision() {
	d.libRevMu.Lock()
	d.libRevVal = ""
	d.libRevExp = time.Time{}
	d.libRevSeq++
	d.libRevMu.Unlock()
	d.settingsMu.Lock()
	delete(d.settingsCache, "library_revision")
	delete(d.settingsExp, "library_revision")
	delete(d.settingsMissing, "library_revision")
	d.settingsSeq++
	d.settingsMu.Unlock()
}

// GetProgressEpoch returns the global progress epoch. Unlike per-user resume
// rows, this key lives in the settings table and is never deleted by ResetAll,
// so any build started before a reset can detect it became stale.
func (d *DB) GetProgressEpoch() int64 {
	var s model.Setting
	if err := d.Read().Where("key = ?", "progress_epoch").First(&s).Error; err != nil {
		return 0
	}
	var v int64
	if _, err := fmt.Sscanf(strings.TrimSpace(s.Value), "%d", &v); err != nil {
		return 0
	}
	return v
}

// BumpProgressEpoch atomically increments the persisted progress epoch.
func (d *DB) BumpProgressEpoch() (int64, error) {
	if d.Gorm == nil {
		return 0, nil
	}
	now := time.Now().UTC()
	var epoch int64
	err := d.Gorm.Transaction(func(tx *gorm.DB) error {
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
		var s model.Setting
		if err := tx.Where("key = ?", "progress_epoch").First(&s).Error; err != nil {
			return err
		}
		if _, err := fmt.Sscanf(strings.TrimSpace(s.Value), "%d", &epoch); err != nil {
			return nil
		}
		return nil
	})
	return epoch, err
}

func (d *DB) Ping(ctx context.Context) error {
	return d.SQL.PingContext(ctx)
}

func (d *DB) Close() error {
	var firstErr error
	if d.ReadSQL != nil && d.ReadSQL != d.SQL {
		if err := d.ReadSQL.Close(); err != nil {
			firstErr = err
		}
	}
	if d.SQL != nil {
		if err := d.SQL.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
