package main

// Finding each other without a server of our own.
//
// Two PCs behind home routers can't just dial each other: neither knows the
// other's current address, and both routers block uninvited traffic. So each
// Courier keeps a line open to a few free, public "message boards" (MQTT
// brokers; no account needed) and uses them for one thing: swapping current
// addresses with a friend. Files and messages never go through a board.
//
// A board is not trusted at all. Notes are pinned under a name only the two
// friends can work out, and sealed with a key only they share, so a board sees
// random-looking names and unreadable bytes. Tampered or forged notes fail to
// open and are ignored. If a board lies or disappears, the worst case is that
// friends don't find each other.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math/big"
	"net"
	"slices"
	"sync"
	"time"
)

var defaultBoards = []string{"broker.emqx.io:8883", "broker.hivemq.com:8883", "test.mosquitto.org:8883"}

// note is one message on a board.
type note struct {
	Kind  string   `json:"k"`           // "call" (I want to connect) or "answer"; "who" and "me" look up an invite code
	From  string   `json:"f"`           // sender's key
	ID    string   `json:"i"`           // ties an answer to its call
	Addrs []string `json:"a,omitempty"` // where the sender can be reached right now

	Invite string `json:"v,omitempty"` // full invite, for someone who typed our four words (code.go)
}

// channel is a private two-way line between two people: one topic each way.
type channel struct {
	out, in string
	seal    cipher.AEAD
	peer    string      // the friend's key; "" on our own invite, where anyone holding the code may write
	found   chan Invite // set while we're looking up someone's code
}

func newChannel(secret []byte, me, them, peer string) (channel, error) {
	topic := func(to string) (string, error) {
		b, err := hkdf.Key(sha256.New, secret, nil, "courier/1 topic to "+to, 16)
		return "courier/" + hex.EncodeToString(b), err
	}
	out, err := topic(them)
	if err != nil {
		return channel{}, err
	}
	in, err := topic(me)
	if err != nil {
		return channel{}, err
	}
	key, err := hkdf.Key(sha256.New, secret, nil, "courier/1 seal", 32)
	if err != nil {
		return channel{}, err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return channel{}, err
	}
	aead, err := cipher.NewGCM(blk)
	return channel{out: out, in: in, seal: aead, peer: peer}, err
}

// The topic is authenticated too, so a note can't be replayed back at its sender.
func (c channel) sealNote(s note) []byte {
	nonce := make([]byte, c.seal.NonceSize())
	rand.Read(nonce)
	return c.seal.Seal(nonce, nonce, mustJSON(s), []byte(c.out))
}

func (c channel) openNote(b []byte) (s note, err error) {
	ns := c.seal.NonceSize()
	if len(b) < ns {
		return s, errors.New("too short")
	}
	plain, err := c.seal.Open(nil, b[:ns], b[ns:], []byte(c.in))
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(plain, &s); err != nil {
		return s, err
	}
	if !validKey(s.From) || (c.peer != "" && s.From != c.peer) {
		return s, errors.New("not from who it should be")
	}
	return s, nil
}

// friendSecret is known only to the two friends: X25519 between their
// identity keys, converted from ed25519 the standard way (RFC 7748 §4.1).
func friendSecret(me ed25519.PrivateKey, theirKey string) ([]byte, error) {
	h := sha512.Sum512(me.Seed())
	priv, err := ecdh.X25519().NewPrivateKey(h[:32])
	if err != nil {
		return nil, err
	}
	pub, err := base64.RawURLEncoding.DecodeString(theirKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("bad key")
	}
	// u = (1+y)/(1-y) mod 2^255-19. Public values only, so big.Int is fine.
	p := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	le := slices.Clone(pub)
	le[31] &= 0x7f
	slices.Reverse(le)
	y, one := new(big.Int).SetBytes(le), big.NewInt(1)
	inv := new(big.Int).ModInverse(new(big.Int).Mod(new(big.Int).Sub(one, y), p), p)
	if inv == nil {
		return nil, errors.New("bad key")
	}
	u := new(big.Int).Mul(new(big.Int).Add(one, y), inv)
	ub := u.Mod(u, p).FillBytes(make([]byte, 32))
	slices.Reverse(ub)
	xpub, err := ecdh.X25519().NewPublicKey(ub)
	if err != nil {
		return nil, err
	}
	return priv.ECDH(xpub)
}

