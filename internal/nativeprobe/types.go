package nativeprobe

import "strings"

// ChapterInfo represents an embedded chapter marker extracted from a media container or Blu-ray MPLS.
type ChapterInfo struct {
	StartSecs float64 `json:"start_secs"`
	EndSecs   float64 `json:"end_secs,omitempty"`
	Title     string  `json:"title,omitempty"`
}

// StreamInfo represents a probed video, audio, or embedded subtitle stream.
type StreamInfo struct {
	Type                 string  `json:"Type"` // Video | Audio | Subtitle
	Index                int     `json:"Index"`
	Codec                string  `json:"Codec"`
	Language             string  `json:"Language,omitempty"`
	DisplayLanguage      string  `json:"DisplayLanguage,omitempty"`
	Title                string  `json:"Title,omitempty"`
	DisplayTitle         string  `json:"DisplayTitle,omitempty"`
	Width                int     `json:"Width,omitempty"`
	Height               int     `json:"Height,omitempty"`
	Channels             int     `json:"Channels,omitempty"`
	ChannelLayout        string  `json:"ChannelLayout,omitempty"`
	SampleRate           int     `json:"SampleRate,omitempty"`
	BitRate              int64   `json:"BitRate,omitempty"`
	BitDepth             int     `json:"BitDepth,omitempty"`
	Profile              string  `json:"Profile,omitempty"`
	Level                int     `json:"Level,omitempty"`
	PixelFormat          string  `json:"PixelFormat,omitempty"`
	ColorSpace           string  `json:"ColorSpace,omitempty"`
	ColorTransfer        string  `json:"ColorTransfer,omitempty"`
	ColorPrimaries       string  `json:"ColorPrimaries,omitempty"`
	AspectRatio          string  `json:"AspectRatio,omitempty"`
	AverageFrameRate     float64 `json:"AverageFrameRate,omitempty"`
	RealFrameRate        float64 `json:"RealFrameRate,omitempty"`
	VideoRange           string  `json:"VideoRange,omitempty"`           // SDR | HDR | HDR10 | HLG | DOVI
	ExtendedVideoType    string  `json:"ExtendedVideoType,omitempty"`    // None | Hdr10 | Hdr10Plus | HyperLogGamma | DolbyVision
	ExtendedVideoSubType string  `json:"ExtendedVideoSubType,omitempty"` // None | DoviProfile50 | DoviProfile76 | DoviProfile81 | ...
	IsDefault            bool    `json:"IsDefault"`
	IsForced             bool    `json:"IsForced"`
	IsExternal           bool    `json:"IsExternal"`
}

// Result holds normalized container & stream metadata extracted by nativeprobe, ffprobe, or Blu-ray ISO probing.
type Result struct {
	Container    string        `json:"container"`
	FileSize     int64         `json:"file_size,omitempty"`
	DurationSecs float64       `json:"duration_secs"`
	Bitrate      int64         `json:"bitrate"`
	Width        int           `json:"width"`
	Height       int           `json:"height"`
	VideoCodec   string        `json:"video_codec"`
	HDRType      string        `json:"hdr_type"`
	Streams      []StreamInfo  `json:"streams"`
	Chapters     []ChapterInfo `json:"chapters,omitempty"`
	Engine       string        `json:"engine"` // native-mp4 | native-mkv | ffprobe | bluray-iso | mediainfo-json
}

func (r *Result) Finalize(fileSize int64) {
	if fileSize > 0 && r.FileSize == 0 {
		r.FileSize = fileSize
	}
	r.VideoCodec = ""
	r.Width = 0
	r.Height = 0
	r.HDRType = ""
	for i := range r.Streams {
		r.Streams[i].Index = i
		r.Streams[i].IsExternal = false
		if r.Streams[i].Type == "Video" && r.VideoCodec == "" {
			r.VideoCodec = r.Streams[i].Codec
			r.Width = r.Streams[i].Width
			r.Height = r.Streams[i].Height
			if r.Streams[i].ExtendedVideoType == "DolbyVision" {
				r.HDRType = "DOVI"
			} else if r.Streams[i].VideoRange != "" && r.Streams[i].VideoRange != "SDR" {
				r.HDRType = r.Streams[i].VideoRange
			}
		}
	}
	effectiveSize := r.FileSize
	if effectiveSize <= 0 {
		effectiveSize = fileSize
	}
	if r.Bitrate == 0 && effectiveSize > 0 && r.DurationSecs > 0 {
		r.Bitrate = int64(float64(effectiveSize*8) / r.DurationSecs)
	}
}

// NormalizeCodec maps raw container/ffprobe/MPLS codec identifiers into Emby-compatible short names.
func NormalizeCodec(raw string) string {
	return normalizeCodec(raw)
}

func normalizeCodec(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(s, "avc"), strings.Contains(s, "h264"), strings.Contains(s, "v_mpeg4/iso/avc"):
		return "h264"
	case strings.Contains(s, "hvc"), strings.Contains(s, "hev"), strings.Contains(s, "h265"), strings.Contains(s, "v_mpegh/iso/hevc"):
		return "hevc"
	case strings.Contains(s, "av01"), strings.Contains(s, "v_av1"):
		return "av1"
	case strings.Contains(s, "vp09"), strings.Contains(s, "v_vp9"):
		return "vp9"
	case strings.Contains(s, "vp08"), strings.Contains(s, "v_vp8"):
		return "vp8"
	case strings.Contains(s, "mp4a"), strings.Contains(s, "a_aac"):
		return "aac"
	case strings.Contains(s, "ec-3"), strings.Contains(s, "a_eac3"), s == "eac3":
		return "eac3"
	case strings.Contains(s, "ac-3"), strings.Contains(s, "a_ac3"), s == "ac3":
		return "ac3"
	case strings.Contains(s, "a_truehd"), strings.Contains(s, "mlpa"), strings.Contains(s, "truehd"):
		return "truehd"
	case strings.Contains(s, "a_dts"), strings.Contains(s, "dtsc"), strings.Contains(s, "dtsh"), strings.HasPrefix(s, "dts"):
		return "dts"
	case strings.Contains(s, "flac"), strings.Contains(s, "a_flac"):
		return "flac"
	case strings.Contains(s, "opus"), strings.Contains(s, "a_opus"):
		return "opus"
	case strings.Contains(s, "a_mpeg/l3"), strings.Contains(s, "mp3"):
		return "mp3"
	case strings.Contains(s, "s_text/utf8"), strings.Contains(s, "subrip"), strings.Contains(s, "tx3g"):
		return "srt"
	case strings.Contains(s, "s_text/ass"):
		return "ass"
	case strings.Contains(s, "s_text/ssa"):
		return "ssa"
	case strings.Contains(s, "s_hdmv/pgs"), s == "pgs", s == "hdmv_pgs_subtitle", s == "pgssub":
		return "pgssub"
	case strings.Contains(s, "s_vobsub"), s == "dvd_subtitle":
		return "dvdsub"
	case strings.Contains(s, "wvtt"), strings.Contains(s, "webvtt"):
		return "vtt"
	default:
		return s
	}
}
