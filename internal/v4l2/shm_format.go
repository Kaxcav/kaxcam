package v4l2

import (
	"encoding/binary"
	"fmt"
	"sync/atomic"
	"unsafe"
)

const (
	// ShmMappingName is the Win32 named file mapping shared between kaxcam.exe and kaxcam-vcam.dll.
	ShmMappingName = `Local\KaxcamSharedFrame`

	// ShmMagic identifies a valid KaxcamSharedFrame header ("KXCM" little-endian).
	ShmMagic   uint32 = 0x4D43584B
	ShmVersion uint32 = 1

	// ShmHeaderBytes is the fixed 64-byte aligned header preceding the planar I420 frame payload.
	ShmHeaderBytes = 64
	ShmMaxW        = 3840
	ShmMaxH        = 2160
	ShmTotalBytes  = ShmHeaderBytes + (ShmMaxW*ShmMaxH*3)/2
)

// WriteShmFrame writes one planar I420 frame into region using a lock-free odd/even seqlock:
//
//	offset  0: uint32 magic (0x4D43584B "KXCM")
//	offset  4: uint32 version (1)
//	offset  8: uint64 seq (odd = write in progress, even = coherent frame)
//	offset 16: uint32 width
//	offset 20: uint32 height
//	offset 24: uint32 fps
//	offset 28: uint32 reserved (0)
//	offset 32: int64  timestampUnixMs (0 = writer inactive / standby)
//	offset 64: byte[] planar YUV420p (W*H*3/2 bytes)
func WriteShmFrame(region []byte, seq *uint64, w, h, fps int, nowUnixMs int64, frame []byte) error {
	want := FrameBytes(w, h)
	if len(frame) != want {
		return fmt.Errorf("shm: frame is %d bytes, want %d", len(frame), want)
	}
	if len(region) < ShmHeaderBytes+want {
		return fmt.Errorf("shm: region is %d bytes, need %d", len(region), ShmHeaderBytes+want)
	}
	if uintptr(unsafe.Pointer(&region[8]))%8 != 0 {
		return fmt.Errorf("shm: region offset 8 is not 8-byte aligned")
	}

	seqPtr := (*uint64)(unsafe.Pointer(&region[8]))
	tsPtr := (*int64)(unsafe.Pointer(&region[32]))

	odd := *seq + 1
	if odd%2 == 0 {
		odd++
	}
	atomic.StoreUint64(seqPtr, odd)

	binary.LittleEndian.PutUint32(region[0:4], ShmMagic)
	binary.LittleEndian.PutUint32(region[4:8], ShmVersion)
	binary.LittleEndian.PutUint32(region[16:20], uint32(w))
	binary.LittleEndian.PutUint32(region[20:24], uint32(h))
	binary.LittleEndian.PutUint32(region[24:28], uint32(fps))
	binary.LittleEndian.PutUint32(region[28:32], 0)
	atomic.StoreInt64(tsPtr, nowUnixMs)

	copy(region[ShmHeaderBytes:ShmHeaderBytes+want], frame)

	even := odd + 1
	atomic.StoreUint64(seqPtr, even)
	*seq = even
	return nil
}

// ClearShmHeartbeat marks the shared memory writer inactive so the DirectShow filter switches to standby.
func ClearShmHeartbeat(region []byte) {
	if len(region) < ShmHeaderBytes || uintptr(unsafe.Pointer(&region[32]))%8 != 0 {
		return
	}
	tsPtr := (*int64)(unsafe.Pointer(&region[32]))
	atomic.StoreInt64(tsPtr, 0)
}

// ReadShmFrame performs the reader side of the seqlock protocol (used by tests to verify
// exact layout parity with windows/vcam/kaxcam_vcam.cpp).
func ReadShmFrame(region []byte, dst []byte) (w, h, fps int, tsMs int64, seq uint64, ok bool) {
	if len(region) < ShmHeaderBytes || uintptr(unsafe.Pointer(&region[8]))%8 != 0 {
		return 0, 0, 0, 0, 0, false
	}
	seqPtr := (*uint64)(unsafe.Pointer(&region[8]))
	tsPtr := (*int64)(unsafe.Pointer(&region[32]))

	s1 := atomic.LoadUint64(seqPtr)
	if s1 == 0 || s1%2 != 0 {
		return 0, 0, 0, 0, 0, false
	}
	if binary.LittleEndian.Uint32(region[0:4]) != ShmMagic || binary.LittleEndian.Uint32(region[4:8]) != ShmVersion {
		return 0, 0, 0, 0, 0, false
	}
	w = int(binary.LittleEndian.Uint32(region[16:20]))
	h = int(binary.LittleEndian.Uint32(region[20:24]))
	fps = int(binary.LittleEndian.Uint32(region[24:28]))
	tsMs = atomic.LoadInt64(tsPtr)
	if validateFormat(w, h, fps) != nil {
		return 0, 0, 0, 0, 0, false
	}
	size := FrameBytes(w, h)
	if len(region) < ShmHeaderBytes+size || len(dst) < size {
		return 0, 0, 0, 0, 0, false
	}
	copy(dst[:size], region[ShmHeaderBytes:ShmHeaderBytes+size])

	s2 := atomic.LoadUint64(seqPtr)
	if s1 != s2 {
		return 0, 0, 0, 0, 0, false
	}
	return w, h, fps, tsMs, s1, true
}
