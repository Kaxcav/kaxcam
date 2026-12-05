package pipeline

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kaxcav/kaxcam/internal/h264"
	"github.com/Kaxcav/kaxcam/internal/ivf"
)

const (
	decoderQueueCap = 16
	staleEntryAge   = 3 * time.Second
	closeKillDelay  = 500 * time.Millisecond
)

type decInput struct {
	data      []byte
	captureMs float64
}

type tsEntry struct {
	sentAt    time.Time
	captureMs float64
}

// Decoder wraps a single ffmpeg child process decoding one stream into raw yuv420p frames.
type Decoder struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	stream     StreamCfg
	canvas     Canvas
	frameBytes int
	onFrame    func([]byte) []byte
	onMetrics  func(decodeMs, captureMs float64, hasEntry bool)
	logger     *slog.Logger

	inCh   chan decInput
	ptsSeq atomic.Uint64

	tsMu   sync.Mutex
	tsFIFO []tsEntry

	done           chan struct{}
	writerDone     chan struct{}
	exited         chan struct{}
	closeOnce      sync.Once
	closeStdinOnce sync.Once
	closed         atomic.Bool
	dead           atomic.Bool
}

// StartDecoder spawns an ffmpeg decoder process for the given stream, transform, and canvas.
func StartDecoder(
	ffmpegPath string,
	hwaccel string,
	s StreamCfg,
	t Transform,
	c Canvas,
	onFrame func([]byte) []byte,
	logger *slog.Logger,
) (*Decoder, error) {
	return startDecoderWithMetrics(ffmpegPath, hwaccel, s, t, c, onFrame, nil, logger)
}

func startDecoderWithMetrics(
	ffmpegPath string,
	hwaccel string,
	s StreamCfg,
	t Transform,
	c Canvas,
	onFrame func([]byte) []byte,
	onMetrics func(decodeMs, captureMs float64, hasEntry bool),
	logger *slog.Logger,
) (*Decoder, error) {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if logger == nil {
		logger = slog.Default()
	}
	frameBytes := c.W * c.H * 3 / 2
	if frameBytes <= 0 {
		return nil, fmt.Errorf("pipeline: invalid canvas %dx%d", c.W, c.H)
	}

	args := BuildArgs(s, t, c, hwaccel)
	cmd := exec.Command(ffmpegPath, args...)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("pipeline: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("pipeline: stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("pipeline: stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("pipeline: start ffmpeg: %w", err)
	}

	d := &Decoder{
		cmd:        cmd,
		stdin:      stdin,
		stdout:     stdout,
		stderr:     stderr,
		stream:     s,
		canvas:     c,
		frameBytes: frameBytes,
		onFrame:    onFrame,
		onMetrics:  onMetrics,
		logger:     logger,
		inCh:       make(chan decInput, decoderQueueCap),
		done:       make(chan struct{}),
		writerDone: make(chan struct{}),
		exited:     make(chan struct{}),
	}

	go d.writeLoop()

	var ioWG sync.WaitGroup
	ioWG.Add(2)
	go func() {
		defer ioWG.Done()
		d.readStdout()
	}()
	go func() {
		defer ioWG.Done()
		d.readStderr()
	}()

	go func() {
		ioWG.Wait()
		_ = d.cmd.Wait()
		d.dead.Store(true)
		d.signalDone()
		close(d.exited)
	}()

	return d, nil
}

// Feed copies payload into the decoder queue without blocking.
// Returns false if the queue is full or the decoder is closed/dead.
func (d *Decoder) Feed(key bool, payload []byte) bool {
	return d.feed(key, 0, payload)
}

func (d *Decoder) feed(_ bool, captureMs float64, payload []byte) bool {
	if d.closed.Load() || d.dead.Load() {
		return false
	}
	sentAt := time.Now()

	var buf []byte
	if d.stream.Codec == "h264" {
		stripped := h264.StripLeadingAUD(payload)
		if len(stripped) == 0 {
			return true
		}
		buf = make([]byte, len(stripped)+len(h264.AUD))
		copy(buf, stripped)
		copy(buf[len(stripped):], h264.AUD)
	} else {
		fps := d.stream.FPS
		if fps <= 0 {
			fps = 30
		}
		seq := d.ptsSeq.Add(1) - 1
		ptsMs := seq * 1000 / uint64(fps)
		fh := ivf.FrameHeader(uint32(len(payload)), ptsMs)
		buf = make([]byte, len(fh)+len(payload))
		copy(buf, fh[:])
		copy(buf[len(fh):], payload)
	}

	item := decInput{data: buf, captureMs: captureMs}
	select {
	case <-d.done:
		return false
	case d.inCh <- item:
		// Stamp on arrival, not on write: decodeMs and Backlog must include queueing,
		// which is precisely the delay that appears when the decoder falls behind.
		d.pushTS(tsEntry{sentAt: sentAt, captureMs: captureMs})
		return true
	default:
		return false
	}
}

// Backlog returns the number of input frames currently awaiting output from ffmpeg,
// pruning entries older than 3 seconds.
func (d *Decoder) Backlog() int {
	now := time.Now()
	d.tsMu.Lock()
	defer d.tsMu.Unlock()
	d.pruneTSLocked(now)
	return len(d.tsFIFO)
}

// Dead reports whether the child process has exited.
func (d *Decoder) Dead() bool {
	return d.dead.Load()
}

// Close stops the decoder by closing stdin and killing the process if it does not exit within 500 ms.
func (d *Decoder) Close() error {
	d.closed.Store(true)
	d.signalDone()

	select {
	case <-d.writerDone:
	case <-time.After(100 * time.Millisecond):
		d.closeStdin()
	}

	select {
	case <-d.exited:
		return nil
	case <-time.After(closeKillDelay):
	}

	if d.cmd.Process != nil {
		_ = d.cmd.Process.Kill()
	}
	<-d.exited
	return nil
}

func (d *Decoder) signalDone() {
	d.closeOnce.Do(func() {
		close(d.done)
	})
}

func (d *Decoder) closeStdin() {
	d.closeStdinOnce.Do(func() {
		_ = d.stdin.Close()
	})
}

func (d *Decoder) writeLoop() {
	defer close(d.writerDone)
	defer d.closeStdin()

	if d.stream.Codec == "vp8" || d.stream.Codec == "vp9" {
		fourcc := ivf.FourCCVP8
		if d.stream.Codec == "vp9" {
			fourcc = ivf.FourCCVP9
		}
		hdr := ivf.Header(fourcc, d.stream.W, d.stream.H)
		if _, err := d.stdin.Write(hdr[:]); err != nil {
			return
		}
	}

	for {
		select {
		case <-d.done:
			return
		case item := <-d.inCh:
			if _, err := d.stdin.Write(item.data); err != nil {
				return
			}
		}
	}
}

func (d *Decoder) readStdout() {
	buf := make([]byte, d.frameBytes)
	for {
		if _, err := io.ReadFull(d.stdout, buf); err != nil {
			return
		}
		now := time.Now()
		entry, ok := d.popTS(now)
		var decodeMs float64
		if ok {
			decodeMs = now.Sub(entry.sentAt).Seconds() * 1000
		}
		if d.onMetrics != nil {
			d.onMetrics(decodeMs, entry.captureMs, ok)
		}
		if d.onFrame != nil {
			recycled := d.onFrame(buf)
			if len(recycled) >= d.frameBytes {
				buf = recycled[:d.frameBytes]
			} else {
				buf = make([]byte, d.frameBytes)
			}
		}
	}
}

func (d *Decoder) readStderr() {
	sc := bufio.NewScanner(d.stderr)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || expectedFFmpegNoise(line):
		case d.closing():
			// Once stdin closes, the final AUD becomes an empty access unit and ffmpeg
			// complains about it in words that change between versions: expected, not an error.
			d.logger.Debug("ffmpeg: " + line)
		default:
			d.logger.Warn("ffmpeg: " + line)
		}
	}
}

