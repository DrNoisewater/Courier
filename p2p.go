package main

// Direct connections between two PCs that are both behind home routers.
//
//  1. Ask a public STUN server "what address do you see me coming from?"
//  2. Swap those addresses with the friend over a message board (signal.go).
//  3. Both sides send to each other at the same moment. Each router sees its
//     own PC talking first, so it lets the other's packets in ("hole punching").
//  4. Run QUIC over that path: one encrypted link both sides open streams on.
//
// Every stream then carries the same friend-to-friend TLS session as a direct
// or relayed connection, so nothing about who is trusted changes here.

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
)

var defaultStun = []string{"stun.l.google.com:19302", "stun.cloudflare.com:3478", "stun.nextcloud.com:3478"}

const (
	quicProto   = "courier/1"
	stunMagic   = 0x2112A442
	answerWait  = 7 * time.Second
	connectWait = 9 * time.Second
	maxAddrs    = 12
)

var quicConf = &quic.Config{
	HandshakeIdleTimeout:       connectWait,
	MaxIdleTimeout:             30 * time.Second,
	KeepAlivePeriod:            10 * time.Second, // also keeps the routers' hole open
	MaxIncomingStreams:         64,
	MaxIncomingUniStreams:      -1,
	InitialStreamReceiveWindow: 1 << 20,
	MaxStreamReceiveWindow:     16 << 20,
	MaxConnectionReceiveWindow: 32 << 20,
}

type p2p struct {
	n    *Node
	udp  *net.UDPConn
	tr   *quic.Transport
	sig  *signaler
	stun []string
	stop context.CancelFunc

	mu       sync.Mutex
	conns    map[string][]*quic.Conn
	calls    map[string]chan netip.AddrPort // our open calls: addresses to try
	guests   map[string]time.Time           // devices that just called using our invite code
	friends  map[string]*reach
	stunWait map[string]chan netip.AddrPort
	mapped   []netip.AddrPort // our public address as others see it
	mappedAt time.Time
	strict   bool // router gives every destination a different port: hard to punch through
}

// reach remembers how calling a friend went, so an offline friend isn't
// called every few seconds. They call us when they come online anyway.
type reach struct {
	dialing sync.Mutex
	err     error
	next    time.Time
	wait    time.Duration
	woken   int // counts wake calls
}

