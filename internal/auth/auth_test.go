package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheck(t *testing.T) {
	const tok = "secret-token-256bit-sample-value"
	wrongSameLen := "Xecret-token-256bit-sample-value"

	tests := []struct {
		name       string
		remoteAddr string
		host       string
		origin     string
		hasOrigin  bool
		url        string
		authHdr    string
		token      string
		want       bool
	}{
		{
			name:       "loopback evil Host",
			remoteAddr: "127.0.0.1:51234",
			host:       "evil.com",
			url:        "/ws/ctl",
			token:      tok,
			want:       false,
		},
		{
			name:       "loopback evil Origin",
			remoteAddr: "127.0.0.1:51234",
			host:       "localhost:8787",
			origin:     "http://evil.com",
			hasOrigin:  true,
			url:        "/ws/ctl",
			token:      tok,
			want:       false,
		},
		{
			name:       "loopback mismatched Origin port",
			remoteAddr: "127.0.0.1:51234",
			host:       "localhost:8787",
			origin:     "http://localhost:9999",
			hasOrigin:  true,
			url:        "/ws/ctl",
			token:      tok,
			want:       false,
		},
		{
			name:       "loopback null Origin",
			remoteAddr: "127.0.0.1:51234",
			host:       "localhost:8787",
			origin:     "null",
			hasOrigin:  true,
			url:        "/ws/ctl",
			token:      tok,
			want:       false,
		},
		{
			name:       "loopback clean no Origin",
			remoteAddr: "127.0.0.1:51234",
			host:       "localhost:8787",
			url:        "/preview.jpg",
			token:      tok,
			want:       true,
		},
		{
			name:       "loopback ipv6 clean matching Origin",
			remoteAddr: "[::1]:51234",
			host:       "[::1]:8787",
			origin:     "http://[::1]:8787",
			hasOrigin:  true,
			url:        "/ws/cam",
			token:      tok,
			want:       true,
		},
		{
			name:       "loopback 127.0.0.1 matching Origin",
			remoteAddr: "127.0.0.1:51234",
			host:       "127.0.0.1:8787",
			origin:     "http://127.0.0.1:8787",
			hasOrigin:  true,
			url:        "/ws/cam",
			token:      tok,
			want:       true,
		},
		{
			name:       "LAN without token",
			remoteAddr: "192.168.1.40:51234",
			host:       "192.168.1.10:8788",
			url:        "/ws/cam",
			token:      tok,
			want:       false,
		},
		{
			name:       "LAN wrong token same length",
			remoteAddr: "192.168.1.40:51234",
			host:       "192.168.1.10:8788",
			url:        "/ws/cam?k=" + wrongSameLen,
			token:      tok,
			want:       false,
		},
		{
			name:       "LAN empty configured token",
			remoteAddr: "192.168.1.40:51234",
			host:       "192.168.1.10:8788",
			url:        "/ws/cam?k=" + tok,
			token:      "",
			want:       false,
		},
		{
			name:       "LAN valid query token",
			remoteAddr: "192.168.1.40:51234",
			host:       "192.168.1.10:8788",
			url:        "/ws/cam?k=" + tok,
			token:      tok,
			want:       true,
		},
		{
			name:       "LAN valid bearer token",
			remoteAddr: "192.168.1.40:51234",
			host:       "192.168.1.10:8788",
			url:        "/preview.jpg",
			authHdr:    "Bearer " + tok,
			token:      tok,
			want:       true,
		},
		{
			name:       "LAN wrong query token but valid bearer token",
			remoteAddr: "192.168.1.40:51234",
			host:       "192.168.1.10:8788",
			url:        "/preview.jpg?k=" + wrongSameLen,
			authHdr:    "Bearer " + tok,
			token:      tok,
			want:       true,
		},
		{
			name:       "LAN valid query token but wrong bearer token",
			remoteAddr: "192.168.1.40:51234",
			host:       "192.168.1.10:8788",
			url:        "/preview.jpg?k=" + tok,
			authHdr:    "Bearer " + wrongSameLen,
			token:      tok,
			want:       true,
		},
		{
			name:       "LAN wrong query token and wrong bearer token",
			remoteAddr: "192.168.1.40:51234",
			host:       "192.168.1.10:8788",
			url:        "/preview.jpg?k=" + wrongSameLen,
			authHdr:    "Bearer " + wrongSameLen,
			token:      tok,
			want:       false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+tc.url, nil)
			req.RemoteAddr = tc.remoteAddr
			req.Host = tc.host
			if tc.hasOrigin {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.authHdr != "" {
				req.Header.Set("Authorization", tc.authHdr)
			}
			if got := Check(req, tc.token); got != tc.want {
				t.Fatalf("Check() = %v, want %v", got, tc.want)
			}
		})
	}
}
