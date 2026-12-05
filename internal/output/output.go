package output

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Kaxcav/kaxcam/internal/v4l2"
)

const (
	standbyDelay = 1500 * time.Millisecond
	maxFreePool  = 4
)

// Timer abstracts time.Timer so tests can drive output timing deterministically.
type Timer interface {
	C() <-chan time.Time
	Reset(d time.Duration) bool
	Stop() bool
}

// Clock abstracts wall time and timer creation.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) NewTimer(d time.Duration) Timer {
	return &realTimer{t: time.NewTimer(d)}
}

type realTimer struct{ t *time.Timer }

func (r *realTimer) C() <-chan time.Time        { return r.t.C }
func (r *realTimer) Reset(d time.Duration) bool { return r.t.Reset(d) }
func (r *realTimer) Stop() bool                 { return r.t.Stop() }

// Status describes the current output device and state for /ws/ctl and /healthz.
type Status struct {
	Device string `json:"device"`
	Label  string `json:"label"`
	W      int    `json:"w"`
	H      int    `json:"h"`
	FPS    int    `json:"fps"`
	State  string `json:"state"` // "none" | "live" | "hold" | "standby"
	Error  string `json:"error"`
}

// Options configures an Output writer.
type Options struct {
	Device        string
	Label         string
	W, H, FPS     int
	Sink          v4l2.Sink
	OpenSink      func(w, h, fps int) (v4l2.Sink, error)
	InitialError  string
	Clock         Clock
	OnStateChange func()
	Logger        *slog.Logger
}

type reconfigReq struct {
	w, h, fps int
	reply     chan error
}

// Output owns the video sink and is the only component that writes to it.
type Output struct {
	clock         Clock
	logger        *slog.Logger
	onStateChange func()
	openSink      func(w, h, fps int) (v4l2.Sink, error)

	// sink is touched exclusively by writerLoop.
	sink v4l2.Sink

	mu          sync.Mutex
	device      string
	label       string
	w, h, fps   int
	frameBytes  int
	noDevice    bool
	errMsg      string
	closed      bool
	hasLive     bool
	onStandby   bool
	lastFrameAt time.Time
	lastState   string

	standby    []byte
	lastLive   []byte
	pending    []byte
	activeBuf  []byte
	activeSeq  uint64
	freePool   [][]byte
	pins       map[*byte]int
	retired    map[*byte][]byte
	cachedSeq  uint64
	cachedJPEG []byte

	wakeCh     chan struct{}
	reconfigCh chan reconfigReq
	stopCh     chan struct{}
	writerDone chan struct{}
	closeOnce  sync.Once
}

// New creates and starts an Output writer.
func New(opts Options) *Output {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.W <= 0 {
		opts.W = 1920
	}
	if opts.H <= 0 {
		opts.H = 1080
	}
	if opts.FPS <= 0 {
		opts.FPS = 30
	}
	noDevice := opts.Sink == nil
	if !noDevice {
		if _, isNull := opts.Sink.(v4l2.NullSink); isNull {
			noDevice = true
		} else if _, isNullPtr := opts.Sink.(*v4l2.NullSink); isNullPtr {
			noDevice = true
		}
	}
	sink := opts.Sink
	if sink == nil {
		sink = v4l2.NullSink{}
	}
	standby := GenerateStandby(opts.W, opts.H)

	o := &Output{
		clock:         opts.Clock,
		logger:        opts.Logger,
		onStateChange: opts.OnStateChange,
		openSink:      opts.OpenSink,
		sink:          sink,
		device:        opts.Device,
		label:         opts.Label,
		w:             opts.W,
		h:             opts.H,
		fps:           opts.FPS,
		frameBytes:    opts.W * opts.H * 3 / 2,
		noDevice:      noDevice,
		errMsg:        opts.InitialError,
		onStandby:     true,
		standby:       standby,
		activeBuf:     standby,
		activeSeq:     1,
		pins:          make(map[*byte]int),
		retired:       make(map[*byte][]byte),
		wakeCh:        make(chan struct{}, 1),
		reconfigCh:    make(chan reconfigReq),
		stopCh:        make(chan struct{}),
		writerDone:    make(chan struct{}),
	}
	o.lastState = o.computeStateLocked(o.clock.Now())

	go o.writerLoop()
	return o
}

