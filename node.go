package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// Wire protocol (inside mutually-authenticated TLS 1.3):
//
//	client → {"type":"hello"}\n                  server → {"ok":true,"name":"..."}\n
//	client → {"type":"file","name":"a/b.go","size":N}\n
//	server → {"ok":true}\n            (or {"ok":false,"error":"..."})
//	client → N raw bytes, then 32-byte SHA-256 of those bytes
//	server → {"ok":true,"saved":"..."}\n
const (
	maxHeader = 64 << 10
	ioTimeout = 60 * time.Second
)

type header struct {
	Type      string `json:"type"`
	Name      string `json:"name,omitempty"`
	Size      int64  `json:"size,omitempty"`
	ID        string `json:"id,omitempty"`     // file: stable transfer id, enables resume
	Secret    string `json:"secret,omitempty"` // pair only
	Addr      string `json:"addr,omitempty"`   // pair only
	batchInfo        // file: the send it's part of; older versions leave it out
}

type reply struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	Name   string `json:"name,omitempty"`
	Saved  string `json:"saved,omitempty"`
	Offset int64  `json:"offset,omitempty"` // file: bytes already received
	Size   int64  `json:"size,omitempty"`   // get/index: bytes that follow
	Share  bool   `json:"share,omitempty"`  // hello: they've set up a shared folder with you
}

type Status struct {
	Online     bool      `json:"online"`
	LastSeen   time.Time `json:"lastSeen"`
	RemoteName string    `json:"remoteName,omitempty"`
	Via        string    `json:"via,omitempty"` // "direct", "internet" or "relay"
}

// Event is something worth a line in the history.
type Event struct {
	Time   time.Time
	Dir    string // "in", "out", "pair" or "sync"
	Key    string
	Friend string
	Name   string
	Size   int64
	OK     bool
	Error  string
	Path   string // where a received file was saved
}

type Node struct {
	id    *Identity
	store *Store

	mu       sync.Mutex
	status   map[string]Status
	route    map[string]string // last route that worked per friend
	ln       net.Listener
	relayOK  bool
	relayErr string

	relayKick chan struct{}
	p2p       *p2p // nil: only direct addresses and the relay
	outbox    *outbox

	outgoing map[string]*outgoing // offered transfers waiting for their data
	pool     map[string][]*peerConn
	dataDir  string
	notify   func(title, body string) // tray balloon; nil when unavailable

	shares      map[string]*shareState
	syncStat    map[string]*SyncStatus
	syncKick    chan string
	pendingNote map[string][]string
	active      int // transfers in progress (keeps the PC awake)
	update      *updater
	history     *history
	rx          receiving
}

func NewNode(id *Identity, store *Store) *Node {
	return &Node{id: id, store: store, status: map[string]Status{}, route: map[string]string{}, relayKick: make(chan struct{}, 1), outgoing: map[string]*outgoing{},
		pool: map[string][]*peerConn{}, shares: map[string]*shareState{}, syncStat: map[string]*SyncStatus{}, syncKick: make(chan string, 32), outbox: &outbox{kick: make(chan struct{}, 1)}, history: newHistory()}
}

// MyAddr is the direct address advertised in invite codes.
func (n *Node) MyAddr() string {
	cfg := n.store.Get()
	if cfg.Advertise != "" {
		return cfg.Advertise
	}
	return detectAddress(cfg.Port)
}

func (n *Node) Invite() string {
	cfg := n.store.Get()
	return encodeInvite(Invite{Name: cfg.Name, Key: n.id.Key, Addr: n.MyAddr(), Relay: cfg.Relay, Secret: cfg.PairSecret})
}

func (n *Node) serverTLS() *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{n.id.Cert},
		// Every device must prove it owns its key. Non-friends may only
		// send a "pair" request carrying your current invite secret.
		ClientAuth: tls.RequireAnyClientCert,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			_, err := peerKey(raw)
			return err
		},
	}
}

func (n *Node) clientTLS(expectKey string) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{n.id.Cert},
		ServerName:   "courier",
		// We don't use certificate authorities. Instead we pin the exact key
		// from the friend's invite code, checked right below.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			key, err := peerKey(raw)
			if err != nil {
				return err
			}
			if key != expectKey {
				return errors.New("the device at that address is NOT your friend (key mismatch)")
			}
			return nil
		},
	}
}

func (n *Node) Listen(addr string) error {
	ln, err := tls.Listen("tcp", addr, n.serverTLS())
	if err != nil {
		return err
	}
	n.ln = ln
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
			go n.handle(c.(*tls.Conn))
		}
	}()
	return nil
}

func (n *Node) Addr() string { return n.ln.Addr().String() }
func (n *Node) Close() error {
	if n.p2p != nil {
		n.p2p.close()
	}
	return n.ln.Close()
}

