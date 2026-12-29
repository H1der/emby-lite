package scraper

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"

	"gorm.io/gorm"
)

const (
	settingTitleOrganizePrefix = "metatube.title_organize."
	// MetadataExtraTitleOrganizeState is the MetadataResult.Extra key carrying
	// the title substitution snapshot produced during a MetaTube scrape.
	MetadataExtraTitleOrganizeState = "title_organize_state"
)

// TitleOrganizeState records the stable pre-substitution display title for an
// item, the title produced after applying the current title substitution
// table, and the canonical hash of that table. It lets OrganizeMetadata stay
// idempotent without changing the item/provider schema.
type TitleOrganizeState struct {
	Base     string `json:"base"`
	Applied  string `json:"applied"`
	RuleHash string `json:"rule_hash"`
}

// TitleOrganizeStateKey returns the settings key used to persist the title
// organize state for an item. Hashing keeps the key within the settings key
// length limit for arbitrarily long item IDs.
func TitleOrganizeStateKey(itemID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(itemID)))
	return settingTitleOrganizePrefix + hex.EncodeToString(sum[:16])
}

// LoadTitleOrganizeState reads an item's persisted title organize state.
// A missing record returns found=false with a nil error; read or decode
// failures are returned to the caller so they are never treated as "no state".
func LoadTitleOrganizeState(db *database.DB, itemID string) (TitleOrganizeState, bool, error) {
	var state TitleOrganizeState
	if db == nil || strings.TrimSpace(itemID) == "" {
		return state, false, nil
	}
	var setting model.Setting
	err := db.Read().Where("key = ?", TitleOrganizeStateKey(itemID)).First(&setting).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return state, false, nil
	}
	if err != nil {
		return TitleOrganizeState{}, false, err
	}
	raw := strings.TrimSpace(setting.Value)
	if raw == "" {
		return TitleOrganizeState{}, false, fmt.Errorf("title organize state for item %s is empty", itemID)
	}
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return TitleOrganizeState{}, false, fmt.Errorf("decode title organize state for item %s: %w", itemID, err)
	}
	state = normalizeTitleOrganizeState(state)
	if state.Base == "" || state.Applied == "" || state.RuleHash == "" {
		return TitleOrganizeState{}, false, fmt.Errorf("title organize state for item %s is incomplete", itemID)
	}
	return state, true, nil
}

func normalizeTitleOrganizeState(state TitleOrganizeState) TitleOrganizeState {
	state.Base = strings.TrimSpace(state.Base)
	state.Applied = strings.TrimSpace(state.Applied)
	state.RuleHash = strings.TrimSpace(state.RuleHash)
	return state
}

func encodeTitleOrganizeState(itemID string, state TitleOrganizeState) (key, raw string, ok bool, err error) {
	state = normalizeTitleOrganizeState(state)
	if strings.TrimSpace(itemID) == "" || state.Base == "" || state.Applied == "" || state.RuleHash == "" {
		return "", "", false, nil
	}
	b, err := json.Marshal(state)
	if err != nil {
		return "", "", false, err
	}
	return TitleOrganizeStateKey(itemID), string(b), true, nil
}

// SaveTitleOrganizeStateTx persists an item's title organize state within tx.
func SaveTitleOrganizeStateTx(tx *gorm.DB, itemID string, state TitleOrganizeState) error {
	key, raw, ok, err := encodeTitleOrganizeState(itemID, state)
	if err != nil || !ok {
		return err
	}
	if tx == nil {
		return errors.New("title organize state transaction is nil")
	}
	return tx.Save(&model.Setting{
		Key:       key,
		Value:     raw,
		Encrypted: false,
		UpdatedAt: time.Now().UTC(),
	}).Error
}

// SyncTitleOrganizeStateCache refreshes the in-memory settings cache after a
// title organize state transaction has committed successfully.
func SyncTitleOrganizeStateCache(db *database.DB, itemID string, state TitleOrganizeState) {
	if db == nil {
		return
	}
	key, raw, ok, err := encodeTitleOrganizeState(itemID, state)
	if err != nil || !ok {
		return
	}
	db.CacheSetting(key, raw)
}

// SaveTitleOrganizeState persists an item's title organize state atomically.
func SaveTitleOrganizeState(db *database.DB, itemID string, state TitleOrganizeState) error {
	if db == nil || strings.TrimSpace(itemID) == "" {
		return nil
	}
	key, raw, ok, err := encodeTitleOrganizeState(itemID, state)
	if err != nil || !ok {
		return err
	}
	if err := db.Gorm.Transaction(func(tx *gorm.DB) error {
		return SaveTitleOrganizeStateTx(tx, itemID, state)
	}); err != nil {
		return err
	}
	db.CacheSetting(key, raw)
	return nil
}

// TitleOrganizeStateFromExtra extracts a title organize state from a metadata
// provider result's Extra map.
func TitleOrganizeStateFromExtra(extra map[string]any) (TitleOrganizeState, bool) {
	if len(extra) == 0 {
		return TitleOrganizeState{}, false
	}
	raw, ok := extra[MetadataExtraTitleOrganizeState]
	if !ok || raw == nil {
		return TitleOrganizeState{}, false
	}
	var state TitleOrganizeState
	switch v := raw.(type) {
	case TitleOrganizeState:
		state = v
	case *TitleOrganizeState:
		if v == nil {
			return TitleOrganizeState{}, false
		}
		state = *v
	default:
		b, err := json.Marshal(v)
		if err != nil || json.Unmarshal(b, &state) != nil {
			return TitleOrganizeState{}, false
		}
	}
	state.Base = strings.TrimSpace(state.Base)
	state.Applied = strings.TrimSpace(state.Applied)
	state.RuleHash = strings.TrimSpace(state.RuleHash)
	if state.Base == "" || state.Applied == "" || state.RuleHash == "" {
		return TitleOrganizeState{}, false
	}
	return state, true
}
