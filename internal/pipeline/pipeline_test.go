package pipeline

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildArgs(t *testing.T) {
	rots := []struct {
		rot  int
		want string
	}{
		{0, ""},
		{90, "transpose=1,"},
		{180, "hflip,vflip,"},
		{270, "transpose=2,"},
	}
	mirs := []struct {
		mir  bool
		want string
	}{
		{false, ""},
		{true, "hflip,"},
	}
	fits := []struct {
		fit    string
		aspect string
		post   string
	}{
		{"cover", "increase", "crop=1920:1080"},
		{"contain", "decrease", "pad=1920:1080:(ow-iw)/2:(oh-ih)/2:black"},
	}
	rngs := []struct {
		rng  string
		want string
	}{
		{"auto", ""},
		{"full", ":in_range=pc"},
		{"limited", ":in_range=tv"},
	}

	canvas := Canvas{W: 1920, H: 1080}
	count := 0
	for _, r := range rots {
		for _, m := range mirs {
			for _, f := range fits {
				for _, g := range rngs {
					count++
					tr := Transform{Fit: f.fit, Rotate: r.rot, Mirror: m.mir, Range: g.rng}
					args := BuildArgs(StreamCfg{Codec: "h264", W: 1920, H: 1080, FPS: 30}, tr, canvas, "none")

					if slices.Contains(args, "-fflags") || slices.Contains(args, "nobuffer") {
						t.Fatalf("forbidden nobuffer in args: %v", args)
					}

					iIdx := slices.Index(args, "-i")
					if iIdx < 0 {
						t.Fatalf("missing -i in %v", args)
					}
					thIdx := slices.Index(args, "-threads")
					if thIdx <= iIdx || thIdx+1 >= len(args) || args[thIdx+1] != "1" {
						t.Fatalf("-threads 1 must appear after -i: %v", args)
					}

					vfIdx := slices.Index(args, "-vf")
					if vfIdx < 0 || vfIdx+1 >= len(args) {
						t.Fatalf("missing -vf in %v", args)
					}
					var wantVF string
					if f.fit == "contain" {
						wantVF = fmt.Sprintf(
							"%s%sscale=1920:1080:force_original_aspect_ratio=decrease:flags=lanczos%s:out_range=tv:out_color_matrix=bt709,pad=1920:1080:(ow-iw)/2:(oh-ih)/2:black,format=yuv420p",
							r.want, m.want, g.want,
						)
					} else {
						wantVF = fmt.Sprintf(
							"%s%scrop='trunc(min(iw,ih*1920/1080)/2)*2':'trunc(min(ih,iw*1080/1920)/2)*2',scale=1920:1080:flags=lanczos%s:out_range=tv:out_color_matrix=bt709,format=yuv420p",
							r.want, m.want, g.want,
						)
					}
					if args[vfIdx+1] != wantVF {
						t.Fatalf("vf = %q, want %q", args[vfIdx+1], wantVF)
					}
				}
			}
		}
	}
	if count != 48 {
		t.Fatalf("tested %d combinations, want 48", count)
	}

	// Codec input format and hwaccel placement
	vpArgs := BuildArgs(StreamCfg{Codec: "vp8", W: 1280, H: 720, FPS: 30}, Transform{Fit: "cover", Range: "auto"}, Canvas{W: 1280, H: 720}, "vaapi")
	if !slices.Contains(vpArgs, "-hwaccel") || !slices.Contains(vpArgs, "vaapi") {
		t.Fatalf("expected -hwaccel vaapi in %v", vpArgs)
	}
	fIdx := slices.Index(vpArgs, "-f")
	if fIdx < 0 || vpArgs[fIdx+1] != "ivf" {
		t.Fatalf("expected -f ivf in %v", vpArgs)
	}
}

func requireFFmpegEncoder(t *testing.T, encoder string) string {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skipf("ffmpeg not installed: %v", err)
	}
	out, err := exec.Command(ffmpeg, "-hide_banner", "-encoders").CombinedOutput()
	if err != nil {
		t.Skipf("ffmpeg -encoders failed: %v", err)
	}
	if !strings.Contains(string(out), encoder) {
		t.Skipf("ffmpeg missing encoder %s", encoder)
	}
	return ffmpeg
}

func latencyBudgetMs(t *testing.T) float64 {
	t.Helper()
	if v := os.Getenv("KAXCAM_LAT_BUDGET_MS"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			t.Fatalf("invalid KAXCAM_LAT_BUDGET_MS %q: %v", v, err)
		}
		return f
	}
	return 16.0
}

