package ws

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type testClient struct {
	conn net.Conn
	br   *bufio.Reader
	bw   *bufio.Writer
}

func dialTestWS(t *testing.T, url string) *testClient {
	t.Helper()
	addr := strings.TrimPrefix(url, "http://")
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
	req := fmt.Sprintf("GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: keep-alive, Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", addr, key)
	if _, err := bw.WriteString(req); err != nil {
		t.Fatalf("write upgrade: %v", err)
	}
	if err := bw.Flush(); err != nil {
		t.Fatalf("flush upgrade: %v", err)
	}

	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read handshake response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101, got %d", resp.StatusCode)
	}
	wantAccept := computeAcceptKey(key)
	if got := resp.Header.Get("Sec-WebSocket-Accept"); got != wantAccept {
		t.Fatalf("Sec-WebSocket-Accept = %q, want %q", got, wantAccept)
	}

	return &testClient{conn: conn, br: br, bw: bw}
}

func (c *testClient) writeFrame(fin bool, rsv byte, op Opcode, masked bool, payload []byte) error {
	var hdr [14]byte
	b0 := byte(op) & 0x0F
	if fin {
		b0 |= 0x80
	}
	b0 |= (rsv & 0x07) << 4
	hdr[0] = b0

	n := len(payload)
	idx := 2
	switch {
	case n <= 125:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}
	if masked {
		hdr[1] |= 0x80
	}

	if _, err := c.bw.Write(hdr[:idx]); err != nil {
		return err
	}
	if masked {
		mask := [4]byte{0x12, 0x34, 0x56, 0x78}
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
	} else if n > 0 {
		if _, err := c.bw.Write(payload); err != nil {
			return err
		}
	}
	return c.bw.Flush()
}

func (c *testClient) readFrame() (fin bool, op Opcode, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin = hdr[0]&0x80 != 0
	op = Opcode(hdr[0] & 0x0F)
	if hdr[1]&0x80 != 0 {
		return false, 0, nil, errors.New("server frame unexpectedly masked")
	}
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	payload = make([]byte, int(length))
	if length > 0 {
		if _, err = io.ReadFull(c.br, payload); err != nil {
			return false, 0, nil, err
		}
	}
	return fin, op, payload, nil
}

