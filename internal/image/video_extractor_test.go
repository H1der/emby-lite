package image

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestComputeScreenGrabOffset(t *testing.T) {
	if got := ComputeScreenGrabOffset(6000); got != 10*time.Minute {
		t.Fatalf("expected 10m for 6000s video, got %v", got)
	}
	if got := ComputeScreenGrabOffset(0); got != 10*time.Second {
		t.Fatalf("expected 10s fallback for unknown duration, got %v", got)
	}
	if got := ComputeScreenGrabOffset(-5); got != 10*time.Second {
		t.Fatalf("expected 10s fallback for negative duration, got %v", got)
	}
	if got := ComputeScreenGrabOffset(5); got != 500*time.Millisecond {
		t.Fatalf("expected 500ms for 5s video, got %v", got)
	}
}

func TestParseFFprobeJSONAndSelectEmbeddedCandidates(t *testing.T) {
	raw := []byte(`{
		"format": {"format_name": "matroska,webm", "duration": "3600.5"},
		"streams": [
			{
				"index": 0,
				"codec_type": "video",
				"codec_name": "hevc",
				"width": 3840,
				"height": 2160,
				"field_order": "tt",
				"color_transfer": "smpte2084",
				"disposition": {"default": 1},
				"side_data_list": [{"side_data_type": "DOVI configuration record"}]
			},
			{
				"index": 1,
				"codec_type": "video",
				"codec_name": "mjpeg",
				"disposition": {"attached_pic": 1},
				"tags": {"comment": "Some random pic"}
			},
			{
				"index": 2,
				"codec_type": "attachment",
				"tags": {"filename": "cover.jpg", "mimetype": "image/jpeg"}
			},
			{
				"index": 3,
				"codec_type": "attachment",
				"tags": {"filename": "fanart_backdrop.png", "mimetype": "image/png"}
			},
			{
				"index": 4,
				"codec_type": "attachment",
				"tags": {"filename": "clearlogo.webp", "mimetype": "image/webp"}
			}
		]
	}`)

	summary, err := ParseFFprobeJSON(raw)
	if err != nil {
		t.Fatalf("ParseFFprobeJSON failed: %v", err)
	}
	if summary.Container != "mkv" {
		t.Fatalf("expected mkv container, got %q", summary.Container)
	}
	if summary.DurationSecs != 3600.5 {
		t.Fatalf("expected duration 3600.5, got %v", summary.DurationSecs)
	}
	if summary.VideoStream == nil || !summary.VideoStream.IsInterlaced || summary.VideoStream.VideoRange != "DOVI" {
		t.Fatalf("unexpected video stream: %+v", summary.VideoStream)
	}
	if len(summary.Attachments) != 3 || len(summary.EmbeddedImages) != 1 {
		t.Fatalf("expected 3 attachments and 1 embedded image, got %d / %d", len(summary.Attachments), len(summary.EmbeddedImages))
	}

	// Movie gets Primary (attachment 2), Backdrop (attachment 3), Logo (attachment 4)
	movieCands := SelectEmbeddedCandidates(summary, false, nil)
	if len(movieCands) != 3 {
		t.Fatalf("expected 3 movie embedded candidates, got %+v", movieCands)
	}
	if movieCands[0].Kind != "Primary" || !movieCands[0].IsAttachment || movieCands[0].StreamIndex != 2 || movieCands[0].Ext != ".jpg" {
		t.Fatalf("unexpected movie Primary candidate: %+v", movieCands[0])
	}
	if movieCands[1].Kind != "Backdrop" || movieCands[1].StreamIndex != 3 || movieCands[1].Ext != ".png" {
		t.Fatalf("unexpected movie Backdrop candidate: %+v", movieCands[1])
	}
	if movieCands[2].Kind != "Logo" || movieCands[2].StreamIndex != 4 || movieCands[2].Ext != ".webp" {
		t.Fatalf("unexpected movie Logo candidate: %+v", movieCands[2])
	}

	// Episode only gets Primary
	epCands := SelectEmbeddedCandidates(summary, true, nil)
	if len(epCands) != 1 || epCands[0].Kind != "Primary" {
		t.Fatalf("expected only Primary for episode, got %+v", epCands)
	}

	// When no attachments exist, Primary falls back to first attached_pic even if comment doesn't match keyword
	summaryNoAtt := &MediaProbeSummary{
		EmbeddedImages: summary.EmbeddedImages,
	}
	fallbackCands := SelectEmbeddedCandidates(summaryNoAtt, false, nil)
	if len(fallbackCands) != 1 || fallbackCands[0].Kind != "Primary" || fallbackCands[0].IsAttachment || fallbackCands[0].StreamIndex != 1 {
		t.Fatalf("expected Primary fallback to attached_pic stream 1, got %+v", fallbackCands)
	}
}