// wake makes the next attempt to reach a friend happen now rather than
// waiting out the pause after a failed one. For things a person asked for.
func (n *Node) wake(key string) {
	if n.p2p != nil {
		n.p2p.wake(key)
	}
}

// idleConn refreshes the deadline on every read/write, so a transfer can
// take as long as it needs but a stalled peer is dropped after ioTimeout.
type idleConn struct{ *tls.Conn }

func (c idleConn) Read(p []byte) (int, error) {
	c.SetDeadline(time.Now().Add(ioTimeout))
	return c.Conn.Read(p)
}
func (c idleConn) Write(p []byte) (int, error) {
	c.SetDeadline(time.Now().Add(ioTimeout))
	return c.Conn.Write(p)
}

func readJSON(br *bufio.Reader, v any) error {
	line, err := br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return errors.New("message too large")
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(line, v)
}

func (n *Node) handle(c *tls.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	if err := c.Handshake(); err != nil {
		log.Printf("refused connection from %s: %v", c.RemoteAddr(), err)
		return
	}
	key, _ := peerKey([][]byte{c.ConnectionState().PeerCertificates[0].Raw})
	ic := idleConn{c}
	br := bufio.NewReaderSize(ic, 4096)
	bw := bufio.NewWriterSize(ic, chunkSize+64)
	enc := json.NewEncoder(flushWriter{bw})
	// One connection carries many requests (folder sends, sync), so loop
	// until the peer hangs up or goes idle.
	for {
		var h header
		if err := readJSON(br, &h); err != nil {
			return
		}
		if h.Type == "pair" {
			n.acceptPair(enc, key, h)
			return
		}
		friend, ok := n.store.FriendByKey(key) // re-checked every request: removal takes effect at once
		if !ok {
			log.Printf("refused %q request from unknown device %s", h.Type, fingerprint(key))
			return
		}
		n.setStatus(key, true, "")
		keep := true
		switch h.Type {
		case "hello":
			enc.Encode(reply{OK: true, Name: n.store.Get().Name, Share: friend.Share != nil})
		case "file":
			keep = n.receiveFile(br, enc, friend, h)
		case "text":
			keep = n.receiveText(br, enc, friend, h)
		case "index":
			keep = n.serveIndex(bw, enc, friend)
		case "get":
			keep = n.serveGet(bw, enc, friend, h)
		case "poke":
			enc.Encode(reply{OK: true})
			if friend.Share == nil {
				// They're sharing a folder with us but we haven't picked where it goes.
				if !n.SyncStatusFor(friend.Key).RemoteShare && n.notify != nil && runtime.GOOS != "android" { // no shared folders on phones yet
					n.notify(friend.Name+" shared a folder with you", "Open Courier to choose where it goes on your PC.")
				}
				n.setRemoteShare(friend.Key, true)
			} else {
				n.kickSync(friend.Key)
			}
		default:
			enc.Encode(reply{Error: "unknown request"})
		}
		if !keep {
			return
		}
	}
}

// flushWriter flushes after each JSON reply so it isn't stuck in the buffer.
type flushWriter struct{ w *bufio.Writer }

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil {
		err = f.w.Flush()
	}
	return n, err
}

// dial reaches a friend by the first route that works: their address (same
// network, Tailscale, port-forward), straight through both routers (p2p.go),
// or the optional relay. Whichever it is, the session is end-to-end TLS
// pinned to the friend's key.
func (n *Node) dial(f Friend, timeout time.Duration) (*tls.Conn, error) {
	relay := n.store.Get().Relay
	type route struct {
		name string
		try  func() (*tls.Conn, error)
	}
	var routes []route
	if f.Addr != "" {
		t := timeout
		if (relay != nil || n.p2p != nil) && t > 2*time.Second {
			t = 2 * time.Second
		}
		routes = append(routes, route{"direct", func() (*tls.Conn, error) {
			d := &net.Dialer{Timeout: t}
			c, err := tls.DialWithDialer(d, "tcp", f.Addr, n.clientTLS(f.Key))
			if err != nil {
				return nil, fmt.Errorf("can't reach %s at %s: %w", f.Name, f.Addr, err)
			}
			return c, nil
		}})
	}
	if n.p2p != nil {
		routes = append(routes, route{"internet", func() (*tls.Conn, error) { return n.p2p.dial(f) }})
	}
	if relay != nil {
		r := *relay
		routes = append(routes, route{"relay", func() (*tls.Conn, error) { return n.dialRelay(f, r, timeout) }})
	}
	n.mu.Lock()
	last := n.route[f.Key]
	n.mu.Unlock()
	slices.SortStableFunc(routes, func(a, b route) int { // what worked last time goes first
		switch last {
		case a.name:
			return -1
		case b.name:
			return 1
		}
		return 0
	})
	errs := map[string]error{}
	for _, rt := range routes {
		c, err := rt.try()
		if err == nil {
			n.mu.Lock()
			n.route[f.Key] = rt.name
			s := n.status[f.Key]
			s.Via = rt.name
			n.status[f.Key] = s
			n.mu.Unlock()
			return c, nil
		}
		errs[rt.name] = err
	}
	n.setStatus(f.Key, false, "")
	for _, name := range []string{"relay", "internet", "direct"} { // most telling first
		if errs[name] != nil {
			return nil, errs[name]
		}
	}
	return nil, fmt.Errorf("no way to reach %s (no address and no relay set up)", f.Name)
}

