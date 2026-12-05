package ws

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	wsGUID            = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	defaultReadLimit  = 4 << 20 // 4 MiB
	writeTimeout      = 5 * time.Second
	maxControlPayload = 125
)

// Opcode identifies a WebSocket frame type per RFC 6455.
type Opcode byte

const (
	OpContinuation Opcode = 0x0
	OpText         Opcode = 0x1
	OpBinary       Opcode = 0x2
	OpClose        Opcode = 0x8
	OpPing         Opcode = 0x9
	OpPong         Opcode = 0xA
)

// Standard and application WebSocket close codes.
const (
	CloseNormalClosure    = 1000
	CloseGoingAway        = 1001
	CloseProtocolError    = 1002
	CloseNoStatusReceived = 1005
	CloseMessageTooBig    = 1009
	CloseReplaced         = 4000
)

var (
	ErrClosed          = errors.New("ws: connection closed")
	ErrMessageTooLarge = errors.New("ws: message too large")
	ErrProtocol        = errors.New("ws: protocol error")
)

// CloseError reports a WebSocket close code and optional UTF-8 reason.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("ws: close %d", e.Code)
	}
	return fmt.Sprintf("ws: close %d (%s)", e.Code, e.Reason)
}

// Conn represents a server-side RFC 6455 WebSocket connection.
type Conn struct {
	conn      net.Conn
	br        *bufio.Reader
	bw        *bufio.Writer
	isClient  bool
	readLimit atomic.Int64
	msgBuf    []byte

	wmu    sync.Mutex
	closed bool
}

// Upgrade validates the HTTP WebSocket handshake and hijacks the connection.
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil, fmt.Errorf("ws: method %s not allowed", r.Method)
	}
	if !headerHasToken(r.Header, "Upgrade", "websocket") {
		http.Error(w, "missing Upgrade: websocket", http.StatusBadRequest)
		return nil, errors.New("ws: missing Upgrade: websocket")
	}
	if !headerHasToken(r.Header, "Connection", "upgrade") {
		http.Error(w, "missing Connection: upgrade", http.StatusBadRequest)
		return nil, errors.New("ws: missing Connection: upgrade")
	}
	if strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
		http.Error(w, "unsupported Sec-WebSocket-Version", http.StatusBadRequest)
		return nil, errors.New("ws: unsupported Sec-WebSocket-Version")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, errors.New("ws: missing Sec-WebSocket-Key")
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return nil, errors.New("ws: ResponseWriter does not implement http.Hijacker")
	}

	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, fmt.Errorf("ws: hijack: %w", err)
	}
	_ = conn.SetDeadline(time.Time{})

	accept := computeAcceptKey(key)
	_, err = fmt.Fprintf(rw.Writer,
		"HTTP/1.1 101 Switching Protocols\r\n"+
			"Upgrade: websocket\r\n"+
			"Connection: Upgrade\r\n"+
			"Sec-WebSocket-Accept: %s\r\n\r\n",
		accept,
	)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ws: write handshake: %w", err)
	}
	if err := rw.Writer.Flush(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ws: flush handshake: %w", err)
	}

	c := &Conn{
		conn: conn,
		br:   rw.Reader,
		bw:   rw.Writer,
	}
	c.readLimit.Store(defaultReadLimit)
	return c, nil
}

// SetReadLimit sets the maximum size in bytes for a single incoming message.
func (c *Conn) SetReadLimit(n int64) {
	c.readLimit.Store(n)
}

// SetReadDeadline sets the read deadline on the underlying connection.
func (c *Conn) SetReadDeadline(t time.Time) error {
	return c.conn.SetReadDeadline(t)
}

