package hub

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Kaxcav/kaxcam/internal/auth"
	"github.com/Kaxcav/kaxcam/internal/config"
	"github.com/Kaxcav/kaxcam/internal/output"
	"github.com/Kaxcav/kaxcam/internal/pipeline"
	"github.com/Kaxcav/kaxcam/internal/ws"
)

const (
	defaultCamReadLimit   = 4 << 20 // 4 MiB
	defaultCamReadTimeout = 5 * time.Second
	defaultPingInterval   = 2 * time.Second
	defaultStateInterval  = 500 * time.Millisecond
	clockSampleWindow     = 10
	camKeyRequestThrottle = 500 * time.Millisecond
)

// Pipeline defines the decoder pipeline operations required by Hub.
type Pipeline interface {
	Configure(s pipeline.StreamCfg) error
	SetTransform(t pipeline.Transform) error
	SetCanvas(c pipeline.Canvas) error
	Feed(key bool, captureMs float64, payload []byte) bool
	Stats() pipeline.Stats
	Close() error
}

// Output defines the output stage operations required by Hub.
type Output interface {
	Reconfigure(w, h, fps int) error
	Status() output.Status
	JPEG() ([]byte, uint64)
}

// ADB defines the optional adb monitor operations required by Hub.
type ADB interface {
	State() ADBState
	Open(serial string) error
}

// Camera describes a camera reported by the phone browser.
type Camera struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Facing string `json:"facing"`
}

// BatteryStats holds battery telemetry from the phone.
type BatteryStats struct {
	Level    float64 `json:"level"`
	Charging bool    `json:"charging"`
}

// PhoneStats holds periodic encoder and capture telemetry from the phone.
type PhoneStats struct {
	CapFPS   float64       `json:"capFps"`
	EncFPS   float64       `json:"encFps"`
	Dropped  uint64        `json:"dropped"`
	Kbps     float64       `json:"kbps"`
	Queue    int           `json:"queue"`
	Buffered int           `json:"buffered"`
	Visible  bool          `json:"visible"`
	Battery  *BatteryStats `json:"battery"`
}

// PhoneState describes the connected phone session for /ws/ctl and /healthz.
type PhoneState struct {
	Connected bool           `json:"connected"`
	Via       string         `json:"via"`
	Remote    string         `json:"remote"`
	UA        string         `json:"ua"`
	Cameras   []Camera       `json:"cameras"`
	Caps      map[string]any `json:"caps"`
	Current   map[string]any `json:"current"`
	Stats     any            `json:"stats"`
}

// ADBDevice describes a detected Android device.
type ADBDevice struct {
	Serial   string `json:"serial"`
	Model    string `json:"model"`
	State    string `json:"state"`
	Reversed bool   `json:"reversed"`
}

// ADBState describes adb availability and detected devices.
type ADBState struct {
	Found   bool        `json:"found"`
	Devices []ADBDevice `json:"devices"`
}

// URLs holds connection URLs presented in the dashboard.
type URLs struct {
	USB string   `json:"usb"`
	LAN []string `json:"lan"`
}

// StateMsg is the canonical /ws/ctl state snapshot message.
type StateMsg struct {
	Type     string          `json:"t"`
	Version  string          `json:"version"`
	Settings config.Settings `json:"settings"`
	Phone    PhoneState      `json:"phone"`
	Pipeline pipeline.Stats  `json:"pipeline"`
	Output   output.Status   `json:"output"`
	ADB      ADBState        `json:"adb"`
	URLs     URLs            `json:"urls"`
}

// HealthStatus is returned by GET /healthz.
type HealthStatus struct {
	Output  output.Status  `json:"output"`
	Phone   PhoneState     `json:"phone"`
	Decoder pipeline.Stats `json:"decoder"`
}

// Options configures a Hub.
type Options struct {
	Config         *config.Config
	Pipeline       Pipeline
	Output         Output
	ADB            ADB
	Version        string
	URLs           URLs
	CamReadLimit   int64
	CamReadTimeout time.Duration
	PingInterval   time.Duration
	StateInterval  time.Duration
	Logger         *slog.Logger
}

type clockSample struct {
	rtt    float64
	offset float64
}

