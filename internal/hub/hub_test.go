package hub

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kaxcav/kaxcam/internal/config"
	"github.com/Kaxcav/kaxcam/internal/output"
	"github.com/Kaxcav/kaxcam/internal/pipeline"
	"github.com/Kaxcav/kaxcam/internal/ws"
)

type mockPipeline struct {
	mu         sync.Mutex
	configured []pipeline.StreamCfg
	transforms []pipeline.Transform
	canvases   []pipeline.Canvas
	feeds      []mockFeed
	feedCh     chan mockFeed
}

type mockFeed struct {
	key       bool
	captureMs float64
	payload   []byte
}

func newMockPipeline() *mockPipeline {
	return &mockPipeline{feedCh: make(chan mockFeed, 16)}
}

func (m *mockPipeline) Configure(s pipeline.StreamCfg) error {
	m.mu.Lock()
	m.configured = append(m.configured, s)
	m.mu.Unlock()
	return nil
}

func (m *mockPipeline) SetTransform(t pipeline.Transform) error {
	m.mu.Lock()
	m.transforms = append(m.transforms, t)
	m.mu.Unlock()
	return nil
}

func (m *mockPipeline) SetCanvas(c pipeline.Canvas) error {
	m.mu.Lock()
	m.canvases = append(m.canvases, c)
	m.mu.Unlock()
	return nil
}

func (m *mockPipeline) Feed(key bool, captureMs float64, payload []byte) bool {
	f := mockFeed{key: key, captureMs: captureMs, payload: append([]byte(nil), payload...)}
	m.mu.Lock()
	m.feeds = append(m.feeds, f)
	m.mu.Unlock()
	select {
	case m.feedCh <- f:
	default:
	}
	return true
}

func (m *mockPipeline) Stats() pipeline.Stats {
	return pipeline.Stats{Codec: "h264", InW: 1920, InH: 1080}
}

func (m *mockPipeline) Close() error { return nil }

type mockOutput struct{}

func (mockOutput) Reconfigure(w, h, fps int) error { return nil }
func (mockOutput) Status() output.Status {
	return output.Status{Device: "none", W: 1920, H: 1080, FPS: 30, State: "none"}
}
func (mockOutput) JPEG() ([]byte, uint64) { return nil, 0 }

type testWSClient struct {
	conn net.Conn
	br   *bufio.Reader
	bw   *bufio.Writer
}

func dialTestWS(t *testing.T, baseURL, path string) *testWSClient {
	t.Helper()
	addr := strings.TrimPrefix(baseURL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	var keyRaw [16]byte
	_, _ = rand.Read(keyRaw[:])
	key := base64.StdEncoding.EncodeToString(keyRaw[:])

	br := bufio.NewReader(conn)
	bw := bufio.NewWriter(conn)
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", path, addr, key)
	if _, err := bw.WriteString(req); err != nil {
		t.Fatalf("write upgrade: %v", err)
	}
	if err := bw.Flush(); err != nil {
		t.Fatalf("flush upgrade: %v", err)
	}

	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read upgrade response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade status = %d, want 101", resp.StatusCode)
	}
	h := sha1.New()
	_, _ = io.WriteString(h, key+"258EAFA5-E914-47DA-95CA-C5AB0DC85B11")
	wantAccept := base64.StdEncoding.EncodeToString(h.Sum(nil))
	if got := resp.Header.Get("Sec-WebSocket-Accept"); got != wantAccept {
		t.Fatalf("Sec-WebSocket-Accept = %q, want %q", got, wantAccept)
	}
	return &testWSClient{conn: conn, br: br, bw: bw}
}

func (c *testWSClient) writeFrame(op ws.Opcode, payload []byte) error {
	var hdr [10]byte
	hdr[0] = 0x80 | byte(op)
	n := len(payload)
	idx := 2
	switch {
	case n <= 125:
		hdr[1] = 0x80 | byte(n)
	case n <= 65535:
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}
	if _, err := c.bw.Write(hdr[:idx]); err != nil {
		return err
	}
	mask := [4]byte{0x11, 0x22, 0x33, 0x44}
	if _, err := c.bw.Write(mask[:]); err != nil {
		return err
	}
	if n > 0 {
		cp := make([]byte, n)
		for i, b := range payload {
			cp[i] = b ^ mask[i&3]
		}
		if _, err := c.bw.Write(cp); err != nil {
			return err
		}
	}
	return c.bw.Flush()
}

func (c *testWSClient) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.writeFrame(ws.OpText, b)
}

func (c *testWSClient) readFrame(timeout time.Duration) (ws.Opcode, []byte, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return 0, nil, err
	}
	op := ws.Opcode(hdr[0] & 0x0F)
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return 0, nil, err
		}
	}
	return op, payload, nil
}

func (c *testWSClient) readNextNonPingText(t *testing.T, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		op, payload, err := c.readFrame(time.Until(deadline))
		if err != nil {
			t.Fatalf("readFrame: %v", err)
		}
		if op == ws.OpText {
			var m map[string]any
			if err := json.Unmarshal(payload, &m); err != nil {
				t.Fatalf("unmarshal %q: %v", payload, err)
			}
			if m["t"] == "ping" {
				continue
			}
			return m
		}
	}
	t.Fatal("timed out waiting for text frame")
	return nil
}

