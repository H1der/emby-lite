package introskip

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"

	"github.com/google/uuid"
)

var (
	introChapterNames = map[string]bool{
		"intro":           true,
		"opening":         true,
		"op":              true,
		"opening credits": true,
		"opening theme":   true,
		"片头":              true,
		"片头曲":             true,
		"オープニング":          true,
		"vorspann":        true,
		"오프닝":             true,
	}

	creditsChapterNames = map[string]bool{
		"credits":      true,
		"end credits":  true,
		"outro":        true,
		"ending":       true,
		"ed":           true,
		"ending theme": true,
		"片尾":           true,
		"片尾曲":          true,
		"演职员表":         true,
		"エンディング":       true,
		"スタッフロール":      true,
		"abspann":      true,
		"엔딩":           true,
		"크레딧":          true,
	}

	plainChapterRe = regexp.MustCompile(`(?i)^(chapter|chap|ch|scene|part|track|第)\s*[\d一二三四五六七八九十百]+(\s*(章|节|部分))?$|^(\d{1,2}:)?\d{2}:\d{2}(\.\d+)?$|^\d{1,3}$`)
)

// testHookAfterMarkerLookup lets tests pause an automatic marker upsert after
// the existing-marker query returns and before any insert/update.
var testHookAfterMarkerLookup func()

// SourcePriority defines the marker overwrite protection hierarchy:
// manual (100) > audio_fingerprint (80) > chapter_map (60) > theintrodb/introdb (50) > play_behavior (30).
func SourcePriority(source string) int {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case SourceManual:
		return 100
	case SourceAudioFingerprint:
		return 80
	case SourceChapterMap:
		return 60
	case SourceTheIntroDB, SourceIntroDB:
		return 50
	case SourcePlayBehavior:
		return 30
	default:
		return 10
	}
}

// IsProtectedSource reports whether a marker source is protected from automatic play-behavior overwrites.
func IsProtectedSource(source string) bool {
	return SourcePriority(source) >= SourcePriority(SourceAudioFingerprint)
}

// IsPlainChapterName reports whether a chapter title is a generic auto-numbered placeholder
// (e.g. "Chapter 01", "00:05:00.000", "第1章") that should be filtered when FilterPlainChapters is enabled.
func IsPlainChapterName(name string) bool {
	s := strings.TrimSpace(name)
	if s == "" {
		return true
	}
	return plainChapterRe.MatchString(s)
}

// FilterPlainChapterRows removes generic auto-numbered chapters while keeping named chapters
// and any chapter carrying an Intro/Credits marker type.
func FilterPlainChapterRows(chapters []model.ItemChapter) []model.ItemChapter {
	if len(chapters) == 0 {
		return chapters
	}
	out := make([]model.ItemChapter, 0, len(chapters))
	for _, ch := range chapters {
		if ch.MarkerType != 0 || !IsPlainChapterName(ch.Name) {
			out = append(out, ch)
		}
	}
	return out
}

// ExtractMarkersFromChapters maps embedded container chapters (OP/Opening/Intro/ED/Credits)
// into IntroStart/IntroEnd/CreditsStart ticks.
func ExtractMarkersFromChapters(chapters []nativeprobe.ChapterInfo, runtimeSecs float64) (introStart, introEnd, creditsStart int64, ok bool) {
	if len(chapters) == 0 {
		return 0, 0, 0, false
	}
	ordered := append([]nativeprobe.ChapterInfo(nil), chapters...)
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].StartSecs < ordered[j].StartSecs
	})

	for i, ch := range ordered {
		norm := normalizeChapterLabel(ch.Title)
		if norm == "" {
			continue
		}
		if introEnd == 0 && introChapterNames[norm] {
			start := ch.StartSecs
			end := ch.EndSecs
			if end <= start && i+1 < len(ordered) {
				end = ordered[i+1].StartSecs
			}
			if end > start && (end-start) >= 5 && (end-start) <= 600 {
				introStart = int64(start * 1e7)
				introEnd = int64(end * 1e7)
				ok = true
			}
			continue
		}
		if creditsStart == 0 && creditsChapterNames[norm] {
			if ch.StartSecs > 0 && (runtimeSecs <= 0 || ch.StartSecs < runtimeSecs) {
				creditsStart = int64(ch.StartSecs * 1e7)
				ok = true
			}
		}
	}
	return introStart, introEnd, creditsStart, ok
}

