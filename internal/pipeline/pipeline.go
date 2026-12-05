package pipeline

import (
	"log/slog"
	"sync"
	"time"
)

const (
	metricsWindowSamples = 120
	requestKeyThrottle   = 500 * time.Millisecond
	restartThrottle      = 300 * time.Millisecond
)

// Options configures a Pipeline instance.
type Options struct {
	FFmpegPath  string
	HWAccel     string
	Canvas      Canvas
	Transform   Transform
	OnFrame     func([]byte) []byte
	RequestKey  func()
	ClockOffset func() (float64, bool)
	Logger      *slog.Logger
}

// Stats snapshots the current pipeline state and performance metrics.
type Stats struct {
	Codec    string  `json:"codec"`
	InW      int     `json:"inW"`
	InH      int     `json:"inH"`
	FPSIn    float64 `json:"fpsIn"`
	FPSOut   float64 `json:"fpsOut"`
	DecodeMs float64 `json:"decodeMs"`
	E2EMs    float64 `json:"e2eMs"`
	Backlog  int     `json:"backlog"`
	Resyncs  uint64  `json:"resyncs"`
	Restarts uint64  `json:"restarts"`
}

// Pipeline owns the active ffmpeg Decoder, handles resyncs and restarts, and aggregates stats.
type Pipeline struct {
	opts   Options
	lifeMu sync.Mutex

	mu                 sync.Mutex
	configured         bool
	closed             bool
	stream             StreamCfg
	transform          Transform
	canvas             Canvas
	dec                *Decoder
	needKey            bool
	lastKeyReq         time.Time
	lastRestartAttempt time.Time
	resyncs            uint64
	restarts           uint64

	fpsIn     fpsWindow
	fpsOut    fpsWindow
	decodeAvg ringAvg
	e2eAvg    ringAvg
}

// New creates a Pipeline ready to be configured.
func New(opts Options) *Pipeline {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Canvas.W <= 0 || opts.Canvas.H <= 0 {
		opts.Canvas = Canvas{W: 1920, H: 1080}
	}
	if opts.Transform.Fit == "" {
		opts.Transform.Fit = "cover"
	}
	if opts.Transform.Range == "" {
		opts.Transform.Range = "auto"
	}
	return &Pipeline{
		opts:      opts,
		transform: opts.Transform,
		canvas:    opts.Canvas,
	}
}

// Configure sets the incoming stream format and (re)starts the decoder requiring a keyframe.
func (p *Pipeline) Configure(s StreamCfg) error {
	p.lifeMu.Lock()
	defer p.lifeMu.Unlock()

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.stream = s
	p.configured = true
	p.needKey = true
	p.lastRestartAttempt = time.Time{}
	t := p.transform
	c := p.canvas
	old := p.dec
	p.dec = nil
	p.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}

	dec, err := p.startDecoder(s, t, c)
	if err != nil {
		return err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = dec.Close()
		return nil
	}
	p.dec = dec
	p.mu.Unlock()
	return nil
}

// SetTransform updates the video filter transform and restarts the decoder if active.
func (p *Pipeline) SetTransform(t Transform) error {
	p.lifeMu.Lock()
	defer p.lifeMu.Unlock()

	p.mu.Lock()
	p.transform = t
	if !p.configured || p.closed {
		p.mu.Unlock()
		return nil
	}
	s := p.stream
	c := p.canvas
	old := p.dec
	p.dec = nil
	p.needKey = true
	p.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}

	dec, err := p.startDecoder(s, t, c)
	if err != nil {
		return err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = dec.Close()
		return nil
	}
	p.dec = dec
	p.mu.Unlock()

	p.maybeRequestKey(time.Now())
	return nil
}

// SetCanvas updates the output canvas dimensions and restarts the decoder if active.
func (p *Pipeline) SetCanvas(c Canvas) error {
	p.lifeMu.Lock()
	defer p.lifeMu.Unlock()

	p.mu.Lock()
	p.canvas = c
	if !p.configured || p.closed {
		p.mu.Unlock()
		return nil
	}
	s := p.stream
	t := p.transform
	old := p.dec
	p.dec = nil
	p.needKey = true
	p.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}

	dec, err := p.startDecoder(s, t, c)
	if err != nil {
		return err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = dec.Close()
		return nil
	}
	p.dec = dec
	p.mu.Unlock()

	p.maybeRequestKey(time.Now())
	return nil
}

// Feed submits an encoded access unit / frame to the decoder. It never blocks.
func (p *Pipeline) Feed(key bool, captureMs float64, payload []byte) bool {
	now := time.Now()

	p.mu.Lock()
	if !p.configured || p.closed {
		p.mu.Unlock()
		return false
	}
	p.fpsIn.Add(now)
	dec := p.dec
	needRestart := dec == nil || dec.Dead()
	lastAttempt := p.lastRestartAttempt
	p.mu.Unlock()

	if needRestart {
		if now.Sub(lastAttempt) < restartThrottle {
			return false
		}
		if !p.tryRestart(now) {
			return false
		}
		p.maybeRequestKey(now)
	}

	p.mu.Lock()
	if p.closed || p.dec == nil {
		p.mu.Unlock()
		return false
	}
	if p.needKey {
		if !key {
			p.mu.Unlock()
			p.maybeRequestKey(now)
			return false
		}
		p.needKey = false
	}
	dec = p.dec
	p.mu.Unlock()

	if !dec.feed(key, captureMs, payload) {
		p.mu.Lock()
		p.needKey = true
		p.resyncs++
		p.mu.Unlock()
		p.maybeRequestKey(now)
		return false
	}
	return true
}

