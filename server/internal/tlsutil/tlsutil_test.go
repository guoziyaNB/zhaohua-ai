package tlsutil

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"regexp"
	"testing"
)

func TestEnsureSelfSignedSANsAndSPKI(t *testing.T) {
	dir := t.TempDir()
	res, err := EnsureSelfSigned(Options{
		CertsDir: dir,
		PublicIP: "203.0.113.55",
		ExtraIPs: []string{"2001:db8::42"},
	})
	if err != nil {
		t.Fatalf("EnsureSelfSigned: %v", err)
	}
	if !res.SelfSigned || res.TLSConfig == nil || res.Cert == nil {
		t.Fatalf("expected valid self-signed result")
	}
	if _, ok := res.Cert.PublicKey.(*ecdsa.PublicKey); !ok {
		t.Fatalf("expected ECDSA public key, got %T", res.Cert.PublicKey)
	}

	// Verify required SANs.
	for _, wantIP := range []string{"127.0.0.1", "::1", "203.0.113.55", "2001:db8::42"} {
		ip := net.ParseIP(wantIP)
		found := false
		for _, have := range res.Cert.IPAddresses {
			if have.Equal(ip) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing SAN IP %s in %v", wantIP, res.Cert.IPAddresses)
		}
	}
	for _, wantDNS := range []string{"localhost", DefaultNodeHostname} {
		found := false
		for _, have := range res.Cert.DNSNames {
			if have == wantDNS {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing SAN DNS %s in %v", wantDNS, res.Cert.DNSNames)
		}
	}

	// Verify exact SPKI SHA-256 fingerprint and short code format.
	sum := sha256.Sum256(res.Cert.RawSubjectPublicKeyInfo)
	wantB64 := base64.RawURLEncoding.EncodeToString(sum[:])
	if res.SPKIBase64URL != wantB64 {
		t.Fatalf("SPKI mismatch: got %s, want %s", res.SPKIBase64URL, wantB64)
	}
	if !regexp.MustCompile(`^[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}$`).MatchString(res.ShortCode) {
		t.Fatalf("unexpected short code format: %s", res.ShortCode)
	}
	formatted, err := FormatShortFingerprint(res.SPKIPin)
	if err != nil || formatted != res.ShortCode {
		t.Fatalf("FormatShortFingerprint(%s) = %q, %v; want %q", res.SPKIPin, formatted, err, res.ShortCode)
	}

	// Calling again with same options must reuse the persisted cert (identical SPKI).
	res2, err := EnsureSelfSigned(Options{
		CertsDir: dir,
		PublicIP: "203.0.113.55",
		ExtraIPs: []string{"2001:db8::42"},
	})
	if err != nil {
		t.Fatalf("second EnsureSelfSigned: %v", err)
	}
	if res2.SPKIBase64URL != res.SPKIBase64URL {
		t.Fatalf("expected reused certificate, got new SPKI %s != %s", res2.SPKIBase64URL, res.SPKIBase64URL)
	}

	// Calling with a new PublicIP must regenerate to include the new SAN.
	res3, err := EnsureSelfSigned(Options{
		CertsDir: dir,
		PublicIP: "198.51.100.77",
	})
	if err != nil {
		t.Fatalf("third EnsureSelfSigned: %v", err)
	}
	if res3.SPKIBase64URL == res.SPKIBase64URL {
		t.Fatalf("expected regenerated cert when PublicIP changed")
	}
}

func TestBehindProxyAndCustomCert(t *testing.T) {
	proxyRes, err := Prepare(Options{BehindProxy: true})
	if err != nil {
		t.Fatalf("Prepare behind proxy: %v", err)
	}
	if !proxyRes.BehindProxy || proxyRes.TLSConfig != nil {
		t.Fatalf("unexpected behind-proxy result: %+v", proxyRes)
	}

	// Reuse a generated cert as custom cert.
	dir := t.TempDir()
	gen, err := EnsureSelfSigned(Options{CertsDir: dir, Domain: "work.example.com"})
	if err != nil {
		t.Fatalf("EnsureSelfSigned: %v", err)
	}
	customRes, err := Prepare(Options{
		CustomCertFile: gen.CertPath,
		CustomKeyFile:  gen.KeyPath,
	})
	if err != nil {
		t.Fatalf("Prepare custom cert: %v", err)
	}
	if customRes.SelfSigned || customRes.SPKIBase64URL != gen.SPKIBase64URL {
		t.Fatalf("custom cert mismatch: %+v", customRes)
	}
}
