package bluray

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf16"
)

const (
	udfSectorSize = 2048

	tagPrimaryVolumeDescriptor = 1
	tagAnchorVolumeDescPtr     = 2
	tagPartitionDescriptor     = 5
	tagLogicalVolumeDescriptor = 6
	tagTerminatingDescriptor   = 8
	tagFileSetDescriptor       = 256
	tagFileIdentifierDesc      = 257
	tagAllocationExtentDesc    = 258
	tagFileEntry               = 261
	tagExtendedFileEntry       = 266
)

type udfExtent struct {
	length   uint32
	location uint32
}

type udfLongAD struct {
	length       uint32
	location     uint32
	partitionRef uint16
	extentType   uint8
}

type udfPartitionMap struct {
	kind             uint8 // 1 = physical, 2 = metadata
	partitionNumber  uint16
	metadataFileLoc  uint32
	metadataMirror   uint32
	metadataExtents  []udfExtent // resolved extents for metadata partition
}

// UDFReader is a minimal, pure-Go read-only UDF (ECMA-167 / UDF 1.02–2.50) filesystem reader
// tailored for reading Blu-ray BDMV structures from local or HTTP-Range ISO images.
type UDFReader struct {
	r               io.ReaderAt
	size            int64
	blockSize       uint32
	physPartitions  map[uint16]uint32 // partitionNumber -> starting sector
	partitionMaps   []udfPartitionMap
	rootICB         udfLongAD
}

// UDFDirEntry describes an entry inside a UDF directory.
type UDFDirEntry struct {
	Name  string
	IsDir bool
	ICB   udfLongAD
}

// OpenUDF detects and opens a UDF filesystem on r (local file or HTTP Range reader).
func OpenUDF(r io.ReaderAt, size int64) (*UDFReader, error) {
	if r == nil || size < 257*udfSectorSize {
		return nil, errors.New("source too small for UDF")
	}

	u := &UDFReader{
		r:              r,
		size:           size,
		blockSize:      udfSectorSize,
		physPartitions: make(map[uint16]uint32),
	}

	avdp, err := u.findAVDP()
	if err != nil {
		return nil, err
	}

	mainVDSLoc := binary.LittleEndian.Uint32(avdp[20:24])
	mainVDSLen := binary.LittleEndian.Uint32(avdp[16:20])
	if mainVDSLen == 0 {
		return nil, errors.New("empty UDF main VDS")
	}

	var fsdICB udfLongAD
	var haveFSD bool

	vdsSectors := int((mainVDSLen + udfSectorSize - 1) / udfSectorSize)
	if vdsSectors > 64 {
		vdsSectors = 64
	}
	sector := make([]byte, udfSectorSize)
	for i := 0; i < vdsSectors; i++ {
		if err := u.readSector(uint64(mainVDSLoc)+uint64(i), sector); err != nil {
			break
		}
		tagID, ok := parseDescriptorTag(sector)
		if !ok {
			continue
		}
		if tagID == tagTerminatingDescriptor {
			break
		}
		switch tagID {
		case tagPartitionDescriptor:
			partNum := binary.LittleEndian.Uint16(sector[22:24])
			partStart := binary.LittleEndian.Uint32(sector[188:192])
			u.physPartitions[partNum] = partStart
		case tagLogicalVolumeDescriptor:
			bs := binary.LittleEndian.Uint32(sector[212:216])
			if bs >= 512 && bs <= 32768 && bs%512 == 0 {
				u.blockSize = bs
			}
			// LogicalVolumeContentsUse (16 bytes at offset 248) is a LongAD pointing to File Set Descriptor.
			fsdICB = parseLongAD(sector[248:264])
			haveFSD = fsdICB.length > 0

			mapTableLen := int(binary.LittleEndian.Uint32(sector[264:268]))
			numMaps := int(binary.LittleEndian.Uint32(sector[268:272]))
			u.parsePartitionMaps(sector[440:], mapTableLen, numMaps)
		}
	}

	if len(u.physPartitions) == 0 || !haveFSD {
		return nil, errors.New("incomplete UDF volume descriptors")
	}

	// Resolve UDF 2.50 Metadata Partition extents (used by almost all Blu-ray discs).
	for i := range u.partitionMaps {
		pm := &u.partitionMaps[i]
		if pm.kind == 2 {
			metaFE, err := u.readBlockPhysical(pm.partitionNumber, pm.metadataFileLoc)
			if err != nil && pm.metadataMirror != 0 {
				metaFE, err = u.readBlockPhysical(pm.partitionNumber, pm.metadataMirror)
			}
			if err == nil {
				if fe, parseErr := u.parseFileEntry(metaFE, pm.partitionNumber, true); parseErr == nil {
					pm.metadataExtents = fe.extents
				}
			}
		}
	}

	fsdBuf, err := u.readLogicalBlock(fsdICB.partitionRef, fsdICB.location)
	if err != nil {
		return nil, fmt.Errorf("read UDF FSD: %w", err)
	}
	if tagID, ok := parseDescriptorTag(fsdBuf); !ok || tagID != tagFileSetDescriptor {
		return nil, errors.New("invalid UDF File Set Descriptor")
	}
	// RootDirectoryICB is at offset 400 (16-byte LongAD).
	u.rootICB = parseLongAD(fsdBuf[400:416])
	if u.rootICB.length == 0 {
		return nil, errors.New("empty UDF root ICB")
	}
	return u, nil
}

