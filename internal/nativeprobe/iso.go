package nativeprobe

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"emby-lite/internal/nativeprobe/bluray"
)

// IsISOPath reports whether a local path or HTTP(S) URL points to an .iso disc image.
func IsISOPath(target string) bool {
	s := strings.TrimSpace(target)
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if u, err := url.Parse(s); err == nil {
			if strings.HasSuffix(strings.ToLower(u.Path), ".iso") {
				return true
			}
			// Check query params (some cloud drive URLs carry filename in query)
			for _, vals := range u.Query() {
				for _, v := range vals {
					if strings.HasSuffix(strings.ToLower(v), ".iso") {
						return true
					}
				}
			}
		}
	}
	return strings.HasSuffix(lower, ".iso")
}

// ProbeLocalISO probes a local Blu-ray ISO using pure-Go UDF + MPLS + temporary M2TS ffprobe.
func (p *Prober) ProbeLocalISO(ctx context.Context, isoPath string) (*Result, error) {
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}

	disc, err := bluray.ReadDisc(f, fi.Size())
	if err != nil {
		return nil, err
	}
	return p.probeBlurayDisc(ctx, disc)
}

// ProbeRemoteISO probes an HTTP/HTTPS Blu-ray ISO via bounded Range requests without downloading the whole disc.
func (p *Prober) ProbeRemoteISO(ctx context.Context, targetURL, userAgent string) (*Result, error) {
	rr, err := bluray.NewHTTPRangeReaderAt(ctx, p.client(), targetURL, userAgent)
	if err != nil {
		return nil, err
	}
	disc, err := bluray.ReadDisc(rr, rr.Size())
	if err != nil {
		return nil, err
	}
	return p.probeBlurayDisc(ctx, disc)
}

func (p *Prober) probeBlurayDisc(ctx context.Context, disc *bluray.DiscInfo) (*Result, error) {
	if disc == nil || disc.Playlist == nil {
		return nil, errors.New("empty Blu-ray disc info")
	}

	var res *Result
	if p.ffprobeBin != "" && len(disc.ClipPaths) > 0 {
		tmpM2TS, _, err := disc.ExtractProbeTempM2TS(p.opts.TempDir, bluray.DefaultProbeBytes)
		if err == nil {
			defer os.Remove(tmpM2TS)
			if probed, probeErr := p.probeWithFFprobeUA(ctx, tmpM2TS, ""); probeErr == nil && probed != nil {
				res = probed
			}
		}
	}

	if res == nil {
		res = &Result{}
	}
	ApplyBlurayDiscMetadata(res, disc)
	return res, nil
}

// ApplyBlurayDiscMetadata merges Blu-ray MPLS playlist metadata (total ISO size, playlist duration,
// stream language codes, TrueHD/AC3 compatibility stream dedup, chapters, and dual-layer DV Profile 7
// fallback) onto a probed Result.
func ApplyBlurayDiscMetadata(res *Result, disc *bluray.DiscInfo) {
	if res == nil || disc == nil || disc.Playlist == nil {
		return
	}
	pl := disc.Playlist
	res.Container = "bluray"
	res.Engine = "bluray-iso"

	if disc.SourceSize > 0 {
		res.FileSize = disc.SourceSize
	}
	if pl.TotalLengthSeconds > 0 {
		res.DurationSecs = pl.TotalLengthSeconds
	}
	if res.FileSize > 0 && res.DurationSecs > 0 {
		res.Bitrate = int64(float64(res.FileSize*8) / res.DurationSecs)
	}

	var discVideos, discAudios, discSubs []bluray.PlaylistStream
	for _, st := range pl.Streams {
		switch {
		case st.IsVideo:
			discVideos = append(discVideos, st)
		case st.IsAudio:
			discAudios = append(discAudios, st)
		case st.IsSubtitle:
			discSubs = append(discSubs, st)
		}
	}

	// Remove ffprobe's expanded AC3 compatibility stream immediately following TrueHD when MPLS lists TrueHD.
	removeExpandedCompatibilityAudio(res, discAudios)

	// Align stream metadata by type and order.
	overlayDiscStreams(res, discVideos, "Video")
	overlayDiscStreams(res, discAudios, "Audio")
	overlayDiscStreams(res, discSubs, "Subtitle")

	// Apply MPLS chapters if ffprobe produced none.
	if len(res.Chapters) == 0 && len(pl.Chapters) > 0 {
		res.Chapters = make([]ChapterInfo, 0, len(pl.Chapters))
		for i, secs := range pl.Chapters {
			res.Chapters = append(res.Chapters, ChapterInfo{
				StartSecs: secs,
				Title:     fmt.Sprintf("Chapter %d", i+1),
			})
		}
	}

	// Dual-layer HEVC Blu-ray Dolby Vision Profile 7 fallback.
	applyISODolbyVisionFallback(res)

	res.Finalize(res.FileSize)
}

