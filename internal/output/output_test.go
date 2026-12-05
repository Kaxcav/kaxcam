package output

import (
	"bytes"
	"errors"
	"image/jpeg"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kaxcav/kaxcam/internal/v4l2"
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	ft := &fakeTimer{
		clock:    c,
		ch:       make(chan time.Time, 1),
		deadline: c.now.Add(d),
		active:   true,
	}
	c.timers = append(c.timers, ft)
	return ft
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var ready []*fakeTimer
	for _, ft := range c.timers {
		if ft.active && !now.Before(ft.deadline) {
			ft.active = false
			ready = append(ready, ft)
		}
	}
	c.mu.Unlock()

	for _, ft := range ready {
		select {
		case ft.ch <- now:
		default:
		}
	}
}

func (c *fakeClock) WaitForTimer(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		n := len(c.timers)
		c.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timer was not registered")
}

type fakeTimer struct {
	clock    *fakeClock
	ch       chan time.Time
	deadline time.Time
	active   bool
}

func (t *fakeTimer) C() <-chan time.Time { return t.ch }

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	wasActive := t.active
	t.deadline = t.clock.now.Add(d)
	t.active = true
	select {
	case <-t.ch:
	default:
	}
	return wasActive
}

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	wasActive := t.active
	t.active = false
	return wasActive
}

type fakeSink struct {
	mu       sync.Mutex
	inFlight atomic.Int32
	maxConc  atomic.Int32
	writes   [][]byte
	closed   bool
	reconfFn func(w, h, fps int) error
	writeCh  chan struct{}
}

func newFakeSink() *fakeSink {
	return &fakeSink{writeCh: make(chan struct{}, 64)}
}

func (s *fakeSink) WriteFrame(b []byte) error {
	cur := s.inFlight.Add(1)
	for {
		prev := s.maxConc.Load()
		if cur <= prev || s.maxConc.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer s.inFlight.Add(-1)

	cp := append([]byte(nil), b...)
	s.mu.Lock()
	s.writes = append(s.writes, cp)
	s.mu.Unlock()
	select {
	case s.writeCh <- struct{}{}:
	default:
	}
	return nil
}

func (s *fakeSink) Reconfigure(w, h, fps int) error {
	if s.reconfFn != nil {
		return s.reconfFn(w, h, fps)
	}
	return nil
}

func (s *fakeSink) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *fakeSink) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.writes)
}

func (s *fakeSink) Last() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.writes) == 0 {
		return nil
	}
	return s.writes[len(s.writes)-1]
}