func splitAccessUnits(data []byte) [][]byte {
	type start struct {
		begin int
		hdr   int
	}
	var starts []start
	for i := 0; ; {
		j := bytes.Index(data[i:], []byte{0, 0, 1})
		if j < 0 {
			break
		}
		pos := i + j
		begin := pos
		if pos > 0 && data[pos-1] == 0 {
			begin = pos - 1
		}
		starts = append(starts, start{begin: begin, hdr: pos + 3})
		i = pos + 3
	}

	var aus [][]byte
	var cur []byte
	for k, st := range starts {
		end := len(data)
		if k+1 < len(starts) {
			end = starts[k+1].begin
		}
		cur = append(cur, data[st.begin:end]...)
		if st.hdr < len(data) {
			nalType := data[st.hdr] & 0x1F
			if nalType == 1 || nalType == 5 {
				aus = append(aus, cur)
				cur = nil
			}
		}
	}
	return aus
}

func TestDecoderLatencyH264(t *testing.T) {
	ffmpeg := requireFFmpegEncoder(t, "libx264")
	budget := latencyBudgetMs(t)

	const (
		w, h, fps, frames = 1280, 720, 30, 90
	)
	streamPath := filepath.Join(t.TempDir(), "test.h264")
	gen := exec.Command(ffmpeg,
		"-loglevel", "error", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", w, h, fps),
		"-frames:v", strconv.Itoa(frames),
		"-c:v", "libx264", "-preset", "veryfast", "-profile:v", "high",
		"-bf", "0", "-g", strconv.Itoa(fps*2), "-b:v", "4M", "-threads", "1",
		"-x264-params", "aud=0:repeat-headers=1:sliced-threads=0:slices=1",
		"-f", "h264", streamPath,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate h264 test stream: %v (%s)", err, out)
	}
	raw, err := os.ReadFile(streamPath)
	if err != nil {
		t.Fatal(err)
	}
	aus := splitAccessUnits(raw)
	if len(aus) != frames {
		t.Fatalf("splitAccessUnits = %d AUs, want %d", len(aus), frames)
	}

	var (
		mu   sync.Mutex
		outs []time.Time
	)
	dec, err := StartDecoder(
		ffmpeg, "none",
		StreamCfg{Codec: "h264", W: w, H: h, FPS: fps},
		Transform{Fit: "cover", Range: "auto"},
		Canvas{W: w, H: h},
		func(buf []byte) []byte {
			mu.Lock()
			outs = append(outs, time.Now())
			mu.Unlock()
			return buf
		},
		nil,
	)
	if err != nil {
		t.Fatalf("StartDecoder: %v", err)
	}
	defer dec.Close()

	sends := make([]time.Time, 0, frames)
	interval := time.Second / fps
	for _, au := range aus {
		sends = append(sends, time.Now())
		if !dec.Feed(false, au) {
			t.Fatalf("Decoder.Feed returned false unexpectedly")
		}
		time.Sleep(interval)
	}

	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(outs)
		mu.Unlock()
		if n >= frames {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	gotOuts := slices.Clone(outs)
	mu.Unlock()
	if len(gotOuts) != frames {
		t.Fatalf("emitted %d/%d frames within 300ms", len(gotOuts), frames)
	}

	var lats []float64
	for i := 15; i < frames; i++ {
		lats = append(lats, gotOuts[i].Sub(sends[i]).Seconds()*1000)
	}
	sort.Float64s(lats)
	median := lats[len(lats)/2]
	p95 := lats[(len(lats)*95)/100]
	t.Logf("H.264 720p30 decode latency: median=%.2f ms, p95=%.2f ms (budget=%.1f ms)", median, p95, budget)
	if median >= budget {
		t.Fatalf("H.264 median latency %.2f ms >= budget %.1f ms", median, budget)
	}
}

func TestDecoderLatencyVP8(t *testing.T) {
	ffmpeg := requireFFmpegEncoder(t, "libvpx")
	budget := latencyBudgetMs(t)

	const (
		w, h, fps, frames = 1280, 720, 30, 90
	)
	ivfPath := filepath.Join(t.TempDir(), "test.ivf")
	gen := exec.Command(ffmpeg,
		"-loglevel", "error", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", w, h, fps),
		"-frames:v", strconv.Itoa(frames),
		"-c:v", "libvpx", "-deadline", "realtime", "-cpu-used", "8",
		"-lag-in-frames", "0", "-b:v", "2M", "-threads", "1",
		"-f", "ivf", ivfPath,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate vp8 test stream: %v (%s)", err, out)
	}
	raw, err := os.ReadFile(ivfPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 32 || string(raw[:4]) != "DKIF" {
		t.Fatalf("invalid IVF stream header")
	}

	var vp8Frames [][]byte
	for off := 32; off+12 <= len(raw); {
		sz := int(binary.LittleEndian.Uint32(raw[off : off+4]))
		off += 12
		if off+sz > len(raw) {
			t.Fatalf("truncated IVF frame at %d", off)
		}
		vp8Frames = append(vp8Frames, raw[off:off+sz])
		off += sz
	}
	if len(vp8Frames) != frames {
		t.Fatalf("parsed %d VP8 frames, want %d", len(vp8Frames), frames)
	}

	var (
		mu   sync.Mutex
		outs []time.Time
	)
	dec, err := StartDecoder(
		ffmpeg, "none",
		StreamCfg{Codec: "vp8", W: w, H: h, FPS: fps},
		Transform{Fit: "cover", Range: "auto"},
		Canvas{W: w, H: h},
		func(buf []byte) []byte {
			mu.Lock()
			outs = append(outs, time.Now())
			mu.Unlock()
			return buf
		},
		nil,
	)
	if err != nil {
		t.Fatalf("StartDecoder: %v", err)
	}
	defer dec.Close()

	sends := make([]time.Time, 0, frames)
	interval := time.Second / fps
	for _, fr := range vp8Frames {
		sends = append(sends, time.Now())
		if !dec.Feed(false, fr) {
			t.Fatalf("Decoder.Feed(vp8) returned false unexpectedly")
		}
		time.Sleep(interval)
	}

	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(outs)
		mu.Unlock()
		if n >= frames {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	gotOuts := slices.Clone(outs)
	mu.Unlock()
	if len(gotOuts) != frames {
		t.Fatalf("emitted %d/%d VP8 frames within 300ms", len(gotOuts), frames)
	}

	var lats []float64
	for i := 15; i < frames; i++ {
		lats = append(lats, gotOuts[i].Sub(sends[i]).Seconds()*1000)
	}
	sort.Float64s(lats)
	median := lats[len(lats)/2]
	p95 := lats[(len(lats)*95)/100]
	t.Logf("VP8 720p30 decode latency: median=%.2f ms, p95=%.2f ms (budget=%.1f ms)", median, p95, budget)
	if median >= budget {
		t.Fatalf("VP8 median latency %.2f ms >= budget %.1f ms", median, budget)
	}
}

func writeFakeDecoderScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-ffmpeg.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestResyncOnOverflow(t *testing.T) {
	// Script sleeps before draining stdin so pipe + 16-entry queue fill up fast.
	script := writeFakeDecoderScript(t, "sleep 0.25\nexec cat >/dev/null")

	var keyReqs atomic.Int32
	p := New(Options{
		FFmpegPath: script,
		Canvas:     Canvas{W: 320, H: 240},
		RequestKey: func() { keyReqs.Add(1) },
	})
	defer p.Close()

	if err := p.Configure(StreamCfg{Codec: "h264", W: 320, H: 240, FPS: 30}); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	idr := []byte{0, 0, 0, 1, 0x65, 0x88}
	if !p.Feed(true, 1, idr) {
		t.Fatal("initial keyframe rejected")
	}

	// Burst large 64 KiB deltas so the kernel pipe buffer + 16-entry channel overflow without blocking.
	bigDelta := make([]byte, 64*1024)
	copy(bigDelta, []byte{0, 0, 0, 1, 0x41, 0x9A})

	overflowed := false
	start := time.Now()
	for i := 0; i < 128; i++ {
		if !p.Feed(false, float64(i+2), bigDelta) {
			overflowed = true
			break
		}
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("Feed blocked during overflow burst (%v)", time.Since(start))
	}
	if !overflowed {
		t.Fatal("expected Feed to return false on queue overflow")
	}

	st := p.Stats()
	if st.Resyncs < 1 {
		t.Fatalf("resyncs = %d, want >= 1", st.Resyncs)
	}
	if keyReqs.Load() < 1 {
		t.Fatalf("RequestKey calls = %d, want >= 1", keyReqs.Load())
	}

	// Wait for fake script to drain stdin and verify deltas stay dropped until a keyframe arrives.
	time.Sleep(350 * time.Millisecond)
	if p.Feed(false, 200, []byte{0, 0, 0, 1, 0x41, 0x9A}) {
		t.Fatal("delta accepted while in resync state")
	}
	if !p.Feed(true, 201, idr) {
		t.Fatal("keyframe rejected after drain")
	}
}

func TestRestartAfterKill(t *testing.T) {
	script := writeFakeDecoderScript(t, "exec cat >/dev/null")

	var keyReqs atomic.Int32
	p := New(Options{
		FFmpegPath: script,
		Canvas:     Canvas{W: 320, H: 240},
		RequestKey: func() { keyReqs.Add(1) },
	})
	defer p.Close()

	if err := p.Configure(StreamCfg{Codec: "h264", W: 320, H: 240, FPS: 30}); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	p.mu.Lock()
	proc := p.dec.cmd.Process
	dec := p.dec
	p.mu.Unlock()

	if err := proc.Kill(); err != nil {
		t.Fatalf("kill child: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for !dec.Dead() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !dec.Dead() {
		t.Fatal("decoder did not report Dead() after Kill")
	}

	// Next Feed with delta triggers restart, sets needKey, requests keyframe, and drops the delta.
	if p.Feed(false, 10, []byte{0, 0, 0, 1, 0x41, 0x9A}) {
		t.Fatal("delta should be rejected immediately after restart")
	}

	st := p.Stats()
	if st.Restarts != 1 {
		t.Fatalf("restarts = %d, want 1", st.Restarts)
	}
	if keyReqs.Load() < 1 {
		t.Fatalf("RequestKey calls = %d, want >= 1", keyReqs.Load())
	}

	// Subsequent keyframe succeeds on the new decoder process.
	if !p.Feed(true, 11, []byte{0, 0, 0, 1, 0x65, 0x88}) {
		t.Fatal("keyframe rejected after restart")
	}
}

// The FIFO of input instants is stamped on arrival: with a decoder that never
// reads, every accepted frame must count in Backlog, not only the one being written.
func TestBacklogCountsQueuedInputs(t *testing.T) {
	script := writeFakeDecoderScript(t, "exec sleep 30")

	dec, err := StartDecoder(
		script, "none",
		StreamCfg{Codec: "h264", W: 320, H: 240, FPS: 30},
		Transform{Fit: "cover", Range: "auto"},
		Canvas{W: 320, H: 240},
		func(buf []byte) []byte { return buf },
		nil,
	)
	if err != nil {
		t.Fatalf("StartDecoder: %v", err)
	}
	defer dec.Close()

	// 1 MiB is larger than any default pipe buffer, so the writer blocks on the
	// first frame and the remaining ones stay queued.
	frame := make([]byte, 1<<20)
	const fed = 5
	for i := 0; i < fed; i++ {
		if !dec.feed(false, float64(i), frame) {
			t.Fatalf("Feed %d rejected although the queue holds 16", i)
		}
	}
	if got := dec.Backlog(); got != fed {
		t.Fatalf("Backlog() = %d, want %d: instants must be stamped on arrival", got, fed)
	}
}

// Starting and stopping a decoder must not log the warnings that the frozen argv
// always produces (their wording changes between ffmpeg versions: 6.1 says
// "no frame!", 8.0 says "missing picture in access unit").
func TestDecoderSwallowsExpectedFFmpegNoise(t *testing.T) {
	ffmpeg := requireFFmpegEncoder(t, "libx264")

	streamPath := filepath.Join(t.TempDir(), "noise.h264")
	gen := exec.Command(ffmpeg,
		"-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30",
		"-frames:v", "3",
		"-c:v", "libx264", "-preset", "veryfast", "-bf", "0", "-g", "60", "-threads", "1",
		"-x264-params", "aud=0:repeat-headers=1:sliced-threads=0:slices=1",
		"-f", "h264", streamPath,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate h264 test stream: %v (%s)", err, out)
	}
	raw, err := os.ReadFile(streamPath)
	if err != nil {
		t.Fatal(err)
	}
	aus := splitAccessUnits(raw)

	// Info level: Debug lines are dropped, so whatever is left is a warning or worse.
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	frames := make(chan struct{}, len(aus))
	dec, err := StartDecoder(
		ffmpeg, "none",
		StreamCfg{Codec: "h264", W: 320, H: 240, FPS: 30},
		Transform{Fit: "cover", Range: "auto"},
		Canvas{W: 320, H: 240},
		func(buf []byte) []byte {
			frames <- struct{}{}
			return buf
		},
		logger,
	)
	if err != nil {
		t.Fatalf("StartDecoder: %v", err)
	}
	t.Cleanup(func() { _ = dec.Close() })

	for i, au := range aus {
		if !dec.Feed(false, au) {
			t.Fatalf("Feed %d rejected", i)
		}
	}
	for range aus {
		select {
		case <-frames:
		case <-time.After(5 * time.Second):
			t.Fatal("decoder did not emit the test frames")
		}
	}
	if err := dec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if logs.Len() > 0 {
		t.Fatalf("expected ffmpeg noise reached the log as a warning:\n%s", logs.String())
	}
}
