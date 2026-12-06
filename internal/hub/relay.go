package hub

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Kaxcav/kaxcam/internal/pipeline"
	"github.com/Kaxcav/kaxcam/internal/ws"
)

const (
	relaySendQueueCap = 32
	pullPingInterval  = 5 * time.Second
	pullReadTimeout   = 35 * time.Second
)

var cameraPatchKeys = []string{
	"camera",
	"facing",
	"width",
	"height",
	"fps",
	"bitrate",
	"codec",
}

func filterCameraPatch(patch map[string]json.RawMessage) map[string]json.RawMessage {
	if len(patch) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage)
	for _, k := range cameraPatchKeys {
		if raw, ok := patch[k]; ok {
			out[k] = raw
		}
	}
	return out
}

type relayFrame struct {
	op   ws.Opcode
	data []byte
}

type relayClient struct {
	conn   *ws.Conn
	sendCh chan relayFrame
	done   chan struct{}
}

type relayPhoneWire struct {
	Connected bool            `json:"connected"`
	Via       string          `json:"via"`
	Remote    string          `json:"remote"`
	UA        string          `json:"ua"`
	Cameras   []Camera        `json:"cameras"`
	Caps      map[string]any  `json:"caps"`
	Current   map[string]any  `json:"current"`
	Stats     json.RawMessage `json:"stats"`
}

func (h *Hub) buildRelayPhoneMsg() ([]byte, bool) {
	h.mu.Lock()
	phone := clonePhoneState(h.phone)
	var clockOff float64
	hasClock := false
	if len(h.clockSamples) > 0 {
		best := h.clockSamples[0]
		for _, s := range h.clockSamples[1:] {
			if s.rtt < best.rtt {
				best = s
			}
		}
		clockOff = best.offset
		hasClock = true
	}
	h.mu.Unlock()

	msg := struct {
		Type        string     `json:"t"`
		Phone       PhoneState `json:"phone"`
		ClockOffset float64    `json:"clockOffset"`
		HasClock    bool       `json:"hasClock"`
	}{
		Type:        "phone",
		Phone:       phone,
		ClockOffset: clockOff,
		HasClock:    hasClock,
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, false
	}
	return b, true
}

func (h *Hub) broadcastRelayPhone() {
	b, ok := h.buildRelayPhoneMsg()
	if !ok {
		return
	}
	h.broadcastRelayText(b)
}

