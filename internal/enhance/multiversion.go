package enhance

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

const introMarkerCardComment = "MediaInfoKeeper.IntroMarkerCard"

// FindCrossLibraryPeerIDs finds non-destructive virtual multi-version peer item IDs in OTHER
// libraries that are strictly within allowedLibIDs (preserving UserLibrary / GroupLibrary isolation).
func FindCrossLibraryPeerIDs(db *database.DB, allowedLibIDs []string, item *model.Item) []string {
	if db == nil || item == nil || len(allowedLibIDs) == 0 {
		return nil
	}
	otherLibs := make([]string, 0, len(allowedLibIDs))
	for _, lid := range allowedLibIDs {
		if lid != "" && lid != item.LibraryID {
			otherLibs = append(otherLibs, lid)
		}
	}
	if len(otherLibs) == 0 {
		return nil
	}

	switch item.Type {
	case "Movie":
		srcPids := parseProviderIDs(item.ProviderIDsJSON)
		tmdb := srcPids["tmdb"]
		imdb := srcPids["imdb"]
		if tmdb == "" && imdb == "" {
			return nil
		}
		var candidates []model.Item
		q := db.Gorm.Select("id", "provider_ids_json").
			Where("library_id IN ? AND type = ? AND soft_deleted_at IS NULL AND id <> ?", otherLibs, "Movie", item.ID)
		if tmdb != "" && imdb != "" {
			q = q.Where("provider_ids_json LIKE ? OR provider_ids_json LIKE ?", "%"+tmdb+"%", "%"+imdb+"%")
		} else if tmdb != "" {
			q = q.Where("provider_ids_json LIKE ?", "%"+tmdb+"%")
		} else {
			q = q.Where("provider_ids_json LIKE ?", "%"+imdb+"%")
		}
		if err := q.Find(&candidates).Error; err != nil || len(candidates) == 0 {
			return nil
		}
		peers := make([]string, 0, len(candidates))
		for _, c := range candidates {
			cpids := parseProviderIDs(c.ProviderIDsJSON)
			if providerIDsMatch(srcPids, cpids) {
				peers = append(peers, c.ID)
			}
		}
		return peers

	case "Episode":
		if item.SeriesID == "" || item.EpisodeNum <= 0 {
			return nil
		}
		var series model.Item
		if err := db.Gorm.Select("id", "provider_ids_json").
			Where("id = ? AND soft_deleted_at IS NULL", item.SeriesID).
			First(&series).Error; err != nil {
			return nil
		}
		srcPids := parseProviderIDs(series.ProviderIDsJSON)
		tmdb := srcPids["tmdb"]
		imdb := srcPids["imdb"]
		if tmdb == "" && imdb == "" {
			return nil
		}
		var peerSeries []model.Item
		q := db.Gorm.Select("id", "provider_ids_json").
			Where("library_id IN ? AND type = ? AND soft_deleted_at IS NULL AND id <> ?", otherLibs, "Series", series.ID)
		if tmdb != "" && imdb != "" {
			q = q.Where("provider_ids_json LIKE ? OR provider_ids_json LIKE ?", "%"+tmdb+"%", "%"+imdb+"%")
		} else if tmdb != "" {
			q = q.Where("provider_ids_json LIKE ?", "%"+tmdb+"%")
		} else {
			q = q.Where("provider_ids_json LIKE ?", "%"+imdb+"%")
		}
		if err := q.Find(&peerSeries).Error; err != nil || len(peerSeries) == 0 {
			return nil
		}
		matchedSeriesIDs := make([]string, 0, len(peerSeries))
		for _, ps := range peerSeries {
			if providerIDsMatch(srcPids, parseProviderIDs(ps.ProviderIDsJSON)) {
				matchedSeriesIDs = append(matchedSeriesIDs, ps.ID)
			}
		}
		if len(matchedSeriesIDs) == 0 {
			return nil
		}
		var peerEps []string
		_ = db.Gorm.Model(&model.Item{}).
			Where("series_id IN ? AND type = ? AND season_num = ? AND episode_num = ? AND soft_deleted_at IS NULL AND id <> ?",
				matchedSeriesIDs, "Episode", item.SeasonNum, item.EpisodeNum, item.ID).
			Pluck("id", &peerEps).Error
		return peerEps
	}
	return nil
}