// startP2P must run before anything that dials.
func (n *Node) startP2P(ctx context.Context, port int, boards, stun []string) error {
	udp, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
	if err != nil { // port taken: any port will do, friends learn it when they call
		if udp, err = net.ListenUDP("udp", nil); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	p := &p2p{n: n, udp: udp, tr: &quic.Transport{Conn: udp}, stun: stun, stop: cancel,
		conns: map[string][]*quic.Conn{}, calls: map[string]chan netip.AddrPort{}, guests: map[string]time.Time{},
		friends: map[string]*reach{}, stunWait: map[string]chan netip.AddrPort{}}
	sc := n.serverTLS()
	sc.NextProtos = []string{quicProto}
	ln, err := p.tr.Listen(sc, quicConf)
	if err != nil {
		cancel()
		udp.Close()
		return err
	}
	p.sig = newSignaler(n, boards)
	p.sig.onSignal = p.onSignal
	p.sig.onUp = func() {
		for _, f := range n.store.Get().Friends {
			p.wake(f.Key)
		}
		n.PingAll() // tell friends we're here
	}
	n.p2p = p
	go p.readPackets(ctx)
	go func() {
		for {
			c, err := ln.Accept(ctx)
			if err != nil {
				return
			}
			go p.accept(c)
		}
	}()
	p.sig.start(ctx)
	return nil
}

func (p *p2p) close() {
	p.stop()
	p.mu.Lock()
	var all []*quic.Conn
	for _, cs := range p.conns {
		all = append(all, cs...)
	}
	p.mu.Unlock()
	for _, c := range all {
		c.CloseWithError(0, "bye") // friends see us go offline right away
	}
	p.tr.Close()
	p.udp.Close()
}

// ───────────────────────────── connections ─────────────────────────────

// streamConn makes one QUIC stream look like an ordinary connection.
type streamConn struct {
	*quic.Stream
	c *quic.Conn
}

func (s streamConn) LocalAddr() net.Addr  { return s.c.LocalAddr() }
func (s streamConn) RemoteAddr() net.Addr { return s.c.RemoteAddr() }
func (s streamConn) Close() error {
	s.CancelRead(0)
	return s.Stream.Close()
}

func (p *p2p) accept(c *quic.Conn) {
	key, err := peerKey([][]byte{c.ConnectionState().TLS.PeerCertificates[0].Raw})
	if err != nil {
		c.CloseWithError(1, "bad key")
		return
	}
	if _, friend := p.n.store.FriendByKey(key); !friend {
		p.mu.Lock()
		at, invited := p.guests[key]
		p.mu.Unlock()
		if !invited || time.Since(at) > 2*time.Minute {
			c.CloseWithError(1, "not a friend")
			return
		}
	}
	// A caller tries all our addresses at once and drops all but the first to
	// connect, without a goodbye. The one it kept is the one it uses, so wait
	// for that before counting on this link ourselves.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	st, err := c.AcceptStream(ctx)
	if err != nil {
		c.CloseWithError(0, "unused")
		return
	}
	go p.answer(st, c)
	p.serve(key, c)
}

func (p *p2p) answer(st *quic.Stream, c *quic.Conn) {
	p.n.handle(tls.Server(streamConn{st, c}, p.n.serverTLS()))
}

// serve answers requests on a link until it drops. Either side can open
// streams, no matter who placed the call.
func (p *p2p) serve(key string, c *quic.Conn) {
	p.mu.Lock()
	p.conns[key] = append(p.conns[key], c)
	p.mu.Unlock()
	log.Printf("linked with %s over the internet (%s)", fingerprint(key), c.RemoteAddr())
	for {
		st, err := c.AcceptStream(context.Background())
		if err != nil {
			break
		}
		go p.answer(st, c)
	}
	p.mu.Lock()
	p.conns[key] = slices.DeleteFunc(p.conns[key], func(x *quic.Conn) bool { return x == c })
	last := len(p.conns[key]) == 0
	p.mu.Unlock()
	if f, ok := p.n.store.FriendByKey(key); ok && last {
		p.wake(key)
		p.n.Ping(f) // gone for good, or just a changed address?
	}
}

// hangUp closes every link to someone, e.g. a friend you removed.
func (p *p2p) hangUp(key string) {
	p.mu.Lock()
	links := slices.Clone(p.conns[key])
	delete(p.guests, key)
	p.mu.Unlock()
	for _, c := range links {
		c.CloseWithError(0, "bye")
	}
}

// networkChanged gets a phone back online after it switched networks or slept.
// Links over a network that's gone are dropped, because they would look alive
// until they timed out. After sleep they may still work: PingAll finds out.
func (n *Node) networkChanged(dropLinks bool) {
	n.closePool()
	select {
	case n.relayKick <- struct{}{}:
	default:
	}
	if p := n.p2p; p == nil {
		go n.PingAll()
	} else {
		p.sig.reconnect() // once it's back, onUp calls every friend
		p.mu.Lock()
		p.mapped, p.mappedAt = nil, time.Time{}
		var all []*quic.Conn
		if dropLinks {
			for _, cs := range p.conns {
				all = append(all, cs...)
			}
		}
		p.mu.Unlock()
		for _, c := range all {
			c.CloseWithError(0, "network changed")
		}
	}
}

func (p *p2p) live(key string) *quic.Conn {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range slices.Backward(p.conns[key]) {
		if c.Context().Err() == nil {
			return c
		}
	}
	return nil
}

func (p *p2p) reach(key string) *reach {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.friends[key]
	if r == nil {
		r = &reach{}
		p.friends[key] = r
	}
	return r
}

// wake makes the next attempt call right away instead of waiting its turn:
// used when a person asked for something, or the network changed.
func (p *p2p) wake(key string) {
	r := p.reach(key)
	p.mu.Lock()
	defer p.mu.Unlock()
	r.next, r.wait = time.Time{}, 0
	r.woken++
}

func (p *p2p) dial(f Friend) (*tls.Conn, error) {
	for attempt := 0; ; attempt++ {
		qc, err := p.link(f)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		st, err := qc.OpenStreamSync(ctx)
		if err == nil {
			tc := tls.Client(streamConn{st, qc}, p.n.clientTLS(f.Key))
			if err = tc.HandshakeContext(ctx); err == nil {
				cancel()
				return tc, nil
			}
		}
		cancel()
		qc.CloseWithError(0, "not responding") // e.g. their PC went to sleep
		if attempt > 0 {
			return nil, fmt.Errorf("connection to %s lost: %w", f.Name, err)
		}
	}
}

// link returns the open link to a friend, calling them if there isn't one.
func (p *p2p) link(f Friend) (*quic.Conn, error) {
	if c := p.live(f.Key); c != nil {
		return c, nil
	}
	r := p.reach(f.Key)
	r.dialing.Lock() // several files at once share one call
	defer r.dialing.Unlock()
	if c := p.live(f.Key); c != nil {
		return c, nil
	}
	p.mu.Lock()
	next, last, woken := r.next, r.err, r.woken
	p.mu.Unlock()
	if last != nil && time.Now().Before(next) {
		return nil, last
	}
	c, err := p.call(f)
	p.mu.Lock()
	defer p.mu.Unlock()
	r.err = err
	if err == nil {
		r.wait = 0
		return c, nil
	}
	if r.woken != woken { // something changed during the call: no pause, the next one may work
		return nil, err
	}
	limit := 5 * time.Minute
	if f.PairSecret != "" { // they don't know us yet, so only we can call
		limit = 30 * time.Second
	}
	r.wait = min(max(r.wait*2, 10*time.Second), limit)
	r.next = time.Now().Add(r.wait)
	return nil, err
}

func (p *p2p) call(f Friend) (*quic.Conn, error) {
	if p.sig.connected() == 0 {
		return nil, errors.New("not connected to the internet yet")
	}
	id := randomHex(12)
	answers := make(chan netip.AddrPort, 32)
	p.mu.Lock()
	p.calls[id] = answers
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.calls, id); p.mu.Unlock() }()

	mine := p.addresses()
	for _, c := range p.sig.friendChannels(f) {
		p.sig.post(c, note{Kind: "call", ID: id, Addrs: mine})
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conf := p.n.clientTLS(f.Key)
	conf.NextProtos = []string{quicProto}
	won := make(chan *quic.Conn)
	tried := map[netip.AddrPort]bool{}
	timeout := time.NewTimer(answerWait)
	defer timeout.Stop()
	for {
		select {
		case a := <-answers:
			if tried[a] || len(tried) >= maxAddrs {
				continue
			}
			if len(tried) == 0 {
				timeout.Reset(connectWait)
			}
			tried[a] = true
			go func() {
				c, err := p.tr.Dial(ctx, net.UDPAddrFromAddrPort(a), conf, quicConf)
				if err != nil {
					return
				}
				select {
				case won <- c:
				case <-ctx.Done():
					c.CloseWithError(0, "spare")
				}
			}()
		case c := <-won:
			go p.serve(f.Key, c)
			return c, nil
		case <-timeout.C:
			if c := p.live(f.Key); c != nil { // they got through to us instead
				return c, nil
			}
			if len(tried) == 0 {
				return nil, fmt.Errorf("%s is offline (Courier isn't open on their side)", f.Name)
			}
			return nil, fmt.Errorf("%s is there, but one of your routers blocks direct connections. A relay gets around this (Settings → Advanced)", f.Name)
		}
	}
}