// Stats returns a snapshot of the pipeline metrics.
func (p *Pipeline) Stats() Stats {
	now := time.Now()
	p.mu.Lock()
	dec := p.dec
	st := Stats{
		Codec:    p.stream.Codec,
		InW:      p.stream.W,
		InH:      p.stream.H,
		FPSIn:    p.fpsIn.Rate(now),
		FPSOut:   p.fpsOut.Rate(now),
		DecodeMs: p.decodeAvg.Avg(),
		E2EMs:    p.e2eAvg.Avg(),
		Resyncs:  p.resyncs,
		Restarts: p.restarts,
	}
	p.mu.Unlock()

	if dec != nil {
		st.Backlog = dec.Backlog()
	}
	return st
}

// Close shuts down the pipeline and any active decoder process.
func (p *Pipeline) Close() error {
	p.lifeMu.Lock()
	defer p.lifeMu.Unlock()

	p.mu.Lock()
	p.closed = true
	dec := p.dec
	p.dec = nil
	p.mu.Unlock()

	if dec != nil {
		return dec.Close()
	}
	return nil
}

func (p *Pipeline) tryRestart(now time.Time) bool {
	p.lifeMu.Lock()
	defer p.lifeMu.Unlock()

	p.mu.Lock()
	if !p.configured || p.closed {
		p.mu.Unlock()
		return false
	}
	if p.dec != nil && !p.dec.Dead() {
		p.mu.Unlock()
		return true
	}
	if now.Sub(p.lastRestartAttempt) < restartThrottle {
		p.mu.Unlock()
		return false
	}
	p.lastRestartAttempt = now
	s := p.stream
	t := p.transform
	c := p.canvas
	old := p.dec
	p.dec = nil
	p.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}

	dec, err := p.startDecoder(s, t, c)
	if err != nil {
		p.opts.Logger.Error("pipeline: restart decoder failed", "err", err)
		return false
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = dec.Close()
		return false
	}
	p.dec = dec
	p.restarts++
	p.needKey = true
	p.mu.Unlock()
	return true
}

func (p *Pipeline) startDecoder(s StreamCfg, t Transform, c Canvas) (*Decoder, error) {
	return startDecoderWithMetrics(
		p.opts.FFmpegPath,
		p.opts.HWAccel,
		s, t, c,
		p.opts.OnFrame,
		p.onDecoderMetrics,
		p.opts.Logger,
	)
}

func (p *Pipeline) onDecoderMetrics(decodeMs, captureMs float64, hasEntry bool) {
	now := time.Now()
	p.mu.Lock()
	p.fpsOut.Add(now)
	if hasEntry {
		p.decodeAvg.Add(decodeMs)
	}
	offsetFn := p.opts.ClockOffset
	p.mu.Unlock()

	if captureMs > 0 && offsetFn != nil {
		if offset, ok := offsetFn(); ok {
			serverNowMs := float64(now.UnixNano()) / 1e6
			e2e := serverNowMs - (captureMs - offset)
			if e2e >= 0 && e2e < 10_000 {
				p.mu.Lock()
				p.e2eAvg.Add(e2e)
				p.mu.Unlock()
			}
		}
	}
}

func (p *Pipeline) maybeRequestKey(now time.Time) {
	p.mu.Lock()
	fn := p.opts.RequestKey
	if fn == nil || now.Sub(p.lastKeyReq) < requestKeyThrottle {
		p.mu.Unlock()
		return
	}
	p.lastKeyReq = now
	p.mu.Unlock()
	fn()
}

type ringAvg struct {
	vals  [metricsWindowSamples]float64
	idx   int
	count int
	sum   float64
}

func (r *ringAvg) Add(v float64) {
	if r.count == metricsWindowSamples {
		r.sum -= r.vals[r.idx]
	} else {
		r.count++
	}
	r.vals[r.idx] = v
	r.sum += v
	r.idx = (r.idx + 1) % metricsWindowSamples
}

func (r *ringAvg) Avg() float64 {
	if r.count == 0 {
		return 0
	}
	return r.sum / float64(r.count)
}

type fpsWindow struct {
	times []time.Time
}

func (w *fpsWindow) Add(now time.Time) {
	w.prune(now)
	w.times = append(w.times, now)
}

func (w *fpsWindow) Rate(now time.Time) float64 {
	w.prune(now)
	return float64(len(w.times))
}

func (w *fpsWindow) prune(now time.Time) {
	cutoff := now.Add(-time.Second)
	cut := 0
	for cut < len(w.times) && w.times[cut].Before(cutoff) {
		cut++
	}
	if cut > 0 {
		copy(w.times, w.times[cut:])
		w.times = w.times[:len(w.times)-cut]
	}
}
