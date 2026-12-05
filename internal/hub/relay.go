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
	pullPingInterval  = 15 * time.Second
	pullReadTimeout   = 35 * time.Second
)

type relayFrame struct {
	op   ws.Opcode
	data []byte
}

type relayClient struct {
	conn   *ws.Conn
	sendCh chan relayFrame
	done   chan struct{}
}

// ServeRelay streams encoded camera access units (/ws/relay) to authenticated PC pull clients
// so a local Linux machine can feed /dev/video10 directly from a cloud/Railway kaxcam instance
// without re-encoding or self-signed TLS prompts.
func (h *Hub) ServeRelay(w http.ResponseWriter, r *http.Request) {
	conn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	conn.SetReadLimit(64 << 10)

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
			T  string  `json:"t"`
			TS float64 `json:"ts"`
		}
		if err := json.Unmarshal(payload, &msg); err != nil {
			continue
		}
		switch msg.T {
		case "key":
			h.RequestKey()
		case "ping":
			pong, err := json.Marshal(struct {
				Type string  `json:"t"`
				TS   float64 `json:"ts"`
			}{Type: "pong", TS: msg.TS})
			if err == nil {
				rc.enqueueControl(pong)
			}
		}
	}
}

func (rc *relayClient) enqueueControl(data []byte) {
	select {
	case rc.sendCh <- relayFrame{op: ws.OpText, data: data}:
	default:
		// Drop one queued frame so control message is never lost.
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
			// Slow relay consumer: drain queued frames, tell client to resync, and ask phone for keyframe.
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

// RelayTarget Holds a resolved WebSocket relay endpoint and bearer/query token.
type RelayTarget struct {
	WSURL string
	Token string
}

// ParseRelayURL converts a dashboard/cam/ws URL (e.g. https://app.up.railway.app#k=TOKEN)
// into the canonical /ws/relay WebSocket URL.
func ParseRelayURL(raw string, fallbackToken string) (RelayTarget, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return RelayTarget{}, fmt.Errorf("pull: invalid url: %w", err)
	}

	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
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

	if u.Path == "" || u.Path == "/" || u.Path == "/cam" {
		u.Path = "/ws/relay"
	}

	return RelayTarget{
		WSURL: u.String(),
		Token: tok,
	}, nil
}

// PullBridge connects outbound to a remote /ws/relay endpoint and feeds the local Pipeline.
type PullBridge struct {
	target RelayTarget
	pipe   Pipeline
	logger *slog.Logger

	mu   sync.Mutex
	conn *ws.Conn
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
	b.mu.Unlock()

	b.logger.Info("pull: conectado ao relay remoto")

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
				ts := float64(time.Now().UnixNano()) / 1e6
				if err := conn.WriteJSON(struct {
					Type string  `json:"t"`
					TS   float64 `json:"ts"`
				}{Type: "ping", TS: ts}); err != nil {
					return
				}
			}
		}
	}()

	needKey := true
	lastKeyReq := time.Time{}

	defer func() {
		close(stopPing)
		b.mu.Lock()
		if b.conn == conn {
			b.conn = nil
		}
		b.mu.Unlock()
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
			var msg struct {
				T       string `json:"t"`
				Codec   string `json:"codec"`
				W       int    `json:"w"`
				H       int    `json:"h"`
				FPS     int    `json:"fps"`
				Bitrate int    `json:"bitrate"`
			}
			if err := json.Unmarshal(payload, &msg); err != nil {
				continue
			}
			switch msg.T {
			case "config":
				if !slices.Contains([]string{"h264", "vp9", "vp8"}, msg.Codec) || msg.W <= 0 || msg.H <= 0 {
					continue
				}
				if msg.FPS <= 0 {
					msg.FPS = 30
				}
				needKey = true
				lastKeyReq = time.Time{}
				if b.pipe != nil {
					if err := b.pipe.Configure(pipeline.StreamCfg{
						Codec: msg.Codec,
						W:     msg.W,
						H:     msg.H,
						FPS:   msg.FPS,
					}); err != nil {
						b.logger.Warn("pull: falha ao configurar pipeline", "err", err)
					}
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
			if b.pipe != nil {
				b.pipe.Feed(key, captureMs, au)
			}
		}
	}
}