// closing reports whether Close was called on this decoder.
func (d *Decoder) closing() bool {
	select {
	case <-d.done:
		return true
	default:
		return false
	}
}

// expectedFFmpegNoise matches the warnings that the frozen argv produces by design:
// probesize 32 leaves no frames to estimate the rate, and an access unit may carry no picture.
func expectedFFmpegNoise(line string) bool {
	return strings.Contains(line, "no frame!") ||
		strings.Contains(line, "not enough frames to estimate rate")
}

func (d *Decoder) pushTS(e tsEntry) {
	d.tsMu.Lock()
	d.pruneTSLocked(e.sentAt)
	d.tsFIFO = append(d.tsFIFO, e)
	d.tsMu.Unlock()
}

func (d *Decoder) popTS(now time.Time) (tsEntry, bool) {
	d.tsMu.Lock()
	defer d.tsMu.Unlock()
	d.pruneTSLocked(now)
	if len(d.tsFIFO) == 0 {
		return tsEntry{}, false
	}
	e := d.tsFIFO[0]
	copy(d.tsFIFO, d.tsFIFO[1:])
	d.tsFIFO = d.tsFIFO[:len(d.tsFIFO)-1]
	return e, true
}

func (d *Decoder) pruneTSLocked(now time.Time) {
	cut := 0
	for cut < len(d.tsFIFO) && now.Sub(d.tsFIFO[cut].sentAt) > staleEntryAge {
		cut++
	}
	if cut > 0 {
		copy(d.tsFIFO, d.tsFIFO[cut:])
		d.tsFIFO = d.tsFIFO[:len(d.tsFIFO)-cut]
	}
}
