package bluray

import (
	"encoding/binary"
	"sort"
	"strings"
)

// PlaylistInfo represents parsed metadata from a Blu-ray BDMV/PLAYLIST/*.mpls file.
type PlaylistInfo struct {
	PlaylistName       string
	TotalLengthSeconds float64
	VideoStreamCount   int
	AudioStreamCount   int
	SubtitleStreamCount int
	Chapters           []float64
	ClipFileNames      []string
	Streams            []PlaylistStream
}

// PlaylistStream represents a single video, audio, or subtitle stream entry in an MPLS playlist.
type PlaylistStream struct {
	Order        int
	PID          int
	StreamType   byte
	Codec        string
	LanguageCode string
	IsVideo      bool
	IsAudio      bool
	IsSubtitle   bool
}

type clipTiming struct {
	timeIn         float64
	relativeTimeIn float64
}

// ParseMPLS parses a Blu-ray MPLS0100/MPLS0200/MPLS0300 binary playlist buffer.
func ParseMPLS(playlistName string, data []byte) *PlaylistInfo {
	if len(data) < 64 {
		return nil
	}
	magic := string(data[:8])
	if magic != "MPLS0100" && magic != "MPLS0200" && magic != "MPLS0300" {
		return nil
	}

	playlistOffset := int(binary.BigEndian.Uint32(data[8:12]))
	chapterOffset := int(binary.BigEndian.Uint32(data[12:16]))
	if playlistOffset <= 0 || playlistOffset+10 > len(data) {
		return nil
	}

	result := &PlaylistInfo{
		PlaylistName: playlistName,
	}

	playlistStreams := make(map[int]PlaylistStream)
	streamOrder := 0
	var clipLengths []clipTiming

	pos := playlistOffset
	// PlayList header: length(4), reserved(2), number_of_PlayItems(2), number_of_SubPaths(2)
	pos += 6
	if pos+4 > len(data) {
		return nil
	}
	clipCount := int(binary.BigEndian.Uint16(data[pos : pos+2]))
	pos += 4

	for i := 0; i < clipCount; i++ {
		if pos+2 > len(data) {
			break
		}
		blockStart := pos
		blockLength := int(binary.BigEndian.Uint16(data[pos : pos+2]))
		pos += 2
		blockEnd := blockStart + blockLength + 2
		if blockLength <= 0 || blockEnd > len(data) {
			break
		}
		if pos+24 > blockEnd {
			pos = blockEnd
			continue
		}

		clipFileName := strings.TrimSpace(string(data[pos : pos+5]))
		pos += 5
		clipFileType := strings.TrimSpace(string(data[pos : pos+4]))
		pos += 4
		pos++ // reserved1
		multiAngle := (data[pos] >> 4) & 1
		pos += 2 // flags + connection_condition/ref_to_STC_id

		if clipFileName != "" && clipFileType != "" {
			result.ClipFileNames = append(result.ClipFileNames, clipFileName+"."+strings.ToLower(clipFileType))
		}

		rawTimeIn := normalizeTimestamp(binary.BigEndian.Uint32(data[pos : pos+4]))
		pos += 4
		rawTimeOut := normalizeTimestamp(binary.BigEndian.Uint32(data[pos : pos+4]))
		pos += 4
		timeIn := float64(rawTimeIn) / 45000.0
		timeOut := float64(rawTimeOut) / 45000.0
		length := timeOut - timeIn
		if length < 0 {
			length = 0
		}

		clipLengths = append(clipLengths, clipTiming{
			timeIn:         timeIn,
			relativeTimeIn: result.TotalLengthSeconds,
		})
		result.TotalLengthSeconds += length

		pos += 12 // UO_mask_table(8) + flags(1) + still_mode(1) + still_time(2)
		if pos > blockEnd {
			pos = blockEnd
			continue
		}

		if multiAngle > 0 && pos+2 <= blockEnd {
			angleCount := int(data[pos])
			pos += 2
			for j := 0; j < angleCount-1 && pos+10 <= blockEnd; j++ {
				angleClipName := strings.TrimSpace(string(data[pos : pos+5]))
				pos += 5
				angleClipType := strings.TrimSpace(string(data[pos : pos+4]))
				pos += 4
				if angleClipName != "" && angleClipType != "" {
					result.ClipFileNames = append(result.ClipFileNames, angleClipName+"."+strings.ToLower(angleClipType))
				}
				pos++ // ref_to_STC_id
			}
		}

		// STN_table header: length(2), reserved(2), stream counts(6), reserved(6)
		if pos+16 <= blockEnd {
			pos += 4
			primaryVideo := int(data[pos])
			primaryAudio := int(data[pos+1])
			pgStreams := int(data[pos+2])
			igStreams := int(data[pos+3])
			secondaryAudio := int(data[pos+4])
			secondaryVideo := int(data[pos+5])
			pos += 12

			readStreams(data, &pos, blockEnd, primaryVideo, playlistStreams, &streamOrder)
			readStreams(data, &pos, blockEnd, primaryAudio, playlistStreams, &streamOrder)
			readStreams(data, &pos, blockEnd, pgStreams, playlistStreams, &streamOrder)
			readStreams(data, &pos, blockEnd, igStreams, playlistStreams, &streamOrder)

			for j := 0; j < secondaryAudio && pos < blockEnd; j++ {
				readStreams(data, &pos, blockEnd, 1, playlistStreams, &streamOrder)
				if pos+2 <= blockEnd {
					extraLen := int(data[pos])
					pos += 2 + extraLen
				}
			}
			for j := 0; j < secondaryVideo && pos < blockEnd; j++ {
				readStreams(data, &pos, blockEnd, 1, playlistStreams, &streamOrder)
				pos += 6
			}
		}

		pos = blockEnd
	}

	// Parse PlayListMark (chapters)
	if chapterOffset > 0 && chapterOffset+6 <= len(data) {
		pos = chapterOffset + 4
		chapterCount := int(binary.BigEndian.Uint16(data[pos : pos+2]))
		pos += 2
		for i := 0; i < chapterCount && pos+14 <= len(data); i++ {
			markType := data[pos+1]
			if markType == 1 {
				clipIndex := int(binary.BigEndian.Uint16(data[pos+2 : pos+4]))
				ts := normalizeTimestamp(binary.BigEndian.Uint32(data[pos+4 : pos+8]))
				if clipIndex >= 0 && clipIndex < len(clipLengths) {
					clip := clipLengths[clipIndex]
					absSecs := float64(ts) / 45000.0
					relSecs := absSecs - clip.timeIn + clip.relativeTimeIn
					if relSecs >= 0 && result.TotalLengthSeconds-relSecs > 1.0 {
						result.Chapters = append(result.Chapters, relSecs)
					}
				}
			}
			pos += 14
		}
	}

	streams := make([]PlaylistStream, 0, len(playlistStreams))
	for _, s := range playlistStreams {
		streams = append(streams, s)
	}
	sort.Slice(streams, func(i, j int) bool { return streams[i].Order < streams[j].Order })
	result.Streams = streams
	for _, s := range streams {
		if s.IsVideo {
			result.VideoStreamCount++
		}
		if s.IsAudio {
			result.AudioStreamCount++
		}
		if s.IsSubtitle {
			result.SubtitleStreamCount++
		}
	}
	return result
}

