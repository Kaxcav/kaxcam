//go:build windows

package v4l2

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// ShmSink writes raw I420 frames into a Win32 Named Shared Memory mapping (`Local\KaxcamSharedFrame`)
// consumed by `kaxcam-vcam.dll` (DirectShow virtual webcam).
type ShmSink struct {
	mu     sync.Mutex
	name   string
	handle syscall.Handle
	addr   uintptr
	region []byte
	seq    uint64
	w, h   int
	fps    int
	closed bool
}

func sliceFromMappedAddr(addr uintptr, length int) []byte {
	ptr := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
	return unsafe.Slice((*byte)(ptr), length)
}

// OpenShmSink creates or opens the named shared memory region and configures w×h@fps.
func OpenShmSink(mappingName string, w, h, fps int) (*ShmSink, error) {
	if err := validateFormat(w, h, fps); err != nil {
		return nil, err
	}
	if w > ShmMaxW || h > ShmMaxH {
		return nil, fmt.Errorf("v4l2: size %dx%d exceeds shared memory ceiling %dx%d", w, h, ShmMaxW, ShmMaxH)
	}
	namePtr, err := syscall.UTF16PtrFromString(mappingName)
	if err != nil {
		return nil, fmt.Errorf("v4l2: invalid mapping name %q: %w", mappingName, err)
	}

	hMap, err := syscall.CreateFileMapping(
		syscall.InvalidHandle,
		nil,
		syscall.PAGE_READWRITE,
		0,
		uint32(ShmTotalBytes),
		namePtr,
	)
	if err != nil {
		return nil, fmt.Errorf("v4l2: CreateFileMapping(%s): %w", mappingName, err)
	}

	addr, err := syscall.MapViewOfFile(
		hMap,
		syscall.FILE_MAP_WRITE,
		0,
		0,
		uintptr(ShmTotalBytes),
	)
	if err != nil {
		_ = syscall.CloseHandle(hMap)
		return nil, fmt.Errorf("v4l2: MapViewOfFile(%s): %w", mappingName, err)
	}

	region := sliceFromMappedAddr(addr, ShmTotalBytes)
	slog.Default().Info("v4l2: windows shared memory sink open",
		"mapping", mappingName, "size", fmt.Sprintf("%dx%d", w, h), "fps", fps)

	return &ShmSink{
		name:   mappingName,
		handle: hMap,
		addr:   addr,
		region: region,
		w:      w,
		h:      h,
		fps:    fps,
	}, nil
}

// WriteFrame publishes one I420 frame into shared memory via lock-free seqlock.
func (s *ShmSink) WriteFrame(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("v4l2: sink closed")
	}
	return WriteShmFrame(s.region, &s.seq, s.w, s.h, s.fps, time.Now().UnixMilli(), b)
}

// Reconfigure updates the active frame geometry without unmapping shared memory.
func (s *ShmSink) Reconfigure(w, h, fps int) error {
	if err := validateFormat(w, h, fps); err != nil {
		return err
	}
	if w > ShmMaxW || h > ShmMaxH {
		return fmt.Errorf("v4l2: size %dx%d exceeds shared memory ceiling %dx%d", w, h, ShmMaxW, ShmMaxH)
	}
	s.mu.Lock()
	s.w = w
	s.h = h
	s.fps = fps
	s.mu.Unlock()
	return nil
}

// Close clears the writer heartbeat and unmaps the shared memory view.
func (s *ShmSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	ClearShmHeartbeat(s.region)
	if s.addr != 0 {
		_ = syscall.UnmapViewOfFile(s.addr)
		s.addr = 0
	}
	s.region = nil
	if s.handle != 0 && s.handle != syscall.InvalidHandle {
		err := syscall.CloseHandle(s.handle)
		s.handle = syscall.InvalidHandle
		return err
	}
	return nil
}

// OpenSink resolves a --device spec on Windows:
//
//	none             NullSink
//	file:PATH        FileSink appending raw frames
//	auto | vcam      ShmSink (`Local\KaxcamSharedFrame` -> DirectShow `kaxcam`)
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
	case spec == "auto" || spec == "vcam" || spec == "shm":
		s, err := OpenShmSink(ShmMappingName, w, h, fps)
		if err != nil {
			return nil, Info{}, err
		}
		if label == "" {
			label = DefaultLabel
		}
		return s, Info{Device: "DirectShow:" + label, Label: label}, nil
	default:
		return nil, Info{}, fmt.Errorf("v4l2: unknown windows device spec %q (use auto, file:PATH or none)", spec)
	}
}