func (h *Hub) applyRemoteCamSet(patch map[string]json.RawMessage, track map[string]any) {
	camPatch := filterCameraPatch(patch)
	if len(camPatch) == 0 && track == nil {
		return
	}

	h.mu.Lock()
	prev := h.cfg.Settings.Clone()
	next := prev.Clone()
	if len(camPatch) > 0 {
		if _, err := next.Patch(camPatch); err != nil {
			h.mu.Unlock()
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
	if len(camPatch) > 0 && h.cfg.Dir != "" {
		_ = h.cfg.Save()
	}
	sess := h.cam
	h.mu.Unlock()

	if sess != nil {
		_ = sess.conn.WriteJSON(struct {
			Type     string `json:"t"`
			Settings any    `json:"settings"`
		}{Type: "settings", Settings: next})
	}
	h.NotifyChange()
}

// ServeRelay streams encoded camera access units (/ws/relay) and bidirectional phone telemetry/controls
// to authenticated PC pull clients so a local Linux machine can feed /dev/video10 directly from a
// cloud/Railway kaxcam instance without re-encoding or self-signed TLS prompts.
func (h *Hub) ServeRelay(w http.ResponseWriter, r *http.Request) {
	conn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	conn.SetReadLimit(256 << 10)

	rc := &relayClient{
		conn:   conn,
		sendCh: make(chan relayFrame, relaySendQueueCap),
		done:   make(chan struct{}),
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = conn.Close(ws.CloseGoingAway, "shutting down")
		return
	}
	h.relayClients[rc] = struct{}{}
	initCfg := slices.Clone(h.lastCamConfig)
	h.mu.Unlock()

	if phonePayload, ok := h.buildRelayPhoneMsg(); ok {
		rc.sendCh <- relayFrame{op: ws.OpText, data: phonePayload}
	}
	if len(initCfg) > 0 {
		rc.sendCh <- relayFrame{op: ws.OpText, data: initCfg}
		h.RequestKey()
	}

	go rc.writeLoop()

	defer func() {
		h.mu.Lock()
		delete(h.relayClients, rc)
		h.mu.Unlock()
		close(rc.done)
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
		var msg struct {
			T     string                     `json:"t"`
			TS    float64                    `json:"ts"`
			Patch map[string]json.RawMessage `json:"patch"`
			Track map[string]any             `json:"track"`
		}
		if err := json.Unmarshal(payload, &msg); err != nil {
			continue
		}
		switch msg.T {
		case "key":
			h.RequestKey()
		case "ping":
			nowMs := float64(time.Now().UnixNano()) / 1e6
			pong, err := json.Marshal(struct {
				Type string  `json:"t"`
				TS   float64 `json:"ts"`
				Now  float64 `json:"now"`
			}{Type: "pong", TS: msg.TS, Now: nowMs})
			if err == nil {
				rc.enqueueControl(pong)
			}
		case "set":
			h.applyRemoteCamSet(msg.Patch, msg.Track)
		}
	}
}

func (rc *relayClient) enqueueControl(data []byte) {
	select {
	case rc.sendCh <- relayFrame{op: ws.OpText, data: data}:
	default:
		select {
		case <-rc.sendCh:
		default:
		}
		select {
		case rc.sendCh <- relayFrame{op: ws.OpText, data: data}:
		default:
		}
	}
}

func (rc *relayClient) writeLoop() {
	for {
		select {
		case <-rc.done:
			return
		case f := <-rc.sendCh:
			var err error
			if f.op == ws.OpBinary {
				err = rc.conn.WriteBinary(f.data)
			} else {
				err = rc.conn.WriteText(f.data)
			}
			if err != nil {
				return
			}
		}
	}
}

func (h *Hub) broadcastRelayText(data []byte) {
	if len(data) == 0 {
		return
	}
	h.mu.Lock()
	if len(h.relayClients) == 0 {
		h.mu.Unlock()
		return
	}
	relays := make([]*relayClient, 0, len(h.relayClients))
	for rc := range h.relayClients {
		relays = append(relays, rc)
	}
	h.mu.Unlock()

	for _, rc := range relays {
		rc.enqueueControl(data)
	}
}

func (h *Hub) broadcastRelayBinary(payload []byte) {
	h.mu.Lock()
	if len(h.relayClients) == 0 {
		h.mu.Unlock()
		return
	}
	relays := make([]*relayClient, 0, len(h.relayClients))
	for rc := range h.relayClients {
		relays = append(relays, rc)
	}
	h.mu.Unlock()

	cp := slices.Clone(payload)
	resyncMsg := []byte(`{"t":"resync"}`)
	needKey := false
	for _, rc := range relays {
		select {
		case rc.sendCh <- relayFrame{op: ws.OpBinary, data: cp}:
		default:
			for {
				select {
				case <-rc.sendCh:
				default:
					goto drained
				}
			}
		drained:
			rc.enqueueControl(resyncMsg)
			needKey = true
		}
	}
	if needKey {
		h.RequestKey()
	}
}

// RelayTarget holds a resolved WebSocket relay endpoint, bearer/query token, and public /cam URL.
type RelayTarget struct {
	WSURL  string
	CamURL string
	Token  string
}

// ParseRelayURL converts a dashboard/cam/ws URL (e.g. https://app.up.railway.app#k=TOKEN)
// into the canonical /ws/relay WebSocket URL and companion /cam#k=TOKEN URL.
func ParseRelayURL(raw string, fallbackToken string) (RelayTarget, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return RelayTarget{}, fmt.Errorf("pull: invalid url: %w", err)
	}

	httpScheme := "https"
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		u.Scheme = "wss"
		httpScheme = "https"
	case "http", "ws":
		u.Scheme = "ws"
		httpScheme = "http"
	default:
		return RelayTarget{}, fmt.Errorf("pull: unsupported url scheme %q (use https:// or wss://)", u.Scheme)
	}
	if u.Host == "" {
		return RelayTarget{}, fmt.Errorf("pull: missing host in %q", raw)
	}

	tok := ""
	if u.Fragment != "" {
		if fragVals, err := url.ParseQuery(u.Fragment); err == nil {
			tok = fragVals.Get("k")
		}
		u.Fragment = ""
	}
	q := u.Query()
	if qTok := q.Get("k"); qTok != "" {
		tok = qTok
	}
	if tok == "" {
		tok = strings.TrimSpace(fallbackToken)
	}
	if tok != "" {
		q.Set("k", tok)
	}
	u.RawQuery = q.Encode()

	cleanPath := strings.TrimRight(u.Path, "/")
	camPath := "/cam"
	if strings.HasPrefix(cleanPath, "/r/") {
		parts := strings.Split(strings.Trim(cleanPath, "/"), "/")
		if len(parts) < 2 || !IsValidRoomID(parts[1]) {
			return RelayTarget{}, fmt.Errorf("pull: invalid room path %q", u.Path)
		}
		roomID := parts[1]
		u.Path = "/r/" + roomID + "/ws/relay"
		camPath = "/r/" + roomID + "/cam"
	} else if cleanPath == "" || cleanPath == "/cam" {
		u.Path = "/ws/relay"
	}

	camU := url.URL{
		Scheme: httpScheme,
		Host:   u.Host,
		Path:   camPath,
	}
	if tok != "" {
		camU.Fragment = "k=" + tok
	}

	return RelayTarget{
		WSURL:  u.String(),
		CamURL: camU.String(),
		Token:  tok,
	}, nil
}

