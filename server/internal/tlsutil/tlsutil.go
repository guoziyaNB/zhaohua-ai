package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

const (
	DefaultNodeHostname = "mewhub-node.local"
	selfSignedValidity  = 10 * 365 * 24 * time.Hour
	renewBefore         = 30 * 24 * time.Hour
)

// Options configures TLS setup for mewhubd.
type Options struct {
	CertsDir       string
	Domain         string
	PublicIP       string
	ExtraIPs       []string
	ExtraDNSNames  []string
	BehindProxy    bool
	CustomCertFile string
	CustomKeyFile  string
	ACMEEnabled    bool
	ACMEEmail      string
}

// Result holds the prepared TLS configuration and certificate pin metadata.
type Result struct {
	TLSConfig       *tls.Config
	Cert            *x509.Certificate
	CertPath        string
	KeyPath         string
	SPKIBase64URL   string // raw base64url SHA-256 of DER SubjectPublicKeyInfo
	SPKIPin         string // "sha256/<b64url>"
	ShortCode       string // "A1B2-C3D4-E5F6-7890"
	SelfSigned      bool
	BehindProxy     bool
	ACMEEnabled     bool
	ACMEHTTPHandler func(http.Handler) http.Handler
}

// SPKIFingerprint computes the SHA-256 of DER SubjectPublicKeyInfo from an X.509 certificate.
// It returns raw base64url (no padding) and the 16-hex-character short code "A1B2-C3D4-E5F6-7890".
func SPKIFingerprint(cert *x509.Certificate) (b64url string, shortCode string, err error) {
	if cert == nil {
		return "", "", errors.New("nil certificate")
	}
	spki := cert.RawSubjectPublicKeyInfo
	if len(spki) == 0 {
		spki, err = x509.MarshalPKIXPublicKey(cert.PublicKey)
		if err != nil {
			return "", "", fmt.Errorf("marshal SPKI: %w", err)
		}
	}
	sum := sha256.Sum256(spki)
	b64url = base64.RawURLEncoding.EncodeToString(sum[:])
	shortCode = formatDigestShort(sum[:])
	return b64url, shortCode, nil
}

// FormatShortFingerprint converts a base64url (or "sha256/<b64url>") SPKI SHA-256 into "A1B2-C3D4-E5F6-7890".
func FormatShortFingerprint(spkiPin string) (string, error) {
	clean := strings.TrimPrefix(strings.TrimSpace(spkiPin), "sha256/")
	raw, err := decodeFlexibleBase64(clean)
	if err != nil {
		return "", fmt.Errorf("decode spki pin: %w", err)
	}
	if len(raw) < 8 {
		return "", fmt.Errorf("spki digest too short: %d bytes", len(raw))
	}
	return formatDigestShort(raw), nil
}

func formatDigestShort(digest []byte) string {
	h := strings.ToUpper(hex.EncodeToString(digest[:8]))
	return fmt.Sprintf("%s-%s-%s-%s", h[0:4], h[4:8], h[8:12], h[12:16])
}

func decodeFlexibleBase64(s string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

// Prepare configures TLS for the server according to Options.
//   - BehindProxy: TLS terminated by Nginx/Caddy; returns Result with BehindProxy=true and nil TLSConfig.
//   - CustomCertFile + CustomKeyFile: loads custom PEM certificate and computes SPKI pin.
//   - Domain + ACMEEnabled: configures autocert ACME manager with HTTP-01 challenge handler.
//   - Default (pure IP / no-domain mode): ensures an ECDSA P-256 self-signed cert with full SANs.
func Prepare(opts Options) (*Result, error) {
	if opts.BehindProxy {
		return &Result{BehindProxy: true}, nil
	}

	if opts.CustomCertFile != "" && opts.CustomKeyFile != "" {
		return loadCustomCert(opts.CustomCertFile, opts.CustomKeyFile)
	}

	if opts.Domain != "" && opts.ACMEEnabled {
		return prepareACME(opts)
	}

	return EnsureSelfSigned(opts)
}

func loadCustomCert(certFile, keyFile string) (*Result, error) {
	tlsCert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load custom TLS keypair: %w", err)
	}
	if len(tlsCert.Certificate) == 0 {
		return nil, errors.New("empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(tlsCert.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("parse leaf certificate: %w", err)
	}
	b64, shortCode, err := SPKIFingerprint(leaf)
	if err != nil {
		return nil, err
	}
	tlsCert.Leaf = leaf
	return &Result{
		TLSConfig:     baseTLSConfig([]tls.Certificate{tlsCert}),
		Cert:          leaf,
		CertPath:      certFile,
		KeyPath:       keyFile,
		SPKIBase64URL: b64,
		SPKIPin:       "sha256/" + b64,
		ShortCode:     shortCode,
		SelfSigned:    false,
	}, nil
}

func prepareACME(opts Options) (*Result, error) {
	cacheDir := filepath.Join(opts.CertsDir, "acme-cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("create acme cache dir: %w", err)
	}
	mgr := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(opts.Domain),
		Cache:      autocert.DirCache(cacheDir),
		Email:      opts.ACMEEmail,
	}
	tlsCfg := mgr.TLSConfig()
	tlsCfg.MinVersion = tls.VersionTLS12
	return &Result{
		TLSConfig:       tlsCfg,
		ACMEEnabled:     true,
		ACMEHTTPHandler: mgr.HTTPHandler,
	}, nil
}