func TestBuildScreenGrabArgsFilterChain(t *testing.T) {
	// 1. SDR interlaced + smart thumbnail
	args, isHDR := BuildScreenGrabArgs(ScreenGrabFilterConfig{
		InputPath:   "/media/clip.mkv",
		OutputPath:  "/data/covers/ab/id_primary.jpg",
		Container:   "mkv",
		VideoStream: &VideoStreamMeta{Index: 0, IsInterlaced: true, VideoRange: "SDR"},
		Offset:      120 * time.Second,
		UseIFrame:   true,
		MaxWidth:    1280,
		Threads:     2,
	})
	if isHDR {
		t.Fatalf("expected SDR isHDR=false")
	}
	vf := argAfter(args, "-vf")
	wantPrefix := "bwdif=0:-1:0,scale=w='min(1280,round(iw*sar/2)*2)':h=-2,thumbnail=n=24"
	if vf != wantPrefix {
		t.Fatalf("unexpected SDR filter chain: got %q want %q", vf, wantPrefix)
	}
	if argAfter(args, "-ss") != "120.000" {
		t.Fatalf("expected -ss 120.000, got %q", argAfter(args, "-ss"))
	}
	if slices.Contains(args, "-skip_frame") {
		t.Fatalf("did not expect -skip_frame nokey for normal mkv without PerfTradeoff")
	}

	// 2. HDR10 with zscale + tonemap (tonemap placed AFTER thumbnail=n=24)
	argsHDR, isHDR := BuildScreenGrabArgs(ScreenGrabFilterConfig{
		InputPath:   "/media/hdr.mkv",
		OutputPath:  "/tmp/out.jpg",
		Container:   "mkv",
		VideoStream: &VideoStreamMeta{Index: 0, VideoRange: "HDR10"},
		Offset:      30 * time.Second,
		UseIFrame:   true,
		MaxWidth:    1280,
		HasZscale:   true,
		HasTonemap:  true,
	})
	if !isHDR {
		t.Fatalf("expected isHDR=true for HDR10 with zscale+tonemap")
	}
	vfHDR := argAfter(argsHDR, "-vf")
	thumbIdx := strings.Index(vfHDR, "thumbnail=n=24")
	toneIdx := strings.Index(vfHDR, "tonemap=tonemap=hable")
	if thumbIdx < 0 || toneIdx < 0 || toneIdx <= thumbIdx {
		t.Fatalf("expected tonemap after thumbnail=n=24, got %q", vfHDR)
	}

	// 3. DoVi with tonemapx uses peak=400
	argsDoVi, isHDR := BuildScreenGrabArgs(ScreenGrabFilterConfig{
		InputPath:   "/media/dovi.mkv",
		OutputPath:  "/tmp/out.jpg",
		Container:   "mkv",
		VideoStream: &VideoStreamMeta{Index: 0, VideoRange: "DOVI"},
		Offset:      30 * time.Second,
		UseIFrame:   true,
		HasTonemapX: true,
	})
	if !isHDR {
		t.Fatalf("expected isHDR=true for DOVI with tonemapx")
	}
	if !strings.Contains(argAfter(argsDoVi, "-vf"), "tonemapx=tonemap=bt2390:desat=0:peak=400:") {
		t.Fatalf("expected tonemapx peak=400 for DOVI, got %q", argAfter(argsDoVi, "-vf"))
	}

	// 4. mpegts enables -skip_frame nokey; fallback attempt (UseIFrame=false) disables both -skip_frame and thumbnail
	argsTS, _ := BuildScreenGrabArgs(ScreenGrabFilterConfig{
		InputPath:  "/media/live.ts",
		OutputPath: "/tmp/out.jpg",
		Container:  "mpegts",
		Offset:     10 * time.Second,
		UseIFrame:  true,
	})
	if argAfter(argsTS, "-skip_frame") != "nokey" {
		t.Fatalf("expected -skip_frame nokey for mpegts, got %v", argsTS)
	}

	argsFallback, _ := BuildScreenGrabArgs(ScreenGrabFilterConfig{
		InputPath:  "/media/live.ts",
		OutputPath: "/tmp/out.jpg",
		Container:  "mpegts",
		Offset:     10 * time.Second,
		UseIFrame:  false,
	})
	if slices.Contains(argsFallback, "-skip_frame") || strings.Contains(argAfter(argsFallback, "-vf"), "thumbnail=n=24") {
		t.Fatalf("fallback attempt should disable -skip_frame and thumbnail filter, got %v", argsFallback)
	}
}

func argAfter(args []string, flag string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}