func readStreams(data []byte, pos *int, limit int, count int, streams map[int]PlaylistStream, streamOrder *int) {
	for i := 0; i < count && *pos < limit; i++ {
		st, ok := createPlaylistStream(data, pos, limit)
		if ok {
			st.Order = *streamOrder
			*streamOrder++
			streams[st.PID] = st
		}
	}
}

func createPlaylistStream(data []byte, pos *int, limit int) (PlaylistStream, bool) {
	if *pos >= limit {
		return PlaylistStream{}, false
	}
	entryLen := int(data[*pos])
	*pos++
	entryStart := *pos
	if entryStart+entryLen > limit || entryLen < 1 {
		*pos = limit
		return PlaylistStream{}, false
	}
	streamType := data[*pos]
	*pos++

	pid := 0
	switch streamType {
	case 1:
		if *pos+2 <= entryStart+entryLen {
			pid = int(binary.BigEndian.Uint16(data[*pos : *pos+2]))
		}
	case 2:
		if *pos+4 <= entryStart+entryLen {
			pid = int(binary.BigEndian.Uint16(data[*pos+2 : *pos+4]))
		}
	case 3:
		if *pos+3 <= entryStart+entryLen {
			pid = int(binary.BigEndian.Uint16(data[*pos+1 : *pos+3]))
		}
	case 4:
		if *pos+4 <= entryStart+entryLen {
			pid = int(binary.BigEndian.Uint16(data[*pos+2 : *pos+4]))
		}
	}
	*pos = entryStart + entryLen

	if *pos >= limit {
		return PlaylistStream{}, false
	}
	attrLen := int(data[*pos])
	*pos++
	attrStart := *pos
	if attrStart+attrLen > limit || attrLen < 1 {
		*pos = limit
		return PlaylistStream{}, false
	}
	codecType := data[*pos]
	*pos++

	var st PlaylistStream
	var valid bool
	switch codecType {
	case 1, 2, 27, 32, 36, 234:
		st = PlaylistStream{
			PID:        pid,
			StreamType: codecType,
			Codec:      mplsCodecName(codecType),
			IsVideo:    true,
		}
		valid = true
	case 3, 4, 128, 129, 131, 132, 133, 134, 161, 162:
		lang := ""
		if *pos+4 <= attrStart+attrLen {
			lang = sanitizeLang(string(data[*pos+1 : *pos+4]))
		}
		st = PlaylistStream{
			PID:          pid,
			StreamType:   codecType,
			Codec:        mplsCodecName(codecType),
			LanguageCode: lang,
			IsAudio:      true,
		}
		valid = true
	case 144, 145:
		lang := ""
		if *pos+3 <= attrStart+attrLen {
			lang = sanitizeLang(string(data[*pos : *pos+3]))
		}
		st = PlaylistStream{
			PID:          pid,
			StreamType:   codecType,
			Codec:        "pgs",
			LanguageCode: lang,
			IsSubtitle:   true,
		}
		valid = true
	case 146:
		lang := ""
		if *pos+4 <= attrStart+attrLen {
			lang = sanitizeLang(string(data[*pos+1 : *pos+4]))
		}
		st = PlaylistStream{
			PID:          pid,
			StreamType:   codecType,
			Codec:        "subtitle",
			LanguageCode: lang,
			IsSubtitle:   true,
		}
		valid = true
	}

	*pos = attrStart + attrLen
	return st, valid
}

func sanitizeLang(s string) string {
	s = strings.TrimSpace(strings.Trim(s, "\x00"))
	if len(s) != 3 {
		return ""
	}
	for i := 0; i < 3; i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return ""
		}
	}
	return strings.ToLower(s)
}

func mplsCodecName(streamType byte) string {
	switch streamType {
	case 1:
		return "mpeg1video"
	case 2:
		return "mpeg2video"
	case 27:
		return "h264"
	case 32:
		return "mvc"
	case 36:
		return "hevc"
	case 234:
		return "vc1"
	case 3:
		return "mp1"
	case 4:
		return "mp2"
	case 128:
		return "lpcm"
	case 129:
		return "ac3"
	case 131:
		return "truehd"
	case 132:
		return "eac3"
	case 133:
		return "dtshd"
	case 134:
		return "dtshd_ma"
	case 161:
		return "eac3"
	case 162:
		return "dtshd_secondary"
	case 144:
		return "pgs"
	case 145:
		return "ig"
	case 146:
		return "text"
	default:
		return "unknown"
	}
}

func normalizeTimestamp(v uint32) uint32 {
	return v & 0x7FFFFFFF
}