func (u *UDFReader) findAVDP() ([]byte, error) {
	candidates := []uint64{256}
	totalSectors := uint64(u.size / udfSectorSize)
	if totalSectors > 256 {
		candidates = append(candidates, totalSectors-256)
	}
	if totalSectors > 1 {
		candidates = append(candidates, totalSectors-1)
	}
	buf := make([]byte, udfSectorSize)
	for _, sec := range candidates {
		if err := u.readSector(sec, buf); err != nil {
			continue
		}
		if tagID, ok := parseDescriptorTag(buf); ok && tagID == tagAnchorVolumeDescPtr {
			out := make([]byte, udfSectorSize)
			copy(out, buf)
			return out, nil
		}
	}
	return nil, errors.New("UDF AVDP not found")
}

func (u *UDFReader) parsePartitionMaps(table []byte, tableLen int, numMaps int) {
	if tableLen > len(table) {
		tableLen = len(table)
	}
	pos := 0
	for i := 0; i < numMaps && pos+2 <= tableLen; i++ {
		mapType := table[pos]
		mapLen := int(table[pos+1])
		if mapLen < 2 || pos+mapLen > tableLen {
			break
		}
		entry := table[pos : pos+mapLen]
		switch mapType {
		case 1:
			if mapLen >= 6 {
				u.partitionMaps = append(u.partitionMaps, udfPartitionMap{
					kind:            1,
					partitionNumber: binary.LittleEndian.Uint16(entry[4:6]),
				})
			}
		case 2:
			// Check for *UDF Metadata Partition (entityID bytes at offset 4..27).
			if mapLen >= 64 && strings.Contains(string(entry[4:28]), "UDF Metadata Partition") {
				partNum := binary.LittleEndian.Uint16(entry[38:40])
				metaLoc := binary.LittleEndian.Uint32(entry[40:44])
				mirrorLoc := binary.LittleEndian.Uint32(entry[44:48])
				u.partitionMaps = append(u.partitionMaps, udfPartitionMap{
					kind:            2,
					partitionNumber: partNum,
					metadataFileLoc: metaLoc,
					metadataMirror:  mirrorLoc,
				})
			} else {
				// Preserve index alignment for unknown Type-2 partition maps.
				u.partitionMaps = append(u.partitionMaps, udfPartitionMap{kind: 0})
			}
		default:
			u.partitionMaps = append(u.partitionMaps, udfPartitionMap{kind: 0})
		}
		pos += mapLen
	}
}

func parseDescriptorTag(buf []byte) (uint16, bool) {
	if len(buf) < 16 {
		return 0, false
	}
	var sum byte
	for i := 0; i < 16; i++ {
		if i == 4 {
			continue
		}
		sum += buf[i]
	}
	if sum != buf[4] {
		return 0, false
	}
	return binary.LittleEndian.Uint16(buf[0:2]), true
}

func parseLongAD(b []byte) udfLongAD {
	if len(b) < 12 {
		return udfLongAD{}
	}
	rawLen := binary.LittleEndian.Uint32(b[0:4])
	return udfLongAD{
		length:       rawLen & 0x3FFFFFFF,
		extentType:   uint8(rawLen >> 30),
		location:     binary.LittleEndian.Uint32(b[4:8]),
		partitionRef: binary.LittleEndian.Uint16(b[8:10]),
	}
}

