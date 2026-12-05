//go:build linux

// Package v4l2 drives a v4l2loopback OUTPUT device: it negotiates the fixed
// YU12 canvas with the driver and writes exactly one frame per write(2).
//
// The ioctls and struct layouts were checked against linux/videodev2.h on
// x86_64 (identical on arm64).
package v4l2

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// DefaultLabel is the card_label scripts/setup.sh gives the loopback device.
const DefaultLabel = "kaxcam"

const (
	vidiocQueryCap     = 0x80685600
	vidiocGFmt         = 0xC0D05604
	vidiocSFmt         = 0xC0D05605
	vidiocSParm        = 0xC0CC5616
	bufTypeVideoOutput = 2
	fieldNone          = 1
	colorspaceRec709   = 3
	pixFmtYUV420       = 0x32315559 // 'YU12'

	capVideoOutput = 0x00000002 // V4L2_CAP_VIDEO_OUTPUT
)

type capability struct { // 104 bytes
	Driver                            [16]byte
	Card                              [32]byte
	BusInfo                           [32]byte
	Version, Capabilities, DeviceCaps uint32
	_                                 [3]uint32
}

type pixFormat struct { // 48 bytes
	Width, Height, PixelFormat, Field, BytesPerLine, SizeImage,
	Colorspace, Priv, Flags, YcbcrEnc, Quantization, XferFunc uint32
}

type format struct { // 208 bytes; a union começa no offset 8
	Type uint32
	_    uint32
	Pix  pixFormat
	_    [152]byte
}

type streamparm struct { // 204 bytes; a union começa no offset 4
	Type, Capability, OutputMode, TpfNum, TpfDen, ExtendedMode, WriteBuffers uint32
	_                                                                        [176]byte
}

// ErrNoDevice is returned when no virtual video device exists yet.
var ErrNoDevice = errors.New("v4l2: no virtual video device (v4l2loopback); rode scripts/setup.sh")

// Sink accepts raw YUV420 frames of one fixed size.
type Sink interface {
	WriteFrame([]byte) error
	Close() error
}

// Reconfigurer is implemented by sinks that change format without being reopened.
type Reconfigurer interface {
	Reconfigure(w, h, fps int) error
}

// Info identifies an open sink.
type Info struct {
	Device string // resolved spec: /dev/videoN, file:PATH or none
	Label  string // card label reported by the driver ("" when n/a)
}

func ioctl(fd int, req uint32, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(req), uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

// Find locates the loopback output device, preferring the one whose sysfs name
// equals label and falling back to the lowest-numbered virtual device.
func Find(label string) (string, error) {
	return FindAt("/sys", label)
}

// FindAt is Find with an injectable sysfs root.
func FindAt(sysRoot, label string) (string, error) {
	dir := filepath.Join(sysRoot, "devices", "virtual", "video4linux")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNoDevice
		}
		return "", fmt.Errorf("v4l2: list %s: %w", dir, err)
	}

	type node struct {
		num  int
		path string
		name string
	}
	var nodes []node
	for _, e := range entries {
		num, ok := videoNumber(e.Name())
		if !ok {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name(), "name"))
		if err != nil {
			continue
		}
		nodes = append(nodes, node{num: num, path: "/dev/" + e.Name(), name: strings.TrimSpace(string(raw))})
	}
	if len(nodes) == 0 {
		return "", ErrNoDevice
	}

	sort.Slice(nodes, func(i, j int) bool { return nodes[i].num < nodes[j].num })
	for _, n := range nodes {
		if n.name == label {
			return n.path, nil
		}
	}
	return nodes[0].path, nil
}

func videoNumber(name string) (int, bool) {
	if !strings.HasPrefix(name, "video") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(name, "video"))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// Device is an open v4l2 OUTPUT device. Frames must be exactly W*H*3/2 bytes.
type Device struct {
	path       string
	f          *os.File
	fd         int
	driver     string
	card       string
	w, h, fps  int
	frameBytes int
}

// FrameBytes is the size of one YUV420 frame of w×h.
func FrameBytes(w, h int) int {
	return w * h * 3 / 2
}

