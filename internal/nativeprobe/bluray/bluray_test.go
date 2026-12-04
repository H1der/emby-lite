package bluray

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func buildSyntheticMPLS(clipName string, durationSecs float64, chapters []float64) []byte {
	var buf bytes.Buffer
	// Header: magic(8), playlistOffset(4), chapterOffset(4), extOffset(4), reserved(20)
	buf.WriteString("MPLS0200")
	playlistOffset := uint32(40)
	_ = binary.Write(&buf, binary.BigEndian, playlistOffset)
	chapterOffsetPos := buf.Len()
	_ = binary.Write(&buf, binary.BigEndian, uint32(0)) // placeholder
	_ = binary.Write(&buf, binary.BigEndian, uint32(0))
	buf.Write(make([]byte, 20))

	// PlayList section
	var playItem bytes.Buffer
	playItem.WriteString(clipName) // 5 bytes
	playItem.WriteString("M2TS")   // 4 bytes
	playItem.WriteByte(0)          // reserved
	playItem.Write([]byte{0, 0})   // flags
	inTime := uint32(45000 * 10)   // 10s
	outTime := uint32(45000 * (10 + int(durationSecs)))
	_ = binary.Write(&playItem, binary.BigEndian, inTime)
	_ = binary.Write(&playItem, binary.BigEndian, outTime)
	playItem.Write(make([]byte, 12)) // UO mask + flags + still

	// STN table: length(2), reserved(2), counts(6), reserved(6)
	var stn bytes.Buffer
	stn.Write([]byte{0, 0})           // reserved
	stn.Write([]byte{1, 2, 1, 0, 0, 0}) // 1 video, 2 audio, 1 pg sub
	stn.Write(make([]byte, 6))

	// Stream 1: HEVC video (pid 0x1011, codecType 36)
	stn.Write([]byte{5, 1, 0x10, 0x11, 0, 0}) // entry len=5, type=1, pid
	stn.Write([]byte{3, 36, 0, 0})            // attr len=3, codec=36 (hevc)
	// Stream 2: TrueHD audio (pid 0x1100, codecType 131, lang eng)
	stn.Write([]byte{5, 1, 0x11, 0x00, 0, 0})
	stn.Write([]byte{5, 131, 0, 'e', 'n', 'g'})
	// Stream 3: AC3 audio (pid 0x1101, codecType 129, lang chi)
	stn.Write([]byte{5, 1, 0x11, 0x01, 0, 0})
	stn.Write([]byte{5, 129, 0, 'c', 'h', 'i'})
	// Stream 4: PGS subtitle (pid 0x1200, codecType 144, lang zho)
	stn.Write([]byte{5, 1, 0x12, 0x00, 0, 0})
	stn.Write([]byte{4, 144, 'z', 'h', 'o'})

	_ = binary.Write(&playItem, binary.BigEndian, uint16(stn.Len()))
	playItem.Write(stn.Bytes())

	var plSec bytes.Buffer
	_ = binary.Write(&plSec, binary.BigEndian, uint32(6+2+playItem.Len()))
	_ = binary.Write(&plSec, binary.BigEndian, uint16(0)) // reserved
	_ = binary.Write(&plSec, binary.BigEndian, uint16(1)) // 1 playItem
	_ = binary.Write(&plSec, binary.BigEndian, uint16(0)) // 0 subPaths
	_ = binary.Write(&plSec, binary.BigEndian, uint16(playItem.Len()))
	plSec.Write(playItem.Bytes())
	buf.Write(plSec.Bytes())

	// PlayListMark (chapters)
	chapterOffset := uint32(buf.Len())
	_ = binary.Write(&buf, binary.BigEndian, uint32(2+len(chapters)*14))
	_ = binary.Write(&buf, binary.BigEndian, uint16(len(chapters)))
	for _, ch := range chapters {
		buf.WriteByte(0)
		buf.WriteByte(1) // entry-mark
		_ = binary.Write(&buf, binary.BigEndian, uint16(0)) // clip index 0
		_ = binary.Write(&buf, binary.BigEndian, uint32(inTime)+uint32(ch*45000))
		buf.Write(make([]byte, 6))
	}

	out := buf.Bytes()
	binary.BigEndian.PutUint32(out[chapterOffsetPos:chapterOffsetPos+4], chapterOffset)
	return out
}

func tagChecksum(b []byte) {
	var sum byte
	for i := 0; i < 16; i++ {
		if i == 4 {
			continue
		}
		sum += b[i]
	}
	b[4] = sum
}

func makeUDFTag(b []byte, tagID uint16) {
	binary.LittleEndian.PutUint16(b[0:2], tagID)
	binary.LittleEndian.PutUint16(b[2:4], 2)
	tagChecksum(b)
}

