//go:build linux

package v4l2

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestStructLayouts(t *testing.T) {
	tests := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"sizeof(capability)", unsafe.Sizeof(capability{}), 104},
		{"sizeof(pixFormat)", unsafe.Sizeof(pixFormat{}), 48},
		{"sizeof(format)", unsafe.Sizeof(format{}), 208},
		{"sizeof(streamparm)", unsafe.Sizeof(streamparm{}), 204},
		{"offsetof(format.Pix)", unsafe.Offsetof(format{}.Pix), 8},
		{"offsetof(streamparm.TpfNum)", unsafe.Offsetof(streamparm{}.TpfNum), 12},
		{"offsetof(streamparm.TpfDen)", unsafe.Offsetof(streamparm{}.TpfDen), 16},
		{"offsetof(capability.DeviceCaps)", unsafe.Offsetof(capability{}.DeviceCaps), 88},
	}
	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, tc.got, tc.want)
		}
	}
}

func TestIoctlNumbers(t *testing.T) {
	tests := []struct {
		name string
		got  uint32
		want uint32
	}{
		{"vidiocQueryCap", vidiocQueryCap, 0x80685600},
		{"vidiocGFmt", vidiocGFmt, 0xC0D05604},
		{"vidiocSFmt", vidiocSFmt, 0xC0D05605},
		{"vidiocSParm", vidiocSParm, 0xC0CC5616},
		{"bufTypeVideoOutput", bufTypeVideoOutput, 2},
		{"fieldNone", fieldNone, 1},
		{"colorspaceRec709", colorspaceRec709, 3},
		{"pixFmtYUV420", pixFmtYUV420, 0x32315559},
	}
	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s = %#x, want %#x", tc.name, tc.got, tc.want)
		}
	}
	if got := fourCC(pixFmtYUV420); got != "YU12" {
		t.Fatalf("pixFmtYUV420 = %q, want YU12", got)
	}
}

func TestFormatNegotiation(t *testing.T) {
	var f format
	f.Type = bufTypeVideoOutput
	f.Pix.Width = 640
	f.Pix.Height = 480
	f.Pix.PixelFormat = 0x34363248 // H264, whatever G_FMT returned
	f.Pix.YcbcrEnc = 1
	f.Pix.Priv = 7

	fillFormat(&f, 1920, 1080)

	if f.Type != bufTypeVideoOutput {
		t.Errorf("Type = %d, want %d", f.Type, bufTypeVideoOutput)
	}
	want := pixFormat{
		Width:        1920,
		Height:       1080,
		PixelFormat:  pixFmtYUV420,
		Field:        fieldNone,
		BytesPerLine: 1920,
		SizeImage:    1920 * 1080 * 3 / 2,
		Colorspace:   colorspaceRec709,
		YcbcrEnc:     1, // untouched from G_FMT
	}
	if f.Pix != want {
		t.Errorf("Pix = %+v, want %+v", f.Pix, want)
	}
	if err := checkFormat(&f, 1920, 1080); err != nil {
		t.Fatalf("checkFormat rejected what fillFormat built: %v", err)
	}

	bad := f
	bad.Pix.Height = 720
	if err := checkFormat(&bad, 1920, 1080); err == nil || !strings.Contains(err.Error(), "1920x720") {
		t.Errorf("size mismatch not reported: %v", err)
	}
	bad = f
	bad.Pix.PixelFormat = 0x34363248
	if err := checkFormat(&bad, 1920, 1080); err == nil || !strings.Contains(err.Error(), "H264") {
		t.Errorf("pixel format mismatch not reported: %v", err)
	}
	bad = f
	bad.Pix.SizeImage = 100
	if err := checkFormat(&bad, 1920, 1080); err == nil || !strings.Contains(err.Error(), "sizeimage 100") {
		t.Errorf("short sizeimage not reported: %v", err)
	}
}