func newTestHubServer(t *testing.T, opts Options) (*Hub, *httptest.Server) {
	t.Helper()
	if opts.Config == nil {
		opts.Config = &config.Config{Settings: config.DefaultSettings()}
	}
	if opts.Output == nil {
		opts.Output = mockOutput{}
	}
	h := New(opts)
	t.Cleanup(func() { _ = h.Close() })

	mux := http.NewServeMux()
	mux.HandleFunc("/ws/cam", h.ServeCam)
	mux.HandleFunc("/ws/ctl", h.ServeCtl)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return h, srv
}

func makeBinaryFrame(key bool, captureMs float64, au []byte) []byte {
	buf := make([]byte, 9+len(au))
	if key {
		buf[0] = 1
	}
	binary.BigEndian.PutUint64(buf[1:9], math.Float64bits(captureMs))
	copy(buf[9:], au)
	return buf
}

func TestCamReplacedBySecondProducer(t *testing.T) {
	_, srv := newTestHubServer(t, Options{Pipeline: newMockPipeline()})

	cam1 := dialTestWS(t, srv.URL, "/ws/cam")
	if err := cam1.writeJSON(map[string]any{"t": "hello", "ua": "phone1", "cameras": []any{}}); err != nil {
		t.Fatal(err)
	}
	msg := cam1.readNextNonPingText(t, 2*time.Second)
	if msg["t"] != "settings" {
		t.Fatalf("cam1 first msg = %v, want settings", msg)
	}

	cam2 := dialTestWS(t, srv.URL, "/ws/cam")
	if err := cam2.writeJSON(map[string]any{"t": "hello", "ua": "phone2", "cameras": []any{}}); err != nil {
		t.Fatal(err)
	}

	// cam1 must receive {"t":"replaced"} followed by close code 4000.
	gotReplaced := false
	gotClose4000 := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (!gotReplaced || !gotClose4000) {
		op, payload, err := cam1.readFrame(time.Until(deadline))
		if err != nil {
			t.Fatalf("cam1 readFrame: %v", err)
		}
		if op == ws.OpText {
			var m map[string]any
			_ = json.Unmarshal(payload, &m)
			if m["t"] == "replaced" {
				gotReplaced = true
			}
		} else if op == ws.OpClose && len(payload) >= 2 {
			code := int(binary.BigEndian.Uint16(payload[:2]))
			if code == ws.CloseReplaced {
				gotClose4000 = true
			}
		}
	}
	if !gotReplaced || !gotClose4000 {
		t.Fatalf("cam1 gotReplaced=%v gotClose4000=%v", gotReplaced, gotClose4000)
	}

	// cam2 stays active and receives its initial settings.
	msg2 := cam2.readNextNonPingText(t, 2*time.Second)
	if msg2["t"] != "settings" {
		t.Fatalf("cam2 msg = %v, want settings", msg2)
	}
}

func TestCamConfigDeltaRequestsKeyAndSkipsFeed(t *testing.T) {
	pipe := newMockPipeline()
	_, srv := newTestHubServer(t, Options{Pipeline: pipe})

	cam := dialTestWS(t, srv.URL, "/ws/cam")
	if err := cam.writeJSON(map[string]any{
		"t":       "config",
		"codec":   "h264",
		"w":       1280,
		"h":       720,
		"fps":     30,
		"bitrate": 4000000,
	}); err != nil {
		t.Fatal(err)
	}

	// Send short (<10 bytes) binary frame: must be ignored.
	if err := cam.writeFrame(ws.OpBinary, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}

	// Send delta frame before any keyframe: must request key and skip Pipeline.Feed.
	delta := makeBinaryFrame(false, 100.5, []byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9A})
	if err := cam.writeFrame(ws.OpBinary, delta); err != nil {
		t.Fatal(err)
	}

	msg := cam.readNextNonPingText(t, 2*time.Second)
	if msg["t"] != "key" {
		t.Fatalf("expected key request after delta, got %v", msg)
	}
	pipe.mu.Lock()
	feedCount := len(pipe.feeds)
	pipe.mu.Unlock()
	if feedCount != 0 {
		t.Fatalf("Pipeline.Feed called %d times on delta before keyframe, want 0", feedCount)
	}

	// Send keyframe: must reach Pipeline.Feed.
	wantAU := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88}
	if err := cam.writeFrame(ws.OpBinary, makeBinaryFrame(true, 133.25, wantAU)); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-pipe.feedCh:
		if !got.key || got.captureMs != 133.25 || !bytes.Equal(got.payload, wantAU) {
			t.Fatalf("Feed got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for keyframe Feed")
	}
}