func makeFID(name string, isDir bool, icbLoc uint32, partRef uint16) []byte {
	osta := append([]byte{8}, []byte(name)...)
	fidSize := 38 + len(osta)
	pad := (4 - (fidSize % 4)) % 4
	b := make([]byte, fidSize+pad)
	if isDir {
		b[18] = 0x02
	}
	b[19] = byte(len(osta))
	// LongAD for child ICB at offset 20..36
	binary.LittleEndian.PutUint32(b[20:24], udfSectorSize)
	binary.LittleEndian.PutUint32(b[24:28], icbLoc)
	binary.LittleEndian.PutUint16(b[28:30], partRef)
	copy(b[38:], osta)
	makeUDFTag(b, tagFileIdentifierDesc)
	return b
}

func makeInlineFE(isDir bool, data []byte) []byte {
	b := make([]byte, udfSectorSize)
	if isDir {
		b[27] = 4
	} else {
		b[27] = 5
	}
	// ICB flags: allocType = 3 (inline)
	binary.LittleEndian.PutUint16(b[34:36], 3)
	binary.LittleEndian.PutUint64(b[56:64], uint64(len(data)))
	binary.LittleEndian.PutUint32(b[172:176], uint32(len(data)))
	copy(b[176:], data)
	makeUDFTag(b, tagFileEntry)
	return b
}

func makeShortADFE(isDir bool, dataLen uint64, blockLoc uint32) []byte {
	b := make([]byte, udfSectorSize)
	if isDir {
		b[27] = 4
	} else {
		b[27] = 5
	}
	// ICB flags: allocType = 0 (short AD)
	binary.LittleEndian.PutUint16(b[34:36], 0)
	binary.LittleEndian.PutUint64(b[56:64], dataLen)
	binary.LittleEndian.PutUint32(b[172:176], 8)
	binary.LittleEndian.PutUint32(b[176:180], uint32(dataLen))
	binary.LittleEndian.PutUint32(b[180:184], blockLoc)
	makeUDFTag(b, tagFileEntry)
	return b
}

// buildSyntheticBlurayISO builds a valid minimal UDF ISO image containing BDMV/PLAYLIST/00001.mpls
// and BDMV/STREAM/00001.m2ts for pure-Go UDF + HTTP Range unit testing.
func buildSyntheticBlurayISO(mplsData, m2tsData []byte) []byte {
	const totalSectors = 320
	img := make([]byte, totalSectors*udfSectorSize)
	writeSec := func(sec int, data []byte) {
		copy(img[sec*udfSectorSize:], data)
	}

	// Sector 256: AVDP pointing to Main VDS at sector 260 (4 sectors)
	avdp := make([]byte, udfSectorSize)
	binary.LittleEndian.PutUint32(avdp[16:20], 4*udfSectorSize)
	binary.LittleEndian.PutUint32(avdp[20:24], 260)
	makeUDFTag(avdp, tagAnchorVolumeDescPtr)
	writeSec(256, avdp)

	// Sector 260: Partition Descriptor (partNum=0, partStart=270)
	pd := make([]byte, udfSectorSize)
	binary.LittleEndian.PutUint16(pd[22:24], 0)
	binary.LittleEndian.PutUint32(pd[188:192], 270)
	makeUDFTag(pd, tagPartitionDescriptor)
	writeSec(260, pd)

	// Sector 261: Logical Volume Descriptor (blockSize=2048, FSD at partRef=0 loc=0, 1 type-1 partition map)
	lvd := make([]byte, udfSectorSize)
	binary.LittleEndian.PutUint32(lvd[212:216], udfSectorSize)
	binary.LittleEndian.PutUint32(lvd[248:252], udfSectorSize) // FSD length
	binary.LittleEndian.PutUint32(lvd[252:256], 0)             // FSD block 0
	binary.LittleEndian.PutUint16(lvd[256:258], 0)             // FSD partRef 0
	binary.LittleEndian.PutUint32(lvd[264:268], 6)             // mapTableLen
	binary.LittleEndian.PutUint32(lvd[268:272], 1)             // numMaps
	// Partition map 0: Type 1 (len 6), volSeq=1, partNum=0
	lvd[440] = 1
	lvd[441] = 6
	binary.LittleEndian.PutUint16(lvd[442:444], 1)
	binary.LittleEndian.PutUint16(lvd[444:446], 0)
	makeUDFTag(lvd, tagLogicalVolumeDescriptor)
	writeSec(261, lvd)

	// Sector 262: Terminating Descriptor
	td := make([]byte, udfSectorSize)
	makeUDFTag(td, tagTerminatingDescriptor)
	writeSec(262, td)

	// Partition starts at sector 270:
	// Block 0 (sec 270): File Set Descriptor -> Root ICB at block 1
	fsd := make([]byte, udfSectorSize)
	binary.LittleEndian.PutUint32(fsd[400:404], udfSectorSize)
	binary.LittleEndian.PutUint32(fsd[404:408], 1)
	binary.LittleEndian.PutUint16(fsd[408:410], 0)
	makeUDFTag(fsd, tagFileSetDescriptor)
	writeSec(270, fsd)

	// Block 1 (sec 271): Root Dir FE (contains "BDMV" -> block 2)
	writeSec(271, makeInlineFE(true, makeFID("BDMV", true, 2, 0)))

	// Block 2 (sec 272): BDMV Dir FE (contains "PLAYLIST" -> block 3, "STREAM" -> block 4)
	bdmvDir := append(makeFID("PLAYLIST", true, 3, 0), makeFID("STREAM", true, 4, 0)...)
	writeSec(272, makeInlineFE(true, bdmvDir))

	// Block 3 (sec 273): PLAYLIST Dir FE (contains "00001.mpls" -> block 5)
	writeSec(273, makeInlineFE(true, makeFID("00001.mpls", false, 5, 0)))

	// Block 4 (sec 274): STREAM Dir FE (contains "00001.m2ts" -> block 6)
	writeSec(274, makeInlineFE(true, makeFID("00001.m2ts", false, 6, 0)))

	// Block 5 (sec 275): 00001.mpls FE (inline)
	writeSec(275, makeInlineFE(false, mplsData))

	// Block 6 (sec 276): 00001.m2ts FE (shortAD pointing to block 10)
	writeSec(276, makeShortADFE(false, uint64(len(m2tsData)), 10))
	// Block 10 (sec 280): 00001.m2ts data
	writeSec(280, m2tsData)

	return img
}