type camSession struct {
	conn       *ws.Conn
	via        string
	remote     string
	stopPing   chan struct{}
	needKeyMu  sync.Mutex
	needKey    bool
	lastKeyReq time.Time
}

type ctlClient struct {
	conn   *ws.Conn
	sendCh chan []byte
	done   chan struct{}
}

// Hub coordinates state, settings, the single /ws/cam producer, and /ws/ctl dashboard clients.
type Hub struct {
	cfg            *config.Config
	pipe           Pipeline
	out            Output
	version        string
	urls           URLs
	camReadLimit   int64
	camReadTimeout time.Duration
	pingInterval   time.Duration
	stateInterval  time.Duration
	logger         *slog.Logger

	mu                sync.Mutex
	adb               ADB
	pull              *PullBridge
	cam               *camSession
	phone             PhoneState
	remotePhone       PhoneState
	remoteClockOffset float64
	hasRemoteClock    bool
	clockSamples      []clockSample
	ctlClients        map[*ctlClient]struct{}
	relayClients      map[*relayClient]struct{}
	lastCamConfig     []byte
	closed            bool

	notifyCh  chan struct{}
	stopCh    chan struct{}
	broadDone chan struct{}
	closeOnce sync.Once
}

// New creates a Hub and starts the /ws/ctl state broadcaster.
func New(opts Options) *Hub {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.CamReadLimit <= 0 {
		opts.CamReadLimit = defaultCamReadLimit
	}
	if opts.CamReadTimeout <= 0 {
		opts.CamReadTimeout = defaultCamReadTimeout
	}
	if opts.PingInterval <= 0 {
		opts.PingInterval = defaultPingInterval
	}
	if opts.StateInterval <= 0 {
		opts.StateInterval = defaultStateInterval
	}
	if opts.Version == "" {
		opts.Version = "0.1.0"
	}
	if opts.URLs.LAN == nil {
		opts.URLs.LAN = []string{}
	}
	if opts.Config == nil {
		opts.Config = &config.Config{Settings: config.DefaultSettings()}
	}

	h := &Hub{
		cfg:            opts.Config,
		pipe:           opts.Pipeline,
		out:            opts.Output,
		adb:            opts.ADB,
		version:        opts.Version,
		urls:           opts.URLs,
		camReadLimit:   opts.CamReadLimit,
		camReadTimeout: opts.CamReadTimeout,
		pingInterval:   opts.PingInterval,
		stateInterval:  opts.StateInterval,
		logger:         opts.Logger,
		phone:          emptyPhoneState(),
		remotePhone:    emptyPhoneState(),
		ctlClients:     make(map[*ctlClient]struct{}),
		relayClients:   make(map[*relayClient]struct{}),
		notifyCh:       make(chan struct{}, 1),
		stopCh:         make(chan struct{}),
		broadDone:      make(chan struct{}),
	}
	go h.broadcastLoop()
	return h
}

// SetADB sets the ADB monitor implementation after Hub creation.
func (h *Hub) SetADB(a ADB) {
	h.mu.Lock()
	h.adb = a
	h.mu.Unlock()
	h.NotifyChange()
}

// SetPullBridge attaches an outbound PullBridge so remote phone state, clock offset,
// keyframe requests, and camera settings sync transparently with local /ws/ctl dashboards.
func (h *Hub) SetPullBridge(b *PullBridge) {
	h.mu.Lock()
	h.pull = b
	h.mu.Unlock()
	if b != nil {
		b.setHub(h)
	}
	h.NotifyChange()
}

// HasLocalCam reports whether a phone is currently connected directly to this Hub (/ws/cam).
func (h *Hub) HasLocalCam() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cam != nil
}

func (h *Hub) setRemotePhoneState(phone PhoneState, clockOffset float64, hasClock bool) {
	h.mu.Lock()
	h.remotePhone = clonePhoneState(phone)
	h.remoteClockOffset = clockOffset
	h.hasRemoteClock = hasClock
	h.mu.Unlock()
	h.NotifyChange()
}

// NotifyChange triggers an immediate state broadcast to all /ws/ctl clients.
func (h *Hub) NotifyChange() {
	select {
	case h.notifyCh <- struct{}{}:
	default:
	}
}

