package ivf

import "encoding/binary"

// Supported IVF video FourCC identifiers.
const (
	FourCCVP8 = "VP80"
	FourCCVP9 = "VP90"
)

// Header builds the 32-byte little-endian IVF stream header.
func Header(fourcc string, w, h int) [32]byte {
	var hdr [32]byte
	copy(hdr[0:4], "DKIF")
	binary.LittleEndian.PutUint16(hdr[4:6], 0)
	binary.LittleEndian.PutUint16(hdr[6:8], 32)
	copy(hdr[8:12], fourcc)
	binary.LittleEndian.PutUint16(hdr[12:14], uint16(w))
	binary.LittleEndian.PutUint16(hdr[14:16], uint16(h))
	binary.LittleEndian.PutUint32(hdr[16:20], 1000)
	binary.LittleEndian.PutUint32(hdr[20:24], 1)
	binary.LittleEndian.PutUint32(hdr[24:28], 0)
	binary.LittleEndian.PutUint32(hdr[28:32], 0)
	return hdr
}

// FrameHeader builds the 12-byte little-endian IVF frame header.
func FrameHeader(size uint32, ptsMs uint64) [12]byte {
	var hdr [12]byte
	binary.LittleEndian.PutUint32(hdr[0:4], size)
	binary.LittleEndian.PutUint64(hdr[4:12], ptsMs)
	return hdr
}