func normalizeChapterLabel(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.Trim(s, "[]()【】<>:：-–—_ ")
	return strings.TrimSpace(s)
}

// MarkerPatch describes a candidate intro/credits update for a specific Item.
type MarkerPatch struct {
	ItemID            string
	SeriesID          string
	SeasonNum         int
	IntroStartTicks   *int64
	IntroEndTicks     *int64
	CreditsStartTicks *int64
	Source            string
	Confidence        float64
	AllowSamePriority bool
}

// UpsertItemMarker writes or merges an item-level IntroMarker respecting the source priority hierarchy.
// Returns (true, nil) if the database row was created or updated. It is used by
// manual marker writes and callers without a cancellable task context.
func UpsertItemMarker(db *database.DB, patch MarkerPatch) (bool, error) {
	return UpsertItemMarkerContext(context.Background(), db, patch)
}

// UpsertItemMarkerContext is the context-aware variant used by automatic
// detection/scan paths so cancellation and plugin disable abort before any DB
// read or write. Manual marker writes keep using UpsertItemMarker.
func UpsertItemMarkerContext(ctx context.Context, db *database.DB, patch MarkerPatch) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if db == nil || strings.TrimSpace(patch.ItemID) == "" {
		return false, nil
	}
	hasIntro := patch.IntroEndTicks != nil && *patch.IntroEndTicks > 0
	hasCredits := patch.CreditsStartTicks != nil && *patch.CreditsStartTicks > 0
	if !hasIntro && !hasCredits {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	now := time.Now().UTC()
	var existing model.IntroMarker
	gormDB := db.Gorm.WithContext(ctx)
	err := gormDB.Where("item_id = ?", patch.ItemID).First(&existing).Error
	if hook := testHookAfterMarkerLookup; hook != nil {
		hook()
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr
		}
		mk := model.IntroMarker{
			ID:         "intro-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12],
			ItemID:     patch.ItemID,
			SeriesID:   patch.SeriesID,
			SeasonNum:  patch.SeasonNum,
			Source:     patch.Source,
			Confidence: patch.Confidence,
			UpdatedAt:  now,
		}
		if hasIntro {
			if patch.IntroStartTicks != nil && *patch.IntroStartTicks >= 0 {
				mk.IntroStartTicks = *patch.IntroStartTicks
			}
			mk.IntroEndTicks = *patch.IntroEndTicks
		}
		if hasCredits {
			mk.CreditsStartTicks = *patch.CreditsStartTicks
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if createErr := gormDB.Create(&mk).Error; createErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return false, ctxErr
			}
			return false, createErr
		}
		return true, nil
	}

	existingPrio := SourcePriority(existing.Source)
	newPrio := SourcePriority(patch.Source)
	canOverwrite := newPrio > existingPrio || (patch.AllowSamePriority && newPrio == existingPrio)

	changed := false
	if hasIntro {
		startVal := int64(0)
		if patch.IntroStartTicks != nil && *patch.IntroStartTicks >= 0 {
			startVal = *patch.IntroStartTicks
		}
		endVal := *patch.IntroEndTicks
		// Fill missing intro even if existing marker came from a higher-priority source that only had credits.
		if existing.IntroEndTicks == 0 || canOverwrite {
			if existing.IntroStartTicks != startVal || existing.IntroEndTicks != endVal {
				existing.IntroStartTicks = startVal
				existing.IntroEndTicks = endVal
				changed = true
			}
		}
	}
	if hasCredits {
		credVal := *patch.CreditsStartTicks
		if existing.CreditsStartTicks == 0 || canOverwrite {
			if existing.CreditsStartTicks != credVal {
				existing.CreditsStartTicks = credVal
				changed = true
			}
		}
	}

	if !changed {
		return false, nil
	}
	if newPrio >= existingPrio || existing.Source == "" {
		existing.Source = patch.Source
		if patch.Confidence > 0 {
			existing.Confidence = patch.Confidence
		}
	}
	if existing.SeriesID == "" && patch.SeriesID != "" {
		existing.SeriesID = patch.SeriesID
	}
	if existing.SeasonNum == 0 && patch.SeasonNum > 0 {
		existing.SeasonNum = patch.SeasonNum
	}
	existing.UpdatedAt = now
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if saveErr := gormDB.Save(&existing).Error; saveErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr
		}
		return false, saveErr
	}
	return true, nil
}
