package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/Kaxcav/kaxcam/internal/config"
)

// LoadOrCreate returns an existing valid cert.pem/key.pem pair in dir or generates
// a new 5-year ECDSA P-256 self-signed certificate and persists it with mode 0600.
func LoadOrCreate(dir string) (tls.Certificate, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, fmt.Errorf("tlscert: mkdir %s: %w", dir, err)
	}
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")

	if cert, err := loadExisting(certPath, keyPath); err == nil {
		return cert, nil
	}

	return generateAndSave(certPath, keyPath)
}

// Fingerprint returns the lowercase hex SHA-256 digest of the leaf certificate DER bytes.
func Fingerprint(cert tls.Certificate) string {
	if len(cert.Certificate) == 0 {
		return ""
	}
	sum := sha256.Sum256(cert.Certificate[0])
	return hex.EncodeToString(sum[:])
}

func loadExisting(certPath, keyPath string) (tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, err
	}
	if len(cert.Certificate) == 0 {
		return tls.Certificate{}, errors.New("tlscert: empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, err
	}
	if now := time.Now(); now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return tls.Certificate{}, errors.New("tlscert: certificate outside its validity period")
	}
	cert.Leaf = leaf
	return cert, nil
}

func generateAndSave(certPath, keyPath string) (tls.Certificate, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("tlscert: generate key: %w", err)
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("tlscert: serial: %w", err)
	}

	now := time.Now()
	dnsNames, ipAddrs := collectSANs()

	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "kaxcam",
			Organization: []string{"kaxcam"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(5, 0, 0),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ipAddrs,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("tlscert: create certificate: %w", err)
	}

	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("tlscert: marshal key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := config.WriteFileAtomic(certPath, certPEM, 0o600); err != nil {
		return tls.Certificate{}, fmt.Errorf("tlscert: write cert: %w", err)
	}
	if err := config.WriteFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return tls.Certificate{}, fmt.Errorf("tlscert: write key: %w", err)
	}

	return loadExisting(certPath, keyPath)
}

func collectSANs() ([]string, []net.IP) {
	seenDNS := map[string]bool{}
	var dnsNames []string
	addDNS := func(name string) {
		if name == "" || seenDNS[name] {
			return
		}
		seenDNS[name] = true
		dnsNames = append(dnsNames, name)
	}

	addDNS("localhost")
	if host, err := os.Hostname(); err == nil && host != "" {
		addDNS(host)
		addDNS(host + ".local")
	}

	seenIP := map[string]bool{}
	var ipAddrs []net.IP
	addIP := func(ip net.IP) {
		if ip == nil {
			return
		}
		key := ip.String()
		if seenIP[key] {
			return
		}
		seenIP[key] = true
		ipAddrs = append(ipAddrs, ip)
	}

	addIP(net.ParseIP("127.0.0.1"))
	addIP(net.ParseIP("::1"))

	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsMulticast() || ip.IsUnspecified() {
				continue
			}
			addIP(ip)
		}
	}

	return dnsNames, ipAddrs
}
