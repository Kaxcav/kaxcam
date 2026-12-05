package ws

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Dial opens a client-side RFC 6455 WebSocket connection over ws:// or wss://.
func Dial(ctx context.Context, rawURL string, headers http.Header) (*Conn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("ws: invalid url: %w", err)
	}

	var defaultPort string
	var useTLS bool
	switch strings.ToLower(u.Scheme) {
	case "ws":
		defaultPort = "80"
	case "wss":
		defaultPort = "443"
		useTLS = true
	default:
		return nil, fmt.Errorf("ws: unsupported scheme %q", u.Scheme)
	}

	host := u.Host
	hostname := u.Hostname()
	if hostname == "" {
		return nil, errors.New("ws: missing host")
	}
	addr := host
	if u.Port() == "" {
		addr = net.JoinHostPort(hostname, defaultPort)
	}

	var netConn net.Conn
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	if useTLS {
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config: &tls.Config{
				ServerName: hostname,
				MinVersion: tls.VersionTLS12,
			},
		}
		netConn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		netConn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("ws: dial %s: %w", addr, err)
	}

	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("ws: generate key: %w", err)
	}
	secKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	reqURI := u.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}

	_ = netConn.SetDeadline(time.Now().Add(10 * time.Second))
	bw := bufio.NewWriter(netConn)
	br := bufio.NewReader(netConn)

	if _, err := fmt.Fprintf(bw,
		"GET %s HTTP/1.1\r\n"+
			"Host: %s\r\n"+
			"Upgrade: websocket\r\n"+
			"Connection: Upgrade\r\n"+
			"Sec-WebSocket-Version: 13\r\n"+
			"Sec-WebSocket-Key: %s\r\n",
		reqURI, host, secKey,
	); err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("ws: write request: %w", err)
	}
	for k, vals := range headers {
		for _, v := range vals {
			if _, err := fmt.Fprintf(bw, "%s: %s\r\n", k, v); err != nil {
				_ = netConn.Close()
				return nil, fmt.Errorf("ws: write header: %w", err)
			}
		}
	}
	if _, err := bw.WriteString("\r\n"); err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("ws: write end headers: %w", err)
	}
	if err := bw.Flush(); err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("ws: flush request: %w", err)
	}

	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("ws: read handshake: %w", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = netConn.Close()
		return nil, fmt.Errorf("ws: unexpected status %d", resp.StatusCode)
	}
	if !headerHasToken(resp.Header, "Upgrade", "websocket") || !headerHasToken(resp.Header, "Connection", "upgrade") {
		_ = netConn.Close()
		return nil, errors.New("ws: invalid upgrade headers in response")
	}
	wantAccept := computeAcceptKey(secKey)
	if strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")) != wantAccept {
		_ = netConn.Close()
		return nil, errors.New("ws: Sec-WebSocket-Accept mismatch")
	}

	_ = netConn.SetDeadline(time.Time{})
	c := &Conn{
		conn:     netConn,
		br:       br,
		bw:       bw,
		isClient: true,
	}
	c.readLimit.Store(defaultReadLimit)
	return c, nil
}