// RequestKey asks the currently connected phone (if any) for an immediate keyframe.
func (h *Hub) RequestKey() {
	h.mu.Lock()
	sess := h.cam
	pull := h.pull
	h.mu.Unlock()
	if sess != nil {
		if err := sess.conn.WriteJSON(struct {
			Type string `json:"t"`
		}{Type: "key"}); err != nil {
			h.logger.Debug("hub: send key request failed", "err", err)
		}
		return
	}
	if pull != nil {
		pull.RequestKey()
	}
}

// ClockOffset returns the minimum-RTT clock offset (phoneMs - serverMs) from the last 10 pings.
func (h *Hub) ClockOffset() (float64, bool) {
	h.mu.Lock()
	if len(h.clockSamples) > 0 {
		best := h.clockSamples[0]
		for _, s := range h.clockSamples[1:] {
			if s.rtt < best.rtt {
				best = s
			}
		}
		h.mu.Unlock()
		return best.offset, true
	}
	pull := h.pull
	remOff := h.remoteClockOffset
	hasRem := h.hasRemoteClock
	h.mu.Unlock()

	if pull != nil && hasRem {
		if relayOff, ok := pull.ClockOffset(); ok {
			return remOff + relayOff, true
		}
	}
	return 0, false
}

// StateSnapshot returns the current StateMsg for /ws/ctl.
func (h *Hub) StateSnapshot() StateMsg {
	h.mu.Lock()
	settings := h.cfg.Settings.Clone()
	var phone PhoneState
	if h.cam != nil || !h.remotePhone.Connected {
		phone = clonePhoneState(h.phone)
	} else {
		phone = clonePhoneState(h.remotePhone)
	}
	adbMon := h.adb
	urls := URLs{
		USB: h.urls.USB,
		LAN: slices.Clone(h.urls.LAN),
	}
	if urls.LAN == nil {
		urls.LAN = []string{}
	}
	h.mu.Unlock()

	var pStats pipeline.Stats
	if h.pipe != nil {
		pStats = h.pipe.Stats()
	}
	var oStatus output.Status
	if h.out != nil {
		oStatus = h.out.Status()
	}
	adbState := ADBState{Devices: []ADBDevice{}}
	if adbMon != nil {
		adbState = adbMon.State()
		if adbState.Devices == nil {
			adbState.Devices = []ADBDevice{}
		}
	}

	return StateMsg{
		Type:     "state",
		Version:  h.version,
		Settings: settings,
		Phone:    phone,
		Pipeline: pStats,
		Output:   oStatus,
		ADB:      adbState,
		URLs:     urls,
	}
}

// Health returns the health payload for GET /healthz.
func (h *Hub) Health() HealthStatus {
	st := h.StateSnapshot()
	return HealthStatus{
		Output:  st.Output,
		Phone:   st.Phone,
		Decoder: st.Pipeline,
	}
}

// ServeCam handles WebSocket connections from the phone producer (/ws/cam).
func (h *Hub) ServeCam(w http.ResponseWriter, r *http.Request) {
	conn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	conn.SetReadLimit(h.camReadLimit)
	_ = conn.SetReadDeadline(time.Now().Add(h.camReadTimeout))

	via := "lan"
	if auth.IsLoopback(r.RemoteAddr) {
		via = "usb"
	}
	remote := remoteIP(r.RemoteAddr)

	sess := &camSession{
		conn:     conn,
		via:      via,
		remote:   remote,
		stopPing: make(chan struct{}),
		needKey:  true,
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = conn.Close(ws.CloseGoingAway, "shutting down")
		return
	}
	prev := h.cam
	h.cam = sess
	h.phone = emptyPhoneState()
	h.phone.Connected = true
	h.phone.Via = via
	h.phone.Remote = remote
	h.clockSamples = nil
	h.lastCamConfig = nil
	h.mu.Unlock()

	if prev != nil {
		close(prev.stopPing)
		_ = prev.conn.WriteJSON(struct {
			Type string `json:"t"`
		}{Type: "replaced"})
		_ = prev.conn.Close(ws.CloseReplaced, "replaced by newer producer")
	}

	h.logger.Info("cam: connected", "via", via, "remote", remote)
	h.NotifyChange()

	go h.pingLoop(sess)

	defer func() {
		select {
		case <-sess.stopPing:
		default:
			close(sess.stopPing)
		}
		_ = conn.Close(ws.CloseNormalClosure, "")

		h.mu.Lock()
		isCurrent := h.cam == sess
		if isCurrent {
			h.cam = nil
			h.phone = emptyPhoneState()
			h.clockSamples = nil
			h.lastCamConfig = nil
		}
		h.mu.Unlock()

		if isCurrent {
			h.logger.Info("cam: disconnected", "via", via, "remote", remote)
			h.NotifyChange()
		}
	}()

	for {
		op, payload, err := conn.Read()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(h.camReadTimeout))

		switch op {
		case ws.OpBinary:
			h.handleCamBinary(sess, payload)
		case ws.OpText:
			h.handleCamText(sess, payload)
		}
	}
}

