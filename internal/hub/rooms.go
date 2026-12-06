package hub

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Kaxcav/kaxcam/internal/config"
)

const (
	roomSaltPrefix     = "kaxcam-room-v1:"
	roomIDHexLen       = 24 // 96 bits (12 bytes) hex-encoded
	defaultMaxRooms    = 32
	defaultMaxRoomConn = 4
	defaultRoomIdleTTL = 5 * time.Minute
	minRoomSecretLen   = 22
	maxRoomSecretLen   = 256
)

// ErrTooManyRooms is returned when the active room cap is reached.
var ErrTooManyRooms = errors.New("rooms: active room limit reached")

// ErrRoomConnLimit is returned when a single room exceeds its concurrent socket cap.
var ErrRoomConnLimit = errors.New("rooms: room connection limit reached")

// RoomID derives the deterministic 24-hex-char public room identifier from a secret token.
func RoomID(secret string) string {
	sum := sha256.Sum256([]byte(roomSaltPrefix + secret))
	return hex.EncodeToString(sum[:12])
}

// IsValidRoomID reports whether id is a 24-character lowercase hex string.
func IsValidRoomID(id string) bool {
	if len(id) != roomIDHexLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// VerifyRoomRequest extracts the bearer/query token from r and verifies in constant time
// that RoomID(secret) equals roomID.
func VerifyRoomRequest(r *http.Request, roomID string) (string, bool) {
	if !IsValidRoomID(roomID) {
		return "", false
	}
	secret := strings.TrimSpace(r.URL.Query().Get("k"))
	if secret == "" {
		const prefix = "Bearer "
		hdr := r.Header.Get("Authorization")
		if len(hdr) > len(prefix) && strings.EqualFold(hdr[:len(prefix)], prefix) {
			secret = strings.TrimSpace(hdr[len(prefix):])
		}
	}
	if len(secret) < minRoomSecretLen || len(secret) > maxRoomSecretLen {
		return "", false
	}
	derived := RoomID(secret)
	if subtle.ConstantTimeCompare([]byte(derived), []byte(roomID)) != 1 {
		return "", false
	}
	return secret, true
}

// BuildCloudRoomRelayURL builds `https://host/r/<RoomID(secret)>#k=<secret>`.
func BuildCloudRoomRelayURL(baseURL, secret string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" || secret == "" {
		return ""
	}
	return base + "/r/" + RoomID(secret) + "#k=" + secret
}

// RoomOptions configures a RoomRegistry.
type RoomOptions struct {
	MaxRooms        int
	MaxConnsPerRoom int
	IdleTTL         time.Duration
	Version         string
	Logger          *slog.Logger
}

type roomEntry struct {
	id          string
	hub         *Hub
	activeConns int
	lastActive  time.Time
}

// RoomRegistry manages isolated stateless relay rooms (/r/{room}/*) without spawning ffmpeg.
type RoomRegistry struct {
	maxRooms int
	maxConns int
	idleTTL  time.Duration
	version  string
	logger   *slog.Logger

	mu        sync.Mutex
	rooms     map[string]*roomEntry
	closed    bool
	stopCh    chan struct{}
	reapDone  chan struct{}
	closeOnce sync.Once
}

