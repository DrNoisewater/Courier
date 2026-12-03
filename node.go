package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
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
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
	Size int64  `json:"size,omitempty"`
}

type reply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Name  string `json:"name,omitempty"`
	Saved string `json:"saved,omitempty"`
}

type Status struct {
	Online     bool      `json:"online"`
	LastSeen   time.Time `json:"lastSeen"`
	RemoteName string    `json:"remoteName,omitempty"`
}

type Event struct {
	Time   time.Time `json:"time"`
	Dir    string    `json:"dir"` // "in" or "out"
	Friend string    `json:"friend"`
	Name   string    `json:"name"`
	Size   int64     `json:"size"`
	OK     bool      `json:"ok"`
	Error  string    `json:"error,omitempty"`
}

type Node struct {
	id    *Identity
	store *Store

	mu     sync.Mutex
	status map[string]Status
	events []Event
	ln     net.Listener
}

func NewNode(id *Identity, store *Store) *Node {
	return &Node{id: id, store: store, status: map[string]Status{}}
}

func (n *Node) serverTLS() *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{n.id.Cert},
		ClientAuth:   tls.RequireAnyClientCert,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			key, err := peerKey(raw)
			if err != nil {
				return err
			}
			if _, ok := n.store.FriendByKey(key); !ok {
				return errors.New("unknown device (not in friends list)")
			}
			return nil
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
func (n *Node) Close() error { return n.ln.Close() }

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
	friend, ok := n.store.FriendByKey(key)
	if !ok {
		return
	}
	n.setStatus(key, true, "")

	ic := idleConn{c}
	br := bufio.NewReaderSize(ic, maxHeader)
	enc := json.NewEncoder(ic)
	var h header
	if err := readJSON(br, &h); err != nil {
		return
	}
	switch h.Type {
	case "hello":
		enc.Encode(reply{OK: true, Name: n.store.Get().Name})
	case "file":
		n.receiveFile(br, enc, friend, h)
	default:
		enc.Encode(reply{Error: "unknown request"})
	}
}

func (n *Node) receiveFile(br *bufio.Reader, enc *json.Encoder, friend Friend, h header) {
	ev := Event{Time: time.Now(), Dir: "in", Friend: friend.Name, Name: h.Name, Size: h.Size}
	fail := func(err error, tell bool) {
		if tell {
			enc.Encode(reply{Error: err.Error()})
		}
		ev.Error = err.Error()
		n.addEvent(ev)
		log.Printf("receive %q from %s failed: %v", h.Name, friend.Name, err)
	}

	rel, err := cleanRelPath(h.Name)
	if err != nil {
		fail(err, true)
		return
	}
	ev.Name = rel
	if h.Size < 0 {
		fail(errors.New("bad size"), true)
		return
	}
	base := filepath.Join(n.store.Get().ReceiveDir, safeSegment(friend.Name))
	target := filepath.Join(base, filepath.FromSlash(rel))
	if !within(base, target) {
		fail(errors.New("unsafe path"), true)
		return
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		fail(fmt.Errorf("can't create folder: %w", err), true)
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".courier-*.part")
	if err != nil {
		fail(fmt.Errorf("can't create file: %w", err), true)
		return
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		if tmpName != "" {
			os.Remove(tmpName)
		}
	}()
	enc.Encode(reply{OK: true})

	sum := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(tmp, sum), br, h.Size); err != nil {
		fail(fmt.Errorf("transfer interrupted: %w", err), false)
		return
	}
	var theirSum [32]byte
	if _, err := io.ReadFull(br, theirSum[:]); err != nil {
		fail(fmt.Errorf("transfer interrupted: %w", err), false)
		return
	}
	if !bytes.Equal(theirSum[:], sum.Sum(nil)) {
		fail(errors.New("checksum mismatch — file was corrupted in transit"), true)
		return
	}
	if err := tmp.Close(); err != nil {
		fail(err, true)
		return
	}
	final, err := placeFile(tmpName, target)
	if err != nil {
		fail(err, true)
		return
	}
	tmpName = ""
	rp, _ := filepath.Rel(base, final)
	enc.Encode(reply{OK: true, Saved: filepath.ToSlash(rp)})
	ev.OK = true
	ev.Name = filepath.ToSlash(rp)
	n.addEvent(ev)
	log.Printf("received %s from %s (%d bytes)", final, friend.Name, h.Size)
}

func (n *Node) dial(f Friend, timeout time.Duration) (*tls.Conn, error) {
	d := &net.Dialer{Timeout: timeout}
	c, err := tls.DialWithDialer(d, "tcp", f.Addr, n.clientTLS(f.Key))
	if err != nil {
		n.setStatus(f.Key, false, "")
		return nil, fmt.Errorf("can't reach %s at %s: %w", f.Name, f.Addr, err)
	}
	return c, nil
}

// SendFile streams size bytes from r to the friend with the given key.
func (n *Node) SendFile(key, name string, size int64, r io.Reader) (string, error) {
	f, ok := n.store.FriendByKey(key)
	if !ok {
		return "", errors.New("unknown friend")
	}
	ev := Event{Time: time.Now(), Dir: "out", Friend: f.Name, Name: name, Size: size}
	saved, err := n.sendFile(f, name, size, r)
	if err != nil {
		ev.Error = err.Error()
	} else {
		ev.OK = true
		ev.Name = saved
	}
	n.addEvent(ev)
	return saved, err
}

func (n *Node) sendFile(f Friend, name string, size int64, r io.Reader) (string, error) {
	rel, err := cleanRelPath(name)
	if err != nil {
		return "", err
	}
	c, err := n.dial(f, 10*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	n.setStatus(f.Key, true, "")
	ic := idleConn{c}
	br := bufio.NewReaderSize(ic, maxHeader)
	if err := json.NewEncoder(ic).Encode(header{Type: "file", Name: rel, Size: size}); err != nil {
		return "", err
	}
	var rp reply
	if err := readJSON(br, &rp); err != nil {
		return "", fmt.Errorf("no answer from %s: %w", f.Name, err)
	}
	if !rp.OK {
		return "", fmt.Errorf("%s refused: %s", f.Name, rp.Error)
	}
	sum := sha256.New()
	bw := bufio.NewWriterSize(ic, 256<<10)
	if _, err := io.CopyN(io.MultiWriter(bw, sum), r, size); err != nil {
		return "", fmt.Errorf("sending: %w", err)
	}
	bw.Write(sum.Sum(nil))
	if err := bw.Flush(); err != nil {
		return "", fmt.Errorf("sending: %w", err)
	}
	if err := readJSON(br, &rp); err != nil {
		return "", fmt.Errorf("no confirmation from %s: %w", f.Name, err)
	}
	if !rp.OK {
		return "", fmt.Errorf("%s: %s", f.Name, rp.Error)
	}
	return rp.Saved, nil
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
	} else {
		n.setStatus(f.Key, false, "")
	}
}

func (n *Node) PingAll() {
	var wg sync.WaitGroup
	for _, f := range n.store.Get().Friends {
		wg.Add(1)
		go func(f Friend) { defer wg.Done(); n.Ping(f) }(f)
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
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = append(n.events, e)
	if len(n.events) > 300 {
		n.events = n.events[len(n.events)-300:]
	}
}

func (n *Node) Events() []Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]Event, len(n.events))
	for i, e := range n.events {
		out[len(out)-1-i] = e
	}
	return out
}