func (h *Hub) pingLoop(sess *camSession) {
	ticker := time.NewTicker(h.pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-sess.stopPing:
			return
		case <-h.stopCh:
			return
		case <-ticker.C:
			ts := float64(time.Now().UnixNano()) / 1e6
			if err := sess.conn.WriteJSON(struct {
				Type string  `json:"t"`
				TS   float64 `json:"ts"`
			}{Type: "ping", TS: ts}); err != nil {
				return
			}
		}
	}
}

func (h *Hub) handleCamBinary(sess *camSession, payload []byte) {
	if len(payload) < 10 {
		return
	}
	key := payload[0]&0x01 != 0
	captureMs := math.Float64frombits(binary.BigEndian.Uint64(payload[1:9]))
	au := payload[9:]

	sess.needKeyMu.Lock()
	if sess.needKey {
		if !key {
			now := time.Now()
			sendKey := now.Sub(sess.lastKeyReq) >= camKeyRequestThrottle
			if sendKey {
				sess.lastKeyReq = now
			}
			sess.needKeyMu.Unlock()
			if sendKey {
				_ = sess.conn.WriteJSON(struct {
					Type string `json:"t"`
				}{Type: "key"})
			}
			return
		}
		sess.needKey = false
	}
	sess.needKeyMu.Unlock()

	if h.pipe != nil {
		h.pipe.Feed(key, captureMs, au)
	}
	h.broadcastRelayBinary(payload)
}

