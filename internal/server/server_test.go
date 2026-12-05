package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Kaxcav/kaxcam/internal/config"
	"github.com/Kaxcav/kaxcam/internal/hub"
	"github.com/Kaxcav/kaxcam/internal/output"
	"github.com/Kaxcav/kaxcam/internal/pipeline"
	"github.com/Kaxcav/kaxcam/internal/tlscert"
	"github.com/Kaxcav/kaxcam/internal/v4l2"
)

type stubPipe struct{}

func (stubPipe) Configure(pipeline.StreamCfg) error    { return nil }
func (stubPipe) SetTransform(pipeline.Transform) error { return nil }
func (stubPipe) SetCanvas(pipeline.Canvas) error       { return nil }
func (stubPipe) Feed(bool, float64, []byte) bool       { return true }
func (stubPipe) Stats() pipeline.Stats                 { return pipeline.Stats{} }
func (stubPipe) Close() error                          { return nil }

func newTestServer(t *testing.T, dist fstest.MapFS, withTLS bool) (*Server, *output.Output, string) {
	t.Helper()
	cfgDir := t.TempDir()
	cfg, err := config.Load(cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	out := output.New(output.Options{
		Device: "none",
		W:      1920,
		H:      1080,
		FPS:    30,
		Sink:   v4l2.NullSink{},
	})
	t.Cleanup(func() { _ = out.Close() })

	h := hub.New(hub.Options{
		Config:   cfg,
		Pipeline: stubPipe{},
		Output:   out,
	})
	t.Cleanup(func() { _ = h.Close() })

	opts := Options{
		Hub:      h,
		Preview:  out,
		Token:    cfg.Token,
		Dist:     dist,
		HTTPAddr: "127.0.0.1:0",
	}
	if withTLS {
		cert, err := tlscert.LoadOrCreate(cfgDir)
		if err != nil {
			t.Fatal(err)
		}
		opts.TLSAddr = "127.0.0.1:0"
		opts.TLSCert = &cert
	}

	srv := New(opts)
	if err := srv.Start(); err != nil {
		t.Fatalf("Server.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, out, cfg.Token
}

func TestHealthzAuthPreviewAndHeaders(t *testing.T) {
	srv, _, _ := newTestServer(t, fstest.MapFS{}, false)
	base := "http://" + srv.HTTPAddr()

	// /healthz is public and returns output, phone, decoder JSON.
	resp, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	if got := resp.Header.Get("Content-Security-Policy"); !strings.Contains(got, "default-src 'self'") {
		t.Fatalf("CSP header = %q", got)
	}
	var health map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	for _, k := range []string{"output", "phone", "decoder"} {
		if _, ok := health[k]; !ok {
			t.Fatalf("/healthz missing key %q: %v", k, health)
		}
	}

	// / without index.html returns 503 "rode make web".
	rRoot, err := http.Get(base + "/")
	if err != nil {
		t.Fatal(err)
	}
	bodyRoot, _ := io.ReadAll(rRoot.Body)
	rRoot.Body.Close()
	if rRoot.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(bodyRoot), "rode make web") {
		t.Fatalf("GET / without index = %d %q", rRoot.StatusCode, bodyRoot)
	}

	// /preview.jpg with Host: evil.com returns 401.
	reqEvil, _ := http.NewRequest(http.MethodGet, base+"/preview.jpg", nil)
	reqEvil.Host = "evil.com"
	rEvil, err := http.DefaultClient.Do(reqEvil)
	if err != nil {
		t.Fatal(err)
	}
	rEvil.Body.Close()
	if rEvil.StatusCode != http.StatusUnauthorized {
		t.Fatalf("Host: evil.com /preview.jpg status = %d, want 401", rEvil.StatusCode)
	}

	// /preview.jpg from localhost decodes as 960x540 standby JPEG.
	localBase := strings.Replace(base, "127.0.0.1", "localhost", 1)
	rJPG, err := http.Get(localBase + "/preview.jpg")
	if err != nil {
		t.Fatal(err)
	}
	jpgData, _ := io.ReadAll(rJPG.Body)
	rJPG.Body.Close()
	if rJPG.StatusCode != http.StatusOK {
		t.Fatalf("GET /preview.jpg status = %d", rJPG.StatusCode)
	}
	img, err := jpeg.Decode(bytes.NewReader(jpgData))
	if err != nil {
		t.Fatalf("jpeg.Decode: %v", err)
	}
	if img.Bounds().Dx() != 960 || img.Bounds().Dy() != 540 {
		t.Fatalf("preview JPEG bounds = %v, want 960x540", img.Bounds())
	}
}

func TestStaticAssetsAndMJPEG(t *testing.T) {
	dist := fstest.MapFS{
		"index.html":    {Data: []byte("<html><body>kaxcam</body></html>")},
		"assets/app.js": {Data: []byte("console.log('ok');")},
	}
	srv, out, _ := newTestServer(t, dist, false)
	base := "http://" + srv.HTTPAddr()

	// / and /cam serve index.html with Cache-Control: no-cache.
	for _, p := range []string{"/", "/cam"} {
		resp, err := http.Get(base + p)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "kaxcam") {
			t.Fatalf("GET %s = %d %q", p, resp.StatusCode, body)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("GET %s Cache-Control = %q, want no-cache", p, cc)
		}
	}

	// /assets/* gets immutable caching.
	rAsset, err := http.Get(base + "/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	rAsset.Body.Close()
	if cc := rAsset.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("/assets/app.js Cache-Control = %q, want immutable", cc)
	}

	// /preview.mjpg streams multipart frames when sequence changes and exits on cancel.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/preview.mjpg", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("ParseMediaType: %v", err)
	}
	mr := multipart.NewReader(resp.Body, params["boundary"])
	readPart := func(part *multipart.Part) []byte {
		t.Helper()
		cl, err := strconv.Atoi(part.Header.Get("Content-Length"))
		if err != nil || cl <= 0 {
			t.Fatalf("invalid part Content-Length %q: %v", part.Header.Get("Content-Length"), err)
		}
		buf := make([]byte, cl)
		if _, err := io.ReadFull(part, buf); err != nil {
			t.Fatalf("ReadFull part: %v", err)
		}
		return buf
	}

	part1, err := mr.NextPart()
	if err != nil {
		t.Fatalf("NextPart 1: %v", err)
	}
	p1Bytes := readPart(part1)
	if _, err := jpeg.Decode(bytes.NewReader(p1Bytes)); err != nil {
		t.Fatalf("MJPEG part 1 invalid JPEG: %v", err)
	}

	// Push a new frame so sequence increments and a second multipart frame arrives.
	out.Push(bytes.Repeat([]byte{80}, 1920*1080*3/2))
	part2, err := mr.NextPart()
	if err != nil {
		t.Fatalf("NextPart 2: %v", err)
	}
	p2Bytes := readPart(part2)
	if _, err := jpeg.Decode(bytes.NewReader(p2Bytes)); err != nil {
		t.Fatalf("MJPEG part 2 invalid JPEG: %v", err)
	}
	cancel()
}

