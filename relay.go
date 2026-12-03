package main

// Relay: a tiny rendezvous server you run on an always-on machine (your
// homelab). Both Courier apps connect OUT to it, so neither friend has to
// open ports. The relay only splices bytes between two connections; the
// friend-to-friend TLS session runs *inside* that pipe, so the relay can't
// read or alter files. A shared relay token keeps strangers from using it.
//
// Relay protocol (inside TLS to the relay, relay key pinned by clients):
//
//	{"op":"listen","token":T}         → {"ok":true} then {"conn":ID,"from":KEY} / {"ping":true} lines
//	{"op":"dial","token":T,"to":KEY}  → {"ok":true} then raw bytes (or {"error":"offline"})
//	{"op":"accept","token":T,"id":ID} → {"ok":true} then raw bytes

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type relayReq struct {
	Op    string `json:"op"`
	Token string `json:"token"`
	To    string `json:"to,omitempty"`
	ID    string `json:"id,omitempty"`
}

type relayMsg struct {
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
	Conn  string `json:"conn,omitempty"`
	From  string `json:"from,omitempty"`
	Ping  bool   `json:"ping,omitempty"`
}

// RelayInfo is everything a Courier app needs to use a relay.
type RelayInfo struct {
	Addrs []string `json:"a"` // tried in order, e.g. public DDNS name, then LAN IP
	Key   string   `json:"k"` // relay's public key (pinned)
	Token string   `json:"t"`
}

const relayPrefix = "courier-relay1-"

func encodeRelayCode(r RelayInfo) string {
	b, _ := json.Marshal(r)
	return relayPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func decodeRelayCode(s string) (RelayInfo, error) {
	var r RelayInfo
	s = strings.Join(strings.Fields(s), "")
	if !strings.HasPrefix(s, relayPrefix) {
		return r, errors.New("that doesn't look like a relay code (it should start with courier-relay1-)")
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, relayPrefix))
	if err != nil || json.Unmarshal(b, &r) != nil {
		return r, errors.New("relay code is damaged — copy it again")
	}
	return r, r.validate()
}

func (r RelayInfo) validate() error {
	if !validKey(r.Key) || r.Token == "" || len(r.Addrs) == 0 {
		return errors.New("relay info is incomplete")
	}
	for _, a := range r.Addrs {
		if err := validAddr(a); err != nil {
			return err
		}
	}
	return nil
}

// bufConn reads through a bufio.Reader so bytes already buffered while
// parsing the JSON line aren't lost when we switch to raw streaming.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ───────────────────────────── server ─────────────────────────────

type relayListener struct {
	mu   sync.Mutex
	conn net.Conn
	enc  *json.Encoder
}

func (l *relayListener) send(m relayMsg) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return l.enc.Encode(m)
}

type pendingDial struct {
	to string
	ch chan net.Conn
}

type RelayServer struct {
	id    *Identity
	token string

	mu        sync.Mutex
	listeners map[string]*relayListener
	pending   map[string]*pendingDial
	slots     chan struct{}
	ln        net.Listener
}

func NewRelayServer(id *Identity, token string) *RelayServer {
	return &RelayServer{
		id: id, token: token,
		listeners: map[string]*relayListener{},
		pending:   map[string]*pendingDial{},
		slots:     make(chan struct{}, 512),
	}
}

func (rs *RelayServer) Listen(addr string) error {
	ln, err := tls.Listen("tcp", addr, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{rs.id.Cert},
		ClientAuth:   tls.RequireAnyClientCert, // proves which Courier is connecting
	})
	if err != nil {
		return err
	}
	rs.ln = ln
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				time.Sleep(100 * time.Millisecond)
				continue
			}
			go rs.handle(c.(*tls.Conn))
		}
	}()
	return nil
}

func (rs *RelayServer) Addr() string { return rs.ln.Addr().String() }
func (rs *RelayServer) Close() error { return rs.ln.Close() }

func (rs *RelayServer) handle(c *tls.Conn) {
	select {
	case rs.slots <- struct{}{}:
		defer func() { <-rs.slots }()
	default:
		c.Close()
		return
	}
	c.SetDeadline(time.Now().Add(15 * time.Second))
	if err := c.Handshake(); err != nil {
		c.Close()
		return
	}
	key, err := peerKey([][]byte{c.ConnectionState().PeerCertificates[0].Raw})
	if err != nil {
		c.Close()
		return
	}
	br := bufio.NewReaderSize(c, 4096)
	enc := json.NewEncoder(c)
	var req relayReq
	if err := readJSON(br, &req); err != nil {
		c.Close()
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(rs.token)) != 1 {
		enc.Encode(relayMsg{Error: "wrong relay token"})
		log.Printf("relay: bad token from %s", c.RemoteAddr())
		c.Close()
		return
	}
	bc := bufConn{c, br}
	switch req.Op {
	case "listen":
		rs.serveListen(bc, enc, key)
	case "dial":
		rs.serveDial(bc, enc, key, req.To)
	case "accept":
		rs.serveAccept(bc, enc, key, req.ID)
	default:
		c.Close()
	}
}

