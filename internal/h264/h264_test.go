package h264

import (
	"bytes"
	"testing"
)

func TestAUDConstant(t *testing.T) {
	want := []byte{0x00, 0x00, 0x00, 0x01, 0x09, 0xF0}
	if !bytes.Equal(AUD, want) {
		t.Fatalf("AUD = %x, want %x", AUD, want)
	}
}

func TestIsKeyframe(t *testing.T) {
	tests := []struct {
		name string
		au   []byte
		want bool
	}{
		{name: "empty", au: nil, want: false},
		{name: "short", au: []byte{0, 0, 1}, want: false},
		{
			name: "non-IDR P-frame 4-byte",
			au:   []byte{0, 0, 0, 1, 0x41, 0x9A, 0x22},
			want: false,
		},
		{
			name: "non-IDR P-frame 3-byte",
			au:   []byte{0, 0, 1, 0x41, 0x9A},
			want: false,
		},
		{
			name: "SPS+PPS+IDR 4-byte",
			au: []byte{
				0, 0, 0, 1, 0x67, 0x64, 0x00, 0x28,
				0, 0, 0, 1, 0x68, 0xEE, 0x3C, 0x80,
				0, 0, 0, 1, 0x65, 0x88, 0x84,
			},
			want: true,
		},
		{
			name: "IDR 3-byte start code",
			au:   []byte{0, 0, 1, 0x25, 0x88, 0x01},
			want: true,
		},
		{
			name: "AUD followed by IDR",
			au:   []byte{0, 0, 0, 1, 0x09, 0xF0, 0, 0, 0, 1, 0x65, 0x01},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsKeyframe(tc.au); got != tc.want {
				t.Fatalf("IsKeyframe() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStripLeadingAUD(t *testing.T) {
	tests := []struct {
		name string
		in   []byte
		want []byte
	}{
		{
			name: "no AUD",
			in:   []byte{0, 0, 0, 1, 0x67, 0x64, 0, 0, 0, 1, 0x65, 0x88},
			want: []byte{0, 0, 0, 1, 0x67, 0x64, 0, 0, 0, 1, 0x65, 0x88},
		},
		{
			name: "4-byte AUD then 4-byte IDR",
			in:   []byte{0, 0, 0, 1, 0x09, 0xF0, 0, 0, 0, 1, 0x65, 0x88},
			want: []byte{0, 0, 0, 1, 0x65, 0x88},
		},
		{
			name: "3-byte AUD then 3-byte P-frame",
			in:   []byte{0, 0, 1, 0x09, 0x10, 0, 0, 1, 0x41, 0x9A},
			want: []byte{0, 0, 1, 0x41, 0x9A},
		},
		{
			name: "4-byte AUD then 3-byte IDR",
			in:   []byte{0, 0, 0, 1, 0x09, 0xF0, 0, 0, 1, 0x65, 0x88},
			want: []byte{0, 0, 1, 0x65, 0x88},
		},
		{
			name: "only AUD",
			in:   []byte{0, 0, 0, 1, 0x09, 0xF0},
			want: nil,
		},
		{
			name: "AUD in middle is preserved",
			in:   []byte{0, 0, 0, 1, 0x41, 0x9A, 0, 0, 0, 1, 0x09, 0xF0},
			want: []byte{0, 0, 0, 1, 0x41, 0x9A, 0, 0, 0, 1, 0x09, 0xF0},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := StripLeadingAUD(tc.in)
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("StripLeadingAUD() = %x, want %x", got, tc.want)
			}
		})
	}
}
