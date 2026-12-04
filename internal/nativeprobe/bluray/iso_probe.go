package bluray

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// DefaultProbeBytes is the total byte prefix copied across ordered MPLS clips for ffprobe.
	DefaultProbeBytes = 8 << 20 // 8MB
)

// DiscInfo holds the parsed UDF filesystem, selected main MPLS playlist, and ordered clip paths.
type DiscInfo struct {
	SourceSize int64
	UDF        *UDFReader
	Playlist   *PlaylistInfo
	ClipPaths  []string
}

// ReadDisc opens a Blu-ray UDF image from r, parses BDMV/PLAYLIST/*.mpls, selects the main
// playlist, and resolves its ordered BDMV/STREAM/*.m2ts clip paths.
func ReadDisc(r io.ReaderAt, size int64) (*DiscInfo, error) {
	udf, err := OpenUDF(r, size)
	if err != nil {
		return nil, err
	}
	playlist, err := ReadMainPlaylist(udf)
	if err != nil {
		return nil, err
	}
	clips := ResolveClipPaths(udf, playlist)
	return &DiscInfo{
		SourceSize: size,
		UDF:        udf,
		Playlist:   playlist,
		ClipPaths:  clips,
	}, nil
}

// ReadMainPlaylist scans BDMV/PLAYLIST/*.mpls and picks the primary feature playlist.
func ReadMainPlaylist(udf *UDFReader) (*PlaylistInfo, error) {
	entries, err := udf.ListDir("BDMV/PLAYLIST")
	if err != nil {
		return nil, fmt.Errorf("list BDMV/PLAYLIST: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	var bestWithVideo *PlaylistInfo
	var bestAny *PlaylistInfo

	for _, e := range entries {
		if e.IsDir || !strings.HasSuffix(strings.ToLower(e.Name), ".mpls") {
			continue
		}
		raw, err := udf.ReadFilePrefix(JoinPath("BDMV/PLAYLIST", e.Name), 4<<20)
		if err != nil || len(raw) < 64 {
			continue
		}
		pl := ParseMPLS(e.Name, raw)
		if pl == nil || pl.TotalLengthSeconds <= 0 {
			continue
		}
		if bestAny == nil || pl.TotalLengthSeconds > bestAny.TotalLengthSeconds {
			bestAny = pl
		}
		if pl.VideoStreamCount > 0 {
			if bestWithVideo == nil || pl.TotalLengthSeconds > bestWithVideo.TotalLengthSeconds {
				bestWithVideo = pl
			}
		}
	}

	if bestWithVideo != nil {
		return bestWithVideo, nil
	}
	if bestAny != nil {
		return bestAny, nil
	}
	return nil, errors.New("no valid MPLS playlist found in BDMV/PLAYLIST")
}

// ResolveClipPaths maps MPLS clip filenames to actual paths inside BDMV/STREAM.
func ResolveClipPaths(udf *UDFReader, playlist *PlaylistInfo) []string {
	if udf == nil || playlist == nil || len(playlist.ClipFileNames) == 0 {
		return nil
	}
	entries, err := udf.ListDir("BDMV/STREAM")
	if err != nil {
		return nil
	}
	byLower := make(map[string]string, len(entries))
	for _, e := range entries {
		if !e.IsDir {
			byLower[strings.ToLower(e.Name)] = JoinPath("BDMV/STREAM", e.Name)
		}
	}

	seen := make(map[string]bool, len(playlist.ClipFileNames))
	out := make([]string, 0, len(playlist.ClipFileNames))
	for _, clip := range playlist.ClipFileNames {
		key := strings.ToLower(strings.TrimSpace(clip))
		if key == "" || seen[key] {
			continue
		}
		if p, ok := byLower[key]; ok {
			seen[key] = true
			out = append(out, p)
		}
	}
	return out
}

// ExtractProbeTempM2TS copies up to probeBytes across the ordered playlist clips into a
// temporary .m2ts file. Caller is responsible for removing the returned file path.
func (d *DiscInfo) ExtractProbeTempM2TS(tempDir string, probeBytes int64) (string, int64, error) {
	if d == nil || d.UDF == nil || len(d.ClipPaths) == 0 {
		return "", 0, errors.New("no Blu-ray clips available to extract")
	}
	if probeBytes <= 0 {
		probeBytes = DefaultProbeBytes
	}
	if strings.TrimSpace(tempDir) != "" {
		if err := os.MkdirAll(tempDir, 0o755); err != nil {
			return "", 0, err
		}
	}
	tmp, err := os.CreateTemp(tempDir, "emby-lite-iso-*.m2ts")
	if err != nil {
		return "", 0, err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	var copied int64
	for _, clipPath := range d.ClipPaths {
		remaining := probeBytes - copied
		if remaining <= 0 {
			break
		}
		data, err := d.UDF.ReadFilePrefix(clipPath, remaining)
		if err != nil || len(data) == 0 {
			continue
		}
		n, err := tmp.Write(data)
		if err != nil {
			return "", copied, err
		}
		copied += int64(n)
	}
	if copied == 0 {
		return "", 0, errors.New("failed to extract any clip bytes from ISO")
	}
	cleanup = false
	return filepath.Clean(tmpPath), copied, nil
}