func (rs *RelayServer) serveListen(c bufConn, enc *json.Encoder, key string) {
	defer c.Close()
	c.SetDeadline(time.Time{})
	l := &relayListener{conn: c, enc: enc}
	rs.mu.Lock()
	if old := rs.listeners[key]; old != nil {
		old.conn.Close()
	}
	rs.listeners[key] = l
	rs.mu.Unlock()
	defer func() {
		rs.mu.Lock()
		if rs.listeners[key] == l {
			delete(rs.listeners, key)
		}
		rs.mu.Unlock()
	}()
	log.Printf("relay: %s online", fingerprint(key))
	defer log.Printf("relay: %s offline", fingerprint(key))
	if l.send(relayMsg{OK: true}) != nil {
		return
	}
	done := make(chan struct{})
	go func() { io.Copy(io.Discard, c); close(done) }()
	t := time.NewTicker(25 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if l.send(relayMsg{Ping: true}) != nil {
				return
			}
		}
	}
}

func (rs *RelayServer) serveDial(c bufConn, enc *json.Encoder, from, to string) {
	rs.mu.Lock()
	l := rs.listeners[to]
	rs.mu.Unlock()
	if l == nil || to == from {
		enc.Encode(relayMsg{Error: "offline"})
		c.Close()
		return
	}
	id := randomHex(16)
	p := &pendingDial{to: to, ch: make(chan net.Conn, 1)}
	rs.mu.Lock()
	rs.pending[id] = p
	rs.mu.Unlock()
	if l.send(relayMsg{Conn: id, From: from}) != nil {
		rs.mu.Lock()
		delete(rs.pending, id)
		rs.mu.Unlock()
		enc.Encode(relayMsg{Error: "offline"})
		c.Close()
		return
	}
	var other net.Conn
	select {
	case other = <-p.ch:
	case <-time.After(10 * time.Second):
		rs.mu.Lock()
		_, still := rs.pending[id]
		delete(rs.pending, id)
		rs.mu.Unlock()
		if still {
			enc.Encode(relayMsg{Error: "offline"})
			c.Close()
			return
		}
		other = <-p.ch // accept won the race; it's arriving now
	}
	c.SetDeadline(time.Time{})
	if enc.Encode(relayMsg{OK: true}) != nil {
		c.Close()
		other.Close()
		return
	}
	splice(c, other)
}

func (rs *RelayServer) serveAccept(c bufConn, enc *json.Encoder, key, id string) {
	rs.mu.Lock()
	p := rs.pending[id]
	if p != nil && p.to == key {
		delete(rs.pending, id)
	} else {
		p = nil
	}
	rs.mu.Unlock()
	if p == nil {
		enc.Encode(relayMsg{Error: "expired"})
		c.Close()
		return
	}
	c.SetDeadline(time.Time{})
	if enc.Encode(relayMsg{OK: true}) != nil {
		c.Close()
	}
	p.ch <- c // the dialer side runs the splice
}

func splice(a, b net.Conn) {
	var once sync.Once
	closeBoth := func() { a.Close(); b.Close() }
	go func() {
		io.CopyBuffer(a, b, make([]byte, 256<<10))
		once.Do(closeBoth)
	}()
	io.CopyBuffer(b, a, make([]byte, 256<<10))
	once.Do(closeBoth)
}

// runRelay is `Courier relay ...` — meant for Docker on your homelab.
func runRelay(args []string) {
	fs := flag.NewFlagSet("relay", flag.ExitOnError)
	dataDir := fs.String("data", envOr("COURIER_RELAY_DATA", "relay-data"), "folder for the relay's key and token")
	listen := fs.String("listen", envOr("COURIER_RELAY_LISTEN", ":47800"), "address to listen on")
	public := fs.String("public", os.Getenv("COURIER_RELAY_PUBLIC"), "address friends use, e.g. myhome.mynetgear.com:47800")
	lan := fs.String("lan", os.Getenv("COURIER_RELAY_LAN"), "optional LAN address, e.g. 192.168.1.50:47800")
	fs.Parse(args)

	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		log.Fatal(err)
	}
	id, err := loadOrCreateIdentity(*dataDir)
	if err != nil {
		log.Fatal(err)
	}
	token := os.Getenv("COURIER_RELAY_TOKEN")
	if token == "" {
		token, err = loadOrCreateToken(filepath.Join(*dataDir, "relay.token"))
		if err != nil {
			log.Fatal(err)
		}
	}
	rs := NewRelayServer(id, token)
	if err := rs.Listen(*listen); err != nil {
		log.Fatal(err)
	}
	var addrs []string
	for _, a := range []string{*public, *lan} {
		if a = strings.TrimSpace(a); a != "" {
			addrs = append(addrs, a)
		}
	}
	log.Printf("Courier relay %s listening on %s", version, *listen)
	if len(addrs) == 0 {
		log.Printf("Set COURIER_RELAY_PUBLIC (your public IP or DDNS name + :47800) to get a relay code.")
	} else {
		code := encodeRelayCode(RelayInfo{Addrs: addrs, Key: id.Key, Token: token})
		os.WriteFile(filepath.Join(*dataDir, "relay-code.txt"), []byte(code+"\n"), 0o600)
		log.Printf("Relay code (paste into Courier → Relay):\n\n%s\n", code)
	}
	select {}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// ───────────────────────────── client ─────────────────────────────