// EnsureSelfSigned loads an existing valid ECDSA P-256 self-signed certificate covering all requested SANs,
// or generates and persists a new one under opts.CertsDir.
func EnsureSelfSigned(opts Options) (*Result, error) {
	if opts.CertsDir == "" {
		return nil, errors.New("certs directory is required")
	}
	if err := os.MkdirAll(opts.CertsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create certs dir: %w", err)
	}

	ips, dnsNames := collectSANs(opts)
	certPath := filepath.Join(opts.CertsDir, "server.crt")
	keyPath := filepath.Join(opts.CertsDir, "server.key")

	if existing, err := tryLoadValidSelfSigned(certPath, keyPath, ips, dnsNames); err == nil {
		return existing, nil
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ECDSA P-256 key: %w", err)
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}

	now := time.Now().UTC()
	cn := DefaultNodeHostname
	if opts.Domain != "" {
		cn = opts.Domain
	} else if opts.PublicIP != "" {
		cn = opts.PublicIP
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   cn,
			Organization: []string{"MewHub Work Node"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(selfSignedValidity),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           ips,
		DNSNames:              dnsNames,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("create self-signed cert: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("marshal EC private key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return nil, fmt.Errorf("write cert file: %w", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return nil, fmt.Errorf("write key file: %w", err)
	}

	leaf, err := x509.ParseCertificate(derBytes)
	if err != nil {
		return nil, fmt.Errorf("parse generated cert: %w", err)
	}
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("build tls keypair: %w", err)
	}
	tlsCert.Leaf = leaf

	b64, shortCode, err := SPKIFingerprint(leaf)
	if err != nil {
		return nil, err
	}

	return &Result{
		TLSConfig:     baseTLSConfig([]tls.Certificate{tlsCert}),
		Cert:          leaf,
		CertPath:      certPath,
		KeyPath:       keyPath,
		SPKIBase64URL: b64,
		SPKIPin:       "sha256/" + b64,
		ShortCode:     shortCode,
		SelfSigned:    true,
	}, nil
}

func tryLoadValidSelfSigned(certPath, keyPath string, requiredIPs []net.IP, requiredDNS []string) (*Result, error) {
	tlsCert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, err
	}
	if len(tlsCert.Certificate) == 0 {
		return nil, errors.New("empty certificate")
	}
	leaf, err := x509.ParseCertificate(tlsCert.Certificate[0])
	if err != nil {
		return nil, err
	}
	if time.Now().Add(renewBefore).After(leaf.NotAfter) {
		return nil, errors.New("certificate expiring soon")
	}
	if !certCoversSANs(leaf, requiredIPs, requiredDNS) {
		return nil, errors.New("certificate SANs do not cover requested hosts")
	}
	b64, shortCode, err := SPKIFingerprint(leaf)
	if err != nil {
		return nil, err
	}
	tlsCert.Leaf = leaf
	return &Result{
		TLSConfig:     baseTLSConfig([]tls.Certificate{tlsCert}),
		Cert:          leaf,
		CertPath:      certPath,
		KeyPath:       keyPath,
		SPKIBase64URL: b64,
		SPKIPin:       "sha256/" + b64,
		ShortCode:     shortCode,
		SelfSigned:    true,
	}, nil
}

func certCoversSANs(cert *x509.Certificate, requiredIPs []net.IP, requiredDNS []string) bool {
	for _, wantIP := range requiredIPs {
		found := false
		for _, haveIP := range cert.IPAddresses {
			if haveIP.Equal(wantIP) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	haveDNS := make(map[string]struct{}, len(cert.DNSNames))
	for _, d := range cert.DNSNames {
		haveDNS[strings.ToLower(d)] = struct{}{}
	}
	for _, wantDNS := range requiredDNS {
		if _, ok := haveDNS[strings.ToLower(wantDNS)]; !ok {
			return false
		}
	}
	return true
}

func collectSANs(opts Options) ([]net.IP, []string) {
	ipSeen := map[string]struct{}{}
	var ips []net.IP
	addIP := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		// Strip brackets if IPv6 literal like [::1].
		trimmed = strings.TrimPrefix(strings.TrimSuffix(trimmed, "]"), "[")
		ip := net.ParseIP(trimmed)
		if ip == nil {
			return
		}
		key := ip.String()
		if _, exists := ipSeen[key]; !exists {
			ipSeen[key] = struct{}{}
			ips = append(ips, ip)
		}
	}

	addIP("127.0.0.1")
	addIP("::1")
	addIP(opts.PublicIP)
	for _, extra := range opts.ExtraIPs {
		addIP(extra)
	}
	// Also include local interface unicast IPs for LAN access.
	if ifaces, err := net.InterfaceAddrs(); err == nil {
		for _, a := range ifaces {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip != nil && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() {
				addIP(ip.String())
			}
		}
	}

	dnsSeen := map[string]struct{}{}
	var dnsNames []string
	addDNS := func(raw string) {
		d := strings.ToLower(strings.TrimSpace(raw))
		if d == "" {
			return
		}
		if net.ParseIP(d) != nil {
			addIP(d)
			return
		}
		if _, exists := dnsSeen[d]; !exists {
			dnsSeen[d] = struct{}{}
			dnsNames = append(dnsNames, d)
		}
	}

	addDNS("localhost")
	addDNS(DefaultNodeHostname)
	addDNS(opts.Domain)
	for _, d := range opts.ExtraDNSNames {
		addDNS(d)
	}

	return ips, dnsNames
}

func baseTLSConfig(certs []tls.Certificate) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: certs,
		NextProtos:   []string{"h2", "http/1.1"},
	}
}
