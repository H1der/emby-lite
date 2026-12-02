package image

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	stdimg "image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/webp"
)

const (
	DefaultSDRExtractTimeoutMs = 10000
	DefaultHDRExtractTimeoutMs = 20000
	DefaultCoverMaxWidth       = 1280
)

var (
	primaryEmbeddedNames  = []string{"poster", "folder", "cover", "default", "movie", "show"}
	backdropEmbeddedNames = []string{"backdrop", "background", "art"}
	logoEmbeddedNames     = []string{"logo"}
)

// ExtractorOptions configures the Jellyfin-style FFmpeg cover extractor.
type ExtractorOptions struct {
	FFmpegPath   string
	FFprobePath  string
	Concurrency  int
	TimeoutMs    int
	PerfTradeoff bool
	MaxWidth     int
	Threads      int
}

// VideoStreamMeta describes the primary video stream used for screen grabbing.
type VideoStreamMeta struct {
	Index        int
	Codec        string
	Width        int
	Height       int
	IsInterlaced bool
	VideoRange   string // SDR | HDR10 | HLG | DOVI
}

// AttachmentMeta describes a container attachment (e.g. MKV cover attachment).
type AttachmentMeta struct {
	Index    int
	FileName string
	MimeType string
}

// EmbeddedImageMeta describes an attached picture stream (e.g. MP4/MKV attached_pic).
type EmbeddedImageMeta struct {
	Index    int
	Codec    string
	Comment  string
	FileName string
}

// MediaProbeSummary contains container and stream metadata needed for embedded extraction & screen grabbing.
type MediaProbeSummary struct {
	Container      string
	DurationSecs   float64
	VideoStream    *VideoStreamMeta
	Attachments    []AttachmentMeta
	EmbeddedImages []EmbeddedImageMeta
}

// EmbeddedCandidate identifies a chosen container attachment or attached_pic stream for an image kind.
type EmbeddedCandidate struct {
	Kind         string // Primary | Backdrop | Logo
	IsAttachment bool
	StreamIndex  int
	Ext          string
}

// ExtractedImage describes a cover image written to disk by VideoExtractor.
type ExtractedImage struct {
	Kind   string // Primary | Backdrop | Logo
	Path   string
	Ext    string
	Width  int
	Height int
	Method string // embedded_attachment | embedded_stream | screen_grab
}

// VideoExtractor implements Jellyfin-style two-tier cover extraction:
// 1. EmbeddedImageProvider (Order 99): MKV attachments + attached_pic streams
// 2. VideoImageProvider / Screen Grabber (Order 100): 10% offset + bwdif/scale/thumbnail=n=24/HDR tonemap + two-stage retry
type VideoExtractor struct {
	ffmpegBin    string
	ffprobeBin   string
	concurrency  int
	timeoutMs    int
	perfTradeoff bool
	maxWidth     int
	threads      int

	sem chan struct{}

	filterOnce     sync.Once
	supportedFltrs map[string]bool
}

// NewVideoExtractor creates a VideoExtractor, auto-discovering ffmpeg/ffprobe if paths are not provided.
func NewVideoExtractor(opts ExtractorOptions) *VideoExtractor {
	ffmpegBin := strings.TrimSpace(opts.FFmpegPath)
	if ffmpegBin == "" {
		if found, err := exec.LookPath("ffmpeg"); err == nil {
			ffmpegBin = found
		}
	}
	ffprobeBin := strings.TrimSpace(opts.FFprobePath)
	if ffprobeBin == "" {
		if found, err := exec.LookPath("ffprobe"); err == nil {
			ffprobeBin = found
		}
	}

	conc := opts.Concurrency
	if conc <= 0 {
		conc = runtime.NumCPU()
		if conc < 1 {
			conc = 1
		}
		if conc > 4 {
			conc = 4
		}
	}

	maxW := opts.MaxWidth
	if maxW <= 0 {
		maxW = DefaultCoverMaxWidth
	}

	threads := opts.Threads
	if threads <= 0 {
		if conc > 1 {
			threads = 2
		} else {
			threads = 0
		}
	}

	return &VideoExtractor{
		ffmpegBin:    ffmpegBin,
		ffprobeBin:   ffprobeBin,
		concurrency:  conc,
		timeoutMs:    opts.TimeoutMs,
		perfTradeoff: opts.PerfTradeoff,
		maxWidth:     maxW,
		threads:      threads,
		sem:          make(chan struct{}, conc),
	}
}

