package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Identity is this install's long-lived keypair. The public key IS your
// identity: friends pin it, and every connection proves possession of the
// private key during the TLS handshake.
type Identity struct {
	Priv ed25519.PrivateKey
	Pub  ed25519.PublicKey
	Key  string // base64url public key
	Cert tls.Certificate
}

func loadOrCreateIdentity(dir string) (*Identity, error) {
	path := filepath.Join(dir, "identity.key")
	var priv ed25519.PrivateKey
	seed, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(seed) != ed25519.SeedSize {
			return nil, fmt.Errorf("%s is corrupt (wrong length)", path)
		}
		priv = ed25519.NewKeyFromSeed(seed)
	case errors.Is(err, os.ErrNotExist):
		_, priv, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, priv.Seed(), 0o600); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	pub := priv.Public().(ed25519.PublicKey)
	cert, err := selfSignedCert(priv)
	if err != nil {
		return nil, err
	}
	return &Identity{Priv: priv, Pub: pub, Key: encodeKey(pub), Cert: cert}, nil
}

func selfSignedCert(priv ed25519.PrivateKey) (tls.Certificate, error) {
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "courier"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().Add(20 * 365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, priv.Public(), priv)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, nil
}

// peerKey extracts the ed25519 public key from the peer's certificate.
// The TLS 1.3 handshake has already proven the peer holds the matching
// private key, so comparing this key to a pinned one authenticates them.
func peerKey(rawCerts [][]byte) (string, error) {
	if len(rawCerts) == 0 {
		return "", errors.New("no certificate presented")
	}
	cert, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return "", err
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return "", errors.New("certificate is not an ed25519 key")
	}
	return encodeKey(pub), nil
}

func encodeKey(pub ed25519.PublicKey) string { return base64.RawURLEncoding.EncodeToString(pub) }

func validKey(s string) bool {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(b) == ed25519.PublicKeySize
}

// fingerprint is a short, human-comparable form of a key. Read it to each
// other over a call/text to confirm nobody swapped an invite code.
func fingerprint(key string) string {
	b, _ := base64.RawURLEncoding.DecodeString(key)
	sum := sha256.Sum256(b)
	h := strings.ToUpper(hex.EncodeToString(sum[:10]))
	return h[0:4] + "-" + h[4:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20]
}

// Invite is what you send your friend so they can add you.
type Invite struct {
	Name   string     `json:"n"`
	Key    string     `json:"k"`
	Addr   string     `json:"a,omitempty"`
	Relay  *RelayInfo `json:"r,omitempty"`
	Secret string     `json:"p,omitempty"` // one-time pairing secret
}

const invitePrefix = "courier1-"

func encodeInvite(inv Invite) string {
	b, _ := json.Marshal(inv)
	return invitePrefix + base64.RawURLEncoding.EncodeToString(b)
}

func decodeInvite(s string) (Invite, error) {
	var inv Invite
	s = strings.Join(strings.Fields(s), "") // tolerate line breaks from chat apps
	if !strings.HasPrefix(s, invitePrefix) {
		return inv, errors.New("that doesn't look like a Courier invite code")
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, invitePrefix))
	if err != nil || json.Unmarshal(b, &inv) != nil {
		return inv, errors.New("invite code is damaged — copy it again")
	}
	if !validKey(inv.Key) {
		return inv, errors.New("invite code has an invalid key")
	}
	if inv.Addr != "" {
		if err := validAddr(inv.Addr); err != nil {
			return inv, err
		}
	}
	if inv.Relay != nil {
		if err := inv.Relay.validate(); err != nil {
			return inv, err
		}
	}
	return inv, nil
}

func validAddr(a string) error {
	host, port, err := net.SplitHostPort(a)
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("address %q must look like host:port (e.g. 100.101.102.103:47700)", a)
	}
	return nil
}

// detectAddress guesses the best address to put in an invite: a Tailscale
// address (100.64.0.0/10) if present, otherwise a private LAN address.
func detectAddress(port int) string {
	_, tsNet, _ := net.ParseCIDR("100.64.0.0/10")
	var lan string
	ifaces, _ := net.InterfaceAddrs()
	for _, a := range ifaces {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.To4() == nil || ipn.IP.IsLoopback() {
			continue
		}
		if tsNet.Contains(ipn.IP) {
			return net.JoinHostPort(ipn.IP.String(), fmt.Sprint(port))
		}
		if lan == "" && ipn.IP.IsPrivate() {
			lan = net.JoinHostPort(ipn.IP.String(), fmt.Sprint(port))
		}
	}
	if lan == "" {
		lan = net.JoinHostPort("127.0.0.1", fmt.Sprint(port))
	}
	return lan
}