func TestTLSDisablesHTTP2AndSupportsWebSocketHijack(t *testing.T) {
	srv, _, token := newTestServer(t, fstest.MapFS{}, true)

	if srv.tlsSrv.TLSNextProto == nil || len(srv.tlsSrv.TLSNextProto) != 0 {
		t.Fatalf("TLSNextProto must be non-nil empty map to disable HTTP/2")
	}

	// Verify /ws/ctl auth check via httptest.ResponseRecorder for non-loopback IP.
	reqNoTok := httptest.NewRequest(http.MethodGet, "https://192.168.1.5:8788/ws/ctl", nil)
	reqNoTok.RemoteAddr = "192.168.1.50:55555"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, reqNoTok)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("LAN without token status = %d, want 401", rec.Code)
	}

	// Perform a real TLS WebSocket upgrade over HTTPS with token query.
	conn, err := tls.Dial("tcp", srv.TLSAddr(), &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls.Dial: %v", err)
	}
	defer conn.Close()

	if proto := conn.ConnectionState().NegotiatedProtocol; proto != "" {
		t.Fatalf("NegotiatedProtocol = %q, want empty (HTTP/1.1 only)", proto)
	}

	var keyRaw [16]byte
	_, _ = rand.Read(keyRaw[:])
	key := base64.StdEncoding.EncodeToString(keyRaw[:])

	bw := bufio.NewWriter(conn)
	br := bufio.NewReader(conn)
	fmt.Fprintf(bw, "GET /ws/ctl?k=%s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		token, srv.TLSAddr(), key)
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}

	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("ReadResponse: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("TLS WS upgrade status = %d, want 101", resp.StatusCode)
	}
	h := sha1.New()
	_, _ = io.WriteString(h, key+"258EAFA5-E914-47DA-95CA-C5AB0DC85B11")
	wantAccept := base64.StdEncoding.EncodeToString(h.Sum(nil))
	if got := resp.Header.Get("Sec-WebSocket-Accept"); got != wantAccept {
		t.Fatalf("Sec-WebSocket-Accept = %q, want %q", got, wantAccept)
	}
}