func (u *UDFReader) readSector(sector uint64, dst []byte) error {
	off := int64(sector) * udfSectorSize
	if off < 0 || off+int64(len(dst)) > u.size {
		return io.ErrUnexpectedEOF
	}
	n, err := u.r.ReadAt(dst, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n < len(dst) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (u *UDFReader) readBlockPhysical(partNum uint16, block uint32) ([]byte, error) {
	startSec, ok := u.physPartitions[partNum]
	if !ok {
		return nil, fmt.Errorf("unknown physical partition %d", partNum)
	}
	off := int64(startSec)*udfSectorSize + int64(block)*int64(u.blockSize)
	buf := make([]byte, u.blockSize)
	n, err := u.r.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n < int(u.blockSize) {
		return nil, io.ErrUnexpectedEOF
	}
	return buf, nil
}

func (u *UDFReader) resolveLogicalOffset(partRef uint16, block uint32) (int64, error) {
	if int(partRef) < len(u.partitionMaps) {
		pm := u.partitionMaps[partRef]
		if pm.kind == 1 {
			startSec, ok := u.physPartitions[pm.partitionNumber]
			if !ok {
				return 0, fmt.Errorf("physical partition %d missing", pm.partitionNumber)
			}
			return int64(startSec)*udfSectorSize + int64(block)*int64(u.blockSize), nil
		}
		if pm.kind == 2 {
			startSec, ok := u.physPartitions[pm.partitionNumber]
			if !ok {
				return 0, fmt.Errorf("metadata backing partition %d missing", pm.partitionNumber)
			}
			byteOff := uint64(block) * uint64(u.blockSize)
			var cur uint64
			for _, ext := range pm.metadataExtents {
				extBytes := uint64(ext.length)
				if byteOff < cur+extBytes {
					rel := byteOff - cur
					return int64(startSec)*udfSectorSize + int64(ext.location)*int64(u.blockSize) + int64(rel), nil
				}
				cur += extBytes
			}
			return 0, fmt.Errorf("metadata block %d out of range", block)
		}
	}
	// Fallback: treat partRef directly as physical partition number.
	startSec, ok := u.physPartitions[partRef]
	if !ok {
		return 0, fmt.Errorf("unknown partition ref %d", partRef)
	}
	return int64(startSec)*udfSectorSize + int64(block)*int64(u.blockSize), nil
}

func (u *UDFReader) readLogicalBlock(partRef uint16, block uint32) ([]byte, error) {
	off, err := u.resolveLogicalOffset(partRef, block)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, u.blockSize)
	n, err := u.r.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n < int(u.blockSize) {
		return nil, io.ErrUnexpectedEOF
	}
	return buf, nil
}

type udfParsedFE struct {
	infoLength uint64
	isDir      bool
	inlineData []byte
	extents    []udfExtent    // physical block extents (for short AD / metadata file)
	longADs    []udfLongAD    // logical extents (for long AD)
	partRef    uint16
}

func (u *UDFReader) parseFileEntry(buf []byte, defaultPartRef uint16, physicalOnly bool) (*udfParsedFE, error) {
	tagID, ok := parseDescriptorTag(buf)
	if !ok || (tagID != tagFileEntry && tagID != tagExtendedFileEntry) {
		return nil, errors.New("invalid UDF file entry")
	}

	// ICBTag starts at offset 16 (20 bytes):
	// FileType at offset 16+11 = 27 (4 = directory, 5 = regular file, 250 = metadata file)
	// Flags at offset 16+18 = 34 (low 3 bits: 0=shortAD, 1=longAD, 2=extendedAD, 3=inline)
	fileType := buf[27]
	icbFlags := binary.LittleEndian.Uint16(buf[34:36])
	allocType := icbFlags & 0x07

	var infoLen uint64
	var eaLen, adLen uint32
	var adOffset int
	if tagID == tagFileEntry {
		if len(buf) < 176 {
			return nil, errors.New("short FileEntry")
		}
		infoLen = binary.LittleEndian.Uint64(buf[56:64])
		eaLen = binary.LittleEndian.Uint32(buf[168:172])
		adLen = binary.LittleEndian.Uint32(buf[172:176])
		adOffset = 176 + int(eaLen)
	} else {
		if len(buf) < 216 {
			return nil, errors.New("short ExtendedFileEntry")
		}
		infoLen = binary.LittleEndian.Uint64(buf[56:64])
		eaLen = binary.LittleEndian.Uint32(buf[208:212])
		adLen = binary.LittleEndian.Uint32(buf[212:216])
		adOffset = 216 + int(eaLen)
	}

	if adOffset < 0 || adOffset+int(adLen) > len(buf) {
		return nil, errors.New("invalid allocation descriptors bounds")
	}
	adBytes := buf[adOffset : adOffset+int(adLen)]

	fe := &udfParsedFE{
		infoLength: infoLen,
		isDir:      fileType == 4,
		partRef:    defaultPartRef,
	}

	switch allocType {
	case 3: // inline data embedded directly in FE
		fe.inlineData = append([]byte(nil), adBytes...)
	case 0: // Short Allocation Descriptors (8 bytes each)
		u.collectShortADs(adBytes, defaultPartRef, physicalOnly, &fe.extents, 0)
	case 1: // Long Allocation Descriptors (16 bytes each)
		u.collectLongADs(adBytes, &fe.longADs, 0)
	default:
		return nil, fmt.Errorf("unsupported UDF allocation descriptor type %d", allocType)
	}
	return fe, nil
}

func (u *UDFReader) collectShortADs(adBytes []byte, partRef uint16, physicalOnly bool, out *[]udfExtent, depth int) {
	if depth > 8 {
		return
	}
	for pos := 0; pos+8 <= len(adBytes); pos += 8 {
		rawLen := binary.LittleEndian.Uint32(adBytes[pos : pos+4])
		loc := binary.LittleEndian.Uint32(adBytes[pos+4 : pos+8])
		extLen := rawLen & 0x3FFFFFFF
		extType := uint8(rawLen >> 30)
		if extLen == 0 {
			break
		}
		if extType == 3 {
			// Continuation Allocation Extent Descriptor
			var nextBuf []byte
			var err error
			if physicalOnly {
				nextBuf, err = u.readBlockPhysical(partRef, loc)
			} else {
				nextBuf, err = u.readLogicalBlock(partRef, loc)
			}
			if err == nil && len(nextBuf) >= 24 {
				if tagID, ok := parseDescriptorTag(nextBuf); ok && tagID == tagAllocationExtentDesc {
					nextLen := int(binary.LittleEndian.Uint32(nextBuf[20:24]))
					if 24+nextLen <= len(nextBuf) {
						u.collectShortADs(nextBuf[24:24+nextLen], partRef, physicalOnly, out, depth+1)
					}
				}
			}
			return
		}
		*out = append(*out, udfExtent{length: extLen, location: loc})
	}
}

func (u *UDFReader) collectLongADs(adBytes []byte, out *[]udfLongAD, depth int) {
	if depth > 8 {
		return
	}
	for pos := 0; pos+16 <= len(adBytes); pos += 16 {
		ad := parseLongAD(adBytes[pos : pos+16])
		if ad.length == 0 {
			break
		}
		if ad.extentType == 3 {
			nextBuf, err := u.readLogicalBlock(ad.partitionRef, ad.location)
			if err == nil && len(nextBuf) >= 24 {
				if tagID, ok := parseDescriptorTag(nextBuf); ok && tagID == tagAllocationExtentDesc {
					nextLen := int(binary.LittleEndian.Uint32(nextBuf[20:24]))
					if 24+nextLen <= len(nextBuf) {
						u.collectLongADs(nextBuf[24:24+nextLen], out, depth+1)
					}
				}
			}
			return
		}
		*out = append(*out, ad)
	}
}

func (u *UDFReader) readFEBytes(fe *udfParsedFE, maxBytes int64) ([]byte, error) {
	limit := int64(fe.infoLength)
	if maxBytes > 0 && maxBytes < limit {
		limit = maxBytes
	}
	if limit <= 0 {
		return nil, nil
	}
	if fe.inlineData != nil {
		if int64(len(fe.inlineData)) < limit {
			limit = int64(len(fe.inlineData))
		}
		return append([]byte(nil), fe.inlineData[:limit]...), nil
	}

	out := make([]byte, 0, limit)
	readSpan := func(partRef uint16, block uint32, extLen uint32) error {
		rem := int64(extLen)
		if int64(len(out))+rem > limit {
			rem = limit - int64(len(out))
		}
		if rem <= 0 {
			return nil
		}
		off, err := u.resolveLogicalOffset(partRef, block)
		if err != nil {
			return err
		}
		chunk := make([]byte, rem)
		n, err := u.r.ReadAt(chunk, off)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		out = append(out, chunk[:n]...)
		return nil
	}

	for _, ext := range fe.extents {
		if int64(len(out)) >= limit {
			break
		}
		if err := readSpan(fe.partRef, ext.location, ext.length); err != nil {
			return nil, err
		}
	}
	for _, ad := range fe.longADs {
		if int64(len(out)) >= limit {
			break
		}
		if err := readSpan(ad.partitionRef, ad.location, ad.length); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (u *UDFReader) listICBDir(icb udfLongAD) ([]UDFDirEntry, error) {
	feBuf, err := u.readLogicalBlock(icb.partitionRef, icb.location)
	if err != nil {
		return nil, err
	}
	fe, err := u.parseFileEntry(feBuf, icb.partitionRef, false)
	if err != nil {
		return nil, err
	}
	if !fe.isDir {
		return nil, errors.New("not a UDF directory")
	}
	data, err := u.readFEBytes(fe, 4<<20)
	if err != nil {
		return nil, err
	}

	var entries []UDFDirEntry
	pos := 0
	for pos+38 <= len(data) {
		tagID, ok := parseDescriptorTag(data[pos : pos+16])
		if !ok || tagID != tagFileIdentifierDesc {
			break
		}
		characteristics := data[pos+18]
		fileIDLen := int(data[pos+19])
		childICB := parseLongAD(data[pos+20 : pos+36])
		impUseLen := int(binary.LittleEndian.Uint16(data[pos+36 : pos+38]))
		nameStart := pos + 38 + impUseLen
		nameEnd := nameStart + fileIDLen
		if nameEnd > len(data) {
			break
		}
		isParent := (characteristics & 0x08) != 0
		isDeleted := (characteristics & 0x04) != 0
		isDir := (characteristics & 0x02) != 0

		if !isParent && !isDeleted && fileIDLen > 0 {
			name := decodeOSTAUnicode(data[nameStart:nameEnd])
			if name != "" {
				entries = append(entries, UDFDirEntry{
					Name:  name,
					IsDir: isDir,
					ICB:   childICB,
				})
			}
		}

		fidSize := 38 + impUseLen + fileIDLen
		pad := (4 - (fidSize % 4)) % 4
		pos += fidSize + pad
	}
	return entries, nil
}

func decodeOSTAUnicode(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	compID := raw[0]
	payload := raw[1:]
	switch compID {
	case 8:
		runes := make([]rune, len(payload))
		for i, b := range payload {
			runes[i] = rune(b)
		}
		return strings.TrimRight(string(runes), "\x00")
	case 16:
		n := len(payload) / 2
		u16 := make([]uint16, n)
		for i := 0; i < n; i++ {
			u16[i] = binary.BigEndian.Uint16(payload[i*2 : i*2+2])
		}
		return strings.TrimRight(string(utf16.Decode(u16)), "\x00")
	default:
		return strings.TrimRight(string(raw), "\x00")
	}
}

func (u *UDFReader) resolvePath(p string) (*UDFDirEntry, error) {
	cleaned := strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/")
	if cleaned == "" {
		return &UDFDirEntry{Name: "", IsDir: true, ICB: u.rootICB}, nil
	}
	parts := strings.Split(cleaned, "/")
	curICB := u.rootICB
	var curEntry *UDFDirEntry
	for idx, seg := range parts {
		entries, err := u.listICBDir(curICB)
		if err != nil {
			return nil, err
		}
		var found *UDFDirEntry
		for i := range entries {
			if strings.EqualFold(entries[i].Name, seg) {
				cp := entries[i]
				found = &cp
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("UDF path not found: %s", p)
		}
		curEntry = found
		if idx < len(parts)-1 && !found.IsDir {
			return nil, fmt.Errorf("UDF path component is not a directory: %s", seg)
		}
		curICB = found.ICB
	}
	return curEntry, nil
}

// ListDir returns entries in a UDF directory path (case-insensitive segments, e.g. "BDMV/PLAYLIST").
func (u *UDFReader) ListDir(dirPath string) ([]UDFDirEntry, error) {
	entry, err := u.resolvePath(dirPath)
	if err != nil {
		return nil, err
	}
	if !entry.IsDir {
		return nil, fmt.Errorf("UDF path is not a directory: %s", dirPath)
	}
	return u.listICBDir(entry.ICB)
}

// ReadFilePrefix reads up to maxBytes (0 = full file up to 64MB safety cap) from a UDF file path.
func (u *UDFReader) ReadFilePrefix(filePath string, maxBytes int64) ([]byte, error) {
	entry, err := u.resolvePath(filePath)
	if err != nil {
		return nil, err
	}
	if entry.IsDir {
		return nil, fmt.Errorf("UDF path is a directory: %s", filePath)
	}
	feBuf, err := u.readLogicalBlock(entry.ICB.partitionRef, entry.ICB.location)
	if err != nil {
		return nil, err
	}
	fe, err := u.parseFileEntry(feBuf, entry.ICB.partitionRef, false)
	if err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		maxBytes = 64 << 20
	}
	return u.readFEBytes(fe, maxBytes)
}

// JoinPath joins UDF path components with forward slashes.
func JoinPath(elem ...string) string {
	return path.Join(elem...)
}