func (p *p2p) onSignal(c channel, s note) {
	if c.found != nil || s.Kind == "who" {
		if c.peer == "" { // only ever on invite code lines
			p.n.onLookup(c, s)
		}
		return
	}
	addrs := parseAddrs(s.Addrs)
	switch s.Kind {
	case "call":
		if c.peer == "" {
			p.mu.Lock()
			p.guests[s.From] = time.Now()
			p.mu.Unlock()
		}
		p.sig.post(c, note{Kind: "answer", ID: s.ID, Addrs: p.addresses()})
		p.punch(s.ID, addrs)
	case "answer":
		for _, a := range addrs {
			p.tryAddr(s.ID, a)
		}
	}
}

func (p *p2p) tryAddr(callID string, a netip.AddrPort) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ch := p.calls[callID]; ch != nil {
		select {
		case ch <- a:
		default:
		}
	}
}

// punch opens our router for a friend who is about to connect. The packets
// carry the call id, so if ours leave from an unexpected port the friend can
// still tell it's us and try that address too.
func (p *p2p) punch(callID string, addrs []netip.AddrPort) {
	id, err := hex.DecodeString(callID)
	if err != nil || len(id) != 12 {
		return
	}
	pkt := append([]byte{0, 0, 'C', 'P'}, id...)
	for range 30 {
		for _, a := range addrs {
			p.tr.WriteTo(pkt, net.UDPAddrFromAddrPort(a))
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// ───────────────────────────── addresses ─────────────────────────────

func parseAddrs(in []string) []netip.AddrPort {
	var out []netip.AddrPort
	for _, s := range in {
		a, err := netip.ParseAddrPort(s)
		if err != nil || a.Port() == 0 || !a.Addr().IsValid() || a.Addr().IsUnspecified() || a.Addr().IsMulticast() || len(out) >= maxAddrs {
			continue
		}
		out = append(out, a)
	}
	return out
}

// addresses lists everywhere this PC might be reachable: the public address
// STUN reports, plus local ones for friends on the same Wi-Fi or Tailscale.
func (p *p2p) addresses() []string {
	port := p.udp.LocalAddr().(*net.UDPAddr).Port
	var out []string
	add := func(a netip.AddrPort) {
		if s := a.String(); len(out) < maxAddrs && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, a := range p.publicAddrs() {
		add(a)
	}
	for _, i := range localIPs() {
		if ip, ok := netip.AddrFromSlice(i); ok && ip.Unmap().IsGlobalUnicast() {
			add(netip.AddrPortFrom(ip.Unmap(), uint16(port)))
		}
	}
	if len(out) == 0 {
		add(netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port)))
	}
	return out
}

func (p *p2p) publicAddrs() []netip.AddrPort {
	p.mu.Lock()
	if time.Since(p.mappedAt) < 20*time.Second {
		defer p.mu.Unlock()
		return p.mapped
	}
	p.mu.Unlock()

	got := make(chan netip.AddrPort, len(p.stun))
	for _, s := range p.stun {
		go func() {
			if a, err := p.askStun(s); err == nil {
				got <- a
			}
		}()
	}
	// Two answers are enough: they give the address, and comparing them
	// shows whether the router keeps it the same for everyone.
	var seen []netip.AddrPort
	deadline := time.After(1500 * time.Millisecond)
wait:
	for len(seen) < min(2, len(p.stun)) {
		select {
		case a := <-got:
			seen = append(seen, a)
		case <-deadline:
			break wait
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(seen) > 0 {
		p.strict = len(seen) > 1 && seen[0] != seen[1]
		p.mapped, p.mappedAt = seen, time.Now()
	} else if time.Since(p.mappedAt) > 2*time.Minute {
		p.mapped = nil
	}
	return p.mapped
}

func (p *p2p) askStun(server string) (netip.AddrPort, error) {
	addr, err := net.ResolveUDPAddr("udp4", server)
	if err != nil {
		return netip.AddrPort{}, err
	}
	tx := make([]byte, 12)
	rand.Read(tx)
	req := binary.BigEndian.AppendUint32([]byte{0, 1, 0, 0}, stunMagic) // binding request
	req = append(req, tx...)
	ch := make(chan netip.AddrPort, 1)
	p.mu.Lock()
	p.stunWait[string(tx)] = ch
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.stunWait, string(tx)); p.mu.Unlock() }()
	for range 3 {
		if _, err := p.tr.WriteTo(req, addr); err != nil {
			return netip.AddrPort{}, err
		}
		select {
		case a := <-ch:
			return a, nil
		case <-time.After(450 * time.Millisecond):
		}
	}
	return netip.AddrPort{}, errors.New("no answer")
}

// readPackets handles what arrives on our port and isn't QUIC: STUN replies
// and hole-punching packets.
func (p *p2p) readPackets(ctx context.Context) {
	buf := make([]byte, 1500)
	for {
		n, from, err := p.tr.ReadNonQUICPacket(ctx, buf)
		if err != nil {
			return
		}
		b := buf[:n]
		if n == 16 && string(b[:4]) == "\x00\x00CP" {
			a := from.(*net.UDPAddr).AddrPort()
			p.tryAddr(hex.EncodeToString(b[4:]), netip.AddrPortFrom(a.Addr().Unmap(), a.Port()))
			continue
		}
		if tx, a, ok := parseStun(b); ok {
			p.mu.Lock()
			if ch := p.stunWait[tx]; ch != nil {
				select {
				case ch <- a:
				default:
				}
			}
			p.mu.Unlock()
		}
	}
}

func parseStun(b []byte) (tx string, a netip.AddrPort, ok bool) {
	if len(b) < 20 || binary.BigEndian.Uint16(b) != 0x0101 || binary.BigEndian.Uint32(b[4:]) != stunMagic {
		return
	}
	tx = string(b[8:20])
	for at := b[20:]; len(at) >= 4; {
		typ, l := binary.BigEndian.Uint16(at), int(binary.BigEndian.Uint16(at[2:]))
		if len(at) < 4+l {
			return
		}
		if v := at[4 : 4+l]; typ == 0x0020 && l == 8 && v[1] == 1 { // XOR-MAPPED-ADDRESS, IPv4
			port := binary.BigEndian.Uint16(v[2:]) ^ (stunMagic >> 16)
			ip := binary.BigEndian.AppendUint32(nil, binary.BigEndian.Uint32(v[4:])^stunMagic)
			return tx, netip.AddrPortFrom(netip.AddrFrom4([4]byte(ip)), port), true
		}
		at = at[min(len(at), 4+(l+3)&^3):]
	}
	return
}

// NetState is what the control panel shows about reaching friends.
func (n *Node) NetState() string {
	switch {
	case n.p2p == nil:
		return "off"
	case n.p2p.sig.connected() == 0:
		return "connecting"
	}
	n.p2p.mu.Lock()
	defer n.p2p.mu.Unlock()
	if n.p2p.strict {
		return "strict"
	}
	return "ready"
}