func (s *fakeSink) WaitWrites(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s.Count() >= want {
			return
		}
		select {
		case <-s.writeCh:
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Fatalf("writes = %d, want >= %d", s.Count(), want)
}

func TestOutputImmediateRepeatStandbyAndShutdown(t *testing.T) {
	const w, h, fps = 32, 16, 10
	frameBytes := w * h * 3 / 2

	clk := newFakeClock(time.Unix(1700000000, 0))
	sink := newFakeSink()

	out := New(Options{
		Device: "/dev/video10",
		Label:  "kaxcam",
		W:      w,
		H:      h,
		FPS:    fps,
		Sink:   sink,
		Clock:  clk,
	})
	clk.WaitForTimer(t)

	if got := out.Status().State; got != "standby" {
		t.Fatalf("initial state = %q, want standby", got)
	}

	live := bytes.Repeat([]byte{123}, frameBytes)
	out.Push(live)
	sink.WaitWrites(t, 1)

	if !bytes.Equal(sink.Last(), live) {
		t.Fatal("first write was not the pushed live frame")
	}
	if got := out.Status().State; got != "live" {
		t.Fatalf("state after push = %q, want live", got)
	}

	// Repeat cadence at 1/fps (100ms): after 200ms we are in hold and have repeated frames.
	clk.Advance(100 * time.Millisecond)
	sink.WaitWrites(t, 2)
	clk.Advance(100 * time.Millisecond)
	sink.WaitWrites(t, 3)

	if got := out.Status().State; got != "hold" {
		t.Fatalf("state after 200ms = %q, want hold", got)
	}
	if !bytes.Equal(sink.Last(), live) {
		t.Fatal("hold tick did not repeat last live frame")
	}

	// After 1.5s total without a new frame, standby must be written.
	clk.Advance(1300 * time.Millisecond)
	sink.WaitWrites(t, 4)

	if got := out.Status().State; got != "standby" {
		t.Fatalf("state after 1.5s = %q, want standby", got)
	}
	wantStandby := GenerateStandby(w, h)
	if !bytes.Equal(sink.Last(), wantStandby) {
		t.Fatal("after 1.5s sink did not receive standby frame")
	}

	if err := out.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Shutdown writes standby once more and closes the sink.
	sink.mu.Lock()
	closed := sink.closed
	writes := sink.writes
	sink.mu.Unlock()
	if !closed {
		t.Fatal("sink was not closed on shutdown")
	}
	if !bytes.Equal(writes[len(writes)-1], wantStandby) {
		t.Fatal("shutdown did not write final standby frame")
	}
	if got := sink.maxConc.Load(); got != 1 {
		t.Fatalf("max concurrent WriteFrame = %d, want 1", got)
	}
	for i, wr := range writes {
		if len(wr) != frameBytes {
			t.Fatalf("write %d len = %d, want %d", i, len(wr), frameBytes)
		}
	}
}

func TestOutputReconfigureSuccessAndError(t *testing.T) {
	clk := newFakeClock(time.Unix(1700000000, 0))
	sink := newFakeSink()
	var failReconf atomic.Bool
	sink.reconfFn = func(w, h, fps int) error {
		if failReconf.Load() {
			return errors.New("device busy")
		}
		return nil
	}

	out := New(Options{
		Device: "/dev/video10",
		Label:  "kaxcam",
		W:      1920,
		H:      1080,
		FPS:    30,
		Sink:   sink,
		Clock:  clk,
	})
	defer out.Close()
	clk.WaitForTimer(t)

	if err := out.Reconfigure(1280, 720, 60); err != nil {
		t.Fatalf("Reconfigure(1280x720@60): %v", err)
	}
	st := out.Status()
	if st.W != 1280 || st.H != 720 || st.FPS != 60 || st.Error != "" {
		t.Fatalf("status after reconfigure = %+v", st)
	}

	failReconf.Store(true)
	if err := out.Reconfigure(1920, 1080, 30); err == nil {
		t.Fatal("expected Reconfigure error")
	}
	st = out.Status()
	if st.W != 1280 || st.H != 720 || st.FPS != 60 || st.Error == "" {
		t.Fatalf("error status did not preserve previous format: %+v", st)
	}
}

func TestOutputPreviewJPEGAndCache(t *testing.T) {
	const w, h = 1920, 1080
	out := New(Options{
		Device: "none",
		W:      w,
		H:      h,
		FPS:    30,
		Sink:   v4l2.NullSink{},
	})
	defer out.Close()

	if got := out.Status().State; got != "none" {
		t.Fatalf("NullSink state = %q, want none", got)
	}

	// Standby JPEG decodes to 960x540.
	standbyJPEG, seq0 := out.JPEG()
	if seq0 == 0 || len(standbyJPEG) == 0 {
		t.Fatalf("unexpected standby JPEG seq=%d len=%d", seq0, len(standbyJPEG))
	}
	img0, err := jpeg.Decode(bytes.NewReader(standbyJPEG))
	if err != nil {
		t.Fatalf("jpeg.Decode(standby): %v", err)
	}
	if img0.Bounds().Dx() != 960 || img0.Bounds().Dy() != 540 {
		t.Fatalf("standby JPEG bounds = %v, want 960x540", img0.Bounds())
	}

	// Build 1920x1080 color-bars YUV420p frame.
	yuv := make([]byte, w*h*3/2)
	barY := [4]byte{235, 180, 90, 16}
	barU := [4]byte{128, 40, 210, 128}
	barV := [4]byte{128, 210, 40, 128}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			bar := (x * 4) / w
			yuv[y*w+x] = barY[bar]
		}
	}
	uOff := w * h
	uvW := w / 2
	uvH := h / 2
	vOff := uOff + uvW*uvH
	for y := 0; y < uvH; y++ {
		for x := 0; x < uvW; x++ {
			bar := (x * 4) / uvW
			yuv[uOff+y*uvW+x] = barU[bar]
			yuv[vOff+y*uvW+x] = barV[bar]
		}
	}

	out.Push(yuv)

	// Wait until activeSeq advances past seq0.
	deadline := time.Now().Add(time.Second)
	var liveJPEG []byte
	var seq1 uint64
	for time.Now().Before(deadline) {
		liveJPEG, seq1 = out.JPEG()
		if seq1 > seq0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if seq1 <= seq0 {
		t.Fatalf("activeSeq did not advance: %d <= %d", seq1, seq0)
	}

	img1, err := jpeg.Decode(bytes.NewReader(liveJPEG))
	if err != nil {
		t.Fatalf("jpeg.Decode(live): %v", err)
	}
	if img1.Bounds().Dx() != 960 || img1.Bounds().Dy() != 540 {
		t.Fatalf("live JPEG bounds = %v, want 960x540", img1.Bounds())
	}

	// Verify cache returns the exact same slice header when no new frame arrived.
	liveJPEG2, seq2 := out.JPEG()
	if seq2 != seq1 {
		t.Fatalf("seq2 = %d, want %d", seq2, seq1)
	}
	if len(liveJPEG2) == 0 || &liveJPEG2[0] != &liveJPEG[0] {
		t.Fatal("JPEG() re-encoded instead of returning cached bytes")
	}
}