func writeSysfsNode(t *testing.T, root, name, label string) {
	t.Helper()
	dir := filepath.Join(root, "devices", "virtual", "video4linux", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "name"), []byte(label+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindAt(t *testing.T) {
	t.Run("label match wins, lowest number breaks ties", func(t *testing.T) {
		root := t.TempDir()
		writeSysfsNode(t, root, "video10", "kaxcam")
		writeSysfsNode(t, root, "video11", "kaxcam")
		writeSysfsNode(t, root, "video2", "Virtual Camera")

		got, err := FindAt(root, "kaxcam")
		if err != nil {
			t.Fatalf("FindAt: %v", err)
		}
		if got != "/dev/video10" {
			t.Fatalf("FindAt = %q, want /dev/video10", got)
		}
	})

	t.Run("unknown label falls back to first virtual by number", func(t *testing.T) {
		root := t.TempDir()
		writeSysfsNode(t, root, "video10", "kaxcam")
		writeSysfsNode(t, root, "video2", "Virtual Camera")
		writeSysfsNode(t, root, "video7", "Other")

		got, err := FindAt(root, "nope")
		if err != nil {
			t.Fatalf("FindAt: %v", err)
		}
		if got != "/dev/video2" {
			t.Fatalf("FindAt = %q, want /dev/video2 (numeric, not lexicographic, order)", got)
		}
	})

	t.Run("non-video and nameless entries are skipped", func(t *testing.T) {
		root := t.TempDir()
		writeSysfsNode(t, root, "video3", "kaxcam")
		base := filepath.Join(root, "devices", "virtual", "video4linux")
		if err := os.WriteFile(filepath.Join(base, "bogus"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(base, "video9"), 0o755); err != nil {
			t.Fatal(err)
		}

		got, err := FindAt(root, "kaxcam")
		if err != nil || got != "/dev/video3" {
			t.Fatalf("FindAt = %q, %v; want /dev/video3", got, err)
		}
	})

	t.Run("empty and missing sysfs ask for setup", func(t *testing.T) {
		if _, err := FindAt(t.TempDir(), "kaxcam"); !errors.Is(err, ErrNoDevice) {
			t.Fatalf("missing sysfs: err = %v, want ErrNoDevice", err)
		}
		if _, err := FindAt(filepath.Join(t.TempDir(), "empty"), "kaxcam"); !errors.Is(err, ErrNoDevice) {
			t.Fatalf("empty sysfs: err = %v, want ErrNoDevice", err)
		}
		if !strings.Contains(ErrNoDevice.Error(), "rode scripts/setup.sh") {
			t.Fatalf("ErrNoDevice must mention the setup script: %v", ErrNoDevice)
		}
	})
}

func TestFileSinkWritesWholeFrames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.yuv")
	const w, h = 4, 2
	size := FrameBytes(w, h)

	s, err := OpenFileSink(path, w, h, 30)
	if err != nil {
		t.Fatalf("OpenFileSink: %v", err)
	}
	defer s.Close()

	frames := make([][]byte, 5)
	for i := range frames {
		frames[i] = bytes.Repeat([]byte{byte(i + 1)}, size)
		if err := s.WriteFrame(frames[i]); err != nil {
			t.Fatalf("WriteFrame %d: %v", i, err)
		}
	}
	if err := s.WriteFrame(make([]byte, size-1)); err == nil {
		t.Fatal("short frame accepted")
	}
	if err := s.WriteFrame(make([]byte, size+1)); err == nil {
		t.Fatal("long frame accepted")
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != len(frames)*size {
		t.Fatalf("file has %d bytes, want %d", len(raw), len(frames)*size)
	}
	for i, fr := range frames {
		if !bytes.Equal(raw[i*size:(i+1)*size], fr) {
			t.Fatalf("frame %d corrupted on disk", i)
		}
	}

	// Reconfigure only changes the accepted frame size; the file keeps growing.
	s2, err := OpenFileSink(path, w, h, 30)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if err := s2.Reconfigure(6, 4, 60); err != nil {
		t.Fatalf("Reconfigure: %v", err)
	}
	if err := s2.WriteFrame(make([]byte, FrameBytes(6, 4))); err != nil {
		t.Fatalf("WriteFrame after reconfigure: %v", err)
	}
	if err := s2.WriteFrame(make([]byte, size)); err == nil {
		t.Fatal("old frame size still accepted after reconfigure")
	}
	_ = s2.Close()
	if st, err := os.Stat(path); err != nil || st.Size() != int64(len(frames)*size+FrameBytes(6, 4)) {
		t.Fatalf("file size = %v, %v; want %d", st, err, len(frames)*size+FrameBytes(6, 4))
	}
}

func TestNullSink(t *testing.T) {
	var s Sink = NullSink{}
	if err := s.WriteFrame(nil); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.(Reconfigurer).Reconfigure(1280, 720, 60); err != nil {
		t.Fatalf("Reconfigure: %v", err)
	}
	if err := s.(Reconfigurer).Reconfigure(0, 720, 60); err == nil {
		t.Fatal("invalid reconfigure accepted")
	}
}

func TestOpenSinkSpecs(t *testing.T) {
	none, info, err := OpenSink("none", 1920, 1080, 30, DefaultLabel)
	if err != nil || info.Device != "none" {
		t.Fatalf("none: %v, %+v", err, info)
	}
	if _, ok := none.(NullSink); !ok {
		t.Fatalf("none spec produced %T", none)
	}

	path := filepath.Join(t.TempDir(), "out.yuv")
	fs, info, err := OpenSink("file:"+path, 1280, 720, 30, DefaultLabel)
	if err != nil {
		t.Fatalf("file spec: %v", err)
	}
	if info.Device != "file:"+path {
		t.Fatalf("file spec info = %+v", info)
	}
	if _, ok := fs.(*FileSink); !ok {
		t.Fatalf("file spec produced %T", fs)
	}
	_ = fs.Close()

	if _, _, err := OpenSink(filepath.Join(t.TempDir(), "missing"), 1280, 720, 30, DefaultLabel); err == nil {
		t.Fatal("open of a non-existent device path must fail")
	}
	if _, _, err := OpenSink("file:"+filepath.Join(t.TempDir(), "no", "dir", "out.yuv"), 1280, 720, 30, DefaultLabel); err == nil {
		t.Fatal("file spec with missing directory must fail")
	}
}

// Open on a regular file exercises the real ioctl path without any /dev/videoN:
// QUERYCAP must fail with ENOTTY and nothing else must be touched.
func TestOpenRejectsNonVideoFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-device")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Open(path, 1920, 1080, 30)
	if err == nil {
		_ = d.Close()
		t.Fatal("Open succeeded on a regular file")
	}
	if !errors.Is(err, syscall.ENOTTY) || !strings.Contains(err.Error(), "VIDIOC_QUERYCAP") {
		t.Fatalf("err = %v, want ENOTTY from VIDIOC_QUERYCAP", err)
	}

	if _, err := Open(path, 0, 1080, 30); err == nil {
		t.Fatal("zero width accepted")
	}
	if _, err := Open(path, 1921, 1080, 30); err == nil {
		t.Fatal("odd width accepted")
	}
	if _, err := Open(path, 1920, 1080, 0); err == nil {
		t.Fatal("zero fps accepted")
	}
}

func TestWriteOnce(t *testing.T) {
	t.Run("whole frame reaches the reader", func(t *testing.T) {
		var p [2]int
		if err := syscall.Pipe(p[:]); err != nil {
			t.Fatal(err)
		}
		r, w := p[0], p[1]
		defer syscall.Close(r)
		defer syscall.Close(w)

		frame := []byte{1, 2, 3, 4, 5, 6}
		d := &Device{path: "pipe", fd: w, frameBytes: len(frame)}
		if err := d.WriteFrame(frame); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
		if err := d.WriteFrame(frame[:2]); err == nil {
			t.Fatal("short frame accepted")
		}
		got := make([]byte, len(frame))
		if _, err := syscall.Read(r, got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, frame) {
			t.Fatalf("read %v, want %v", got, frame)
		}
	})

	t.Run("blocked device surfaces the errno", func(t *testing.T) {
		var p [2]int
		if err := syscall.Pipe(p[:]); err != nil {
			t.Fatal(err)
		}
		r, w := p[0], p[1]
		defer syscall.Close(r)
		defer syscall.Close(w)
		if err := syscall.SetNonblock(w, true); err != nil {
			t.Fatal(err)
		}

		chunk := make([]byte, 4096)
		for {
			if _, err := syscall.Write(w, chunk); errors.Is(err, syscall.EAGAIN) {
				break
			} else if err != nil {
				t.Fatal(err)
			}
		}
		if err := writeOnce(w, "pipe", []byte{1}); !errors.Is(err, syscall.EAGAIN) {
			t.Fatalf("err = %v, want EAGAIN", err)
		}
	})
}