// Open opens path as a v4l2 OUTPUT device and negotiates YU12 w×h at fps.
func Open(path string, w, h, fps int) (*Device, error) {
	if err := validateFormat(w, h, fps); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("v4l2: open %s: %w%s", path, err, hint(err))
	}
	d := &Device{
		path:       path,
		f:          f,
		fd:         int(f.Fd()),
		w:          w,
		h:          h,
		fps:        fps,
		frameBytes: FrameBytes(w, h),
	}
	if err := d.probe(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := d.setFormat(w, h); err != nil {
		_ = f.Close()
		return nil, err
	}
	d.setFps(fps)

	slog.Default().Info("v4l2: device open",
		"path", path, "driver", d.driver, "card", d.card, "size", fmt.Sprintf("%dx%d", w, h), "fps", fps)
	return d, nil
}

func validateFormat(w, h, fps int) error {
	if w <= 0 || h <= 0 || w%2 != 0 || h%2 != 0 {
		return fmt.Errorf("v4l2: invalid size %dx%d", w, h)
	}
	if fps <= 0 {
		return fmt.Errorf("v4l2: invalid fps %d", fps)
	}
	return nil
}

func (d *Device) probe() error {
	var cap capability
	if err := ioctl(d.fd, vidiocQueryCap, unsafe.Pointer(&cap)); err != nil {
		return fmt.Errorf("v4l2: %s: VIDIOC_QUERYCAP: %w%s", d.path, err, hint(err))
	}
	caps := cap.DeviceCaps
	if caps == 0 {
		caps = cap.Capabilities
	}
	if caps&capVideoOutput == 0 {
		return fmt.Errorf("v4l2: %s is not a video output device", d.path)
	}
	d.driver = cString(cap.Driver[:])
	d.card = cString(cap.Card[:])
	return nil
}

// setFormat negotiates w×h. d.w/d.h/d.frameBytes only move once the driver
// has confirmed the exact format, so a failed call leaves them untouched.
func (d *Device) setFormat(w, h int) error {
	var f format
	f.Type = bufTypeVideoOutput
	if err := ioctl(d.fd, vidiocGFmt, unsafe.Pointer(&f)); err != nil {
		return fmt.Errorf("v4l2: %s: VIDIOC_G_FMT: %w%s", d.path, err, hint(err))
	}
	fillFormat(&f, w, h)
	if err := ioctl(d.fd, vidiocSFmt, unsafe.Pointer(&f)); err != nil {
		return fmt.Errorf("v4l2: %s: VIDIOC_S_FMT %dx%d: %w%s", d.path, w, h, err, hint(err))
	}
	if err := checkFormat(&f, w, h); err != nil {
		return fmt.Errorf("v4l2: %s: VIDIOC_S_FMT: %w", d.path, err)
	}
	d.w, d.h = w, h
	d.frameBytes = FrameBytes(w, h)
	return nil
}

// setFps only hints the driver; a refusal is not fatal.
func (d *Device) setFps(fps int) {
	var sp streamparm
	sp.Type = bufTypeVideoOutput
	sp.TpfNum = 1
	sp.TpfDen = uint32(fps)
	if err := ioctl(d.fd, vidiocSParm, unsafe.Pointer(&sp)); err != nil {
		slog.Default().Warn("v4l2: VIDIOC_S_PARM refused; frame rate hint not applied",
			"path", d.path, "fps", fps, "err", err.Error())
	}
	d.fps = fps
}

func fillFormat(f *format, w, h int) {
	f.Pix.Width = uint32(w)
	f.Pix.Height = uint32(h)
	f.Pix.PixelFormat = pixFmtYUV420
	f.Pix.Field = fieldNone
	f.Pix.BytesPerLine = uint32(w)
	f.Pix.SizeImage = uint32(FrameBytes(w, h))
	f.Pix.Colorspace = colorspaceRec709
	f.Pix.Priv = 0
}

func checkFormat(f *format, w, h int) error {
	want := uint32(FrameBytes(w, h))
	switch {
	case f.Pix.Width != uint32(w) || f.Pix.Height != uint32(h):
		return fmt.Errorf("driver kept %dx%d, want %dx%d", f.Pix.Width, f.Pix.Height, w, h)
	case f.Pix.PixelFormat != pixFmtYUV420:
		return fmt.Errorf("driver kept pixel format %s, want YU12", fourCC(f.Pix.PixelFormat))
	case f.Pix.SizeImage < want:
		return fmt.Errorf("driver kept sizeimage %d, want >= %d", f.Pix.SizeImage, want)
	}
	return nil
}

// Path returns the device node path.
func (d *Device) Path() string { return d.path }

// Driver returns the kernel driver name reported by QUERYCAP.
func (d *Device) Driver() string { return d.driver }

// Card returns the card label reported by QUERYCAP.
func (d *Device) Card() string { return d.card }

