package v4l2

import (
	"bytes"
	"sync/atomic"
	"testing"
	"unsafe"
)

func alignedShmBuf(size int) []byte {
	words := make([]uint64, (size+7)/8)
	return unsafe.Slice((*byte)(unsafe.Pointer(&words[0])), len(words)*8)[:size]
}

func TestShmSeqlockRoundTripAndHeartbeatClear(t *testing.T) {
	const w, h, fps = 1920, 1080, 30
	fsize := FrameBytes(w, h)
	region := alignedShmBuf(ShmHeaderBytes + fsize)
	frame := bytes.Repeat([]byte{0x42, 0x80, 0x7F}, fsize/3)
	var seq uint64

	if err := WriteShmFrame(region, &seq, w, h, fps, 1700000000123, frame); err != nil {
		t.Fatalf("WriteShmFrame: %v", err)
	}
	if seq != 2 {
		t.Fatalf("seq = %d, want 2", seq)
	}

	dst := make([]byte, fsize)
	gw, gh, gfps, gts, gseq, ok := ReadShmFrame(region, dst)
	if !ok {
		t.Fatal("ReadShmFrame returned ok=false on coherent buffer")
	}
	if gw != w || gh != h || gfps != fps || gts != 1700000000123 || gseq != 2 {
		t.Fatalf("got (%dx%d@%d ts=%d seq=%d)", gw, gh, gfps, gts, gseq)
	}
	if !bytes.Equal(dst, frame) {
		t.Fatal("frame payload mismatch")
	}

	// Simulate torn write in progress (odd seq): reader must reject.
	atomic.StoreUint64((*uint64)(unsafe.Pointer(&region[8])), 3)
	if _, _, _, _, _, ok := ReadShmFrame(region, dst); ok {
		t.Fatal("ReadShmFrame accepted odd seq during torn write")
	}
	atomic.StoreUint64((*uint64)(unsafe.Pointer(&region[8])), 4)

	ClearShmHeartbeat(region)
	_, _, _, gts2, _, ok2 := ReadShmFrame(region, dst)
	if !ok2 || gts2 != 0 {
		t.Fatalf("expected heartbeat 0 after ClearShmHeartbeat, got ok=%v ts=%d", ok2, gts2)
	}
}