// PullBridge connects outbound to a remote /ws/relay endpoint, feeds the local Pipeline,
// and synchronizes remote PhoneState + camera controls with the local Hub.
type PullBridge struct {
	target RelayTarget
	pipe   Pipeline
	logger *slog.Logger

	mu           sync.Mutex
	hub          *Hub
	conn         *ws.Conn
	clockSamples []clockSample
}

// NewPullBridge validates rawURL and constructs a PullBridge.
func NewPullBridge(rawURL, fallbackToken string, pipe Pipeline, logger *slog.Logger) (*PullBridge, error) {
	if logger == nil {
		logger = slog.Default()
	}
	target, err := ParseRelayURL(rawURL, fallbackToken)
	if err != nil {
		return nil, err
	}
	return &PullBridge{
		target: target,
		pipe:   pipe,
		logger: logger,
	}, nil
}

// CamURL returns the public /cam#k=TOKEN URL corresponding to this relay target.
func (b *PullBridge) CamURL() string {
	return b.target.CamURL
}

func (b *PullBridge) setHub(h *Hub) {
	b.mu.Lock()
	b.hub = h
	b.mu.Unlock()
}

// ClockOffset returns the minimum-RTT clock offset (relayServerMs - localMs).
func (b *PullBridge) ClockOffset() (float64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.clockSamples) == 0 {
		return 0, false
	}
	best := b.clockSamples[0]
	for _, s := range b.clockSamples[1:] {
		if s.rtt < best.rtt {
			best = s
		}
	}
	return best.offset, true
}

// RequestKey forwards a keyframe request to the remote relay server if connected.
func (b *PullBridge) RequestKey() {
	b.mu.Lock()
	conn := b.conn
	b.mu.Unlock()
	if conn == nil {
		return
	}
	_ = conn.WriteJSON(struct {
		Type string `json:"t"`
	}{Type: "key"})
}

