package co

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"time"
)

// Identity is this instance's own key pair, made for this module alone. A
// peer knows it by its fingerprint: the SHA-256 of the public key.
type Identity struct {
	cert        tls.Certificate
	Fingerprint string
}

// The name in every certificate is the same: whoever reaches the port learns
// nothing about the person behind it.
const certName = "kombinat-coop"

func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// identity reads the key, and makes it on first use.
func (s Store) identity() (*Identity, error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	var kept struct {
		PKCS8 []byte `json:"pkcs8"`
	}
	raw, err := os.ReadFile(s.path("identity.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		if kept.PKCS8, err = x509.MarshalPKCS8PrivateKey(key); err != nil {
			return nil, err
		}
		if err := writeFile(s.path("identity.json"), kept); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &kept); err != nil {
			return nil, fail("internal", "identity.json cannot be read: %v", err)
		}
	}
	parsed, err := x509.ParsePKCS8PrivateKey(kept.PKCS8)
	if err != nil {
		return nil, fail("internal", "identity.json holds no key: %v", err)
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, fail("internal", "identity.json holds a key of another kind")
	}
	// Peers pin the key, so nothing else in the certificate matters.
	t := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: certName}, DNSNames: []string{certName},
		NotBefore: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, t, t, key.Public(), key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Identity{tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, fingerprint(leaf)}, nil
}

// A card is what one human hands to the other: a fingerprint and, when this
// instance can be reached, its address. It holds no secret.
var cardShape = regexp.MustCompile(`^kombinat-coop:1:([0-9a-f]{64})(?:@(\S+))?$`)

func (c Config) card(fp string) string {
	card := "kombinat-coop:1:" + fp
	at := c.Listen.Public
	if ip, err := netip.ParseAddr(c.Listen.Address); at == "" && c.Listen.Enabled && err == nil && !ip.Unmap().IsLoopback() {
		at = c.listenOn()
	}
	if at != "" {
		card += "@" + at
	}
	return card
}

func readCard(s string) (fp, address string, err error) {
	m := cardShape.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", "", fail("invalid", "this is no card: it begins with kombinat-coop:1: and is one line")
	}
	if m[2] != "" {
		if address, err = cleanAddress(m[2]); err != nil {
			return "", "", err
		}
	}
	return m[1], address, nil
}