func TestParseMPLSAndSyntheticUDFOverHTTPRange(t *testing.T) {
	mplsBytes := buildSyntheticMPLS("00001", 7200, []float64{0, 600, 1800, 3600})
	pl := ParseMPLS("00001.mpls", mplsBytes)
	if pl == nil {
		t.Fatalf("ParseMPLS returned nil")
	}
	if pl.TotalLengthSeconds != 7200 {
		t.Fatalf("expected 7200s, got %.2f", pl.TotalLengthSeconds)
	}
	if pl.VideoStreamCount != 1 || pl.AudioStreamCount != 2 || pl.SubtitleStreamCount != 1 {
		t.Fatalf("unexpected stream counts: v=%d a=%d s=%d", pl.VideoStreamCount, pl.AudioStreamCount, pl.SubtitleStreamCount)
	}
	if len(pl.ClipFileNames) != 1 || pl.ClipFileNames[0] != "00001.m2ts" {
		t.Fatalf("unexpected clips: %v", pl.ClipFileNames)
	}
	if len(pl.Chapters) != 4 {
		t.Fatalf("expected 4 chapters, got %d", len(pl.Chapters))
	}

	m2tsPayload := bytes.Repeat([]byte("BDMV_M2TS_SAMPLE"), 256)
	isoBytes := buildSyntheticBlurayISO(mplsBytes, m2tsPayload)

	// Serve ISO via HTTP Range server to validate full remote Blu-ray ISO probing path.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		if !strings.HasPrefix(rng, "bytes=") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(isoBytes)
			return
		}
		parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
		start, _ := strconv.Atoi(parts[0])
		end, _ := strconv.Atoi(parts[1])
		if end >= len(isoBytes) {
			end = len(isoBytes) - 1
		}
		w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(end)+"/"+strconv.Itoa(len(isoBytes)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(isoBytes[start : end+1])
	}))
	defer srv.Close()

	rr, err := NewHTTPRangeReaderAt(context.Background(), srv.Client(), srv.URL+"/movie.iso", "TestUA/1.0")
	if err != nil {
		t.Fatalf("NewHTTPRangeReaderAt: %v", err)
	}
	disc, err := ReadDisc(rr, rr.Size())
	if err != nil {
		t.Fatalf("ReadDisc over HTTP Range: %v", err)
	}
	if disc.Playlist.PlaylistName != "00001.mpls" || disc.Playlist.TotalLengthSeconds != 7200 {
		t.Fatalf("unexpected disc playlist: %+v", disc.Playlist)
	}
	if len(disc.ClipPaths) != 1 || disc.ClipPaths[0] != "BDMV/STREAM/00001.m2ts" {
		t.Fatalf("unexpected clip paths: %v", disc.ClipPaths)
	}
	tmpPath, copied, err := disc.ExtractProbeTempM2TS(t.TempDir(), 1024)
	if err != nil {
		t.Fatalf("ExtractProbeTempM2TS: %v", err)
	}
	if copied != 1024 || tmpPath == "" {
		t.Fatalf("expected 1024 copied bytes, got %d (%s)", copied, tmpPath)
	}
}
