package ivf

import (
	"bytes"
	"testing"
)

func TestHeader(t *testing.T) {
	got := Header(FourCCVP8, 1920, 1080)
	want := [32]byte{
		'D', 'K', 'I', 'F',
		0x00, 0x00, // version 0
		0x20, 0x00, // header size 32
		'V', 'P', '8', '0',
		0x80, 0x07, // 1920 LE
		0x38, 0x04, // 1080 LE
		0xE8, 0x03, 0x00, 0x00, // 1000 LE
		0x01, 0x00, 0x00, 0x00, // 1 LE
		0x00, 0x00, 0x00, 0x00, // frame count 0
		0x00, 0x00, 0x00, 0x00, // unused 0
	}
	if !bytes.Equal(got[:], want[:]) {
		t.Fatalf("Header(VP80) = %x, want %x", got, want)
	}

	got9 := Header(FourCCVP9, 1280, 720)
	if string(got9[8:12]) != "VP90" {
		t.Fatalf("fourcc = %q, want VP90", got9[8:12])
	}
	if got9[12] != 0x00 || got9[13] != 0x05 || got9[14] != 0xD0 || got9[15] != 0x02 {
		t.Fatalf("dimensions = %x, want 1280x720 LE", got9[12:16])
	}
}

func TestFrameHeader(t *testing.T) {
	got := FrameHeader(0x01020304, 0x0000000000010203)
	want := [12]byte{
		0x04, 0x03, 0x02, 0x01,
		0x03, 0x02, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00,
	}
	if !bytes.Equal(got[:], want[:]) {
		t.Fatalf("FrameHeader = %x, want %x", got, want)
	}
}
