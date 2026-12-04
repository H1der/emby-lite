package nativeprobe

import (
	"testing"

	"emby-lite/internal/nativeprobe/bluray"
)

func TestParseFFprobeJSONRichMetadata(t *testing.T) {
	sample := `{
		"format": {
			"format_name": "matroska,webm",
			"duration": "6512.864",
			"bit_rate": "82100000",
			"size": "66838123456"
		},
		"streams": [
			{
				"index": 0,
				"codec_type": "video",
				"codec_name": "hevc",
				"profile": "Main 10",
				"level": 153,
				"pix_fmt": "yuv420p10le",
				"width": 3840,
				"height": 2160,
				"display_aspect_ratio": "16:9",
				"avg_frame_rate": "24000/1001",
				"r_frame_rate": "24000/1001",
				"color_space": "bt2020nc",
				"color_transfer": "smpte2084",
				"color_primaries": "bt2020",
				"disposition": {"default": 1},
				"side_data_list": [
					{"side_data_type": "DOVI configuration record", "dv_profile": 8, "dv_bl_signal_compatibility_id": 1}
				]
			},
			{
				"index": 1,
				"codec_type": "audio",
				"codec_name": "truehd",
				"channels": 8,
				"channel_layout": "7.1",
				"sample_rate": "48000",
				"bit_rate": "4200000",
				"tags": {"language": "eng", "title": "Atmos 7.1"},
				"disposition": {"default": 1}
			}
		],
		"chapters": [
			{"start_time": "0.0", "end_time": "90.0", "tags": {"title": "OP"}},
			{"start_time": "90.0", "end_time": "1400.0", "tags": {"title": "Main"}}
		]
	}`

	res, err := parseFFprobeJSON([]byte(sample))
	if err != nil {
		t.Fatalf("parseFFprobeJSON: %v", err)
	}
	if res.Container != "mkv" || res.HDRType != "DOVI" || res.Width != 3840 {
		t.Fatalf("unexpected result header: %+v", res)
	}
	if len(res.Streams) != 2 {
		t.Fatalf("expected 2 streams, got %d", len(res.Streams))
	}
	v := res.Streams[0]
	if v.BitDepth != 10 || v.ExtendedVideoType != "DolbyVision" || v.ExtendedVideoSubType != "DoviProfile81" {
		t.Fatalf("unexpected video stream: %+v", v)
	}
	if v.AverageFrameRate < 23.97 || v.AverageFrameRate > 23.98 {
		t.Fatalf("unexpected fps: %v", v.AverageFrameRate)
	}
	a := res.Streams[1]
	if a.ChannelLayout != "7.1" || a.SampleRate != 48000 || a.Language != "eng" {
		t.Fatalf("unexpected audio stream: %+v", a)
	}
	if len(res.Chapters) != 2 || res.Chapters[0].Title != "OP" || res.Chapters[0].EndSecs != 90 {
		t.Fatalf("unexpected chapters: %+v", res.Chapters)
	}
}

func TestApplyBlurayDiscMetadataDedupAndDVP7(t *testing.T) {
	res := &Result{
		Container:    "mpegts",
		DurationSecs: 30,
		FileSize:     8 << 20,
		Streams: []StreamInfo{
			{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, ColorTransfer: "smpte2084", VideoRange: "HDR10", ExtendedVideoType: "Hdr10"},
			{Type: "Video", Codec: "hevc", Width: 1920, Height: 1080}, // Dolby Vision EL
			{Type: "Audio", Codec: "truehd", Channels: 8},
			{Type: "Audio", Codec: "ac3", Channels: 6}, // embedded TrueHD compatibility AC3 core
			{Type: "Audio", Codec: "dts", Channels: 6},
		},
	}
	disc := &bluray.DiscInfo{
		SourceSize: 45_000_000_000,
		Playlist: &bluray.PlaylistInfo{
			PlaylistName:       "00800.mpls",
			TotalLengthSeconds: 7200,
			Chapters:           []float64{0, 600, 1200},
			Streams: []bluray.PlaylistStream{
				{IsVideo: true, Codec: "hevc"},
				{IsAudio: true, Codec: "truehd", LanguageCode: "eng"},
				{IsAudio: true, Codec: "dtshd_ma", LanguageCode: "chi"},
				{IsSubtitle: true, Codec: "pgs", LanguageCode: "zho"},
			},
		},
	}

	ApplyBlurayDiscMetadata(res, disc)

	if res.Container != "bluray" || res.FileSize != 45_000_000_000 || res.DurationSecs != 7200 {
		t.Fatalf("unexpected disc header: %+v", res)
	}
	// Main video should get DV Profile 7 fallback.
	if res.Streams[0].ExtendedVideoType != "DolbyVision" || res.Streams[0].ExtendedVideoSubType != "DoviProfile76" {
		t.Fatalf("expected DoviProfile76 fallback, got %+v", res.Streams[0])
	}
	// TrueHD + AC3 core dedup: should have 2 audio streams (eng truehd, chi dts) + 1 appended zho pgssub.
	var audios, subs []StreamInfo
	for _, st := range res.Streams {
		if st.Type == "Audio" {
			audios = append(audios, st)
		} else if st.Type == "Subtitle" {
			subs = append(subs, st)
		}
	}
	if len(audios) != 2 || audios[0].Language != "eng" || audios[1].Language != "chi" {
		t.Fatalf("unexpected audio streams after dedup/overlay: %+v", audios)
	}
	if len(subs) != 1 || subs[0].Codec != "pgssub" || subs[0].Language != "zho" {
		t.Fatalf("unexpected subtitle streams: %+v", subs)
	}
	if len(res.Chapters) != 3 || res.Chapters[1].StartSecs != 600 {
		t.Fatalf("unexpected chapters: %+v", res.Chapters)
	}
}