func (n *Node) relayTLS(r RelayInfo) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{n.id.Cert},
		ServerName:         "courier-relay",
		InsecureSkipVerify: true, // relay key is pinned below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			key, err := peerKey(raw)
			if err != nil {
				return err
			}
			if key != r.Key {
				return errors.New("relay key mismatch — the server at that address isn't your relay")
			}
			return nil
		},
	}
}

// relayOpen connects to the relay, sends one request and waits for ok.
func (n *Node) relayOpen(r RelayInfo, req relayReq, timeout time.Duration) (net.Conn, error) {
	req.Token = r.Token
	var lastErr error
	for _, addr := range r.Addrs {
		d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
		c, err := tls.DialWithDialer(d, "tcp", addr, n.relayTLS(r))
		if err != nil {
			lastErr = fmt.Errorf("can't reach relay: %w", err)
			continue
		}
		c.SetDeadline(time.Now().Add(15 * time.Second))
		br := bufio.NewReaderSize(c, 4096)
		var m relayMsg
		if err := json.NewEncoder(c).Encode(req); err == nil {
			err = readJSON(br, &m)
			if err == nil && m.OK {
				return bufConn{c, br}, nil
			}
			if err == nil {
				err = errors.New(m.Error)
			}
			c.Close()
			return nil, err // relay answered: don't try other addresses
		} else {
			lastErr = err
		}
		c.Close()
	}
	return nil, lastErr
}

func (n *Node) dialRelay(f Friend, r RelayInfo, timeout time.Duration) (*tls.Conn, error) {
	c, err := n.relayOpen(r, relayReq{Op: "dial", To: f.Key}, timeout)
	if err != nil {
		if err.Error() == "offline" {
			return nil, fmt.Errorf("%s is offline (Courier isn't open on their side)", f.Name)
		}
		return nil, err
	}
	tc := tls.Client(c, n.clientTLS(f.Key))
	tc.SetDeadline(time.Now().Add(15 * time.Second))
	if err := tc.Handshake(); err != nil {
		tc.Close()
		return nil, err
	}
	tc.SetDeadline(time.Time{})
	return tc, nil
}

// relayLoop keeps this app registered with the relay so friends can reach it.
func (n *Node) relayLoop(stop <-chan struct{}) {
	backoff := 2 * time.Second
	for {
		cfg := n.store.Get()
		if cfg.Relay == nil {
			n.setRelayState(false, "")
		} else {
			connected, err := n.relayListen(*cfg.Relay, stop)
			if connected {
				backoff = time.Second
			}
			if err != nil {
				n.setRelayState(false, err.Error())
			}
		}
		select {
		case <-stop:
			return
		case <-n.relayKick:
			backoff = 2 * time.Second
		case <-time.After(backoff):
			if backoff < 30*time.Second {
				backoff *= 2
			}
		}
	}
}

func (n *Node) relayListen(r RelayInfo, stop <-chan struct{}) (bool, error) {
	c, err := n.relayOpen(r, relayReq{Op: "listen"}, 10*time.Second)
	if err != nil {
		return false, err
	}
	defer c.Close()
	n.setRelayState(true, "")
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		select {
		case <-stop:
		case <-n.relayKick: // settings changed: reconnect
		case <-quit:
			return
		}
		c.Close()
	}()
	br := bufio.NewReader(c)
	for {
		c.SetReadDeadline(time.Now().Add(70 * time.Second))
		var m relayMsg
		if err := readJSON(br, &m); err != nil {
			return true, fmt.Errorf("lost connection to relay: %w", err)
		}
		if m.Conn != "" {
			go n.relayAccept(r, m.Conn)
		}
	}
}

func (n *Node) relayAccept(r RelayInfo, id string) {
	c, err := n.relayOpen(r, relayReq{Op: "accept", ID: id}, 10*time.Second)
	if err != nil {
		return
	}
	n.handle(tls.Server(c, n.serverTLS()))
}

func (n *Node) kickRelay() {
	select {
	case n.relayKick <- struct{}{}:
	default:
	}
}

func (n *Node) setRelayState(ok bool, errMsg string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.relayOK, n.relayErr = ok, errMsg
}

func (n *Node) RelayState() (bool, string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.relayOK, n.relayErr
}
