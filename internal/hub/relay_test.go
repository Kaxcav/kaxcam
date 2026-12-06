package hub

import (
	"context"
	"encoding/binary"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Kaxcav/kaxcam/internal/auth"
	"github.com/Kaxcav/kaxcam/internal/config"
	"github.com/Kaxcav/kaxcam/internal/pipeline"
	"github.com/Kaxcav/kaxcam/internal/ws"
)

type recordingPipeline struct {
	mu      sync.Mutex
	cfgs    []pipeline.StreamCfg
	frames  [][]byte
	keys    []bool
	reqKeys int
}

func (r *recordingPipeline) Configure(s pipeline.StreamCfg) error {
	r.mu.Lock()
	r.cfgs = append(r.cfgs, s)
	r.mu.Unlock()
	return nil
}

func (r *recordingPipeline) SetTransform(pipeline.Transform) error { return nil }
func (r *recordingPipeline) SetCanvas(pipeline.Canvas) error       { return nil }

func (r *recordingPipeline) Feed(key bool, _ float64, payload []byte) bool {
	cp := make([]byte, len(payload))
	copy(cp, payload)
	r.mu.Lock()
	r.frames = append(r.frames, cp)
	r.keys = append(r.keys, key)
	r.mu.Unlock()
	return true
}

func (r *recordingPipeline) Stats() pipeline.Stats { return pipeline.Stats{} }
func (r *recordingPipeline) Close() error          { return nil }

func TestParseRelayURL(t *testing.T) {
	got, err := ParseRelayURL("https://kaxcam-prod.up.railway.app/#k=secret123", "")
	if err != nil {
		t.Fatalf("ParseRelayURL: %v", err)
	}
	want := "wss://kaxcam-prod.up.railway.app/ws/relay?k=secret123"
	if got.WSURL != want || got.Token != "secret123" {
		t.Fatalf("got (%q, %q), want (%q, secret123)", got.WSURL, got.Token, want)
	}
}

func TestRelayAndPullBridgeEndToEnd(t *testing.T) {
	const tok = "relay-secret-token-256"
	cloudPipe := &recordingPipeline{}
	cloudHub := New(Options{
		Config:   &config.Config{Token: tok, Settings: config.DefaultSettings()},
		Pipeline: cloudPipe,
	})
	defer cloudHub.Close()

	mux := http.NewServeMux()
	protect := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			// Force token check by simulating non-loopback remote IP.
			r.RemoteAddr = "203.0.113.10:54321"
			if !auth.Check(r, tok) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /ws/cam", protect(cloudHub.ServeCam))
	mux.HandleFunc("GET /ws/relay", protect(cloudHub.ServeRelay))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Connect simulated phone to /ws/cam via ws.Dial.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	camConn, err := ws.Dial(ctx, "ws"+srv.URL[4:]+"/ws/cam?k="+tok, nil)
	if err != nil {
		t.Fatalf("ws.Dial cam: %v", err)
	}
	defer camConn.Close(ws.CloseNormalClosure, "")

	if err := camConn.WriteJSON(map[string]any{
		"t": "hello", "ua": "AndroidTest/1.0",
		"cameras": []map[string]any{{"id": "cam-back", "label": "Back Camera", "facing": "environment"}},
	}); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	if err := camConn.WriteJSON(map[string]any{
		"t": "config", "codec": "h264", "w": 1920, "h": 1080, "fps": 30, "bitrate": 8000000,
	}); err != nil {
		t.Fatalf("write config: %v", err)
	}

	// Start PC PullBridge + local Hub against the HTTP test server URL with #k=tok.
	localPipe := &recordingPipeline{}
	localHub := New(Options{
		Config:   &config.Config{Token: "local-tok", Settings: config.DefaultSettings()},
		Pipeline: localPipe,
	})
	defer localHub.Close()

	bridge, err := NewPullBridge(srv.URL+"/#k="+tok, "", localPipe, nil)
	if err != nil {
		t.Fatalf("NewPullBridge: %v", err)
	}
	localHub.SetPullBridge(bridge)
	pullCtx, cancelPull := context.WithCancel(ctx)
	pullDone := make(chan struct{})
	go func() {
		defer close(pullDone)
		bridge.Run(pullCtx)
	}()
	defer func() {
		cancelPull()
		<-pullDone
	}()

	// Wait until localPipe receives Configure from initial relay handshake.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		localPipe.mu.Lock()
		nCfg := len(localPipe.cfgs)
		localPipe.mu.Unlock()
		if nCfg > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Send keyframe binary packet from phone -> cloud -> relay -> localPipe.
	pkt := make([]byte, 9+5)
	pkt[0] = 0x01 // keyframe
	binary.BigEndian.PutUint64(pkt[1:9], math.Float64bits(123456.0))
	copy(pkt[9:], []byte{0x00, 0x00, 0x00, 0x01, 0x65})
	if err := camConn.WriteBinary(pkt); err != nil {
		t.Fatalf("write binary: %v", err)
	}

	for time.Now().Before(deadline) {
		localPipe.mu.Lock()
		nFrames := len(localPipe.frames)
		localPipe.mu.Unlock()
		if nFrames > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	localPipe.mu.Lock()
	defer localPipe.mu.Unlock()
	if len(localPipe.cfgs) == 0 || localPipe.cfgs[0].Codec != "h264" || localPipe.cfgs[0].W != 1920 {
		t.Fatalf("unexpected localPipe cfgs: %+v", localPipe.cfgs)
	}
	if len(localPipe.frames) != 1 || !localPipe.keys[0] || string(localPipe.frames[0]) != "\x00\x00\x00\x01\x65" {
		t.Fatalf("unexpected relayed frames: keys=%v frames=%x", localPipe.keys, localPipe.frames)
	}

	snap := localHub.StateSnapshot()
	if !snap.Phone.Connected || snap.Phone.Via != "cloud" || len(snap.Phone.Cameras) != 1 || snap.Phone.Cameras[0].ID != "cam-back" {
		t.Fatalf("unexpected mirrored remote phone state: %+v", snap.Phone)
	}
}