func (h *Hub) handleCamText(sess *camSession, payload []byte) {
	var env struct {
		T string `json:"t"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		h.logger.Debug("cam: invalid json", "err", err)
		return
	}

	switch env.T {
	case "hello":
		var msg struct {
			UA      string   `json:"ua"`
			Cameras []Camera `json:"cameras"`
		}
		if err := json.Unmarshal(payload, &msg); err != nil {
			return
		}
		if msg.Cameras == nil {
			msg.Cameras = []Camera{}
		}
		h.mu.Lock()
		if h.cam == sess {
			h.phone.UA = msg.UA
			h.phone.Cameras = msg.Cameras
		}
		settings := h.cfg.Settings.Clone()
		h.mu.Unlock()

		_ = sess.conn.WriteJSON(struct {
			Type     string          `json:"t"`
			Settings config.Settings `json:"settings"`
		}{Type: "settings", Settings: settings})
		h.NotifyChange()

	case "config":
		var msg struct {
			Codec   string `json:"codec"`
			W       int    `json:"w"`
			H       int    `json:"h"`
			FPS     int    `json:"fps"`
			Bitrate int    `json:"bitrate"`
		}
		if err := json.Unmarshal(payload, &msg); err != nil {
			return
		}
		if !slices.Contains([]string{"h264", "vp9", "vp8"}, msg.Codec) || msg.W <= 0 || msg.H <= 0 {
			h.logger.Warn("cam: invalid config message", "codec", msg.Codec, "w", msg.W, "h", msg.H)
			return
		}
		if msg.FPS <= 0 {
			msg.FPS = 30
		}

		sess.needKeyMu.Lock()
		sess.needKey = true
		sess.lastKeyReq = time.Time{}
		sess.needKeyMu.Unlock()

		h.logger.Info("cam: stream config", "codec", msg.Codec, "w", msg.W, "h", msg.H, "fps", msg.FPS, "bitrate", msg.Bitrate)
		cfgRelay, _ := json.Marshal(struct {
			Type    string `json:"t"`
			Codec   string `json:"codec"`
			W       int    `json:"w"`
			H       int    `json:"h"`
			FPS     int    `json:"fps"`
			Bitrate int    `json:"bitrate"`
		}{
			Type:    "config",
			Codec:   msg.Codec,
			W:       msg.W,
			H:       msg.H,
			FPS:     msg.FPS,
			Bitrate: msg.Bitrate,
		})
		h.mu.Lock()
		if h.cam == sess {
			h.lastCamConfig = cfgRelay
		}
		h.mu.Unlock()
		h.broadcastRelayText(cfgRelay)

		if h.pipe != nil {
			if err := h.pipe.Configure(pipeline.StreamCfg{
				Codec: msg.Codec,
				W:     msg.W,
				H:     msg.H,
				FPS:   msg.FPS,
			}); err != nil {
				h.logger.Warn("cam: pipeline configure failed", "err", err)
			}
		}
		h.NotifyChange()

	case "caps":
		var msg struct {
			Caps    map[string]any `json:"caps"`
			Current map[string]any `json:"current"`
		}
		if err := json.Unmarshal(payload, &msg); err != nil {
			return
		}
		if msg.Caps == nil {
			msg.Caps = map[string]any{}
		}
		if msg.Current == nil {
			msg.Current = map[string]any{}
		}
		h.mu.Lock()
		if h.cam == sess {
			h.phone.Caps = msg.Caps
			h.phone.Current = msg.Current
		}
		h.mu.Unlock()
		h.NotifyChange()

	case "stats":
		var st PhoneStats
		if err := json.Unmarshal(payload, &st); err != nil {
			return
		}
		h.mu.Lock()
		if h.cam == sess {
			h.phone.Stats = &st
		}
		h.mu.Unlock()
		h.NotifyChange()

	case "pong":
		var msg struct {
			TS  float64 `json:"ts"`
			Now float64 `json:"now"`
		}
		if err := json.Unmarshal(payload, &msg); err != nil || msg.TS <= 0 || msg.Now <= 0 {
			return
		}
		nowServer := float64(time.Now().UnixNano()) / 1e6
		rtt := nowServer - msg.TS
		if rtt < 0 || rtt > 30_000 {
			return
		}
		offset := msg.Now - (msg.TS + rtt/2)

		h.mu.Lock()
		if h.cam == sess {
			h.clockSamples = append(h.clockSamples, clockSample{rtt: rtt, offset: offset})
			if len(h.clockSamples) > clockSampleWindow {
				copy(h.clockSamples, h.clockSamples[len(h.clockSamples)-clockSampleWindow:])
				h.clockSamples = h.clockSamples[:clockSampleWindow]
			}
		}
		h.mu.Unlock()
	}
}

// ServeCtl handles WebSocket connections from the dashboard UI (/ws/ctl).
func (h *Hub) ServeCtl(w http.ResponseWriter, r *http.Request) {
	conn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	conn.SetReadLimit(1 << 20)

	c := &ctlClient{
		conn:   conn,
		sendCh: make(chan []byte, 4),
		done:   make(chan struct{}),
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = conn.Close(ws.CloseGoingAway, "shutting down")
		return
	}
	h.ctlClients[c] = struct{}{}
	h.mu.Unlock()

	if snap, err := json.Marshal(h.StateSnapshot()); err == nil {
		c.enqueue(snap)
	}

	go c.writeLoop()

	defer func() {
		h.mu.Lock()
		delete(h.ctlClients, c)
		h.mu.Unlock()
		close(c.done)
		_ = conn.Close(ws.CloseNormalClosure, "")
	}()

	for {
		op, payload, err := conn.Read()
		if err != nil {
			return
		}
		if op != ws.OpText {
			continue
		}
		h.handleCtlMessage(c, payload)
	}
}

func (c *ctlClient) enqueue(msg []byte) {
	select {
	case c.sendCh <- msg:
	default:
		// Drop oldest queued message if buffer is full, then push latest.
		select {
		case <-c.sendCh:
		default:
		}
		select {
		case c.sendCh <- msg:
		default:
		}
	}
}

func (c *ctlClient) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case msg := <-c.sendCh:
			if err := c.conn.WriteText(msg); err != nil {
				return
			}
		}
	}
}

func (h *Hub) handleCtlMessage(c *ctlClient, payload []byte) {
	var msg struct {
		T      string                     `json:"t"`
		Patch  map[string]json.RawMessage `json:"patch"`
		Track  map[string]any             `json:"track"`
		Serial string                     `json:"serial"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		h.sendCtlError(c, fmt.Sprintf("invalid json: %v", err))
		return
	}

	switch msg.T {
	case "set":
		h.handleCtlSet(c, msg.Patch, msg.Track)
	case "open":
		h.mu.Lock()
		adbMon := h.adb
		h.mu.Unlock()
		if adbMon == nil {
			h.sendCtlError(c, "adb monitor unavailable")
			return
		}
		if err := adbMon.Open(msg.Serial); err != nil {
			h.sendCtlError(c, err.Error())
		}
	case "key":
		h.RequestKey()
	default:
		h.sendCtlError(c, fmt.Sprintf("unknown command %q", msg.T))
	}
}

