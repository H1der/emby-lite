package nativeprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Options struct {
	EnableFFprobeFallback bool
	FFprobePath           string
	HTTPTimeout           time.Duration
	HTTPClient            *http.Client
	TempDir               string
}

type Prober struct {
	opts       Options
	mu         sync.RWMutex
	httpClient *http.Client
	ffprobeBin string
}

func New(opts Options) *Prober {
	timeout := opts.HTTPTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Timeout: timeout,
		}
	}
	p := &Prober{
		opts:       opts,
		httpClient: hc,
	}
	if opts.EnableFFprobeFallback {
		bin := opts.FFprobePath
		if bin == "" {
			if found, err := exec.LookPath("ffprobe"); err == nil {
				bin = found
			}
		}
		p.ffprobeBin = bin
	}
	return p
}

// SetHTTPClient replaces the outbound HTTP client used for remote STRM / HTTP ISO Range probing.
func (p *Prober) SetHTTPClient(c *http.Client) {
	if c == nil {
		return
	}
	p.mu.Lock()
	p.httpClient = c
	p.mu.Unlock()
}

func (p *Prober) client() *http.Client {
	p.mu.RLock()
	hc := p.httpClient
	p.mu.RUnlock()
	if hc == nil {
		return http.DefaultClient
	}
	return hc
}

func (p *Prober) HasFFprobe() bool {
	return p.ffprobeBin != ""
}

// ProbeLocal probes a local media file using pure-Go parsers first (and Blu-ray UDF+MPLS for .iso),
// with optional ffprobe fallback.
func (p *Prober) ProbeLocal(ctx context.Context, path string) (*Result, error) {
	if IsISOPath(path) {
		return p.ProbeLocalISO(ctx, path)
	}
	if res, err := p.ProbeLocalNativeOnly(ctx, path); err == nil {
		return res, nil
	}
	if p.ffprobeBin != "" {
		return p.probeWithFFprobe(ctx, path)
	}
	return nil, errors.New("unsupported container for nativeprobe and ffprobe fallback unavailable")
}

// ProbeFullLocal prefers full ffprobe extraction (rich stream metadata, DV profile, chapters)
// for MediaInfo persistence, with ISO UDF+MPLS handling and pure-Go fallback when ffprobe is absent.
func (p *Prober) ProbeFullLocal(ctx context.Context, path string) (*Result, error) {
	if IsISOPath(path) {
		return p.ProbeLocalISO(ctx, path)
	}
	if p.ffprobeBin != "" {
		if res, err := p.probeWithFFprobe(ctx, path); err == nil && res != nil && len(res.Streams) > 0 {
			return res, nil
		}
	}
	return p.ProbeLocalNativeOnly(ctx, path)
}

// ProbeLocalNativeOnly performs fast pure-Go container header probing without invoking external ffprobe.
func (p *Prober) ProbeLocalNativeOnly(_ context.Context, path string) (*Result, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}

	ext := strings.ToLower(filepath.Ext(path))
	return probeReadSeeker(f, fi.Size(), ext)
}

// ProbeRemoteURL probes an HTTP/HTTPS STRM target using bounded Range requests (never downloads the whole file).
func (p *Prober) ProbeRemoteURL(ctx context.Context, targetURL, extHint string) (*Result, error) {
	return p.ProbeRemoteURLWithUA(ctx, targetURL, extHint, "")
}

// ProbeRemoteURLWithUA probes an HTTP/HTTPS STRM target using bounded Range requests
// with a caller-specified User-Agent (matching UA-bound cloud-drive 302 direct links).
func (p *Prober) ProbeRemoteURLWithUA(ctx context.Context, targetURL, extHint, userAgent string) (*Result, error) {
	if IsISOPath(targetURL) || strings.EqualFold(strings.TrimPrefix(extHint, "."), "iso") {
		return p.ProbeRemoteISO(ctx, targetURL, userAgent)
	}
	rr, err := NewBoundedHTTPRangeReaderWithUA(ctx, p.client(), targetURL, userAgent)
	if err == nil {
		if res, pErr := probeReadSeeker(rr, rr.Size(), extHint); pErr == nil {
			return res, nil
		}
	}
	if p.ffprobeBin != "" {
		return p.probeWithFFprobeUA(ctx, targetURL, userAgent)
	}
	if err != nil {
		return nil, err
	}
	return nil, errors.New("remote container could not be parsed via nativeprobe")
}

// ProbeFullRemoteWithUA performs full remote probing (preferring ISO UDF+MPLS for ISOs and ffprobe
// for complete stream/chapter/DV fields, falling back to bounded pure-Go Range parsing).
func (p *Prober) ProbeFullRemoteWithUA(ctx context.Context, targetURL, extHint, userAgent string) (*Result, error) {
	if IsISOPath(targetURL) || strings.EqualFold(strings.TrimPrefix(extHint, "."), "iso") {
		return p.ProbeRemoteISO(ctx, targetURL, userAgent)
	}
	if p.ffprobeBin != "" {
		if res, err := p.probeWithFFprobeUA(ctx, targetURL, userAgent); err == nil && res != nil && len(res.Streams) > 0 {
			return res, nil
		}
	}
	rr, err := NewBoundedHTTPRangeReaderWithUA(ctx, p.client(), targetURL, userAgent)
	if err != nil {
		return nil, err
	}
	return probeReadSeeker(rr, rr.Size(), extHint)
}