func startTestServer(t *testing.T, handler func(*Conn)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Upgrade(w, r)
		if err != nil {
			return
		}
		handler(c)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHandshakeValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = Upgrade(w, r)
	}))
	defer srv.Close()

	tests := []struct {
		name   string
		method string
		hdrs   map[string]string
		want   int
	}{
		{
			name:   "missing key",
			method: http.MethodGet,
			hdrs:   map[string]string{"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Version": "13"},
			want:   http.StatusBadRequest,
		},
		{
			name:   "wrong version",
			method: http.MethodGet,
			hdrs:   map[string]string{"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Version": "12", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="},
			want:   http.StatusBadRequest,
		},
		{
			name:   "wrong method",
			method: http.MethodPost,
			hdrs:   map[string]string{"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="},
			want:   http.StatusMethodNotAllowed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, srv.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.hdrs {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestTextBinaryJSONAndPayloads(t *testing.T) {
	srv := startTestServer(t, func(c *Conn) {
		defer c.Close(CloseNormalClosure, "")
		for {
			op, p, err := c.Read()
			if err != nil {
				return
			}
			switch op {
			case OpText:
				if string(p) == "json" {
					_ = c.WriteJSON(map[string]any{"ok": true, "n": 42})
				} else {
					_ = c.WriteText(p)
				}
			case OpBinary:
				_ = c.WriteBinary(p)
			}
		}
	})

	cl := dialTestWS(t, srv.URL)

	// Text echo
	if err := cl.writeFrame(true, 0, OpText, true, []byte("hello kaxcam")); err != nil {
		t.Fatal(err)
	}
	fin, op, got, err := cl.readFrame()
	if err != nil || !fin || op != OpText || string(got) != "hello kaxcam" {
		t.Fatalf("text echo got (%v, %v, %q, %v)", fin, op, got, err)
	}

	// WriteJSON
	if err := cl.writeFrame(true, 0, OpText, true, []byte("json")); err != nil {
		t.Fatal(err)
	}
	fin, op, got, err = cl.readFrame()
	if err != nil || !fin || op != OpText || !strings.Contains(string(got), `"ok":true`) {
		t.Fatalf("json got (%v, %v, %q, %v)", fin, op, got, err)
	}

	// Exact payload boundaries: 125, 126, 65535, 65536, 1 MiB
	sizes := []int{125, 126, 65535, 65536, 1 << 20}
	for _, sz := range sizes {
		want := make([]byte, sz)
		for i := range want {
			want[i] = byte(i*31 + 7)
		}
		if err := cl.writeFrame(true, 0, OpBinary, true, want); err != nil {
			t.Fatalf("write size %d: %v", sz, err)
		}
		fin, op, got, err := cl.readFrame()
		if err != nil {
			t.Fatalf("read size %d: %v", sz, err)
		}
		if !fin || op != OpBinary || !bytes.Equal(got, want) {
			t.Fatalf("size %d mismatch: fin=%v op=%v len=%d", sz, fin, op, len(got))
		}
	}
}

func TestFragmentedAndInterleavedPing(t *testing.T) {
	srv := startTestServer(t, func(c *Conn) {
		defer c.Close(CloseNormalClosure, "")
		op, p, err := c.Read()
		if err != nil {
			t.Errorf("Read error: %v", err)
			return
		}
		if op != OpText {
			t.Errorf("op = %v, want OpText", op)
			return
		}
		_ = c.WriteText(p)
	})

	cl := dialTestWS(t, srv.URL)

	// 3 fragments with a Ping interleaved between fragment 1 and 2
	if err := cl.writeFrame(false, 0, OpText, true, []byte("part1-")); err != nil {
		t.Fatal(err)
	}
	if err := cl.writeFrame(true, 0, OpPing, true, []byte("hb")); err != nil {
		t.Fatal(err)
	}
	if err := cl.writeFrame(false, 0, OpContinuation, true, []byte("part2-")); err != nil {
		t.Fatal(err)
	}
	if err := cl.writeFrame(true, 0, OpContinuation, true, []byte("part3")); err != nil {
		t.Fatal(err)
	}

	// First response frame must be Pong with "hb"
	fin, op, got, err := cl.readFrame()
	if err != nil || !fin || op != OpPong || string(got) != "hb" {
		t.Fatalf("expected pong 'hb', got (%v, %v, %q, %v)", fin, op, got, err)
	}

	// Second response frame is reassembled text
	fin, op, got, err = cl.readFrame()
	if err != nil || !fin || op != OpText || string(got) != "part1-part2-part3" {
		t.Fatalf("expected reassembled message, got (%v, %v, %q, %v)", fin, op, got, err)
	}
}

func TestReadLimit1009AndUnmasked1002(t *testing.T) {
	t.Run("over read limit 1009", func(t *testing.T) {
		done := make(chan error, 1)
		srv := startTestServer(t, func(c *Conn) {
			c.SetReadLimit(128)
			_, _, err := c.Read()
			done <- err
		})
		cl := dialTestWS(t, srv.URL)
		if err := cl.writeFrame(true, 0, OpBinary, true, make([]byte, 129)); err != nil {
			t.Fatal(err)
		}
		_, op, payload, err := cl.readFrame()
		if err != nil || op != OpClose || len(payload) < 2 {
			t.Fatalf("expected close frame, got op=%v len=%d err=%v", op, len(payload), err)
		}
		if code := int(binary.BigEndian.Uint16(payload[:2])); code != CloseMessageTooBig {
			t.Fatalf("close code = %d, want 1009", code)
		}
		readErr := <-done
		var ce *CloseError
		if !errors.As(readErr, &ce) || ce.Code != CloseMessageTooBig {
			t.Fatalf("server Read err = %v, want CloseError(1009)", readErr)
		}
	})

	t.Run("unmasked client frame 1002", func(t *testing.T) {
		done := make(chan error, 1)
		srv := startTestServer(t, func(c *Conn) {
			_, _, err := c.Read()
			done <- err
		})
		cl := dialTestWS(t, srv.URL)
		if err := cl.writeFrame(true, 0, OpText, false, []byte("bad")); err != nil {
			t.Fatal(err)
		}
		_, op, payload, err := cl.readFrame()
		if err != nil || op != OpClose || len(payload) < 2 {
			t.Fatalf("expected close frame, got op=%v len=%d err=%v", op, len(payload), err)
		}
		if code := int(binary.BigEndian.Uint16(payload[:2])); code != CloseProtocolError {
			t.Fatalf("close code = %d, want 1002", code)
		}
		readErr := <-done
		var ce *CloseError
		if !errors.As(readErr, &ce) || ce.Code != CloseProtocolError {
			t.Fatalf("server Read err = %v, want CloseError(1002)", readErr)
		}
	})

	t.Run("rsv bits non-zero 1002", func(t *testing.T) {
		done := make(chan error, 1)
		srv := startTestServer(t, func(c *Conn) {
			_, _, err := c.Read()
			done <- err
		})
		cl := dialTestWS(t, srv.URL)
		if err := cl.writeFrame(true, 1, OpText, true, []byte("rsv")); err != nil {
			t.Fatal(err)
		}
		_, op, payload, err := cl.readFrame()
		if err != nil || op != OpClose || len(payload) < 2 {
			t.Fatalf("expected close frame, got op=%v len=%d err=%v", op, len(payload), err)
		}
		if code := int(binary.BigEndian.Uint16(payload[:2])); code != CloseProtocolError {
			t.Fatalf("close code = %d, want 1002", code)
		}
		<-done
	})
}

func TestCloseHandshakeBothDirections(t *testing.T) {
	t.Run("client initiates close", func(t *testing.T) {
		done := make(chan error, 1)
		srv := startTestServer(t, func(c *Conn) {
			_, _, err := c.Read()
			done <- err
		})
		cl := dialTestWS(t, srv.URL)

		var payload [6]byte
		binary.BigEndian.PutUint16(payload[:2], CloseGoingAway)
		copy(payload[2:], "bye!")
		if err := cl.writeFrame(true, 0, OpClose, true, payload[:]); err != nil {
			t.Fatal(err)
		}

		_, op, got, err := cl.readFrame()
		if err != nil || op != OpClose || len(got) < 2 {
			t.Fatalf("expected echoed close, got op=%v err=%v", op, err)
		}
		if code := int(binary.BigEndian.Uint16(got[:2])); code != CloseGoingAway || string(got[2:]) != "bye!" {
			t.Fatalf("echoed close = (%d, %q), want (1001, 'bye!')", code, got[2:])
		}
		readErr := <-done
		var ce *CloseError
		if !errors.As(readErr, &ce) || ce.Code != CloseGoingAway || ce.Reason != "bye!" {
			t.Fatalf("server err = %v, want CloseError(1001, 'bye!')", readErr)
		}
	})

	t.Run("server initiates close", func(t *testing.T) {
		srv := startTestServer(t, func(c *Conn) {
			_ = c.Close(CloseReplaced, "replaced")
		})
		cl := dialTestWS(t, srv.URL)
		_, op, got, err := cl.readFrame()
		if err != nil || op != OpClose || len(got) < 2 {
			t.Fatalf("expected server close, got op=%v err=%v", op, err)
		}
		if code := int(binary.BigEndian.Uint16(got[:2])); code != CloseReplaced || string(got[2:]) != "replaced" {
			t.Fatalf("server close = (%d, %q), want (4000, 'replaced')", code, got[2:])
		}
	})

	t.Run("server truncates a long reason on a rune boundary", func(t *testing.T) {
		srv := startTestServer(t, func(c *Conn) {
			_ = c.Close(CloseReplaced, strings.Repeat("ç", 100))
		})
		cl := dialTestWS(t, srv.URL)
		_, op, got, err := cl.readFrame()
		if err != nil || op != OpClose || len(got) > maxControlPayload || len(got) < 2 {
			t.Fatalf("expected a close frame of at most 125 bytes, got op=%v len=%d err=%v", op, len(got), err)
		}
		if code := int(binary.BigEndian.Uint16(got[:2])); code != CloseReplaced {
			t.Fatalf("close code = %d, want 4000", code)
		}
		if reason := string(got[2:]); !utf8.ValidString(reason) || strings.Trim(reason, "ç") != "" {
			t.Fatalf("close reason split a rune: %q", reason)
		}
	})
}

func TestHijackBufferedBytesAndNetPipe(t *testing.T) {
	// Verify net.Pipe-backed Conn preserves buffered bytes in bufio.Reader and concurrent writers don't race.
	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()
	defer clientConn.Close()

	// Build a masked text frame and prepend it right after an HTTP request in the server's bufio.Reader.
	var frame bytes.Buffer
	frame.Write([]byte{0x81, 0x85, 0x10, 0x20, 0x30, 0x40})
	msg := []byte("early")
	mask := [4]byte{0x10, 0x20, 0x30, 0x40}
	for i, b := range msg {
		frame.WriteByte(b ^ mask[i&3])
	}

	c := &Conn{
		conn: serverConn,
		br:   bufio.NewReader(io.MultiReader(bytes.NewReader(frame.Bytes()), serverConn)),
		bw:   bufio.NewWriter(serverConn),
	}
	c.readLimit.Store(defaultReadLimit)

	op, got, err := c.Read()
	if err != nil || op != OpText || string(got) != "early" {
		t.Fatalf("buffered Read got (%v, %q, %v)", op, got, err)
	}

	// Concurrent WriteText/WriteBinary on net.Pipe
	cl := &testClient{
		conn: clientConn,
		br:   bufio.NewReader(clientConn),
		bw:   bufio.NewWriter(clientConn),
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := c.WriteText([]byte("t")); err != nil {
				t.Errorf("WriteText: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := c.WriteBinary([]byte("b")); err != nil {
				t.Errorf("WriteBinary: %v", err)
				return
			}
		}
	}()

	for i := 0; i < 20; i++ {
		if _, _, _, err := cl.readFrame(); err != nil {
			t.Fatalf("client read %d: %v", i, err)
		}
	}
	wg.Wait()
}
