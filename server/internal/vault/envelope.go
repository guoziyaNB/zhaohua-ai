package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	envelopeVersion  = 1
	hkdfInfoPrefix   = "mewhub-e2ee-v1:"
	aes256KeyLen     = 32
	aesGCMNonceLen   = 12
	x25519PubKeySize = 32
)

// SealEnvelope encrypts plaintext into an EnvelopeV1 using an ephemeral X25519
// key pair, HKDF-SHA256 ("mewhub-e2ee-v1:"+aad), and AES-256-GCM, then signs
// sha256(ephemeral_pub||nonce||ciphertext||aad) with senderEd25519Priv.
func SealEnvelope(
	plaintext []byte,
	aad, deviceID string,
	recipientX25519Pub *ecdh.PublicKey,
	senderEd25519Priv ed25519.PrivateKey,
) (EnvelopeV1, error) {
	if recipientX25519Pub == nil {
		return EnvelopeV1{}, errors.New("vault: recipient X25519 public key is nil")
	}
	if recipientX25519Pub.Curve() != ecdh.X25519() {
		return EnvelopeV1{}, errors.New("vault: recipient key is not X25519")
	}
	if len(senderEd25519Priv) != ed25519.PrivateKeySize {
		return EnvelopeV1{}, errors.New("vault: invalid sender Ed25519 private key length")
	}

	ephPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return EnvelopeV1{}, fmt.Errorf("vault: generate ephemeral X25519 key: %w", err)
	}

	shared, err := ephPriv.ECDH(recipientX25519Pub)
	if err != nil {
		return EnvelopeV1{}, fmt.Errorf("vault: X25519 key agreement: %w", err)
	}
	defer zeroBytes(shared)

	symKey, err := hkdf.Key(sha256.New, shared, nil, hkdfInfoPrefix+aad, aes256KeyLen)
	if err != nil {
		return EnvelopeV1{}, fmt.Errorf("vault: HKDF-SHA256 derive key: %w", err)
	}
	defer zeroBytes(symKey)

	block, err := aes.NewCipher(symKey)
	if err != nil {
		return EnvelopeV1{}, fmt.Errorf("vault: create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return EnvelopeV1{}, fmt.Errorf("vault: create AES-GCM: %w", err)
	}

	nonce := make([]byte, aesGCMNonceLen)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return EnvelopeV1{}, fmt.Errorf("vault: generate nonce: %w", err)
	}

	ciphertext := gcm.Seal(nil, nonce, plaintext, []byte(aad))

	env := EnvelopeV1{
		V:            envelopeVersion,
		EphemeralPub: base64.RawURLEncoding.EncodeToString(ephPriv.PublicKey().Bytes()),
		Nonce:        base64.RawURLEncoding.EncodeToString(nonce),
		Ciphertext:   base64.RawURLEncoding.EncodeToString(ciphertext),
		AAD:          aad,
		DeviceID:     deviceID,
	}

	digest := envelopeSignDigest(env)
	sig := ed25519.Sign(senderEd25519Priv, digest[:])
	env.Sig = base64.RawURLEncoding.EncodeToString(sig)

	return env, nil
}

// OpenEnvelope authenticates and decrypts an EnvelopeV1. It verifies the
// Ed25519 signature over sha256(ephemeral_pub||nonce||ciphertext||aad) before
// performing ECDH and AES-256-GCM decryption.
func OpenEnvelope(
	env EnvelopeV1,
	nodeX25519Priv *ecdh.PrivateKey,
	deviceEd25519Pub ed25519.PublicKey,
) ([]byte, error) {
	if env.V != envelopeVersion {
		return nil, fmt.Errorf("vault: unsupported envelope version %d", env.V)
	}
	if nodeX25519Priv == nil {
		return nil, errors.New("vault: node X25519 private key is nil")
	}
	if nodeX25519Priv.Curve() != ecdh.X25519() {
		return nil, errors.New("vault: node key is not X25519")
	}
	if len(deviceEd25519Pub) != ed25519.PublicKeySize {
		return nil, errors.New("vault: invalid device Ed25519 public key length")
	}

	sigBytes, err := decodeBase64Flex(env.Sig)
	if err != nil {
		return nil, fmt.Errorf("vault: decode signature: %w", err)
	}
	if len(sigBytes) != ed25519.SignatureSize {
		return nil, errors.New("vault: invalid Ed25519 signature length")
	}

	digest := envelopeSignDigest(env)
	if !ed25519.Verify(deviceEd25519Pub, digest[:], sigBytes) {
		return nil, errors.New("vault: envelope signature verification failed")
	}

	ephPubBytes, err := decodeBase64Flex(env.EphemeralPub)
	if err != nil {
		return nil, fmt.Errorf("vault: decode ephemeral_pub: %w", err)
	}
	if len(ephPubBytes) != x25519PubKeySize {
		return nil, errors.New("vault: invalid X25519 ephemeral public key length")
	}
	ephPub, err := ecdh.X25519().NewPublicKey(ephPubBytes)
	if err != nil {
		return nil, fmt.Errorf("vault: parse ephemeral X25519 public key: %w", err)
	}

	nonce, err := decodeBase64Flex(env.Nonce)
	if err != nil {
		return nil, fmt.Errorf("vault: decode nonce: %w", err)
	}
	if len(nonce) != aesGCMNonceLen {
		return nil, fmt.Errorf("vault: invalid nonce length %d", len(nonce))
	}

	ciphertext, err := decodeBase64Flex(env.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("vault: decode ciphertext: %w", err)
	}

	shared, err := nodeX25519Priv.ECDH(ephPub)
	if err != nil {
		return nil, fmt.Errorf("vault: X25519 key agreement: %w", err)
	}
	defer zeroBytes(shared)

	symKey, err := hkdf.Key(sha256.New, shared, nil, hkdfInfoPrefix+env.AAD, aes256KeyLen)
	if err != nil {
		return nil, fmt.Errorf("vault: HKDF-SHA256 derive key: %w", err)
	}
	defer zeroBytes(symKey)

	block, err := aes.NewCipher(symKey)
	if err != nil {
		return nil, fmt.Errorf("vault: create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("vault: create AES-GCM: %w", err)
	}

	plaintext, err := gcm.Open(nil, nonce, ciphertext, []byte(env.AAD))
	if err != nil {
		return nil, fmt.Errorf("vault: AES-GCM decryption failed: %w", err)
	}
	return plaintext, nil
}

// envelopeSignDigest intentionally preserves the un-delimited concatenation
// without DeviceID for wire compatibility with existing Flutter WorkCrypto
// clients. Changing this digest format would break SealEnvelope/OpenEnvelope
// interoperability. Tampering with AAD or shifting bytes across fields is
// still rejected because AAD is bound into both HKDF-SHA256 info and
// AES-256-GCM associated data (and callers bind DeviceID to the expected AAD).
func envelopeSignDigest(env EnvelopeV1) [sha256.Size]byte {
	h := sha256.New()
	_, _ = io.WriteString(h, env.EphemeralPub)
	_, _ = io.WriteString(h, env.Nonce)
	_, _ = io.WriteString(h, env.Ciphertext)
	_, _ = io.WriteString(h, env.AAD)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// decodeBase64Flex accepts base64url or standard base64, with or without '=' padding.
func decodeBase64Flex(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty base64 string")
	}
	// Normalize URL-safe alphabet to standard alphabet and strip padding.
	norm := strings.NewReplacer("-", "+", "_", "/").Replace(s)
	norm = strings.TrimRight(norm, "=")
	return base64.RawStdEncoding.DecodeString(norm)
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
