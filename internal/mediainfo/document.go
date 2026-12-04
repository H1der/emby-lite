package mediainfo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"
)

const sidecarSuffix = "-mediainfo.json"

var templateTokenRe = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)

// Document matches MediaInfoKeeper's -mediainfo.json array item schema for lossless round-trip compatibility.
type Document struct {
	MediaSourceInfo *EmbyMediaSourceInfo `json:"MediaSourceInfo,omitempty"`
	Chapters        []EmbyChapterInfo    `json:"Chapters"`
	EmbeddedImage   string               `json:"EmbeddedImage,omitempty"`
}

// EmbyMediaSourceInfo mirrors Emby's MediaSourceInfo DTO stored in -mediainfo.json.
type EmbyMediaSourceInfo struct {
	Chapters               []EmbyChapterInfo `json:"Chapters"`
	Protocol               string            `json:"Protocol,omitempty"`
	Type                   string            `json:"Type,omitempty"`
	Container              string            `json:"Container,omitempty"`
	Size                   int64             `json:"Size,omitempty"`
	Name                   string            `json:"Name,omitempty"`
	IsRemote               bool              `json:"IsRemote"`
	HasMixedProtocols      bool              `json:"HasMixedProtocols"`
	RunTimeTicks           int64             `json:"RunTimeTicks,omitempty"`
	Bitrate                int64             `json:"Bitrate,omitempty"`
	SupportsTranscoding    bool              `json:"SupportsTranscoding"`
	SupportsDirectStream   bool              `json:"SupportsDirectStream"`
	SupportsDirectPlay     bool              `json:"SupportsDirectPlay"`
	IsInfiniteStream       bool              `json:"IsInfiniteStream"`
	RequiresOpening        bool              `json:"RequiresOpening"`
	RequiresClosing        bool              `json:"RequiresClosing"`
	RequiresLooping        bool              `json:"RequiresLooping"`
	SupportsProbing        bool              `json:"SupportsProbing"`
	MediaStreams           []EmbyMediaStream `json:"MediaStreams"`
}

// EmbyMediaStream mirrors Emby's MediaStream DTO stored in -mediainfo.json.
type EmbyMediaStream struct {
	Codec                           string  `json:"Codec,omitempty"`
	ColorTransfer                   string  `json:"ColorTransfer,omitempty"`
	ColorPrimaries                  string  `json:"ColorPrimaries,omitempty"`
	ColorSpace                      string  `json:"ColorSpace,omitempty"`
	TimeBase                        string  `json:"TimeBase,omitempty"`
	VideoRange                      string  `json:"VideoRange,omitempty"`
	Title                           string  `json:"Title,omitempty"`
	DisplayTitle                    string  `json:"DisplayTitle,omitempty"`
	Language                        string  `json:"Language,omitempty"`
	DisplayLanguage                 string  `json:"DisplayLanguage,omitempty"`
	IsInterlaced                    bool    `json:"IsInterlaced"`
	ChannelLayout                   string  `json:"ChannelLayout,omitempty"`
	BitRate                         int64   `json:"BitRate,omitempty"`
	BitDepth                        int     `json:"BitDepth,omitempty"`
	Channels                        int     `json:"Channels,omitempty"`
	SampleRate                      int     `json:"SampleRate,omitempty"`
	IsDefault                       bool    `json:"IsDefault"`
	IsForced                        bool    `json:"IsForced"`
	IsHearingImpaired               bool    `json:"IsHearingImpaired"`
	Height                          int     `json:"Height,omitempty"`
	Width                           int     `json:"Width,omitempty"`
	AverageFrameRate                float64 `json:"AverageFrameRate,omitempty"`
	RealFrameRate                   float64 `json:"RealFrameRate,omitempty"`
	Profile                         string  `json:"Profile,omitempty"`
	Type                            string  `json:"Type,omitempty"`
	AspectRatio                     string  `json:"AspectRatio,omitempty"`
	Index                           int     `json:"Index"`
	IsExternal                      bool    `json:"IsExternal"`
	IsTextSubtitleStream            bool    `json:"IsTextSubtitleStream"`
	SupportsExternalStream          bool    `json:"SupportsExternalStream"`
	Protocol                        string  `json:"Protocol,omitempty"`
	PixelFormat                     string  `json:"PixelFormat,omitempty"`
	Level                           int     `json:"Level,omitempty"`
	ExtendedVideoType               string  `json:"ExtendedVideoType,omitempty"`
	ExtendedVideoSubType            string  `json:"ExtendedVideoSubType,omitempty"`
	ExtendedVideoSubTypeDescription string  `json:"ExtendedVideoSubTypeDescription,omitempty"`
}