// ForwardSet sends camera settings/track updates to the remote relay server.
func (b *PullBridge) ForwardSet(patch map[string]json.RawMessage, track map[string]any) {
	b.mu.Lock()
	conn := b.conn
	b.mu.Unlock()
	if conn == nil {
		return
	}
	_ = conn.WriteJSON(struct {
		Type  string                     `json:"t"`
		Patch map[string]json.RawMessage `json:"patch,omitempty"`
		Track map[string]any             `json:"track,omitempty"`
	}{
		Type:  "set",
		Patch: patch,
		Track: track,
	})
}

// Run maintains the outbound WebSocket relay connection with exponential backoff until ctx is canceled.
func (b *PullBridge) Run(ctx context.Context) {
	backoffs := []time.Duration{
		250 * time.Millisecond,
		500 * time.Millisecond,
		1000 * time.Millisecond,
		2000 * time.Millisecond,
	}
	attempt := 0

	for {
		if ctx.Err() != nil {
			return
		}

		opened, err := b.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if opened {
			attempt = 0
		}
		delay := backoffs[min(attempt, len(backoffs)-1)]
		attempt++
		if err != nil {
			b.logger.Warn("pull: desconectado do relay; reconectando", "err", err, "backoff", delay)
		}

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (b *PullBridge) sendPing(conn *ws.Conn) error {
	ts := float64(time.Now().UnixNano()) / 1e6
	return conn.WriteJSON(struct {
		Type string  `json:"t"`
		TS   float64 `json:"ts"`
	}{Type: "ping", TS: ts})
}

func (b *PullBridge) runOnce(ctx context.Context) (bool, error) {
	headers := make(http.Header)
	if b.target.Token != "" {
		headers.Set("Authorization", "Bearer "+b.target.Token)
	}

	dialCtx, cancelDial := context.WithTimeout(ctx, 10*time.Second)
	conn, err := ws.Dial(dialCtx, b.target.WSURL, headers)
	cancelDial()
	if err != nil {
		return false, err
	}
	conn.SetReadLimit(defaultCamReadLimit)
	_ = conn.SetReadDeadline(time.Now().Add(pullReadTimeout))

	b.mu.Lock()
	b.conn = conn
	b.clockSamples = nil
	b.mu.Unlock()

	b.logger.Info("pull: conectado ao relay remoto")
	_ = b.sendPing(conn)

	stopPing := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close(ws.CloseGoingAway, "shutting down")
		case <-stopPing:
		}
	}()

	go func() {
		ticker := time.NewTicker(pullPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopPing:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := b.sendPing(conn); err != nil {
					return
				}
			}
		}
	}()

	needKey := true
	lastKeyReq := time.Time{}
	seenPhoneMsg := false

	defer func() {
		close(stopPing)
		b.mu.Lock()
		if b.conn == conn {
			b.conn = nil
			b.clockSamples = nil
		}
		h := b.hub
		b.mu.Unlock()
		if h != nil {
			h.setRemotePhoneState(emptyPhoneState(), 0, false)
		}
		_ = conn.Close(ws.CloseNormalClosure, "")
	}()

	for {
		op, payload, err := conn.Read()
		if err != nil {
			return true, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(pullReadTimeout))

		switch op {
		case ws.OpText:
			var env struct {
				T string `json:"t"`
			}
			if err := json.Unmarshal(payload, &env); err != nil {
				continue
			}
			switch env.T {
			case "phone":
				var msg struct {
					Phone       relayPhoneWire `json:"phone"`
					ClockOffset float64        `json:"clockOffset"`
					HasClock    bool           `json:"hasClock"`
				}
				if err := json.Unmarshal(payload, &msg); err != nil {
					continue
				}
				seenPhoneMsg = true
				ps := decodeRelayPhone(msg.Phone)
				b.mu.Lock()
				h := b.hub
				b.mu.Unlock()
				if h != nil {
					h.setRemotePhoneState(ps, msg.ClockOffset, msg.HasClock)
				}

			case "pong":
				var msg struct {
					TS  float64 `json:"ts"`
					Now float64 `json:"now"`
				}
				if err := json.Unmarshal(payload, &msg); err != nil || msg.TS <= 0 || msg.Now <= 0 {
					continue
				}
				nowLocal := float64(time.Now().UnixNano()) / 1e6
				rtt := nowLocal - msg.TS
				if rtt >= 0 && rtt <= 30_000 {
					offset := msg.Now - (msg.TS + rtt/2)
					b.mu.Lock()
					b.clockSamples = append(b.clockSamples, clockSample{rtt: rtt, offset: offset})
					if len(b.clockSamples) > clockSampleWindow {
						copy(b.clockSamples, b.clockSamples[len(b.clockSamples)-clockSampleWindow:])
						b.clockSamples = b.clockSamples[:clockSampleWindow]
					}
					b.mu.Unlock()
				}

			case "config":
				var msg struct {
					Codec   string `json:"codec"`
					W       int    `json:"w"`
					H       int    `json:"h"`
					FPS     int    `json:"fps"`
					Bitrate int    `json:"bitrate"`
				}
				if err := json.Unmarshal(payload, &msg); err != nil {
					continue
				}
				if !slices.Contains([]string{"h264", "vp9", "vp8"}, msg.Codec) || msg.W <= 0 || msg.H <= 0 {
					continue
				}
				if msg.FPS <= 0 {
					msg.FPS = 30
				}
				needKey = true
				lastKeyReq = time.Time{}
				b.mu.Lock()
				h := b.hub
				b.mu.Unlock()
				localCam := h != nil && h.HasLocalCam()
				if b.pipe != nil && !localCam {
					if err := b.pipe.Configure(pipeline.StreamCfg{
						Codec: msg.Codec,
						W:     msg.W,
						H:     msg.H,
						FPS:   msg.FPS,
					}); err != nil {
						b.logger.Warn("pull: falha ao configurar pipeline", "err", err)
					}
				}
				if !seenPhoneMsg {
					b.setFallbackActivePhone()
				}

			case "resync":
				needKey = true
				b.RequestKey()
			}

		case ws.OpBinary:
			if len(payload) < 10 {
				continue
			}
			key := payload[0]&0x01 != 0
			captureMs := math.Float64frombits(binary.BigEndian.Uint64(payload[1:9]))
			au := payload[9:]

			if needKey {
				if !key {
					if time.Since(lastKeyReq) >= camKeyRequestThrottle {
						lastKeyReq = time.Now()
						b.RequestKey()
					}
					continue
				}
				needKey = false
			}
			if !seenPhoneMsg {
				b.setFallbackActivePhone()
			}
			b.mu.Lock()
			h := b.hub
			b.mu.Unlock()
			if b.pipe != nil && (h == nil || !h.HasLocalCam()) {
				b.pipe.Feed(key, captureMs, au)
			}
		}
	}
}

func (b *PullBridge) setFallbackActivePhone() {
	b.mu.Lock()
	h := b.hub
	b.mu.Unlock()
	if h == nil {
		return
	}
	ps := emptyPhoneState()
	ps.Connected = true
	ps.Via = "cloud"
	h.setRemotePhoneState(ps, 0, false)
}

func decodeRelayPhone(w relayPhoneWire) PhoneState {
	ps := emptyPhoneState()
	ps.Connected = w.Connected
	if w.Connected {
		ps.Via = "cloud"
	} else {
		ps.Via = w.Via
	}
	ps.Remote = w.Remote
	ps.UA = w.UA
	if w.Cameras != nil {
		ps.Cameras = w.Cameras
	}
	if w.Caps != nil {
		ps.Caps = w.Caps
	}
	if w.Current != nil {
		ps.Current = w.Current
	}
	trimmed := strings.TrimSpace(string(w.Stats))
	if len(trimmed) > 2 && trimmed != "null" {
		var st PhoneStats
		if err := json.Unmarshal(w.Stats, &st); err == nil {
			ps.Stats = &st
		}
	}
	return ps
}