func TestCtlSetInvalidReturnsErrorAndKeepsState(t *testing.T) {
	cfgDir := t.TempDir()
	cfg, err := config.Load(cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	_, srv := newTestHubServer(t, Options{Config: cfg, Pipeline: newMockPipeline()})

	ctl := dialTestWS(t, srv.URL, "/ws/ctl")
	initState := ctl.readNextNonPingText(t, 2*time.Second)
	if initState["t"] != "state" {
		t.Fatalf("initial ctl msg = %v, want state", initState)
	}

	if err := ctl.writeJSON(map[string]any{
		"t":     "set",
		"patch": map[string]any{"rotate": 45},
	}); err != nil {
		t.Fatal(err)
	}

	errMsg := ctl.readNextNonPingText(t, 2*time.Second)
	if errMsg["t"] != "error" || errMsg["message"] == "" {
		t.Fatalf("expected error message, got %v", errMsg)
	}
	if cfg.Settings.Rotate != 0 {
		t.Fatalf("Rotate changed to %d after invalid set", cfg.Settings.Rotate)
	}
}

func TestCtlSetRotateForwardsSettingsAndRestartsDecoder(t *testing.T) {
	cfgDir := t.TempDir()
	cfg, err := config.Load(cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	pipe := newMockPipeline()
	_, srv := newTestHubServer(t, Options{Config: cfg, Pipeline: pipe})

	cam := dialTestWS(t, srv.URL, "/ws/cam")
	if err := cam.writeJSON(map[string]any{"t": "hello", "ua": "pixel", "cameras": []any{}}); err != nil {
		t.Fatal(err)
	}
	_ = cam.readNextNonPingText(t, 2*time.Second) // initial settings

	ctl := dialTestWS(t, srv.URL, "/ws/ctl")
	_ = ctl.readNextNonPingText(t, 2*time.Second) // initial state

	if err := ctl.writeJSON(map[string]any{
		"t":     "set",
		"patch": map[string]any{"rotate": 90},
		"track": map[string]any{"zoom": 2.0},
	}); err != nil {
		t.Fatal(err)
	}

	// Phone must receive updated settings with rotate=90 and track.zoom=2.
	msg := cam.readNextNonPingText(t, 2*time.Second)
	if msg["t"] != "settings" {
		t.Fatalf("phone msg = %v, want settings", msg)
	}
	sMap, _ := msg["settings"].(map[string]any)
	if sMap["rotate"] != float64(90) {
		t.Fatalf("phone settings rotate = %v, want 90", sMap["rotate"])
	}
	trackMap, _ := sMap["track"].(map[string]any)
	if trackMap["zoom"] != float64(2) {
		t.Fatalf("phone settings track.zoom = %v, want 2", trackMap["zoom"])
	}

	// Pipeline.SetTransform must have been called with Rotate: 90.
	pipe.mu.Lock()
	transforms := append([]pipeline.Transform(nil), pipe.transforms...)
	pipe.mu.Unlock()
	if len(transforms) != 1 || transforms[0].Rotate != 90 {
		t.Fatalf("Pipeline.SetTransform calls = %+v, want Rotate=90", transforms)
	}

	// Reload config from disk: rotate persisted, track NOT persisted.
	reloaded, err := config.Load(cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Settings.Rotate != 90 || len(reloaded.Settings.Track) != 0 {
		t.Fatalf("reloaded settings = %+v", reloaded.Settings)
	}
}

func TestCamSilenceTimeoutAndClockOffset(t *testing.T) {
	t.Parallel()

	// Verify default silence timeout is 5s and short silence closes the connection.
	hDefault := New(Options{Pipeline: newMockPipeline(), Output: mockOutput{}})
	if hDefault.camReadTimeout != 5*time.Second {
		t.Fatalf("default camReadTimeout = %v, want 5s", hDefault.camReadTimeout)
	}
	_ = hDefault.Close()

	h, srv := newTestHubServer(t, Options{
		Pipeline:       newMockPipeline(),
		CamReadTimeout: 120 * time.Millisecond,
		PingInterval:   5 * time.Second,
	})

	cam := dialTestWS(t, srv.URL, "/ws/cam")
	// Send pong samples to verify min-RTT clock offset selection.
	nowMs := float64(time.Now().UnixNano()) / 1e6
	if err := cam.writeJSON(map[string]any{"t": "pong", "ts": nowMs - 40, "now": nowMs + 100}); err != nil {
		t.Fatal(err)
	}
	if err := cam.writeJSON(map[string]any{"t": "pong", "ts": nowMs - 4, "now": nowMs + 500}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(time.Second)
	var closed bool
	for time.Now().Before(deadline) {
		if _, ok := h.ClockOffset(); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	off, ok := h.ClockOffset()
	if !ok {
		t.Fatal("expected ClockOffset to be populated")
	}
	if off < 400 || off > 600 {
		t.Fatalf("ClockOffset = %v, expected ~500 (from lowest-RTT sample)", off)
	}

	// Stay silent past CamReadTimeout; server must close the connection.
	for time.Now().Before(time.Now().Add(time.Second)) {
		_, _, err := cam.readFrame(600 * time.Millisecond)
		if err != nil {
			closed = true
			break
		}
	}
	if !closed {
		t.Fatal("expected server to close silent /ws/cam connection")
	}
}