// Read reads one complete message (reassembling fragments and handling control frames).
// The returned payload slice is valid only until the next Read call.
func (c *Conn) Read() (Opcode, []byte, error) {
	c.msgBuf = c.msgBuf[:0]
	fragmented := false
	var msgOp Opcode

	for {
		var hdr [2]byte
		if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
			return 0, nil, err
		}

		fin := hdr[0]&0x80 != 0
		rsv := hdr[0] & 0x70
		op := Opcode(hdr[0] & 0x0F)
		masked := hdr[1]&0x80 != 0
		length := uint64(hdr[1] & 0x7F)

		if rsv != 0 {
			_ = c.Close(CloseProtocolError, "reserved bits must be 0")
			return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "reserved bits must be 0"}
		}
		if !c.isClient && !masked {
			_ = c.Close(CloseProtocolError, "client frames must be masked")
			return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "client frames must be masked"}
		}
		if c.isClient && masked {
			_ = c.Close(CloseProtocolError, "server frames must not be masked")
			return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "server frames must not be masked"}
		}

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
			if length&(1<<63) != 0 {
				_ = c.Close(CloseProtocolError, "invalid 64-bit length")
				return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "invalid 64-bit length"}
			}
		}

		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, mask[:]); err != nil {
				return 0, nil, err
			}
		}

		// Control frames (0x8..0xF) may arrive between data fragments.
		if op&0x08 != 0 {
			if !fin || length > maxControlPayload {
				_ = c.Close(CloseProtocolError, "invalid control frame")
				return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "invalid control frame"}
			}
			if op != OpClose && op != OpPing && op != OpPong {
				_ = c.Close(CloseProtocolError, "unknown control opcode")
				return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "unknown control opcode"}
			}

			var ctrl [maxControlPayload]byte
			ctrlPayload := ctrl[:int(length)]
			if length > 0 {
				if _, err := io.ReadFull(c.br, ctrlPayload); err != nil {
					return 0, nil, err
				}
				if masked {
					unmask(ctrlPayload, mask)
				}
			}

			switch op {
			case OpPing:
				if err := c.writeFrame(OpPong, ctrlPayload); err != nil {
					return 0, nil, err
				}
			case OpPong:
				// Ignore unsolicited or solicited pongs.
			case OpClose:
				if len(ctrlPayload) == 1 {
					_ = c.Close(CloseProtocolError, "invalid close payload")
					return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "invalid close payload"}
				}
				code := CloseNoStatusReceived
				reason := ""
				if len(ctrlPayload) >= 2 {
					code = int(binary.BigEndian.Uint16(ctrlPayload[:2]))
					reason = string(ctrlPayload[2:])
					if !utf8.ValidString(reason) {
						_ = c.Close(CloseProtocolError, "invalid close reason")
						return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "invalid close reason"}
					}
					_ = c.Close(code, reason)
				} else {
					_ = c.closeEmpty()
				}
				return OpClose, nil, &CloseError{Code: code, Reason: reason}
			}
			continue
		}

		if op != OpContinuation && op != OpText && op != OpBinary {
			_ = c.Close(CloseProtocolError, "unknown data opcode")
			return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "unknown data opcode"}
		}
		if !fragmented {
			if op == OpContinuation {
				_ = c.Close(CloseProtocolError, "unexpected continuation frame")
				return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "unexpected continuation frame"}
			}
			msgOp = op
		} else if op != OpContinuation {
			_ = c.Close(CloseProtocolError, "expected continuation frame")
			return 0, nil, &CloseError{Code: CloseProtocolError, Reason: "expected continuation frame"}
		}

		limit := c.readLimit.Load()
		curLen := uint64(len(c.msgBuf))
		if limit > 0 && (length > uint64(limit) || curLen+length > uint64(limit)) {
			_ = c.Close(CloseMessageTooBig, "message too big")
			return 0, nil, &CloseError{Code: CloseMessageTooBig, Reason: "message too big"}
		}

		if length > 0 {
			n := int(length)
			oldLen := len(c.msgBuf)
			c.growMsgBuf(oldLen + n)
			dst := c.msgBuf[oldLen : oldLen+n]
			if _, err := io.ReadFull(c.br, dst); err != nil {
				return 0, nil, err
			}
			if masked {
				unmask(dst, mask)
			}
		}

		if fin {
			return msgOp, c.msgBuf, nil
		}
		fragmented = true
	}
}

func (c *Conn) growMsgBuf(needed int) {
	if cap(c.msgBuf) >= needed {
		c.msgBuf = c.msgBuf[:needed]
		return
	}
	newCap := cap(c.msgBuf) * 2
	if newCap < needed {
		newCap = needed
	}
	grown := make([]byte, needed, newCap)
	copy(grown, c.msgBuf)
	c.msgBuf = grown
}

// WriteText sends a UTF-8 text message as a single unmasked frame.
func (c *Conn) WriteText(p []byte) error {
	return c.writeFrame(OpText, p)
}

// WriteBinary sends a binary message as a single unmasked frame.
func (c *Conn) WriteBinary(p []byte) error {
	return c.writeFrame(OpBinary, p)
}

// WriteJSON encodes v as JSON and sends it as a text message.
func (c *Conn) WriteJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteText(b)
}

// Close sends a WebSocket close frame with code and reason, then closes the connection.
func (c *Conn) Close(code int, reason string) error {
	var buf [maxControlPayload]byte
	binary.BigEndian.PutUint16(buf[:2], uint16(code))
	maxReason := maxControlPayload - 2
	if len(reason) > maxReason {
		// Cut on a rune boundary: a close frame carrying split UTF-8 is invalid.
		reason = reason[:maxReason]
		for !utf8.ValidString(reason) {
			reason = reason[:len(reason)-1]
		}
	}
	n := 2 + copy(buf[2:], reason)
	return c.closeWithPayload(buf[:n])
}

func (c *Conn) closeEmpty() error {
	return c.closeWithPayload(nil)
}

func (c *Conn) closeWithPayload(payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	err := c.writeFrameLocked(OpClose, payload)
	closeErr := c.conn.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func (c *Conn) writeFrame(op Opcode, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if err := c.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}
	return c.writeFrameLocked(op, payload)
}

func (c *Conn) writeFrameLocked(op Opcode, payload []byte) error {
	var hdr [14]byte
	hdr[0] = 0x80 | byte(op)
	n := len(payload)
	maskBit := byte(0)
	if c.isClient {
		maskBit = 0x80
	}
	hdrLen := 2
	switch {
	case n <= 125:
		hdr[1] = maskBit | byte(n)
	case n <= 65535:
		hdr[1] = maskBit | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = maskBit | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}

	var mask [4]byte
	if c.isClient {
		if _, err := rand.Read(mask[:]); err != nil {
			return err
		}
		copy(hdr[hdrLen:hdrLen+4], mask[:])
		hdrLen += 4
	}

	if _, err := c.bw.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if c.isClient {
			maskedBuf := make([]byte, n)
			copy(maskedBuf, payload)
			unmask(maskedBuf, mask)
			if _, err := c.bw.Write(maskedBuf); err != nil {
				return err
			}
		} else {
			if _, err := c.bw.Write(payload); err != nil {
				return err
			}
		}
	}
	return c.bw.Flush()
}

func computeAcceptKey(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, key)
	_, _ = io.WriteString(h, wsGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func unmask(b []byte, mask [4]byte) {
	for i := range b {
		b[i] ^= mask[i&3]
	}
}