// Push submits a decoded YUV420p frame for immediate output and returns a recycled buffer if available.
// It never blocks.
func (o *Output) Push(frame []byte) []byte {
	o.mu.Lock()
	if o.closed || len(frame) != o.frameBytes {
		o.mu.Unlock()
		return frame
	}

	if o.pending != nil {
		if len(o.freePool) < maxFreePool && cap(o.pending) >= o.frameBytes {
			o.freePool = append(o.freePool, o.pending[:o.frameBytes])
		}
	}
	o.pending = frame
	o.lastFrameAt = o.clock.Now()
	o.hasLive = true

	var recycle []byte
	if n := len(o.freePool); n > 0 {
		recycle = o.freePool[n-1]
		o.freePool = o.freePool[:n-1]
	}
	o.mu.Unlock()

	select {
	case o.wakeCh <- struct{}{}:
	default:
	}
	return recycle
}

// Reconfigure changes the output canvas/fps and updates the underlying sink.
func (o *Output) Reconfigure(w, h, fps int) error {
	if w <= 0 || h <= 0 || w%2 != 0 || h%2 != 0 || fps <= 0 {
		return fmt.Errorf("output: invalid format %dx%d@%d", w, h, fps)
	}
	reply := make(chan error, 1)
	req := reconfigReq{w: w, h: h, fps: fps, reply: reply}
	select {
	case o.reconfigCh <- req:
	case <-o.writerDone:
		return errors.New("output: closed")
	}
	select {
	case err := <-reply:
		return err
	case <-o.writerDone:
		return errors.New("output: closed")
	}
}

// Status returns a snapshot of the output status.
func (o *Output) Status() Status {
	now := o.clock.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	return Status{
		Device: o.device,
		Label:  o.label,
		W:      o.w,
		H:      o.h,
		FPS:    o.fps,
		State:  o.computeStateLocked(now),
		Error:  o.errMsg,
	}
}

// JPEG returns the current preview JPEG bytes (subsampled by 2, limited->full range, quality 70)
// and the frame sequence number. Repeated calls with no new frame return the cached bytes.
func (o *Output) JPEG() ([]byte, uint64) {
	o.mu.Lock()
	if o.cachedSeq == o.activeSeq && len(o.cachedJPEG) > 0 {
		data := o.cachedJPEG
		seq := o.cachedSeq
		o.mu.Unlock()
		return data, seq
	}
	buf := o.activeBuf
	seq := o.activeSeq
	w, h := o.w, o.h
	o.pinLocked(buf)
	o.mu.Unlock()

	encoded, err := encodePreviewJPEG(buf, w, h)

	o.mu.Lock()
	o.unpinLocked(buf)
	if err != nil {
		data := o.cachedJPEG
		cseq := o.cachedSeq
		o.mu.Unlock()
		return data, cseq
	}
	if o.activeSeq == seq {
		o.cachedJPEG = encoded
		o.cachedSeq = seq
	}
	o.mu.Unlock()
	return encoded, seq
}

// Close writes a final standby frame, closes the sink, and stops the writer goroutine.
func (o *Output) Close() error {
	o.closeOnce.Do(func() {
		o.mu.Lock()
		o.closed = true
		o.mu.Unlock()
		close(o.stopCh)
	})
	<-o.writerDone
	return nil
}

func (o *Output) writerLoop() {
	defer close(o.writerDone)

	interval := o.frameInterval()
	timer := o.clock.NewTimer(interval)
	defer timer.Stop()

	for {
		select {
		case <-o.stopCh:
			o.mu.Lock()
			standby := o.standby
			o.mu.Unlock()
			if len(standby) > 0 {
				if err := o.sink.WriteFrame(standby); err != nil {
					o.logger.Warn("output: shutdown standby write failed", "err", err)
				}
			}
			if err := o.sink.Close(); err != nil {
				o.logger.Warn("output: sink close failed", "err", err)
			}
			return

		case req := <-o.reconfigCh:
			err := o.handleReconfigure(req.w, req.h, req.fps)
			interval = o.frameInterval()
			timer.Reset(interval)
			req.reply <- err
			o.notifyIfChanged(o.clock.Now())

		case <-o.wakeCh:
			o.writePending()
			timer.Reset(interval)
			o.notifyIfChanged(o.clock.Now())

		case <-timer.C():
			o.writeTick()
			timer.Reset(interval)
			o.notifyIfChanged(o.clock.Now())
		}
	}
}

func (o *Output) writePending() {
	o.mu.Lock()
	buf := o.pending
	o.pending = nil
	if buf == nil {
		o.mu.Unlock()
		return
	}
	oldLive := o.lastLive
	o.lastLive = buf
	o.activeBuf = buf
	o.activeSeq++
	o.onStandby = false
	o.pinLocked(buf)
	if oldLive != nil {
		o.recycleOrRetireLocked(oldLive)
	}
	o.mu.Unlock()

	o.writeToSink(buf)

	o.mu.Lock()
	o.unpinLocked(buf)
	o.mu.Unlock()
}