// signaler keeps the board connections and routes notes.
type signaler struct {
	n        *Node
	boards   []*board
	onSignal func(channel, note)
	onUp     func() // called when we go from no boards to at least one

	mu      sync.Mutex
	secrets map[string][]byte    // friend key -> shared secret
	lookups map[string]channel   // codes being looked up right now
	seen    map[string]time.Time // notes arrive once per board: act on the first
	up      int
}

func newSignaler(n *Node, addrs []string) *signaler {
	s := &signaler{n: n, secrets: map[string][]byte{}, lookups: map[string]channel{}, seen: map[string]time.Time{}}
	for _, a := range addrs {
		s.boards = append(s.boards, &board{addr: a, subs: map[string]bool{}, kick: make(chan struct{}, 1)})
	}
	return s
}

func (s *signaler) start(ctx context.Context) {
	for _, b := range s.boards {
		go s.keepConnected(ctx, b)
	}
}

// reconnect starts every board connection over, without waiting out a pause.
func (s *signaler) reconnect() {
	for _, b := range s.boards {
		b.mu.Lock()
		if b.conn != nil {
			b.conn.Close()
		}
		b.mu.Unlock()
		select {
		case b.kick <- struct{}{}:
		default:
		}
	}
	for i := 0; i < 50 && s.connected() > 0; i++ {
		time.Sleep(10 * time.Millisecond) // so nobody tries to call over the old ones
	}
}

func (s *signaler) connected() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.up
}

// friendChannels are the lines to one friend. Until pairing is finished
// that includes the line both sides can work out from the invite code.
func (s *signaler) friendChannels(f Friend) []channel {
	var out []channel
	s.mu.Lock()
	sec := s.secrets[f.Key]
	if sec == nil {
		var err error
		if sec, err = friendSecret(s.n.id.Priv, f.Key); err == nil {
			s.secrets[f.Key] = sec
		}
	}
	s.mu.Unlock()
	if sec != nil {
		if c, err := newChannel(sec, s.n.id.Key, f.Key, f.Key); err == nil {
			out = append(out, c)
		}
	}
	if f.PairSecret != "" {
		if c, err := newChannel([]byte(f.PairSecret), "guest", "host", f.Key); err == nil {
			out = append(out, c)
		}
	}
	return out
}

func (s *signaler) channels() map[string]channel {
	cfg := s.n.store.Get()
	s.mu.Lock()
	m := maps.Clone(s.lookups)
	s.mu.Unlock()
	for _, f := range cfg.Friends {
		for _, c := range s.friendChannels(f) {
			m[c.in] = c
		}
	}
	if cfg.PairSecret != "" {
		if c, err := newChannel([]byte(cfg.PairSecret), "host", "guest", ""); err == nil {
			m[c.in] = c
		}
	}
	return m
}

// post puts a note on every board we can reach. Subscriptions go first on
// the same connection, so the answer can't arrive before we're listening.
func (s *signaler) post(c channel, sig note) {
	sig.From = s.n.id.Key
	chans := s.channels()
	for _, b := range s.boards {
		b.sync(chans)
		b.publish(c.out, c.sealNote(sig))
	}
}

func (s *signaler) receive(topic string, payload []byte) {
	c, ok := s.channels()[topic]
	if !ok {
		return
	}
	sig, err := c.openNote(payload)
	if err != nil || sig.From == s.n.id.Key {
		return
	}
	id := sig.Kind + sig.From + sig.ID
	now := time.Now()
	s.mu.Lock()
	_, dup := s.seen[id]
	for k, t := range s.seen {
		if now.Sub(t) > 10*time.Minute {
			delete(s.seen, k)
		}
	}
	s.seen[id] = now
	s.mu.Unlock()
	if !dup {
		s.onSignal(c, sig)
	}
}

func (s *signaler) keepConnected(ctx context.Context, b *board) {
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := b.session(ctx, s)
		if time.Since(start) > time.Minute {
			backoff = 2 * time.Second
		}
		if ctx.Err() == nil {
			log.Printf("message board %s: %v (retrying in %s)", b.addr, err, backoff)
		}
		select {
		case <-ctx.Done():
		case <-b.kick:
			backoff = 2 * time.Second
		case <-time.After(backoff):
			backoff = min(backoff*2, 5*time.Minute)
		}
	}
}

// ───────────────────────────── MQTT 3.1.1 ─────────────────────────────
// Just the handful of packets we need: connect, subscribe, publish, ping.