// FormatBeautifiedMediaSourceName formats a MediaSource DTO name as "{Res} {DV Profile} - {Bitrate} Mbps"
// (matching MediaInfoKeeper's PlaybackMediaSourceName.cs).
func FormatBeautifiedMediaSourceName(ms map[string]any) string {
	if ms == nil {
		return ""
	}
	streams := extractMediaStreams(ms)
	var video map[string]any
	for _, st := range streams {
		if strings.EqualFold(asString(st["Type"]), "Video") {
			video = st
			break
		}
	}
	var w, h int
	var dv string
	if video != nil {
		w = asInt(video["Width"])
		h = asInt(video["Height"])
		dv = dolbyVisionLabel(video)
	}
	if w == 0 && h == 0 {
		w = asInt(ms["Width"])
		h = asInt(ms["Height"])
	}
	if dv == "" {
		if hdr := asString(ms["HDRType"]); hdr != "" {
			dv = dolbyVisionLabel(map[string]any{"VideoRangeType": hdr})
		}
	}

	bitrate := asInt64(ms["Bitrate"])
	if bitrate <= 0 {
		var sum int64
		for _, st := range streams {
			if b, ok := st["IsExternal"].(bool); ok && b {
				continue
			}
			sum += asInt64(st["BitRate"])
		}
		bitrate = sum
	}
	if bitrate <= 0 {
		return ""
	}

	res := resolutionLabel(w, h)
	if res == "" {
		return ""
	}
	mbps := int(math.Round(float64(bitrate) / 1_000_000.0))
	if mbps < 1 {
		mbps = 1
	}
	if dv != "" {
		return fmt.Sprintf("%s %s - %d Mbps", res, dv, mbps)
	}
	return fmt.Sprintf("%s - %d Mbps", res, mbps)
}

// AppendIntroMarkerCards appends read-only Intro/Credits attachment cards to a non-playback
// MediaSource DTO's MediaStreams and orders them Video -> Audio -> IntroMarkerCard -> Subtitle -> Other.
func AppendIntroMarkerCards(ms map[string]any, marker *model.IntroMarker, itemRuntimeTicks int64) {
	if ms == nil || marker == nil {
		return
	}
	hasIntro := marker.IntroStartTicks > 0 || marker.IntroEndTicks > 0
	hasCredits := marker.CreditsStartTicks > 0
	if !hasIntro && !hasCredits {
		return
	}

	streams := extractMediaStreams(ms)
	for _, st := range streams {
		if strings.EqualFold(asString(st["Type"]), "Attachment") && asString(st["Comment"]) == introMarkerCardComment {
			return // already appended
		}
	}

	if hasIntro {
		streams = append(streams, newIntroMarkerCardStream("片头", formatTicksRange(marker.IntroStartTicks, marker.IntroEndTicks)))
	}
	if hasCredits {
		endTicks := asInt64(ms["RunTimeTicks"])
		if endTicks <= 0 {
			endTicks = itemRuntimeTicks
		}
		streams = append(streams, newIntroMarkerCardStream("片尾", formatTicksRange(marker.CreditsStartTicks, endTicks)))
	}

	sort.SliceStable(streams, func(i, j int) bool {
		return streamDisplayOrder(streams[i]) < streamDisplayOrder(streams[j])
	})
	ms["MediaStreams"] = streams
}

// newIntroMarkerCardStream builds an Emby-compatible Attachment MediaStream DTO.
// Emby's C# MediaStream serializes non-nullable boolean/enum defaults (false / "File"),
// and strongly-typed clients such as Yamby fail deserialization if IsDefault/IsForced/etc. are omitted.
func newIntroMarkerCardStream(displayTitle, title string) map[string]any {
	return map[string]any{
		"Type":                   "Attachment",
		"Index":                  -1,
		"DisplayTitle":           displayTitle,
		"Title":                  title,
		"Comment":                introMarkerCardComment,
		"IsDefault":              false,
		"IsForced":               false,
		"IsExternal":             false,
		"IsExternalUrl":          false,
		"IsInterlaced":           false,
		"IsHearingImpaired":      false,
		"IsTextSubtitleStream":   false,
		"SupportsExternalStream": false,
		"Protocol":               "File",
	}
}

func streamDisplayOrder(st map[string]any) int {
	switch strings.ToLower(asString(st["Type"])) {
	case "video":
		return 0
	case "audio":
		return 1
	case "attachment":
		if asString(st["Comment"]) == introMarkerCardComment {
			return 2
		}
		return 5
	case "subtitle":
		return 4
	default:
		return 5
	}
}