// EmbyChapterInfo mirrors Emby's ChapterInfo DTO stored in -mediainfo.json.
type EmbyChapterInfo struct {
	StartPositionTicks int64  `json:"StartPositionTicks"`
	Name               string `json:"Name,omitempty"`
	MarkerType         string `json:"MarkerType,omitempty"`
	ChapterIndex       int    `json:"ChapterIndex,omitempty"`
}

// PathInput provides metadata needed to expand MediaInfoKeeper path templates.
type PathInput struct {
	MediaPath string
	ItemType  string // Movie | Episode | Series | Season
	TMDBID    string
}

// ResolvePath resolves the primary -mediainfo.json path using MediaInfoKeeper's exact template semantics.
// When rootTemplate is empty, places the sidecar next to the media file.
func ResolvePath(in PathInput, rootTemplate string) string {
	mediaPath := strings.TrimSpace(in.MediaPath)
	if mediaPath == "" {
		return ""
	}
	dir := filepath.Dir(mediaPath)
	ext := filepath.Ext(mediaPath)
	baseNoExt := strings.TrimSuffix(filepath.Base(mediaPath), ext)
	fileName := baseNoExt + sidecarSuffix

	tmpl := strings.TrimSpace(rootTemplate)
	if tmpl == "" {
		return filepath.Join(dir, fileName)
	}

	if containsSupportedToken(tmpl) {
		expanded := expandPathTemplate(tmpl, in, dir, baseNoExt, ext)
		expanded = strings.TrimSpace(expanded)
		if expanded == "" {
			return filepath.Join(dir, fileName)
		}
		if strings.EqualFold(filepath.Ext(expanded), ".json") {
			return filepath.Clean(expanded)
		}
		return filepath.Join(filepath.Clean(expanded), fileName)
	}

	return filepath.Join(filepath.Clean(tmpl), fileName)
}

// FallbackPath returns a collision-free fallback path under <dataDir>/mediainfo/fallback
// used automatically when the configured path (e.g. a read-only :ro media directory) is not writable.
func FallbackPath(in PathInput, dataDir string) string {
	mediaPath := strings.TrimSpace(in.MediaPath)
	if mediaPath == "" {
		return ""
	}
	baseRoot := filepath.Join(strings.TrimSpace(dataDir), "mediainfo")
	if strings.TrimSpace(dataDir) == "" {
		baseRoot = filepath.Join(".", "data", "mediainfo")
	}
	ext := filepath.Ext(mediaPath)
	baseNoExt := strings.TrimSuffix(filepath.Base(mediaPath), ext)
	sum := sha256.Sum256([]byte(filepath.Clean(mediaPath)))
	prefix := hex.EncodeToString(sum[:6])
	return filepath.Join(baseRoot, "fallback", prefix+"-"+baseNoExt+sidecarSuffix)
}

// CandidateReadPaths returns deduplicated paths to check when restoring -mediainfo.json:
// 1) Configured root/template path
// 2) Read-only fallback path under DATA_DIR
// 3) Beside media file (picks up pre-existing MediaInfoKeeper sidecars automatically)
func CandidateReadPaths(in PathInput, rootTemplate, dataDir string) []string {
	candidates := []string{
		ResolvePath(in, rootTemplate),
		FallbackPath(in, dataDir),
		ResolvePath(in, ""),
	}
	seen := make(map[string]bool, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, p := range candidates {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		key := strings.ToLower(filepath.Clean(p))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, filepath.Clean(p))
	}
	return out
}

func containsSupportedToken(tmpl string) bool {
	for _, m := range templateTokenRe.FindAllStringSubmatch(tmpl, -1) {
		if len(m) >= 2 && isSupportedToken(m[1]) {
			return true
		}
	}
	return false
}

func isSupportedToken(token string) bool {
	switch token {
	case "parentFolderPath", "fileNameWithoutExtension", "extension", "type", "tmdbId", "mediaType":
		return true
	default:
		return false
	}
}