type board struct {
	addr string
	mu   sync.Mutex
	conn net.Conn // nil while disconnected
	subs map[string]bool
	pid  uint16
	kick chan struct{} // reconnect now
}

func mqttStr(s string) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...)
}

func mqttPacket(first byte, body []byte) []byte {
	return append(binary.AppendUvarint([]byte{first}, uint64(len(body))), body...)
}

func readMQTT(r io.Reader) (first byte, body []byte, err error) {
	var one [1]byte
	if _, err = io.ReadFull(r, one[:]); err != nil {
		return
	}
	first = one[0]
	size := 0
	for shift := 0; ; shift += 7 {
		if shift > 21 {
			return first, nil, errors.New("bad packet")
		}
		if _, err = io.ReadFull(r, one[:]); err != nil {
			return
		}
		size |= int(one[0]&0x7f) << shift
		if one[0]&0x80 == 0 {
			break
		}
	}
	if size > 64<<10 {
		return first, nil, errors.New("packet too large")
	}
	body = make([]byte, size)
	_, err = io.ReadFull(r, body)
	return
}

// write must be called with b.mu held.
func (b *board) write(pkt []byte) {
	if b.conn == nil {
		return
	}
	b.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := b.conn.Write(pkt); err != nil {
		b.conn.Close() // the read loop notices and reconnects
	}
}

// sync subscribes to exactly the topics we need right now.
func (b *board) sync(want map[string]channel) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn == nil {
		return
	}
	send := func(first byte, topic string, tail ...byte) {
		b.pid = max(1, b.pid+1)
		body := append(binary.BigEndian.AppendUint16(nil, b.pid), mqttStr(topic)...)
		b.write(mqttPacket(first, append(body, tail...)))
	}
	for t := range want {
		if !b.subs[t] {
			b.subs[t] = true
			send(0x82, t, 0)
		}
	}
	for t := range b.subs {
		if _, ok := want[t]; !ok {
			delete(b.subs, t)
			send(0xa2, t)
		}
	}
}

func (b *board) publish(topic string, payload []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.write(mqttPacket(0x30, append(mqttStr(topic), payload...)))
}

func (b *board) session(ctx context.Context, s *signaler) error {
	// The board's certificate isn't checked on purpose: these are strangers'
	// servers either way, everything we post is already sealed, and an expired
	// certificate on a free service shouldn't stop friends from connecting.
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{InsecureSkipVerify: true}}
	c, err := d.DialContext(ctx, "tcp", b.addr)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

	c.SetDeadline(time.Now().Add(15 * time.Second))
	hello := append(mqttStr("MQTT"), 4, 2, 0, 60) // v3.1.1, clean session, 60 s keep-alive
	if _, err := c.Write(mqttPacket(0x10, append(hello, mqttStr("c"+randomHex(10))...))); err != nil {
		return err
	}
	first, body, err := readMQTT(c)
	if err != nil {
		return err
	}
	if first != 0x20 || len(body) != 2 || body[1] != 0 {
		return fmt.Errorf("refused us (% x)", body)
	}
	c.SetDeadline(time.Time{})

	b.mu.Lock()
	b.conn, b.subs = c, map[string]bool{}
	b.mu.Unlock()
	b.sync(s.channels())
	s.mu.Lock()
	s.up++
	firstUp := s.up == 1
	s.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.conn = nil
		b.mu.Unlock()
		s.mu.Lock()
		s.up--
		s.mu.Unlock()
	}()
	if firstUp && s.onUp != nil {
		go s.onUp()
	}

	quit := make(chan struct{})
	defer close(quit)
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for i := 1; ; i++ {
			select {
			case <-quit:
				return
			case <-t.C:
			}
			b.sync(s.channels()) // pick up new friends and new invite codes
			if i%12 == 0 {
				b.mu.Lock()
				b.write([]byte{0xc0, 0})
				b.mu.Unlock()
			}
		}
	}()
	for {
		c.SetReadDeadline(time.Now().Add(70 * time.Second))
		first, body, err := readMQTT(c)
		if err != nil {
			return err
		}
		if first&0xf0 != 0x30 || len(body) < 2 {
			continue
		}
		tl := int(binary.BigEndian.Uint16(body))
		if first&0x06 != 0 || len(body) < 2+tl {
			continue
		}
		go s.receive(string(body[2:2+tl]), body[2+tl:])
	}
}
