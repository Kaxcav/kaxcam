package hub

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Kaxcav/kaxcam/internal/auth"
	"github.com/Kaxcav/kaxcam/internal/config"
	"github.com/Kaxcav/kaxcam/internal/ws"
)

func TestRoomIsolationAuthAndZeroConflict(t *testing.T) {
	const (
		ownerTok = "owner-root-secret-token-256-bits-ok"
		friendA  = "friend-a-secret-token-256-bits-valid"
		friendB  = "friend-b-secret-token-256-bits-valid"
	)

	ownerPipe := &recordingPipeline{}
	ownerHub := New(Options{
		Config:   &config.Config{Token: ownerTok, Settings: config.DefaultSettings()},
		Pipeline: ownerPipe,
	})
	defer ownerHub.Close()

	rooms := NewRoomRegistry(RoomOptions{
		MaxRooms:        4,
		MaxConnsPerRoom: 4,
		IdleTTL:         5 * time.Second,
	})
	defer rooms.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws/cam", func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "198.51.100.1:40000"
		if !auth.Check(r, ownerTok) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ownerHub.ServeCam(w, r)
	})
	mux.HandleFunc("GET /r/{room}/ws/{endpoint}", func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "198.51.100.2:40001"
		rooms.ServeRoom(w, r, r.PathValue("room"), r.PathValue("endpoint"))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Connect owner phone to root /ws/cam.
	ownerCam, err := ws.Dial(ctx, "ws"+srv.URL[4:]+"/ws/cam?k="+ownerTok, nil)
	if err != nil {
		t.Fatalf("dial owner cam: %v", err)
	}
	defer ownerCam.Close(ws.CloseNormalClosure, "")
	_ = ownerCam.WriteJSON(map[string]any{"t": "hello", "ua": "OwnerPhone", "cameras": []any{}})

	// 2. Wrong secret against Friend A's room must fail with HTTP 401.
	roomA := RoomID(friendA)
	if _, err := ws.Dial(ctx, fmt.Sprintf("ws%s/r/%s/ws/relay?k=%s", srv.URL[4:], roomA, friendB), nil); err == nil {
		t.Fatalf("expected 401 when dialing roomA with friendB secret")
	}

	// 3. Connect Friend A's PC PullBridge + Friend B's PC PullBridge simultaneously.
	pipeA := &recordingPipeline{}
	hubA := New(Options{Config: &config.Config{Token: friendA, Settings: config.DefaultSettings()}, Pipeline: pipeA})
	defer hubA.Close()
	bridgeA, err := NewPullBridge(BuildCloudRoomRelayURL(srv.URL, friendA), "", pipeA, nil)
	if err != nil {
		t.Fatalf("NewPullBridge A: %v", err)
	}
	hubA.SetPullBridge(bridgeA)
	if wantCam := srv.URL + "/r/" + roomA + "/cam#k=" + friendA; bridgeA.CamURL() != wantCam {
		t.Fatalf("CamURL = %q, want %q", bridgeA.CamURL(), wantCam)
	}

	pipeB := &recordingPipeline{}
	hubB := New(Options{Config: &config.Config{Token: friendB, Settings: config.DefaultSettings()}, Pipeline: pipeB})
	defer hubB.Close()
	bridgeB, err := NewPullBridge(BuildCloudRoomRelayURL(srv.URL, friendB), "", pipeB, nil)
	if err != nil {
		t.Fatalf("NewPullBridge B: %v", err)
	}
	hubB.SetPullBridge(bridgeB)

	pullCtx, cancelPull := context.WithCancel(ctx)
	doneA, doneB := make(chan struct{}), make(chan struct{})
	go func() { defer close(doneA); bridgeA.Run(pullCtx) }()
	go func() { defer close(doneB); bridgeB.Run(pullCtx) }()
	defer func() {
		cancelPull()
		<-doneA
		<-doneB
	}()

	// Wait until both PullBridges have connected to their respective rooms.
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		if rooms.ActiveRoomCount() == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rooms.ActiveRoomCount() != 2 {
		t.Fatalf("expected 2 active rooms from PullBridges, got %d", rooms.ActiveRoomCount())
	}

	// 4. Connect Friend A's phone to /r/{roomA}/ws/cam and stream a keyframe.
	camA, err := ws.Dial(ctx, fmt.Sprintf("ws%s/r/%s/ws/cam?k=%s", srv.URL[4:], roomA, friendA), nil)
	if err != nil {
		t.Fatalf("dial camA: %v", err)
	}
	defer camA.Close(ws.CloseNormalClosure, "")

	_ = camA.WriteJSON(map[string]any{
		"t": "hello", "ua": "FriendAPhone",
		"cameras": []map[string]any{{"id": "camA0", "label": "FriendA Main", "facing": "environment"}},
	})
	_ = camA.WriteJSON(map[string]any{"t": "config", "codec": "h264", "w": 2560, "h": 1440, "fps": 30, "bitrate": 12000000})

	// Wait until bridgeA receives the relayed stream config before sending the single keyframe.
	cfgDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(cfgDeadline) {
		pipeA.mu.Lock()
		nCfg := len(pipeA.cfgs)
		pipeA.mu.Unlock()
		if nCfg > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	pktA := make([]byte, 9+4)
	pktA[0] = 0x01
	binary.BigEndian.PutUint64(pktA[1:9], math.Float64bits(999.0))
	copy(pktA[9:], []byte{0xAA, 0xBB, 0xCC, 0xDD})
	if err := camA.WriteBinary(pktA); err != nil {
		t.Fatalf("camA write binary: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pipeA.mu.Lock()
		got := len(pipeA.frames)
		pipeA.mu.Unlock()
		if got > 0 && hubA.StateSnapshot().Phone.UA == "FriendAPhone" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Verify Friend A got its video & phone state, while Friend B and Owner got ZERO cross-talk!
	pipeA.mu.Lock()
	nA := len(pipeA.frames)
	pipeA.mu.Unlock()
	if nA != 1 {
		t.Fatalf("pipeA frames = %d, want 1", nA)
	}
	pipeB.mu.Lock()
	nB := len(pipeB.frames)
	pipeB.mu.Unlock()
	if nB != 0 {
		t.Fatalf("cross-talk: pipeB received %d frames from Friend A!", nB)
	}
	ownerPipe.mu.Lock()
	nOwner := len(ownerPipe.frames)
	ownerPipe.mu.Unlock()
	if nOwner != 0 || !ownerHub.StateSnapshot().Phone.Connected || ownerHub.StateSnapshot().Phone.UA != "OwnerPhone" {
		t.Fatalf("owner session disrupted: connected=%v ua=%q frames=%d",
			ownerHub.StateSnapshot().Phone.Connected, ownerHub.StateSnapshot().Phone.UA, nOwner)
	}

	// 5. Verify ForwardSet from Friend A's PC reaches Friend A's phone.
	bridgeA.ForwardSet(map[string]json.RawMessage{"fps": json.RawMessage(`60`)}, map[string]any{"iso": 800})
	_ = camA.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		op, msg, err := camA.Read()
		if err != nil {
			t.Fatalf("camA read settings: %v", err)
		}
		if op != ws.OpText {
			continue
		}
		var env struct {
			T        string          `json:"t"`
			Settings config.Settings `json:"settings"`
		}
		if json.Unmarshal(msg, &env) == nil && env.T == "settings" && env.Settings.FPS == 60 {
			break
		}
	}
}

func TestRoomCapacityAndIdleEviction(t *testing.T) {
	rooms := NewRoomRegistry(RoomOptions{
		MaxRooms:        2,
		MaxConnsPerRoom: 2,
		IdleTTL:         50 * time.Millisecond,
	})
	defer rooms.Close()

	s1 := "secret-room-one-0123456789"
	s2 := "secret-room-two-0123456789"
	s3 := "secret-room-three-01234567"

	now := time.Now()
	_, rel1, err := rooms.acquire(RoomID(s1), s1, now)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	_, rel2, err := rooms.acquire(RoomID(s2), s2, now)
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}

	// 3rd room while 2 are active must fail with ErrTooManyRooms.
	if _, _, err := rooms.acquire(RoomID(s3), s3, now); err != ErrTooManyRooms {
		t.Fatalf("expected ErrTooManyRooms, got %v", err)
	}

	// Per-room connection cap (MaxConnsPerRoom == 2) must return ErrRoomConnLimit on 3rd conn in room 1.
	_, rel1b, err := rooms.acquire(RoomID(s1), s1, now)
	if err != nil {
		t.Fatalf("acquire 1b: %v", err)
	}
	if _, _, err := rooms.acquire(RoomID(s1), s1, now); err != ErrRoomConnLimit {
		t.Fatalf("expected ErrRoomConnLimit, got %v", err)
	}
	rel1b()

	rel1()
	rel2()

	// Short secret (< 22 chars) must fail VerifyRoomRequest.
	shortSec := "123456789012345678901" // 21 chars
	reqShort := httptest.NewRequest(http.MethodGet, "/r/"+RoomID(shortSec)+"/ws/relay?k="+shortSec, nil)
	if _, ok := VerifyRoomRequest(reqShort, RoomID(shortSec)); ok {
		t.Fatal("VerifyRoomRequest accepted 21-char secret (< 22 minimum)")
	}

	// Invalid endpoint must return 404 without allocating a room slot.
	rooms.EvictIdle(now.Add(100 * time.Millisecond))
	rec404 := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodGet, "/r/"+RoomID(s3)+"/ws/bogus?k="+s3, nil)
	rooms.ServeRoom(rec404, req404, RoomID(s3), "bogus")
	if rec404.Code != http.StatusNotFound || rooms.ActiveRoomCount() != 0 {
		t.Fatalf("invalid endpoint status=%d rooms=%d, want 404 and 0 rooms", rec404.Code, rooms.ActiveRoomCount())
	}

	// HTTP 429 check via ServeRoom when room connection cap is saturated.
	_, hold1, _ := rooms.acquire(RoomID(s3), s3, now.Add(200*time.Millisecond))
	_, hold2, _ := rooms.acquire(RoomID(s3), s3, now.Add(200*time.Millisecond))
	rec429 := httptest.NewRecorder()
	req429 := httptest.NewRequest(http.MethodGet, "/r/"+RoomID(s3)+"/ws/relay?k="+s3, nil)
	rooms.ServeRoom(rec429, req429, RoomID(s3), "relay")
	if rec429.Code != http.StatusTooManyRequests {
		t.Fatalf("saturated room status=%d, want 429", rec429.Code)
	}
	hold1()
	hold2()
	rooms.EvictIdle(now.Add(500 * time.Millisecond))

	// After IdleTTL passes, acquiring room 3 evicts idle rooms and succeeds.
	_, rel3, err := rooms.acquire(RoomID(s3), s3, now.Add(600*time.Millisecond))
	if err != nil {
		t.Fatalf("acquire 3 after idle TTL: %v", err)
	}
	rel3()
	if got := rooms.ActiveRoomCount(); got != 1 {
		t.Fatalf("ActiveRoomCount = %d, want 1", got)
	}
}