func formatTicksRange(startTicks, endTicks int64) string {
	var s, e string
	if startTicks >= 0 && (startTicks > 0 || endTicks > 0) {
		s = formatTicksHMS(startTicks)
	}
	if endTicks > 0 {
		e = formatTicksHMS(endTicks)
	}
	if s != "" && e != "" {
		return s + " - " + e
	}
	if s != "" {
		return s
	}
	return e
}

func formatTicksHMS(ticks int64) string {
	if ticks < 0 {
		ticks = 0
	}
	d := time.Duration(ticks) * 100 * time.Nanosecond
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	sec := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%02d:%02d:%02d", h, m, sec)
}

func resolutionLabel(w, h int) string {
	switch {
	case w >= 3800 || h >= 2000:
		return "4K"
	case h >= 1440:
		return "1440p"
	case h >= 1080:
		return "1080p"
	case h >= 720:
		return "720p"
	case h > 0:
		return fmt.Sprintf("%dp", h)
	default:
		return ""
	}
}

func dolbyVisionLabel(video map[string]any) string {
	extType := strings.ToLower(asString(video["ExtendedVideoType"]))
	extSub := strings.ToLower(asString(video["ExtendedVideoSubType"]))
	vRange := strings.ToLower(asString(video["VideoRange"]))
	vRangeType := strings.ToLower(asString(video["VideoRangeType"]))

	isDV := strings.Contains(extType, "dolbyvision") ||
		strings.Contains(vRange, "dolby") ||
		strings.Contains(vRange, "dovi") ||
		strings.Contains(vRangeType, "dovi") ||
		strings.Contains(vRangeType, "dolby")
	if !isDV {
		return ""
	}
	for _, src := range []string{extSub, vRangeType, vRange} {
		switch {
		case strings.Contains(src, "76"), strings.Contains(src, "profile 7"), strings.Contains(src, "p7"):
			return "DV P7"
		case strings.Contains(src, "81"), strings.Contains(src, "82"), strings.Contains(src, "83"),
			strings.Contains(src, "84"), strings.Contains(src, "85"), strings.Contains(src, "profile 8"), strings.Contains(src, "p8"):
			return "DV P8"
		case strings.Contains(src, "50"), strings.Contains(src, "profile 5"), strings.Contains(src, "p5"):
			return "DV P5"
		case strings.Contains(src, "42"), strings.Contains(src, "profile 4"), strings.Contains(src, "p4"):
			return "DV P4"
		case strings.Contains(src, "61"), strings.Contains(src, "profile 6"), strings.Contains(src, "p6"):
			return "DV P6"
		case strings.Contains(src, "92"), strings.Contains(src, "profile 9"), strings.Contains(src, "p9"):
			return "DV P9"
		case strings.Contains(src, "10"), strings.Contains(src, "profile 1"):
			return "DV P1"
		case strings.Contains(src, "22"), strings.Contains(src, "02"), strings.Contains(src, "profile 2"):
			return "DV P2"
		case strings.Contains(src, "30"), strings.Contains(src, "profile 3"):
			return "DV P3"
		}
	}
	return "DV"
}

func extractMediaStreams(ms map[string]any) []map[string]any {
	raw, ok := ms["MediaStreams"]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []map[string]any:
		out := make([]map[string]any, len(v))
		copy(out, v)
		return out
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, elem := range v {
			if m, ok := elem.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func parseProviderIDs(raw string) map[string]string {
	out := make(map[string]string)
	if strings.TrimSpace(raw) == "" {
		return out
	}
	var m map[string]string
	if json.Unmarshal([]byte(raw), &m) != nil {
		return out
	}
	for k, v := range m {
		lk := strings.ToLower(strings.TrimSpace(k))
		lv := strings.ToLower(strings.TrimSpace(v))
		if lk != "" && lv != "" {
			out[lk] = lv
		}
	}
	return out
}

func providerIDsMatch(a, b map[string]string) bool {
	matched := false
	for _, k := range []string{"tmdb", "imdb"} {
		va, oka := a[k]
		vb, okb := b[k]
		if oka && okb && va != "" && vb != "" {
			if va != vb {
				return false // conflict
			}
			matched = true
		}
	}
	return matched
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case int32:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}