func probeReadSeeker(rs io.ReadSeeker, size int64, extHint string) (*Result, error) {
	var head [12]byte
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	n, _ := io.ReadFull(rs, head[:])
	if n >= 4 && head[0] == 0x1A && head[1] == 0x45 && head[2] == 0xDF && head[3] == 0xA3 {
		return ProbeMKV(rs, size)
	}
	if n >= 8 && string(head[4:8]) == "ftyp" {
		return ProbeMP4(rs, size)
	}

	switch strings.ToLower(strings.TrimPrefix(extHint, ".")) {
	case "mp4", "mov", "m4v":
		return ProbeMP4(rs, size)
	case "mkv", "webm":
		return ProbeMKV(rs, size)
	}
	return nil, errors.New("unrecognized container magic")
}

func (p *Prober) probeWithFFprobe(ctx context.Context, target string) (*Result, error) {
	return p.probeWithFFprobeUA(ctx, target, "")
}

func (p *Prober) probeWithFFprobeUA(ctx context.Context, target, userAgent string) (*Result, error) {
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	args := []string{
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-show_chapters",
	}
	lower := strings.ToLower(strings.TrimSpace(target))
	if ua := strings.TrimSpace(userAgent); ua != "" && (strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) {
		args = append(args, "-user_agent", ua)
	}
	args = append(args, target)

	cmd := exec.CommandContext(runCtx, p.ffprobeBin, args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseFFprobeJSON(out)
}

func parseFFprobeJSON(out []byte) (*Result, error) {
	var parsed struct {
		Format struct {
			FormatName string `json:"format_name"`
			Duration   string `json:"duration"`
			BitRate    string `json:"bit_rate"`
			Size       string `json:"size"`
		} `json:"format"`
		Streams []struct {
			Index              int               `json:"index"`
			CodecType          string            `json:"codec_type"`
			CodecName          string            `json:"codec_name"`
			Profile            string            `json:"profile"`
			Level              int               `json:"level"`
			PixFmt             string            `json:"pix_fmt"`
			Width              int               `json:"width"`
			Height             int               `json:"height"`
			DisplayAspectRatio string            `json:"display_aspect_ratio"`
			AvgFrameRate       string            `json:"avg_frame_rate"`
			RFrameRate         string            `json:"r_frame_rate"`
			Channels           int               `json:"channels"`
			ChannelLayout      string            `json:"channel_layout"`
			SampleRate         string            `json:"sample_rate"`
			BitRate            string            `json:"bit_rate"`
			BitsPerRawSample   string            `json:"bits_per_raw_sample"`
			ColorSpace         string            `json:"color_space"`
			ColorTransfer      string            `json:"color_transfer"`
			ColorPrimaries     string            `json:"color_primaries"`
			Tags               map[string]string `json:"tags"`
			Disposition        map[string]int    `json:"disposition"`
			SideDataList       []struct {
				SideDataType         string `json:"side_data_type"`
				DVProfile            int    `json:"dv_profile"`
				DVBLSignalCompatID   int    `json:"dv_bl_signal_compatibility_id"`
				DVVersionMajor       int    `json:"dv_version_major"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Chapters []struct {
			StartTime string            `json:"start_time"`
			EndTime   string            `json:"end_time"`
			Tags      map[string]string `json:"tags"`
		} `json:"chapters"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, err
	}

	res := &Result{Engine: "ffprobe"}
	if names := strings.Split(parsed.Format.FormatName, ","); len(names) > 0 {
		res.Container = strings.TrimSpace(names[0])
		if res.Container == "matroska" {
			res.Container = "mkv"
		}
	}
	res.DurationSecs, _ = strconv.ParseFloat(parsed.Format.Duration, 64)
	res.Bitrate, _ = strconv.ParseInt(parsed.Format.BitRate, 10, 64)
	fileSize, _ := strconv.ParseInt(parsed.Format.Size, 10, 64)
	res.FileSize = fileSize

	for _, s := range parsed.Streams {
		var st StreamInfo
		st.Codec = normalizeCodec(s.CodecName)
		st.Language = tagLookupCI(s.Tags, "language")
		st.Title = tagLookupCI(s.Tags, "title")
		st.Profile = s.Profile
		st.Level = s.Level
		st.BitRate, _ = strconv.ParseInt(s.BitRate, 10, 64)
		if st.BitRate == 0 {
			if bps := tagLookupCI(s.Tags, "BPS"); bps != "" {
				st.BitRate, _ = strconv.ParseInt(bps, 10, 64)
			}
		}
		st.IsDefault = s.Disposition["default"] == 1
		st.IsForced = s.Disposition["forced"] == 1

		switch s.CodecType {
		case "video":
			// Skip attached cover art pictures (MJPEG/PNG with attached_pic disposition).
			if s.Disposition["attached_pic"] == 1 {
				continue
			}
			st.Type = "Video"
			st.Width = s.Width
			st.Height = s.Height
			st.PixelFormat = s.PixFmt
			st.ColorSpace = s.ColorSpace
			st.ColorTransfer = s.ColorTransfer
			st.ColorPrimaries = s.ColorPrimaries
			st.AspectRatio = s.DisplayAspectRatio
			st.AverageFrameRate = parseFraction(s.AvgFrameRate)
			st.RealFrameRate = parseFraction(s.RFrameRate)
			st.BitDepth = parseBitDepth(s.BitsPerRawSample, s.PixFmt)
			st.VideoRange = "SDR"
			st.ExtendedVideoType = "None"
			st.ExtendedVideoSubType = "None"

			if strings.EqualFold(s.ColorTransfer, "smpte2084") {
				st.VideoRange = "HDR10"
				st.ExtendedVideoType = "Hdr10"
			} else if strings.EqualFold(s.ColorTransfer, "arib-std-b67") {
				st.VideoRange = "HLG"
				st.ExtendedVideoType = "HyperLogGamma"
			}
			for _, sd := range s.SideDataList {
				sdType := strings.ToLower(sd.SideDataType)
				if strings.Contains(sdType, "dovi") || strings.Contains(sdType, "dolby vision") || sd.DVProfile > 0 {
					st.VideoRange = "DOVI"
					st.ExtendedVideoType = "DolbyVision"
					st.ExtendedVideoSubType = mapDoviSubType(sd.DVProfile, sd.DVBLSignalCompatID)
					break
				}
				if strings.Contains(sdType, "hdr10+") || strings.Contains(sdType, "hdr dynamic metadata smpte2094-40") {
					if st.ExtendedVideoType != "DolbyVision" {
						st.VideoRange = "HDR10+"
						st.ExtendedVideoType = "Hdr10Plus"
					}
				}
			}
		case "audio":
			st.Type = "Audio"
			st.Channels = s.Channels
			st.ChannelLayout = s.ChannelLayout
			st.SampleRate, _ = strconv.Atoi(s.SampleRate)
		case "subtitle":
			st.Type = "Subtitle"
		default:
			continue
		}
		res.Streams = append(res.Streams, st)
	}

	for _, ch := range parsed.Chapters {
		startSecs, err := strconv.ParseFloat(ch.StartTime, 64)
		if err != nil || startSecs < 0 {
			continue
		}
		endSecs, _ := strconv.ParseFloat(ch.EndTime, 64)
		res.Chapters = append(res.Chapters, ChapterInfo{
			StartSecs: startSecs,
			EndSecs:   endSecs,
			Title:     tagLookupCI(ch.Tags, "title"),
		})
	}

	res.Finalize(fileSize)
	return res, nil
}

func tagLookupCI(tags map[string]string, key string) string {
	if len(tags) == 0 {
		return ""
	}
	if v, ok := tags[key]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parseFraction(raw string) float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "0/0" {
		return 0
	}
	if idx := strings.IndexByte(raw, '/'); idx > 0 {
		num, err1 := strconv.ParseFloat(raw[:idx], 64)
		den, err2 := strconv.ParseFloat(raw[idx+1:], 64)
		if err1 == nil && err2 == nil && den > 0 {
			return num / den
		}
		return 0
	}
	v, _ := strconv.ParseFloat(raw, 64)
	return v
}

func parseBitDepth(bitsPerRawSample, pixFmt string) int {
	if v, err := strconv.Atoi(strings.TrimSpace(bitsPerRawSample)); err == nil && v > 0 {
		return v
	}
	pf := strings.ToLower(pixFmt)
	switch {
	case strings.Contains(pf, "12le"), strings.Contains(pf, "12be"), strings.Contains(pf, "p12"):
		return 12
	case strings.Contains(pf, "10le"), strings.Contains(pf, "10be"), strings.Contains(pf, "p10"):
		return 10
	case pf != "":
		return 8
	default:
		return 0
	}
}

func mapDoviSubType(profile, compatID int) string {
	switch profile {
	case 4:
		return "DoviProfile42"
	case 5:
		return "DoviProfile50"
	case 6:
		return "DoviProfile61"
	case 7:
		return "DoviProfile76"
	case 8:
		if compatID >= 1 && compatID <= 5 {
			return fmt.Sprintf("DoviProfile8%d", compatID)
		}
		return "DoviProfile81"
	case 9:
		return "DoviProfile92"
	default:
		if profile > 0 {
			return fmt.Sprintf("DoviProfile%d0", profile)
		}
		return "None"
	}
}