func (o *Output) writeTick() {
	now := o.clock.Now()
	o.mu.Lock()
	var frame []byte
	var pinned bool
	if !o.hasLive || now.Sub(o.lastFrameAt) >= standbyDelay {
		if !o.onStandby {
			o.onStandby = true
			o.activeBuf = o.standby
			o.activeSeq++
		}
		frame = o.standby
	} else {
		frame = o.lastLive
		if frame != nil {
			o.pinLocked(frame)
			pinned = true
		}
	}
	o.mu.Unlock()

	if len(frame) > 0 {
		o.writeToSink(frame)
	}
	if pinned {
		o.mu.Lock()
		o.unpinLocked(frame)
		o.mu.Unlock()
	}
}

func (o *Output) writeToSink(frame []byte) {
	err := o.sink.WriteFrame(frame)
	o.mu.Lock()
	if err != nil {
		if o.errMsg != err.Error() {
			o.errMsg = err.Error()
			o.logger.Warn("output: write frame failed", "err", err)
		}
	} else if o.errMsg != "" && !o.noDevice {
		o.errMsg = ""
	}
	o.mu.Unlock()
}

func (o *Output) handleReconfigure(w, h, fps int) error {
	o.mu.Lock()
	oldW, oldH, oldFPS := o.w, o.h, o.fps
	o.mu.Unlock()

	var err error
	if reconf, ok := o.sink.(v4l2.Reconfigurer); ok {
		err = reconf.Reconfigure(w, h, fps)
	} else if o.openSink != nil {
		_ = o.sink.Close()
		var next v4l2.Sink
		next, err = o.openSink(w, h, fps)
		if err == nil && next != nil {
			o.sink = next
		} else if err != nil {
			if prev, rerr := o.openSink(oldW, oldH, oldFPS); rerr == nil && prev != nil {
				o.sink = prev
			}
		}
	} else {
		err = errors.New("output: sink does not support reconfigure")
	}

	if err != nil {
		o.mu.Lock()
		o.errMsg = err.Error()
		o.mu.Unlock()
		return err
	}

	newStandby := GenerateStandby(w, h)
	newBytes := w * h * 3 / 2

	o.mu.Lock()
	o.w = w
	o.h = h
	o.fps = fps
	o.frameBytes = newBytes
	o.standby = newStandby
	o.hasLive = false
	o.onStandby = true
	if o.lastLive != nil {
		o.recycleOrRetireLocked(o.lastLive)
		o.lastLive = nil
	}
	o.pending = nil
	o.freePool = nil
	o.activeBuf = newStandby
	o.activeSeq++
	o.cachedJPEG = nil
	o.cachedSeq = 0
	if !o.noDevice {
		o.errMsg = ""
	}
	o.mu.Unlock()

	return nil
}

func (o *Output) frameInterval() time.Duration {
	o.mu.Lock()
	fps := o.fps
	o.mu.Unlock()
	if fps <= 0 {
		fps = 30
	}
	return time.Second / time.Duration(fps)
}

func (o *Output) computeStateLocked(now time.Time) string {
	if o.noDevice {
		return "none"
	}
	if !o.hasLive || now.Sub(o.lastFrameAt) >= standbyDelay {
		return "standby"
	}
	fps := o.fps
	if fps <= 0 {
		fps = 30
	}
	liveWindow := 2 * (time.Second / time.Duration(fps))
	if now.Sub(o.lastFrameAt) < liveWindow {
		return "live"
	}
	return "hold"
}

func (o *Output) notifyIfChanged(now time.Time) {
	o.mu.Lock()
	st := o.computeStateLocked(now)
	changed := st != o.lastState
	if changed {
		o.lastState = st
	}
	fn := o.onStateChange
	o.mu.Unlock()
	if changed && fn != nil {
		fn()
	}
}

func (o *Output) pinLocked(buf []byte) {
	if len(buf) == 0 {
		return
	}
	o.pins[&buf[0]]++
}

func (o *Output) unpinLocked(buf []byte) {
	if len(buf) == 0 {
		return
	}
	key := &buf[0]
	n := o.pins[key]
	if n <= 1 {
		delete(o.pins, key)
		if ret, ok := o.retired[key]; ok {
			delete(o.retired, key)
			if len(ret) == o.frameBytes && len(o.freePool) < maxFreePool {
				o.freePool = append(o.freePool, ret)
			}
		}
		return
	}
	o.pins[key] = n - 1
}

func (o *Output) recycleOrRetireLocked(buf []byte) {
	if len(buf) == 0 {
		return
	}
	key := &buf[0]
	if o.pins[key] > 0 {
		o.retired[key] = buf
		return
	}
	if len(buf) == o.frameBytes && len(o.freePool) < maxFreePool {
		o.freePool = append(o.freePool, buf)
	}
}