func (e *VideoExtractor) Available() bool {
	return e != nil && e.ffmpegBin != ""
}

func (e *VideoExtractor) HasFFprobe() bool {
	return e != nil && e.ffprobeBin != ""
}

func (e *VideoExtractor) Concurrency() int {
	if e == nil {
		return 0
	}
	return e.concurrency
}

func (e *VideoExtractor) FFmpegPath() string {
	if e == nil {
		return ""
	}
	return e.ffmpegBin
}

func (e *VideoExtractor) acquire(ctx context.Context) error {
	select {
	case e.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *VideoExtractor) release() {
	<-e.sem
}

func (e *VideoExtractor) supportsFilter(name string) bool {
	e.filterOnce.Do(func() {
		e.supportedFltrs = map[string]bool{}
		if e.ffmpegBin == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, e.ffmpegBin, "-hide_banner", "-filters").Output()
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				// Format: " ... tonemapx          V->V       ..."
				e.supportedFltrs[strings.ToLower(fields[1])] = true
			}
		}
	})
	return e.supportedFltrs[strings.ToLower(name)]
}

func (e *VideoExtractor) extractTimeout(hdr bool) time.Duration {
	if e.timeoutMs > 0 {
		return time.Duration(e.timeoutMs) * time.Millisecond
	}
	if hdr {
		return DefaultHDRExtractTimeoutMs * time.Millisecond
	}
	return DefaultSDRExtractTimeoutMs * time.Millisecond
}

// ProbeMedia inspects streams and attachments of a local media file via ffprobe.
func (e *VideoExtractor) ProbeMedia(ctx context.Context, inputPath string) (*MediaProbeSummary, error) {
	if e.ffprobeBin == "" {
		return nil, errors.New("ffprobe unavailable")
	}
	if err := e.acquire(ctx); err != nil {
		return nil, err
	}
	defer e.release()

	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, e.ffprobeBin,
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		inputPath,
	)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return ParseFFprobeJSON(out)
}