// Pair sends our identity to a friend whose invite we pasted, so they add
// us automatically. Proven by the one-time secret from their invite.
func (n *Node) Pair(f Friend) error {
	if f.PairSecret == "" {
		return nil
	}
	c, err := n.dial(f, 10*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	ic := idleConn{c}
	cfg := n.store.Get()
	if err := json.NewEncoder(ic).Encode(header{Type: "pair", Secret: f.PairSecret, Name: cfg.Name, Addr: n.MyAddr()}); err != nil {
		return err
	}
	var rp reply
	if err := readJSON(bufio.NewReader(ic), &rp); err != nil {
		return err
	}
	if !rp.OK {
		return fmt.Errorf("%s didn't accept: %s", f.Name, rp.Error)
	}
	n.store.Update(func(c *Config) error {
		for i := range c.Friends {
			if c.Friends[i].Key == f.Key {
				c.Friends[i].PairSecret = ""
			}
		}
		return nil
	})
	n.setStatus(f.Key, true, rp.Name)
	log.Printf("paired with %s", f.Name)
	return nil
}

func (n *Node) acceptPair(enc *json.Encoder, key string, h header) {
	if _, ok := n.store.FriendByKey(key); ok {
		enc.Encode(reply{OK: true, Name: n.store.Get().Name}) // already friends
		return
	}
	name := strings.TrimSpace(h.Name)
	if name == "" {
		name = "Friend"
	}
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	addr := h.Addr
	if validAddr(addr) != nil {
		addr = ""
	}
	err := n.store.Update(func(c *Config) error {
		if c.PairSecret == "" || subtle.ConstantTimeCompare([]byte(h.Secret), []byte(c.PairSecret)) != 1 {
			return errors.New("invite code already used or replaced — ask for a new one")
		}
		c.Friends = append(c.Friends, Friend{Name: name, Key: key, Addr: addr})
		c.renewInvite() // invite codes work once
		return nil
	})
	if err != nil {
		enc.Encode(reply{Error: err.Error()})
		log.Printf("refused pairing from %s: %v", fingerprint(key), err)
		return
	}
	n.setStatus(key, true, name)
	n.addEvent(Event{Time: time.Now(), Dir: "pair", Key: key, Friend: name, Name: "added you as a friend", OK: true})
	log.Printf("%s (%s) added you as a friend", name, fingerprint(key))
	enc.Encode(reply{OK: true, Name: n.store.Get().Name})
}

func (n *Node) Ping(f Friend) {
	c, err := n.dial(f, 5*time.Second)
	if err != nil {
		return
	}
	defer c.Close()
	ic := idleConn{c}
	json.NewEncoder(ic).Encode(header{Type: "hello"})
	var rp reply
	if readJSON(bufio.NewReader(ic), &rp) == nil && rp.OK {
		n.setStatus(f.Key, true, rp.Name)
		n.setRemoteShare(f.Key, rp.Share)
	} else {
		n.setStatus(f.Key, false, "")
	}
}

func (n *Node) PingAll() {
	var wg sync.WaitGroup
	for _, f := range n.store.Get().Friends {
		wg.Add(1)
		go func(f Friend) {
			defer wg.Done()
			if f.PairSecret != "" {
				n.Pair(f) // finish pairing that couldn't complete earlier
			} else {
				n.Ping(f)
			}
		}(f)
	}
	wg.Wait()
}

func (n *Node) pingLoop(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		n.PingAll()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (n *Node) setStatus(key string, online bool, name string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	s := n.status[key]
	if online && !s.Online {
		n.outbox.friendOnline(key)
	}
	s.Online = online
	if online {
		s.LastSeen = time.Now()
	}
	if name != "" {
		s.RemoteName = name
	}
	n.status[key] = s
}

func (n *Node) Status(key string) Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.status[key]
}

func (n *Node) addEvent(e Event) {
	x := Entry{Time: e.Time, Kind: "file", Dir: e.Dir, Key: e.Key, Friend: e.Friend, Name: e.Name, Size: e.Size, OK: e.OK, Error: e.Error, Path: e.Path}
	if e.Dir == "pair" || e.Dir == "sync" { // both are things that came to us
		x.Kind, x.Dir = e.Dir, "in"
	}
	n.history.add(x)
}
