package v4l2

import (
	"errors"
	"fmt"
	"os"
)

// DefaultLabel is the card/device label given to the virtual webcam.
const DefaultLabel = "kaxcam"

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
	Device string // resolved spec: /dev/videoN, DirectShow:kaxcam, file:PATH or none
	Label  string // card label reported by the driver ("" when n/a)
}

// FrameBytes is the size of one YUV420 frame of w×h.
func FrameBytes(w, h int) int {
	return w * h * 3 / 2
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