// ParseFFprobeJSON parses ffprobe -show_format -show_streams JSON output into a MediaProbeSummary.
func ParseFFprobeJSON(raw []byte) (*MediaProbeSummary, error) {
	var parsed struct {
		Format struct {
			FormatName string `json:"format_name"`
			Duration   string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			Index         int               `json:"index"`
			CodecType     string            `json:"codec_type"`
			CodecName     string            `json:"codec_name"`
			Width         int               `json:"width"`
			Height        int               `json:"height"`
			FieldOrder    string            `json:"field_order"`
			ColorTransfer string            `json:"color_transfer"`
			Tags          map[string]string `json:"tags"`
			Disposition   map[string]int    `json:"disposition"`
			SideDataList  []struct {
				SideDataType string `json:"side_data_type"`
			} `json:"side_data_list"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}

	summary := &MediaProbeSummary{}
	if names := strings.Split(parsed.Format.FormatName, ","); len(names) > 0 {
		c := strings.TrimSpace(strings.ToLower(names[0]))
		if c == "matroska" {
			c = "mkv"
		}
		summary.Container = c
	}
	summary.DurationSecs, _ = strconv.ParseFloat(strings.TrimSpace(parsed.Format.Duration), 64)

	tagCI := func(tags map[string]string, keys ...string) string {
		for _, want := range keys {
			for k, v := range tags {
				if strings.EqualFold(k, want) && strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
		}
		return ""
	}

	for _, s := range parsed.Streams {
		switch strings.ToLower(s.CodecType) {
		case "attachment":
			fn := tagCI(s.Tags, "filename", "title")
			mime := tagCI(s.Tags, "mimetype")
			if isImageAttachment(fn, mime) {
				summary.Attachments = append(summary.Attachments, AttachmentMeta{
					Index:    s.Index,
					FileName: fn,
					MimeType: mime,
				})
			}
		case "video":
			if s.Disposition["attached_pic"] == 1 {
				summary.EmbeddedImages = append(summary.EmbeddedImages, EmbeddedImageMeta{
					Index:    s.Index,
					Codec:    strings.ToLower(strings.TrimSpace(s.CodecName)),
					Comment:  tagCI(s.Tags, "comment", "title", "description"),
					FileName: tagCI(s.Tags, "filename"),
				})
				continue
			}
			// Pick first regular video stream (or prefer default video stream if not yet chosen).
			isDefault := s.Disposition["default"] == 1
			if summary.VideoStream == nil || (isDefault && summary.VideoStream.Index != s.Index && !isFirstDefault(parsed.Streams, summary.VideoStream.Index)) {
				vr := "SDR"
				hasDoVi := false
				for _, sd := range s.SideDataList {
					if strings.Contains(strings.ToLower(sd.SideDataType), "dovi") ||
						strings.Contains(strings.ToLower(sd.SideDataType), "dolby vision") {
						hasDoVi = true
						break
					}
				}
				switch {
				case hasDoVi:
					vr = "DOVI"
				case strings.EqualFold(s.ColorTransfer, "smpte2084"):
					vr = "HDR10"
				case strings.EqualFold(s.ColorTransfer, "arib-std-b67"):
					vr = "HLG"
				}
				fo := strings.ToLower(strings.TrimSpace(s.FieldOrder))
				interlaced := fo == "tt" || fo == "bb" || fo == "tb" || fo == "bt"
				summary.VideoStream = &VideoStreamMeta{
					Index:        s.Index,
					Codec:        strings.ToLower(strings.TrimSpace(s.CodecName)),
					Width:        s.Width,
					Height:       s.Height,
					IsInterlaced: interlaced,
					VideoRange:   vr,
				}
			}
		}
	}
	return summary, nil
}

func isFirstDefault(streams []struct {
	Index         int               `json:"index"`
	CodecType     string            `json:"codec_type"`
	CodecName     string            `json:"codec_name"`
	Width         int               `json:"width"`
	Height        int               `json:"height"`
	FieldOrder    string            `json:"field_order"`
	ColorTransfer string            `json:"color_transfer"`
	Tags          map[string]string `json:"tags"`
	Disposition   map[string]int    `json:"disposition"`
	SideDataList  []struct {
		SideDataType string `json:"side_data_type"`
	} `json:"side_data_list"`
}, idx int) bool {
	for _, s := range streams {
		if s.Index == idx {
			return s.Disposition["default"] == 1
		}
	}
	return false
}

func isImageAttachment(fileName, mimeType string) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(mimeType)), "image/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(fileName))) {
	case ".jpg", ".jpeg", ".png", ".webp", ".bmp", ".gif":
		return true
	default:
		return false
	}
}

func extFromAttachment(fileName, mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/bmp":
		return ".bmp"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	}
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(fileName))) {
	case ".png":
		return ".png"
	case ".webp":
		return ".webp"
	case ".gif":
		return ".gif"
	case ".bmp":
		return ".bmp"
	default:
		return ".jpg"
	}
}

func extFromEmbeddedCodec(codec string) string {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "png":
		return ".png"
	case "webp":
		return ".webp"
	case "gif":
		return ".gif"
	case "bmp":
		return ".bmp"
	default:
		return ".jpg"
	}
}

// SelectEmbeddedCandidates implements Jellyfin EmbeddedImageProvider matching rules.
// For episodes, only Primary is considered; for movies/other videos, Primary, Backdrop, and Logo are considered.
func SelectEmbeddedCandidates(summary *MediaProbeSummary, isEpisode bool, wantedKinds map[string]bool) []EmbeddedCandidate {
	if summary == nil {
		return nil
	}
	kinds := []string{"Primary", "Backdrop", "Logo"}
	if isEpisode {
		kinds = []string{"Primary"}
	}

	containsAny := func(s string, keywords []string) bool {
		low := strings.ToLower(s)
		for _, kw := range keywords {
			if strings.Contains(low, kw) {
				return true
			}
		}
		return false
	}

	var out []EmbeddedCandidate
	for _, kind := range kinds {
		if len(wantedKinds) > 0 && !wantedKinds[kind] {
			continue
		}
		var keywords []string
		switch kind {
		case "Primary":
			keywords = primaryEmbeddedNames
		case "Backdrop":
			keywords = backdropEmbeddedNames
		case "Logo":
			keywords = logoEmbeddedNames
		default:
			continue
		}

		// 1. Attachments first (MKV cover attachments).
		matched := false
		for _, att := range summary.Attachments {
			if att.FileName != "" && containsAny(att.FileName, keywords) {
				out = append(out, EmbeddedCandidate{
					Kind:         kind,
					IsAttachment: true,
					StreamIndex:  att.Index,
					Ext:          extFromAttachment(att.FileName, att.MimeType),
				})
				matched = true
				break
			}
		}
		if matched {
			continue
		}

		// 2. Fall back to attached_pic streams.
		if len(summary.EmbeddedImages) == 0 {
			continue
		}
		var chosen *EmbeddedImageMeta
		for i := range summary.EmbeddedImages {
			em := &summary.EmbeddedImages[i]
			if (em.Comment != "" && containsAny(em.Comment, keywords)) ||
				(em.FileName != "" && containsAny(em.FileName, keywords)) {
				chosen = em
				break
			}
		}
		// Jellyfin rule: for Primary only, default to first embedded image if none matched by label.
		if chosen == nil && kind == "Primary" {
			chosen = &summary.EmbeddedImages[0]
		}
		if chosen != nil {
			out = append(out, EmbeddedCandidate{
				Kind:         kind,
				IsAttachment: false,
				StreamIndex:  chosen.Index,
				Ext:          extFromEmbeddedCodec(chosen.Codec),
			})
		}
	}
	return out
}

// ComputeScreenGrabOffset implements Jellyfin VideoImageProvider offset logic:
// 10% into the video when duration is known, otherwise 10 seconds.
func ComputeScreenGrabOffset(durationSecs float64) time.Duration {
	if durationSecs > 0 {
		d := time.Duration(durationSecs * 0.10 * float64(time.Second))
		if d < 0 {
			return 0
		}
		return d
	}
	return 10 * time.Second
}

// ScreenGrabFilterConfig controls FFmpeg argument construction (pure function for testability).
type ScreenGrabFilterConfig struct {
	InputPath    string
	OutputPath   string
	Container    string
	VideoStream  *VideoStreamMeta
	Offset       time.Duration
	UseIFrame    bool
	PerfTradeoff bool
	MaxWidth     int
	Threads      int
	HasTonemapX  bool
	HasZscale    bool
	HasTonemap   bool
}

// BuildScreenGrabArgs constructs the Jellyfin-style FFmpeg command arguments for video frame extraction.
// Filter chain order: deint (bwdif) -> scale (SAR + maxWidth) -> thumbnail=n=24 -> SW HDR tonemap.
func BuildScreenGrabArgs(cfg ScreenGrabFilterConfig) (args []string, isHDR bool) {
	var filters []string

	// 1. Deinterlace interlaced video streams.
	if cfg.VideoStream != nil && cfg.VideoStream.IsInterlaced {
		filters = append(filters, "bwdif=0:-1:0")
	}

	// 2. Correct non-square pixel SAR and cap width to keep cover size lightweight.
	if cfg.MaxWidth > 0 {
		filters = append(filters, fmt.Sprintf("scale=w='min(%d,round(iw*sar/2)*2)':h=-2", cfg.MaxWidth))
	} else {
		filters = append(filters, "scale=round(iw*sar/2)*2:round(ih/2)*2")
	}

	// 3. Smart frame selection: sample 24 frames and pick the most representative (avoids black frames).
	enableThumbnail := !cfg.PerfTradeoff && cfg.UseIFrame && !strings.EqualFold(cfg.Container, "wtv")
	if enableThumbnail {
		filters = append(filters, "thumbnail=n=24")
	}

	// 4. Software HDR/DoVi tone-mapping placed AFTER thumbnail so it only runs on the single chosen frame.
	vr := ""
	if cfg.VideoStream != nil {
		vr = strings.ToUpper(strings.TrimSpace(cfg.VideoStream.VideoRange))
	}
	if vr != "" && vr != "SDR" {
		if cfg.HasTonemapX {
			peak := "100"
			if vr == "DOVI" {
				peak = "400"
			}
			isHDR = true
			filters = append(filters, fmt.Sprintf("tonemapx=tonemap=bt2390:desat=0:peak=%s:t=bt709:m=bt709:p=bt709:format=yuv420p:range=full", peak))
		} else if cfg.HasZscale && cfg.HasTonemap && vr != "DOVI" {
			isHDR = true
			filters = append(filters, "zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=hable:desat=0:peak=100,zscale=t=bt709:m=bt709:out_range=full,format=yuv420p")
		}
	}

	args = append(args, "-hide_banner", "-nostdin", "-y")

	// Fast keyframe-only decode when PerfTradeoff is enabled or container is mpegts.
	seekMpegTs := cfg.Offset > 0 && strings.EqualFold(cfg.Container, "mpegts")
	if cfg.UseIFrame && (cfg.PerfTradeoff || seekMpegTs) {
		args = append(args, "-skip_frame", "nokey")
	}

	if cfg.Offset > 0 {
		args = append(args, "-ss", formatFFmpegSeconds(cfg.Offset))
	}

	args = append(args, "-i", cfg.InputPath)
	if cfg.VideoStream != nil && cfg.VideoStream.Index >= 0 {
		args = append(args, "-map", fmt.Sprintf("0:%d", cfg.VideoStream.Index))
	} else {
		args = append(args, "-map", "0:v:0")
	}
	if cfg.Threads > 0 {
		args = append(args, "-threads", strconv.Itoa(cfg.Threads))
	}
	args = append(args,
		"-v", "quiet",
		"-frames:v", "1",
		"-vf", strings.Join(filters, ","),
		"-q:v", "3",
		"-f", "image2",
		cfg.OutputPath,
	)
	return args, isHDR
}

func formatFFmpegSeconds(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := d.Seconds()
	return fmt.Sprintf("%.3f", secs)
}

// ExtractCoversForMedia performs Jellyfin-style cover extraction for a local video file,
// running only the enabled providers in providerOrder (supported: "embedded", "screen_grabber";
// empty defaults to ["embedded", "screen_grabber"]).
//
// wantedKinds restricts which image kinds to produce (nil/empty means Primary only for episodes, or Primary+Backdrop+Logo for movies).
func (e *VideoExtractor) ExtractCoversForMedia(
	ctx context.Context,
	inputPath string,
	outputDir string,
	itemID string,
	isEpisode bool,
	knownDurationSecs float64,
	knownContainer string,
	knownHDRType string,
	wantedKinds map[string]bool,
	providerOrder []string,
) ([]ExtractedImage, error) {
	if !e.Available() {
		return nil, errors.New("ffmpeg unavailable")
	}
	if len(providerOrder) == 0 {
		providerOrder = []string{"embedded", "screen_grabber"}
	}
	fi, err := os.Stat(inputPath)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("media file unavailable: %s", inputPath)
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, err
	}

	// Probe container once via ffprobe if available (gives attachments, attached_pic, duration, interlaced, HDR).
	var summary *MediaProbeSummary
	if e.HasFFprobe() {
		if probed, pErr := e.ProbeMedia(ctx, inputPath); pErr == nil && probed != nil {
			summary = probed
		}
	}
	if summary == nil {
		summary = &MediaProbeSummary{
			Container:    strings.ToLower(strings.TrimPrefix(knownContainer, ".")),
			DurationSecs: knownDurationSecs,
		}
		if knownHDRType != "" {
			summary.VideoStream = &VideoStreamMeta{
				Index:      -1,
				VideoRange: knownHDRType,
			}
		}
	} else {
		if summary.DurationSecs <= 0 && knownDurationSecs > 0 {
			summary.DurationSecs = knownDurationSecs
		}
		if summary.Container == "" && knownContainer != "" {
			summary.Container = strings.ToLower(strings.TrimPrefix(knownContainer, "."))
		}
		if summary.VideoStream != nil && (summary.VideoStream.VideoRange == "" || summary.VideoStream.VideoRange == "SDR") && knownHDRType != "" {
			summary.VideoStream.VideoRange = knownHDRType
		}
	}

	var results []ExtractedImage
	obtainedKinds := map[string]bool{}
	wantPrimary := len(wantedKinds) == 0 || wantedKinds["Primary"]
	var lastGrabErr error

	for _, provider := range providerOrder {
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		switch strings.ToLower(strings.TrimSpace(provider)) {
		case "embedded":
			// Remaining wanted kinds not yet obtained
			remWanted := map[string]bool{}
			if len(wantedKinds) == 0 {
				remWanted["Primary"] = !obtainedKinds["Primary"]
				if !isEpisode {
					remWanted["Backdrop"] = !obtainedKinds["Backdrop"]
					remWanted["Logo"] = !obtainedKinds["Logo"]
				}
			} else {
				for k, v := range wantedKinds {
					if v && !obtainedKinds[k] {
						remWanted[k] = true
					}
				}
			}
			candidates := SelectEmbeddedCandidates(summary, isEpisode, remWanted)
			for _, cand := range candidates {
				if ctx.Err() != nil {
					return results, ctx.Err()
				}
				if obtainedKinds[cand.Kind] {
					continue
				}
				targetPath := coverOutputPath(outputDir, itemID, cand.Kind, cand.Ext)
				w, h, extErr := e.extractEmbeddedCandidate(ctx, inputPath, targetPath, cand)
				if extErr != nil {
					continue
				}
				method := "embedded_stream"
				if cand.IsAttachment {
					method = "embedded_attachment"
				}
				results = append(results, ExtractedImage{
					Kind:   cand.Kind,
					Path:   targetPath,
					Ext:    cand.Ext,
					Width:  w,
					Height: h,
					Method: method,
				})
				obtainedKinds[cand.Kind] = true
			}

		case "screen_grabber":
			if !wantPrimary || obtainedKinds["Primary"] {
				continue
			}
			// Skip if ffprobe confirmed the file has no video stream at all (e.g. audio-only).
			if e.HasFFprobe() && summary.VideoStream == nil && len(summary.Attachments) == 0 && len(summary.EmbeddedImages) == 0 && summary.Container != "" {
				continue
			}
			targetPath := coverOutputPath(outputDir, itemID, "Primary", ".jpg")
			w, h, grabErr := e.extractVideoFrame(ctx, inputPath, targetPath, summary)
			if grabErr != nil {
				lastGrabErr = grabErr
				continue
			}
			results = append(results, ExtractedImage{
				Kind:   "Primary",
				Path:   targetPath,
				Ext:    ".jpg",
				Width:  w,
				Height: h,
				Method: "screen_grab",
			})
			obtainedKinds["Primary"] = true
		}
	}

	if len(results) == 0 && lastGrabErr != nil {
		return nil, lastGrabErr
	}
	return results, nil
}

func coverOutputPath(outputDir, itemID, kind, ext string) string {
	shard := "00"
	if len(itemID) >= 2 {
		shard = strings.ToLower(itemID[:2])
	}
	safeKind := strings.ToLower(kind)
	return filepath.Join(outputDir, shard, fmt.Sprintf("%s_%s%s", itemID, safeKind, ext))
}

func (e *VideoExtractor) extractEmbeddedCandidate(ctx context.Context, inputPath, targetPath string, cand EmbeddedCandidate) (int, int, error) {
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return 0, 0, err
	}
	tmpPath := tempSiblingPath(targetPath, cand.Ext)
	defer os.Remove(tmpPath)

	if err := e.acquire(ctx); err != nil {
		return 0, 0, err
	}
	defer e.release()

	runTimeout := e.extractTimeout(false)

	// For MKV attachments, try -dump_attachment:<index> first (zero re-encoding, preserves original bytes).
	// Note: ffmpeg exits non-zero when no output file is specified even after dumping the attachment successfully,
	// so we validate the dumped file via image.DecodeConfig.
	if cand.IsAttachment {
		runCtx, cancel := context.WithTimeout(ctx, runTimeout)
		cmd := exec.CommandContext(runCtx, e.ffmpegBin,
			"-hide_banner", "-nostdin", "-y",
			fmt.Sprintf("-dump_attachment:%d", cand.StreamIndex), tmpPath,
			"-i", inputPath,
		)
		_ = cmd.Run()
		cancel()

		if w, h, ok := validateImageFile(tmpPath); ok {
			if err := atomicReplace(tmpPath, targetPath); err != nil {
				return 0, 0, err
			}
			return w, h, nil
		}
		_ = os.Remove(tmpPath)
	}

	// Standard stream extraction (attached_pic or attachment fallback).
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	args := []string{
		"-hide_banner", "-nostdin", "-y",
		"-i", inputPath,
		"-map", fmt.Sprintf("0:%d", cand.StreamIndex),
		"-v", "quiet",
		"-frames:v", "1",
		"-f", "image2",
		tmpPath,
	}
	cmd := exec.CommandContext(runCtx, e.ffmpegBin, args...)
	if err := cmd.Run(); err != nil {
		return 0, 0, err
	}
	w, h, ok := validateImageFile(tmpPath)
	if !ok {
		return 0, 0, errors.New("extracted embedded image is empty or invalid")
	}
	if err := atomicReplace(tmpPath, targetPath); err != nil {
		return 0, 0, err
	}
	return w, h, nil
}

func (e *VideoExtractor) extractVideoFrame(ctx context.Context, inputPath, targetPath string, summary *MediaProbeSummary) (int, int, error) {
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return 0, 0, err
	}
	offset := ComputeScreenGrabOffset(summary.DurationSecs)
	hasTonemapX := e.supportsFilter("tonemapx")
	hasZscale := e.supportsFilter("zscale")
	hasTonemap := e.supportsFilter("tonemap")

	attempt := func(useIFrame bool) (int, int, error) {
		tmpPath := tempSiblingPath(targetPath, ".jpg")
		defer os.Remove(tmpPath)

		args, isHDR := BuildScreenGrabArgs(ScreenGrabFilterConfig{
			InputPath:    inputPath,
			OutputPath:   tmpPath,
			Container:    summary.Container,
			VideoStream:  summary.VideoStream,
			Offset:       offset,
			UseIFrame:    useIFrame,
			PerfTradeoff: e.perfTradeoff,
			MaxWidth:     e.maxWidth,
			Threads:      e.threads,
			HasTonemapX:  hasTonemapX,
			HasZscale:    hasZscale,
			HasTonemap:   hasTonemap,
		})

		if err := e.acquire(ctx); err != nil {
			return 0, 0, err
		}
		runCtx, cancel := context.WithTimeout(ctx, e.extractTimeout(isHDR))
		cmd := exec.CommandContext(runCtx, e.ffmpegBin, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		cancel()
		e.release()

		if err != nil {
			return 0, 0, fmt.Errorf("ffmpeg screen grab failed: %w", err)
		}
		w, h, ok := validateImageFile(tmpPath)
		if !ok {
			return 0, 0, errors.New("ffmpeg produced empty or invalid image")
		}
		if err := atomicReplace(tmpPath, targetPath); err != nil {
			return 0, 0, err
		}
		return w, h, nil
	}

	// Jellyfin two-stage extraction: try fast/smart I-frame + thumbnail=n=24 first, fall back to standard decode.
	if w, h, err := attempt(true); err == nil {
		return w, h, nil
	}
	if ctx.Err() != nil {
		return 0, 0, ctx.Err()
	}
	return attempt(false)
}

func tempSiblingPath(targetPath, ext string) string {
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	return targetPath + "." + hex.EncodeToString(rnd[:]) + ".tmp" + ext
}

func validateImageFile(path string) (int, int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		return 0, 0, false
	}
	cfg, _, err := stdimg.DecodeConfig(f)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

func atomicReplace(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Windows fallback when destination already exists.
	_ = os.Remove(dst)
	return os.Rename(src, dst)
}
