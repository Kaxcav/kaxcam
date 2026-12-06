package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Kaxcav/kaxcam/internal/auth"
	"github.com/Kaxcav/kaxcam/internal/hub"
)

const (
	cspHeader = "default-src 'self'; connect-src 'self' ws: wss:; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; worker-src 'self' blob:"
	mjpegFPS  = 10
)

// PreviewProvider supplies the subsampled JPEG preview frame and sequence counter.
type PreviewProvider interface {
	JPEG() ([]byte, uint64)
}

// Options configures the HTTP and optional HTTPS servers.
type Options struct {
	Hub      *hub.Hub
	Rooms    *hub.RoomRegistry
	Preview  PreviewProvider
	Token    string
	Dist     fs.FS
	HTTPAddr string
	TLSAddr  string
	TLSCert  *tls.Certificate
	Logger   *slog.Logger
}

// Server serves the SPA, WebSockets, preview streams, and health endpoint.
type Server struct {
	opts      Options
	rooms     *hub.RoomRegistry
	ownsRooms bool
	logger    *slog.Logger
	handler   http.Handler

	httpSrv *http.Server
	tlsSrv  *http.Server

	mu       sync.Mutex
	httpLn   net.Listener
	tlsLn    net.Listener
	stopCh   chan struct{}
	stopOnce sync.Once
}

// New constructs a Server with all routes and security headers configured.
func New(opts Options) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	rooms := opts.Rooms
	ownsRooms := false
	if rooms == nil {
		rooms = hub.NewRoomRegistry(hub.RoomOptions{Logger: opts.Logger})
		ownsRooms = true
	}
	s := &Server{
		opts:      opts,
		rooms:     rooms,
		ownsRooms: ownsRooms,
		logger:    opts.Logger,
		stopCh:    make(chan struct{}),
	}
	s.handler = s.buildHandler()
	return s
}

// Handler returns the HTTP handler (useful for httptest).
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Start binds the HTTP listener (and HTTPS listener if TLSAddr is set) and starts serving.
func (s *Server) Start() error {
	httpLn, err := net.Listen("tcp", s.opts.HTTPAddr)
	if err != nil {
		return fmt.Errorf("server: listen http %s: %w", s.opts.HTTPAddr, err)
	}

	var tlsLn net.Listener
	if s.opts.TLSAddr != "" {
		if s.opts.TLSCert == nil {
			_ = httpLn.Close()
			return errors.New("server: TLSAddr set without TLSCert")
		}
		tlsCfg := &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{*s.opts.TLSCert},
		}
		rawLn, err := net.Listen("tcp", s.opts.TLSAddr)
		if err != nil {
			_ = httpLn.Close()
			return fmt.Errorf("server: listen tls %s: %w", s.opts.TLSAddr, err)
		}
		tlsLn = tls.NewListener(rawLn, tlsCfg)
	}

	httpSrv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	var tlsSrv *http.Server
	if tlsLn != nil {
		tlsSrv = &http.Server{
			Handler:           s.handler,
			ReadHeaderTimeout: 10 * time.Second,
			// Disable HTTP/2 so WebSocket upgrades can always hijack the connection.
			TLSNextProto: make(map[string]func(*http.Server, *tls.Conn, http.Handler)),
		}
	}

	s.mu.Lock()
	s.httpLn = httpLn
	s.tlsLn = tlsLn
	s.httpSrv = httpSrv
	s.tlsSrv = tlsSrv
	s.mu.Unlock()

	errCh := make(chan error, 2)
	go func() {
		if err := httpSrv.Serve(httpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("server: http serve: %w", err)
		}
	}()

	if tlsSrv != nil {
		go func() {
			if err := tlsSrv.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("server: tls serve: %w", err)
			}
		}()
	}

	select {
	case err := <-errCh:
		_ = s.Shutdown(context.Background())
		return err
	default:
		return nil
	}
}

// HTTPAddr returns the bound HTTP address, or empty if not started.
func (s *Server) HTTPAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.httpLn == nil {
		return ""
	}
	return s.httpLn.Addr().String()
}

// TLSAddr returns the bound HTTPS address, or empty if disabled/not started.
func (s *Server) TLSAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tlsLn == nil {
		return ""
	}
	return s.tlsLn.Addr().String()
}