// Reconfigure negotiates a new canvas on the open device without closing it.
// On failure the previous format stays in effect.
func (d *Device) Reconfigure(w, h, fps int) error {
	if err := validateFormat(w, h, fps); err != nil {
		return err
	}
	if err := d.setFormat(w, h); err != nil {
		if restore := d.setFormat(d.w, d.h); restore != nil {
			slog.Default().Warn("v4l2: could not restore the previous format", "path", d.path, "err", restore.Error())
		}
		return err
	}
	d.setFps(fps)
	return nil
}

// WriteFrame writes one whole frame with a single write(2).
func (d *Device) WriteFrame(b []byte) error {
	if len(b) != d.frameBytes {
		return fmt.Errorf("v4l2: %s: frame is %d bytes, want %d", d.path, len(b), d.frameBytes)
	}
	return writeOnce(d.fd, d.path, b)
}

// Close releases the device. In normal operation only internal/output does
// this, at shutdown.
func (d *Device) Close() error {
	if d.fd < 0 {
		return nil
	}
	err := d.f.Close()
	d.fd = -1
	return err
}

func writeOnce(fd int, path string, b []byte) error {
	for {
		n, err := syscall.Write(fd, b)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("v4l2: %s: write: %w%s", path, err, hint(err))
		}
		if n != len(b) {
			return fmt.Errorf("v4l2: %s: short write: %d of %d bytes", path, n, len(b))
		}
		return nil
	}
}

func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return string(b[:i])
	}
	return string(b)
}

func fourCC(v uint32) string {
	return string([]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)})
}

func hint(err error) string {
	switch {
	case errors.Is(err, syscall.EBUSY):
		return " (device busy: an application is reading the camera; close it and retry)"
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return " (permission denied: add your user to the video group and log in again)"
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ENODEV):
		return " (rode scripts/setup.sh para criar o dispositivo)"
	}
	return ""
}

// FileSink appends raw YUV420 frames to a file. It backs --device file:PATH.
type FileSink struct {
	f          *os.File
	path       string
	frameBytes int
}

// OpenFileSink opens path for appending w×h frames.
func OpenFileSink(path string, w, h, fps int) (*FileSink, error) {
	if err := validateFormat(w, h, fps); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("v4l2: open %s: %w", path, err)
	}
	return &FileSink{f: f, path: path, frameBytes: FrameBytes(w, h)}, nil
}

func (s *FileSink) WriteFrame(b []byte) error {
	if len(b) != s.frameBytes {
		return fmt.Errorf("v4l2: %s: frame is %d bytes, want %d", s.path, len(b), s.frameBytes)
	}
	if _, err := s.f.Write(b); err != nil {
		return fmt.Errorf("v4l2: %s: write: %w", s.path, err)
	}
	return nil
}

func (s *FileSink) Reconfigure(w, h, fps int) error {
	if err := validateFormat(w, h, fps); err != nil {
		return err
	}
	s.frameBytes = FrameBytes(w, h)
	return nil
}

func (s *FileSink) Close() error {
	return s.f.Close()
}

// NullSink discards every frame. It keeps the pipeline running when there is
// no output device.
type NullSink struct{}

func (NullSink) WriteFrame([]byte) error         { return nil }
func (NullSink) Reconfigure(w, h, fps int) error { return validateFormat(w, h, fps) }
func (NullSink) Close() error                    { return nil }

// OpenSink resolves a --device spec into a Sink:
//
//	none          NullSink
//	file:PATH     FileSink appending raw frames
//	auto          Find(label) then Open
//	anything else Open(spec) as a v4l2 device
func OpenSink(spec string, w, h, fps int, label string) (Sink, Info, error) {
	switch {
	case spec == "" || spec == "none":
		return NullSink{}, Info{Device: "none"}, nil
	case strings.HasPrefix(spec, "file:"):
		s, err := OpenFileSink(strings.TrimPrefix(spec, "file:"), w, h, fps)
		if err != nil {
			return nil, Info{}, err
		}
		return s, Info{Device: spec}, nil
	case spec == "auto":
		path, err := Find(label)
		if err != nil {
			return nil, Info{}, err
		}
		return openDevice(path, w, h, fps)
	default:
		return openDevice(spec, w, h, fps)
	}
}

func openDevice(path string, w, h, fps int) (Sink, Info, error) {
	d, err := Open(path, w, h, fps)
	if err != nil {
		return nil, Info{}, err
	}
	return d, Info{Device: path, Label: d.card}, nil
}