// NewRoomRegistry creates a RoomRegistry and starts background idle room eviction.
func NewRoomRegistry(opts RoomOptions) *RoomRegistry {
	if opts.MaxRooms <= 0 {
		opts.MaxRooms = defaultMaxRooms
	}
	if opts.MaxConnsPerRoom <= 0 {
		opts.MaxConnsPerRoom = defaultMaxRoomConn
	}
	if opts.IdleTTL <= 0 {
		opts.IdleTTL = defaultRoomIdleTTL
	}
	if opts.Version == "" {
		opts.Version = "0.2.0"
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	rr := &RoomRegistry{
		maxRooms: opts.MaxRooms,
		maxConns: opts.MaxConnsPerRoom,
		idleTTL:  opts.IdleTTL,
		version:  opts.Version,
		logger:   opts.Logger,
		rooms:    make(map[string]*roomEntry),
		stopCh:   make(chan struct{}),
		reapDone: make(chan struct{}),
	}
	go rr.reapLoop()
	return rr
}

// ActiveRoomCount returns the current number of allocated rooms (for metrics/tests).
func (rr *RoomRegistry) ActiveRoomCount() int {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return len(rr.rooms)
}

func (rr *RoomRegistry) acquire(roomID, secret string, now time.Time) (*Hub, func(), error) {
	rr.mu.Lock()
	if rr.closed {
		rr.mu.Unlock()
		return nil, nil, errors.New("rooms: registry closed")
	}

	var evicted []*Hub
	for id, entry := range rr.rooms {
		if entry.activeConns == 0 && now.Sub(entry.lastActive) >= rr.idleTTL {
			evicted = append(evicted, entry.hub)
			delete(rr.rooms, id)
		}
	}

	entry, exists := rr.rooms[roomID]
	if !exists {
		if len(rr.rooms) >= rr.maxRooms {
			rr.mu.Unlock()
			for _, h := range evicted {
				_ = h.Close()
			}
			return nil, nil, ErrTooManyRooms
		}
		roomHub := New(Options{
			Config: &config.Config{
				Token:    secret,
				Settings: config.DefaultSettings(),
			},
			Version: rr.version,
			Logger:  rr.logger.With("room", roomID[:8]),
		})
		entry = &roomEntry{
			id:         roomID,
			hub:        roomHub,
			lastActive: now,
		}
		rr.rooms[roomID] = entry
	}

	if entry.activeConns >= rr.maxConns {
		rr.mu.Unlock()
		for _, h := range evicted {
			_ = h.Close()
		}
		return nil, nil, ErrRoomConnLimit
	}

	entry.activeConns++
	entry.lastActive = now
	h := entry.hub
	rr.mu.Unlock()

	for _, eh := range evicted {
		_ = eh.Close()
	}

	var relOnce sync.Once
	release := func() {
		relOnce.Do(func() {
			rr.mu.Lock()
			if cur, ok := rr.rooms[roomID]; ok && cur == entry {
				cur.activeConns--
				cur.lastActive = time.Now()
			}
			rr.mu.Unlock()
		})
	}
	return h, release, nil
}

// ServeRoom handles an authenticated WebSocket endpoint ("cam" | "ctl" | "relay") for roomID.
func (rr *RoomRegistry) ServeRoom(w http.ResponseWriter, r *http.Request, roomID, endpoint string) {
	switch endpoint {
	case "cam", "ctl", "relay":
	default:
		http.NotFound(w, r)
		return
	}

	secret, ok := VerifyRoomRequest(r, roomID)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	roomHub, release, err := rr.acquire(roomID, secret, time.Now())
	if err != nil {
		if errors.Is(err, ErrTooManyRooms) {
			http.Error(w, "room capacity reached", http.StatusServiceUnavailable)
			return
		}
		if errors.Is(err, ErrRoomConnLimit) {
			http.Error(w, "too many room connections", http.StatusTooManyRequests)
			return
		}
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	defer release()

	switch endpoint {
	case "cam":
		roomHub.ServeCam(w, r)
	case "ctl":
		roomHub.ServeCtl(w, r)
	case "relay":
		roomHub.ServeRelay(w, r)
	}
}

// EvictIdle removes and closes rooms that have had zero connections for at least idleTTL.
func (rr *RoomRegistry) EvictIdle(now time.Time) int {
	rr.mu.Lock()
	var evicted []*Hub
	for id, entry := range rr.rooms {
		if entry.activeConns == 0 && now.Sub(entry.lastActive) >= rr.idleTTL {
			evicted = append(evicted, entry.hub)
			delete(rr.rooms, id)
		}
	}
	rr.mu.Unlock()

	for _, h := range evicted {
		_ = h.Close()
	}
	return len(evicted)
}

func (rr *RoomRegistry) reapLoop() {
	defer close(rr.reapDone)
	interval := min(rr.idleTTL/2, time.Minute)
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-rr.stopCh:
			return
		case now := <-ticker.C:
			rr.EvictIdle(now)
		}
	}
}

// Close shuts down all active rooms and stops the reaper goroutine.
func (rr *RoomRegistry) Close() error {
	rr.closeOnce.Do(func() {
		rr.mu.Lock()
		rr.closed = true
		hubs := make([]*Hub, 0, len(rr.rooms))
		for id, entry := range rr.rooms {
			hubs = append(hubs, entry.hub)
			delete(rr.rooms, id)
		}
		rr.mu.Unlock()

		close(rr.stopCh)
		for _, h := range hubs {
			_ = h.Close()
		}
	})
	<-rr.reapDone
	return nil
}
