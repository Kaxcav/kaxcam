package auth

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// IsLoopback reports whether remoteAddr (ip or ip:port) resolves to a loopback address.
func IsLoopback(remoteAddr string) bool {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

// Check enforces the kaxcam authentication policy:
//   - Loopback requests are trusted only when Host is localhost/127.0.0.1/[::1]
//     and Origin is either absent or matches Host.
//   - Non-loopback requests require a constant-time match of token via query "k"
//     or "Authorization: Bearer <token>".
func Check(r *http.Request, token string) bool {
	if IsLoopback(r.RemoteAddr) {
		if !isLocalHostHeader(r.Host) {
			return false
		}
		origins := r.Header.Values("Origin")
		if len(origins) == 0 {
			return true
		}
		if len(origins) > 1 {
			return false
		}
		return originMatchesHost(origins[0], r.Host)
	}

	if token == "" {
		return false
	}
	return tokenMatches(r.URL.Query().Get("k"), token) ||
		tokenMatches(bearerToken(r.Header.Get("Authorization")), token)
}

// tokenMatches reports whether presented equals token in time independent of its content.
func tokenMatches(presented, token string) bool {
	return presented != "" && subtle.ConstantTimeCompare([]byte(presented), []byte(token)) == 1
}

// bearerToken extracts the credential from an "Authorization: Bearer <token>" header.
func bearerToken(header string) string {
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}

func isLocalHostHeader(hostHdr string) bool {
	if hostHdr == "" {
		return false
	}
	host := hostHdr
	if h, _, err := net.SplitHostPort(hostHdr); err == nil {
		host = h
	}
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

func originMatchesHost(origin, hostHdr string) bool {
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, hostHdr)
}
