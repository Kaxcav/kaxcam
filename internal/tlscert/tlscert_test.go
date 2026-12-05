package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestLoadOrCreateReusesFingerprintAndSetsSANs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")

	cert1, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("LoadOrCreate 1: %v", err)
	}
	fp1 := Fingerprint(cert1)
	if fp1 == "" {
		t.Fatal("empty fingerprint")
	}

	if cert1.Leaf == nil {
		t.Fatal("expected parsed Leaf certificate")
	}
	pub, ok := cert1.Leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		t.Fatalf("expected ECDSA P-256 key, got %T", cert1.Leaf.PublicKey)
	}

	// Valid for ~5 years
	dur := cert1.Leaf.NotAfter.Sub(cert1.Leaf.NotBefore)
	if dur < 4*365*24*time.Hour || dur > 6*365*24*time.Hour {
		t.Fatalf("unexpected validity duration: %v", dur)
	}

	if !slices.Contains(cert1.Leaf.DNSNames, "localhost") {
		t.Fatalf("DNSNames %v missing localhost", cert1.Leaf.DNSNames)
	}
	hasV4, hasV6 := false, false
	for _, ip := range cert1.Leaf.IPAddresses {
		if ip.Equal(net.ParseIP("127.0.0.1")) {
			hasV4 = true
		}
		if ip.Equal(net.ParseIP("::1")) {
			hasV6 = true
		}
	}
	if !hasV4 || !hasV6 {
		t.Fatalf("IPAddresses %v missing loopback SANs", cert1.Leaf.IPAddresses)
	}

	for _, name := range []string{"cert.pem", "key.pem"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%s perm = %o, want 0600", name, perm)
		}
	}

	cert2, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("LoadOrCreate 2: %v", err)
	}
	fp2 := Fingerprint(cert2)
	if fp2 != fp1 {
		t.Fatalf("fingerprint changed on reopen: %s != %s", fp2, fp1)
	}
}

func TestLoadOrCreateReplacesExpiredCertificate(t *testing.T) {
	dir := t.TempDir()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().AddDate(-1, 0, 0)
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    past.AddDate(-1, 0, 0),
		NotAfter:     past,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(filepath.Join(dir, "cert.pem"), certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	cert, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if !cert.Leaf.NotAfter.After(time.Now()) {
		t.Fatalf("expired certificate was reused: NotAfter %v", cert.Leaf.NotAfter)
	}
	if again, err := LoadOrCreate(dir); err != nil || Fingerprint(again) != Fingerprint(cert) {
		t.Fatalf("replacement was not persisted: err=%v", err)
	}
}