func removeExpandedCompatibilityAudio(res *Result, discAudios []bluray.PlaylistStream) {
	if len(discAudios) == 0 || len(res.Streams) == 0 {
		return
	}
	audioIndices := make([]int, 0, len(res.Streams))
	for i, st := range res.Streams {
		if st.Type == "Audio" {
			audioIndices = append(audioIndices, i)
		}
	}
	removeSet := make(map[int]bool)
	curIdx := 0
	for discIdx := 0; discIdx < len(discAudios) && curIdx < len(audioIndices); discIdx++ {
		if curIdx+1 < len(audioIndices) {
			curSt := res.Streams[audioIndices[curIdx]]
			nextSt := res.Streams[audioIndices[curIdx+1]]
			if normalizeCodec(discAudios[discIdx].Codec) == "truehd" &&
				normalizeCodec(curSt.Codec) == "truehd" &&
				normalizeCodec(nextSt.Codec) == "ac3" {
				removeSet[audioIndices[curIdx+1]] = true
				curIdx += 2
				continue
			}
		}
		curIdx++
	}
	if len(removeSet) == 0 {
		return
	}
	filtered := make([]StreamInfo, 0, len(res.Streams)-len(removeSet))
	for i, st := range res.Streams {
		if !removeSet[i] {
			filtered = append(filtered, st)
		}
	}
	res.Streams = filtered
}

func overlayDiscStreams(res *Result, discStreams []bluray.PlaylistStream, streamType string) {
	if len(discStreams) == 0 {
		return
	}
	existing := make([]int, 0, len(res.Streams))
	for i := range res.Streams {
		if res.Streams[i].Type == streamType {
			existing = append(existing, i)
		}
	}

	limit := len(existing)
	if len(discStreams) < limit {
		limit = len(discStreams)
	}
	for i := 0; i < limit; i++ {
		st := &res.Streams[existing[i]]
		if discStreams[i].LanguageCode != "" {
			st.Language = discStreams[i].LanguageCode
		}
		if st.Codec == "" {
			st.Codec = normalizeCodec(discStreams[i].Codec)
		}
	}

	for i := len(existing); i < len(discStreams); i++ {
		codec := normalizeCodec(discStreams[i].Codec)
		if streamType == "Subtitle" && (codec == "" || codec == "pgs") {
			codec = "pgssub"
		}
		res.Streams = append(res.Streams, StreamInfo{
			Type:     streamType,
			Codec:    codec,
			Language: discStreams[i].LanguageCode,
		})
	}
}

func applyISODolbyVisionFallback(res *Result) {
	var videoIdxs []int
	for i := range res.Streams {
		if res.Streams[i].Type == "Video" {
			videoIdxs = append(videoIdxs, i)
		}
	}
	if len(videoIdxs) < 2 {
		return
	}
	sort.Slice(videoIdxs, func(i, j int) bool {
		a, b := res.Streams[videoIdxs[i]], res.Streams[videoIdxs[j]]
		if a.Width != b.Width {
			return a.Width > b.Width
		}
		if a.Height != b.Height {
			return a.Height > b.Height
		}
		return a.Index < b.Index
	})

	main := &res.Streams[videoIdxs[0]]
	if main.ExtendedVideoType == "DolbyVision" {
		return
	}
	// Check main stream is HDR HEVC base layer.
	isHDRBase := strings.EqualFold(main.Codec, "hevc") &&
		(strings.EqualFold(main.ColorTransfer, "smpte2084") ||
			strings.EqualFold(main.VideoRange, "HDR10") ||
			strings.EqualFold(main.VideoRange, "HDR") ||
			strings.EqualFold(main.ExtendedVideoType, "Hdr10"))
	if !isHDRBase {
		return
	}

	// Check secondary stream looks like a 1080p HEVC Dolby Vision enhancement layer.
	for _, idx := range videoIdxs[1:] {
		el := res.Streams[idx]
		if strings.EqualFold(el.Codec, "hevc") &&
			((el.Width == 1920 && el.Height == 1080) || (el.Width > 0 && el.Width <= 1920 && el.Height <= 1080)) {
			main.VideoRange = "DOVI"
			main.ExtendedVideoType = "DolbyVision"
			main.ExtendedVideoSubType = "DoviProfile76"
			return
		}
	}
}