func expandPathTemplate(tmpl string, in PathInput, dir, baseNoExt, ext string) string {
	var b strings.Builder
	last := 0
	matches := templateTokenRe.FindAllStringSubmatchIndex(tmpl, -1)
	for _, idx := range matches {
		b.WriteString(tmpl[last:idx[0]])
		token := tmpl[idx[2]:idx[3]]
		val, ok := resolveTokenValue(token, in, dir, baseNoExt, ext)
		if !ok {
			b.WriteString(tmpl[idx[0]:idx[1]])
		} else {
			prevChar := byte(0)
			if idx[0] > 0 {
				prevChar = tmpl[idx[0]-1]
			}
			nextChar := byte(0)
			if idx[1] < len(tmpl) {
				nextChar = tmpl[idx[1]]
			}
			val = normalizeTemplateBoundary(val, prevChar, nextChar)
			b.WriteString(val)
		}
		last = idx[1]
	}
	b.WriteString(tmpl[last:])
	return b.String()
}

func resolveTokenValue(token string, in PathInput, dir, baseNoExt, ext string) (string, bool) {
	switch token {
	case "parentFolderPath":
		return dir, true
	case "fileNameWithoutExtension":
		return baseNoExt, true
	case "extension":
		return ext, true
	case "type":
		switch strings.ToLower(in.ItemType) {
		case "movie":
			return "movie", true
		case "series", "season", "episode":
			return "tv", true
		default:
			return "", true
		}
	case "tmdbId":
		return strings.TrimSpace(in.TMDBID), true
	case "mediaType":
		return "video", true
	default:
		return "", false
	}
}