// Shutdown stops MJPEG streams, closes WebSockets via Hub, and shuts down HTTP(S) servers.
func (s *Server) Shutdown(ctx context.Context) error {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})

	if s.opts.Hub != nil {
		_ = s.opts.Hub.Close()
	}
	if s.ownsRooms && s.rooms != nil {
		_ = s.rooms.Close()
	}

	s.mu.Lock()
	httpSrv := s.httpSrv
	tlsSrv := s.tlsSrv
	s.mu.Unlock()

	var errs []error
	if httpSrv != nil {
		if err := httpSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if tlsSrv != nil {
		if err := tlsSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /ws/cam", s.requireAuth(s.opts.Hub.ServeCam))
	mux.HandleFunc("GET /ws/ctl", s.requireAuth(s.opts.Hub.ServeCtl))
	mux.HandleFunc("GET /ws/relay", s.requireAuth(s.opts.Hub.ServeRelay))
	mux.HandleFunc("GET /r/{room}/cam", s.handleRoomCamPage)
	mux.HandleFunc("GET /r/{room}/ws/{endpoint}", s.handleRoomWS)
	mux.HandleFunc("GET /preview.jpg", s.requireAuth(s.handlePreviewJPG))
	mux.HandleFunc("GET /preview.mjpg", s.requireAuth(s.handlePreviewMJPEG))
	mux.HandleFunc("/", s.handleStatic)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", cspHeader)
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !auth.Check(r, s.opts.Token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s.opts.Hub.Health())
}

func (s *Server) handleRoomCamPage(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("room")
	if !hub.IsValidRoomID(roomID) {
		http.NotFound(w, r)
		return
	}
	s.serveIndex(w, r)
}

func (s *Server) handleRoomWS(w http.ResponseWriter, r *http.Request) {
	if s.rooms == nil {
		http.NotFound(w, r)
		return
	}
	s.rooms.ServeRoom(w, r, r.PathValue("room"), r.PathValue("endpoint"))
}

func (s *Server) handlePreviewJPG(w http.ResponseWriter, _ *http.Request) {
	if s.opts.Preview == nil {
		http.Error(w, "preview unavailable", http.StatusServiceUnavailable)
		return
	}
	jpegBytes, _ := s.opts.Preview.JPEG()
	if len(jpegBytes) == 0 {
		http.Error(w, "preview unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(jpegBytes)
}

func (s *Server) handlePreviewMJPEG(w http.ResponseWriter, r *http.Request) {
	if s.opts.Preview == nil {
		http.Error(w, "preview unavailable", http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	w.Header().Set("Cache-Control", "no-store")
	flusher, _ := w.(http.Flusher)

	var lastSeq uint64
	sendIfChanged := func() error {
		data, seq := s.opts.Preview.JPEG()
		if len(data) == 0 || seq == lastSeq {
			return nil
		}
		lastSeq = seq
		if _, err := fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(data)); err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		if _, err := w.Write([]byte("\r\n")); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	if err := sendIfChanged(); err != nil {
		return
	}

	ticker := time.NewTicker(time.Second / mjpegFPS)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.stopCh:
			return
		case <-ticker.C:
			if err := sendIfChanged(); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	clean := path.Clean("/" + r.URL.Path)
	if clean == "/" || clean == "/cam" {
		s.serveIndex(w, r)
		return
	}

	if s.opts.Dist == nil {
		http.NotFound(w, r)
		return
	}

	rel := strings.TrimPrefix(clean, "/")
	info, err := fs.Stat(s.opts.Dist, rel)
	if err == nil && !info.IsDir() {
		if strings.HasPrefix(clean, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.ServeFileFS(w, r, s.opts.Dist, rel)
		return
	}

	if strings.HasPrefix(clean, "/assets/") {
		http.NotFound(w, r)
		return
	}

	s.serveIndex(w, r)
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	if s.opts.Dist == nil {
		http.Error(w, "rode make web", http.StatusServiceUnavailable)
		return
	}
	if _, err := fs.Stat(s.opts.Dist, "index.html"); err != nil {
		http.Error(w, "rode make web", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFileFS(w, r, s.opts.Dist, "index.html")
}