func (h *Hub) handleCtlSet(c *ctlClient, patch map[string]json.RawMessage, track map[string]any) {
	h.mu.Lock()
	prev := h.cfg.Settings.Clone()
	next := prev.Clone()

	var touched []string
	var err error
	if len(patch) > 0 {
		touched, err = next.Patch(patch)
		if err != nil {
			h.mu.Unlock()
			h.sendCtlError(c, err.Error())
			return
		}
	}

	if track != nil {
		if next.Track == nil {
			next.Track = map[string]any{}
		}
		for k, v := range track {
			if v == nil {
				delete(next.Track, k)
			} else {
				next.Track[k] = v
			}
		}
	}

	h.cfg.Settings = next
	if len(patch) > 0 && h.cfg.Dir != "" {
		if saveErr := h.cfg.Save(); saveErr != nil {
			h.cfg.Settings = prev
			h.mu.Unlock()
			h.sendCtlError(c, fmt.Sprintf("save settings: %v", saveErr))
			return
		}
	}
	sess := h.cam
	pull := h.pull
	h.mu.Unlock()

	outChanged := slices.Contains(touched, "outWidth") ||
		slices.Contains(touched, "outHeight") ||
		slices.Contains(touched, "outFps")

	if outChanged && h.out != nil {
		if err := h.out.Reconfigure(next.OutWidth, next.OutHeight, next.OutFPS); err != nil {
			h.mu.Lock()
			h.cfg.Settings.OutWidth = prev.OutWidth
			h.cfg.Settings.OutHeight = prev.OutHeight
			h.cfg.Settings.OutFPS = prev.OutFPS
			if h.cfg.Dir != "" {
				_ = h.cfg.Save()
			}
			h.mu.Unlock()
			h.sendCtlError(c, err.Error())
			h.NotifyChange()
			return
		}
	}

	if outChanged && h.pipe != nil {
		if err := h.pipe.SetCanvas(pipeline.Canvas{W: next.OutWidth, H: next.OutHeight}); err != nil {
			h.logger.Warn("hub: set canvas failed", "err", err)
		}
	}

	transformChanged := slices.Contains(touched, "fit") ||
		slices.Contains(touched, "rotate") ||
		slices.Contains(touched, "mirror") ||
		slices.Contains(touched, "range")

	if transformChanged && h.pipe != nil {
		if err := h.pipe.SetTransform(pipeline.Transform{
			Fit:    next.Fit,
			Rotate: next.Rotate,
			Mirror: next.Mirror,
			Range:  next.Range,
		}); err != nil {
			h.logger.Warn("hub: set transform failed", "err", err)
		}
	}

	if sess != nil {
		_ = sess.conn.WriteJSON(struct {
			Type     string          `json:"t"`
			Settings config.Settings `json:"settings"`
		}{Type: "settings", Settings: next})
	} else if pull != nil {
		camPatch := filterCameraPatch(patch)
		if len(camPatch) > 0 || track != nil {
			pull.ForwardSet(camPatch, track)
		}
	}
	h.NotifyChange()
}