func normalizeTemplateBoundary(val string, prevChar, nextChar byte) string {
	if val == "" {
		return ""
	}
	if isDirSep(prevChar) {
		val = trimPathRoot(val)
	}
	if isDirSep(nextChar) {
		val = strings.TrimRight(val, `/\`)
	}
	return val
}

func isDirSep(c byte) bool {
	return c == '/' || c == '\\'
}

func trimPathRoot(p string) string {
	if len(p) >= 2 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' {
		p = p[2:]
	}
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
		seps := 0
		for i := 2; i < len(p); i++ {
			if isDirSep(p[i]) {
				seps++
				if seps == 2 {
					p = p[i+1:]
					break
				}
			}
		}
	}
	return strings.TrimLeft(p, `/\`)
}

// ParseDocuments decodes a -mediainfo.json payload (array format or single object fallback).
func ParseDocuments(raw []byte) ([]Document, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, errors.New("empty mediainfo json")
	}
	if strings.HasPrefix(trimmed, "[") {
		var docs []Document
		if err := json.Unmarshal(raw, &docs); err != nil {
			return nil, err
		}
		return docs, nil
	}
	var single Document
	if err := json.Unmarshal(raw, &single); err != nil {
		return nil, err
	}
	return []Document{single}, nil
}

// ReadDocument searches candidate paths and returns the first valid -mediainfo.json document.
func ReadDocument(in PathInput, rootTemplate, dataDir string) (*Document, string, error) {
	for _, p := range CandidateReadPaths(in, rootTemplate, dataDir) {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		docs, err := ParseDocuments(raw)
		if err != nil || len(docs) == 0 {
			continue
		}
		if docs[0].HasPayload() {
			return &docs[0], p, nil
		}
	}
	return nil, "", os.ErrNotExist
}

// WriteDocument writes a MediaInfoKeeper-compatible -mediainfo.json file atomically.
// If the configured destination is read-only / permission-denied, it falls back to <dataDir>/mediainfo/fallback
// and logs a warning so read-only media mounts never fail persistence.
func WriteDocument(in PathInput, doc *Document, rootTemplate, dataDir string) (writtenPath string, usedFallback bool, err error) {
	if doc == nil || !doc.HasPayload() {
		return "", false, errors.New("empty mediainfo document")
	}
	primary := ResolvePath(in, rootTemplate)
	if primary == "" {
		return "", false, errors.New("cannot resolve mediainfo json path")
	}
	payload, err := json.MarshalIndent([]Document{*doc}, "", "    ")
	if err != nil {
		return "", false, err
	}

	if writeErr := writeFileAtomic(primary, payload); writeErr == nil {
		return primary, false, nil
	} else {
		fb := FallbackPath(in, dataDir)
		if fb == "" || strings.EqualFold(filepath.Clean(fb), filepath.Clean(primary)) {
			return "", false, writeErr
		}
		if fbErr := writeFileAtomic(fb, payload); fbErr != nil {
			return "", false, fmt.Errorf("primary write (%s) failed: %v; fallback (%s) failed: %w", primary, writeErr, fb, fbErr)
		}
		slog.Warn("mediainfo json path not writable, fell back to data_dir", "primary", primary, "fallback", fb, "err", writeErr)
		return fb, true, nil
	}
}

func writeFileAtomic(target string, data []byte) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".mediainfo-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	ok = true
	return nil
}

// DeleteDocument removes any persisted -mediainfo.json at the configured or fallback paths.
func DeleteDocument(in PathInput, rootTemplate, dataDir string) (deleted []string) {
	targets := []string{
		ResolvePath(in, rootTemplate),
		FallbackPath(in, dataDir),
	}
	seen := make(map[string]bool, len(targets))
	for _, p := range targets {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		key := strings.ToLower(clean)
		if seen[key] {
			continue
		}
		seen[key] = true
		if err := os.Remove(clean); err == nil {
			deleted = append(deleted, clean)
		}
	}
	return deleted
}

func (d *Document) HasPayload() bool {
	if d == nil {
		return false
	}
	return d.MediaSourceInfo != nil || len(d.Chapters) > 0 || strings.TrimSpace(d.EmbeddedImage) != ""
}

// ToProbeResult converts a MediaInfoKeeper Document into emby-lite's nativeprobe.Result.
func (d *Document) ToProbeResult() *nativeprobe.Result {
	if d == nil || d.MediaSourceInfo == nil {
		return nil
	}
	msi := d.MediaSourceInfo
	res := &nativeprobe.Result{
		Container: strings.ToLower(strings.TrimSpace(msi.Container)),
		FileSize:  msi.Size,
		Bitrate:   msi.Bitrate,
		Engine:    "mediainfo-json",
	}
	if msi.RunTimeTicks > 0 {
		res.DurationSecs = float64(msi.RunTimeTicks) / 1e7
	}
	for _, s := range msi.MediaStreams {
		if s.IsExternal {
			continue
		}
		stType := normalizeStreamType(s.Type)
		if stType == "" {
			continue
		}
		st := nativeprobe.StreamInfo{
			Type:                 stType,
			Index:                s.Index,
			Codec:                nativeprobe.NormalizeCodec(s.Codec),
			Language:             s.Language,
			DisplayLanguage:      s.DisplayLanguage,
			Title:                s.Title,
			DisplayTitle:         s.DisplayTitle,
			Width:                s.Width,
			Height:               s.Height,
			Channels:             s.Channels,
			ChannelLayout:        s.ChannelLayout,
			SampleRate:           s.SampleRate,
			BitRate:              s.BitRate,
			BitDepth:             s.BitDepth,
			Profile:              s.Profile,
			Level:                s.Level,
			PixelFormat:          s.PixelFormat,
			ColorSpace:           s.ColorSpace,
			ColorTransfer:        s.ColorTransfer,
			ColorPrimaries:       s.ColorPrimaries,
			AspectRatio:          s.AspectRatio,
			AverageFrameRate:     s.AverageFrameRate,
			RealFrameRate:        s.RealFrameRate,
			VideoRange:           s.VideoRange,
			ExtendedVideoType:    s.ExtendedVideoType,
			ExtendedVideoSubType: s.ExtendedVideoSubType,
			IsDefault:            s.IsDefault,
			IsForced:             s.IsForced,
			IsExternal:           false,
		}
		if st.Type == "Video" && st.ExtendedVideoType == "DolbyVision" && st.VideoRange == "" {
			st.VideoRange = "DOVI"
		}
		res.Streams = append(res.Streams, st)
	}

	chapters := d.Chapters
	if len(chapters) == 0 && len(msi.Chapters) > 0 {
		chapters = msi.Chapters
	}
	for _, ch := range chapters {
		res.Chapters = append(res.Chapters, nativeprobe.ChapterInfo{
			StartSecs: float64(ch.StartPositionTicks) / 1e7,
			Title:     ch.Name,
		})
	}
	res.Finalize(msi.Size)
	return res
}

// FromProbeResult converts a nativeprobe.Result + source metadata into a MediaInfoKeeper Document.
func FromProbeResult(src *model.MediaSource, res *nativeprobe.Result) *Document {
	if res == nil {
		return nil
	}
	name := ""
	isRemote := false
	fileSize := res.FileSize
	if src != nil {
		name = src.VersionLabel
		if name == "" && src.Path != "" {
			name = strings.TrimSuffix(filepath.Base(src.Path), filepath.Ext(src.Path))
		}
		isRemote = src.SourceType == "strm"
		if fileSize <= 0 {
			fileSize = src.FileSize
		}
	}

	streams := make([]EmbyMediaStream, 0, len(res.Streams))
	for i, s := range res.Streams {
		if s.IsExternal {
			continue
		}
		extType := s.ExtendedVideoType
		if extType == "" {
			extType = "None"
		}
		extSub := s.ExtendedVideoSubType
		if extSub == "" {
			extSub = "None"
		}
		streams = append(streams, EmbyMediaStream{
			Codec:                s.Codec,
			ColorTransfer:        s.ColorTransfer,
			ColorPrimaries:       s.ColorPrimaries,
			ColorSpace:           s.ColorSpace,
			VideoRange:           s.VideoRange,
			Title:                s.Title,
			DisplayTitle:         s.DisplayTitle,
			Language:             s.Language,
			DisplayLanguage:      s.DisplayLanguage,
			ChannelLayout:        s.ChannelLayout,
			BitRate:              s.BitRate,
			BitDepth:             s.BitDepth,
			Channels:             s.Channels,
			SampleRate:           s.SampleRate,
			IsDefault:            s.IsDefault,
			IsForced:             s.IsForced,
			Height:               s.Height,
			Width:                s.Width,
			AverageFrameRate:     s.AverageFrameRate,
			RealFrameRate:        s.RealFrameRate,
			Profile:              s.Profile,
			Type:                 s.Type,
			AspectRatio:          s.AspectRatio,
			Index:                i,
			IsExternal:           false,
			Protocol:             "File",
			PixelFormat:          s.PixelFormat,
			Level:                s.Level,
			ExtendedVideoType:    extType,
			ExtendedVideoSubType: extSub,
		})
	}

	chapters := make([]EmbyChapterInfo, 0, len(res.Chapters))
	for i, ch := range res.Chapters {
		chapters = append(chapters, EmbyChapterInfo{
			StartPositionTicks: int64(ch.StartSecs * 1e7),
			Name:               ch.Title,
			ChapterIndex:       i,
		})
	}

	return &Document{
		MediaSourceInfo: &EmbyMediaSourceInfo{
			Chapters:             []EmbyChapterInfo{},
			Protocol:             "File",
			Type:                 "Default",
			Container:            res.Container,
			Size:                 fileSize,
			Name:                 name,
			IsRemote:             isRemote,
			RunTimeTicks:         int64(res.DurationSecs * 1e7),
			Bitrate:              res.Bitrate,
			SupportsTranscoding:  false,
			SupportsDirectStream: true,
			SupportsDirectPlay:   true,
			SupportsProbing:      true,
			MediaStreams:         streams,
		},
		Chapters: chapters,
	}
}

// FromDBSource builds a MediaInfoKeeper Document from persisted DB MediaSource + ItemChapters.
func FromDBSource(src *model.MediaSource, chapters []model.ItemChapter) *Document {
	if src == nil || strings.TrimSpace(src.ProbeJSON) == "" || strings.TrimSpace(src.ProbeJSON) == "null" {
		return nil
	}
	var streams []nativeprobe.StreamInfo
	if err := json.Unmarshal([]byte(src.ProbeJSON), &streams); err != nil || len(streams) == 0 {
		return nil
	}
	res := &nativeprobe.Result{
		Container:    src.Container,
		FileSize:     src.FileSize,
		DurationSecs: src.DurationSecs,
		Bitrate:      src.Bitrate,
		Width:        src.Width,
		Height:       src.Height,
		VideoCodec:   src.VideoCodec,
		HDRType:      src.HDRType,
		Streams:      streams,
	}
	for _, ch := range chapters {
		res.Chapters = append(res.Chapters, nativeprobe.ChapterInfo{
			StartSecs: float64(ch.StartTicks) / 1e7,
			Title:     ch.Name,
		})
	}
	return FromProbeResult(src, res)
}

func normalizeStreamType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "video":
		return "Video"
	case "audio":
		return "Audio"
	case "subtitle":
		return "Subtitle"
	default:
		return ""
	}
}

// ExtractTMDBID parses "Tmdb" from Item.ProviderIDsJSON.
func ExtractTMDBID(providerIDsJSON string) string {
	if strings.TrimSpace(providerIDsJSON) == "" {
		return ""
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(providerIDsJSON), &m); err != nil {
		return ""
	}
	for k, v := range m {
		if strings.EqualFold(k, "tmdb") && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