func (h *Hub) sendCtlError(c *ctlClient, message string) {
	b, err := json.Marshal(struct {
		Type    string `json:"t"`
		Message string `json:"message"`
	}{Type: "error", Message: message})
	if err != nil {
		return
	}
	c.enqueue(b)
}

func (h *Hub) broadcastLoop() {
	defer close(h.broadDone)
	ticker := time.NewTicker(h.stateInterval)
	defer ticker.Stop()

	for {
		select {
		case <-h.stopCh:
			return
		case <-ticker.C:
			h.broadcastState()
		case <-h.notifyCh:
			h.broadcastState()
		}
	}
}

func (h *Hub) broadcastState() {
	h.mu.Lock()
	hasCtl := len(h.ctlClients) > 0
	hasRelay := len(h.relayClients) > 0
	h.mu.Unlock()

	if hasRelay {
		h.broadcastRelayPhone()
	}
	if !hasCtl {
		return
	}

	data, err := json.Marshal(h.StateSnapshot())
	if err != nil {
		return
	}

	h.mu.Lock()
	clients := make([]*ctlClient, 0, len(h.ctlClients))
	for c := range h.ctlClients {
		clients = append(clients, c)
	}
	h.mu.Unlock()

	for _, c := range clients {
		c.enqueue(data)
	}
}

// Close shuts down the broadcaster and closes all active WebSocket sessions with 1001.
func (h *Hub) Close() error {
	h.closeOnce.Do(func() {
		h.mu.Lock()
		h.closed = true
		cam := h.cam
		h.cam = nil
		clients := make([]*ctlClient, 0, len(h.ctlClients))
		for c := range h.ctlClients {
			clients = append(clients, c)
		}
		relays := make([]*relayClient, 0, len(h.relayClients))
		for rc := range h.relayClients {
			relays = append(relays, rc)
		}
		h.mu.Unlock()

		close(h.stopCh)

		if cam != nil {
			select {
			case <-cam.stopPing:
			default:
				close(cam.stopPing)
			}
			_ = cam.conn.Close(ws.CloseGoingAway, "server shutting down")
		}
		for _, c := range clients {
			_ = c.conn.Close(ws.CloseGoingAway, "server shutting down")
		}
		for _, rc := range relays {
			_ = rc.conn.Close(ws.CloseGoingAway, "server shutting down")
		}
	})
	<-h.broadDone
	return nil
}

func emptyPhoneState() PhoneState {
	return PhoneState{
		Cameras: []Camera{},
		Caps:    map[string]any{},
		Current: map[string]any{},
		Stats:   struct{}{},
	}
}

func clonePhoneState(p PhoneState) PhoneState {
	cp := p
	cp.Cameras = slices.Clone(p.Cameras)
	if cp.Cameras == nil {
		cp.Cameras = []Camera{}
	}
	if p.Caps != nil {
		cp.Caps = make(map[string]any, len(p.Caps))
		for k, v := range p.Caps {
			cp.Caps[k] = v
		}
	} else {
		cp.Caps = map[string]any{}
	}
	if p.Current != nil {
		cp.Current = make(map[string]any, len(p.Current))
		for k, v := range p.Current {
			cp.Current[k] = v
		}
	} else {
		cp.Current = map[string]any{}
	}
	if st, ok := p.Stats.(*PhoneStats); ok && st != nil {
		stCopy := *st
		if st.Battery != nil {
			bCopy := *st.Battery
			stCopy.Battery = &bCopy
		}
		cp.Stats = &stCopy
	} else if cp.Stats == nil {
		cp.Stats = struct{}{}
	}
	return cp
}

func remoteIP(remoteAddr string) string {
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(remoteAddr, "[]")
}

// ErrUnsupported can be wrapped by ADB implementations when not available.
var ErrUnsupported = errors.New("hub: unsupported")
