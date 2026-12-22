package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBoard is a tiny MQTT broker, standing in for the public ones.
func fakeBoard(t testing.TB, addr string) string {
	id, err := loadOrCreateIdentity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{id.Cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	subs := map[string]map[net.Conn]bool{}
	serve := func(c net.Conn) {
		defer c.Close()
		defer func() {
			mu.Lock()
			for _, m := range subs {
				delete(m, c)
			}
			mu.Unlock()
		}()
		for {
			first, body, err := readMQTT(c)
			if err != nil {
				return
			}
			mu.Lock()
			switch first {
			case 0x10:
				c.Write([]byte{0x20, 2, 0, 0})
			case 0xc0:
				c.Write([]byte{0xd0, 0})
			case 0x82, 0xa2:
				topic := string(body[4 : 4+binary.BigEndian.Uint16(body[2:])])
				if subs[topic] == nil {
					subs[topic] = map[net.Conn]bool{}
				}
				if first == 0x82 {
					subs[topic][c] = true
					c.Write([]byte{0x90, 3, body[0], body[1], 0})
				} else {
					delete(subs[topic], c)
				}
			case 0x30:
				topic := string(body[2 : 2+binary.BigEndian.Uint16(body)])
				for sub := range subs[topic] {
					sub.Write(mqttPacket(0x30, body))
				}
			}
			mu.Unlock()
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return ln.Addr().String()
}

func fakeStun(t testing.TB, addr string) string {
	c, err := net.ListenPacket("udp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 20 {
				continue
			}
			a := from.(*net.UDPAddr)
			out := append([]byte{1, 1, 0, 12}, buf[4:20]...)
			out = append(out, 0, 0x20, 0, 8, 0, 1)
			out = binary.BigEndian.AppendUint16(out, uint16(a.Port)^(stunMagic>>16))
			out = binary.BigEndian.AppendUint32(out, binary.BigEndian.Uint32(a.IP.To4())^stunMagic)
			c.WriteTo(out, from)
		}
	}()
	return c.LocalAddr().String()
}

// TestServeFakeInternet isn't a test: it runs the stand-in services on fixed
// addresses for trying real Courier processes behind simulated routers.
func TestServeFakeInternet(t *testing.T) {
	ips := os.Getenv("COURIER_FAKE_INTERNET")
	if ips == "" {
		t.Skip("only for manual network simulations")
	}
	for _, ip := range strings.Split(ips, ",") {
		fakeBoard(t, ip+":8883")
		fakeStun(t, ip+":3478")
	}
	select {}
}

func goOnline(t *testing.T, n *Node, board, stun string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := n.startP2P(ctx, 0, []string{board}, []string{stun}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "board connection", func() bool { return n.p2p.sig.connected() > 0 })
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// accept an invite the way the control panel does, minus any usable address.
func useInvite(t *testing.T, n *Node, code string) Friend {
	t.Helper()
	inv, err := decodeInvite(code)
	if err != nil {
		t.Fatal(err)
	}
	f := Friend{Name: inv.Name, Key: inv.Key, PairSecret: inv.Secret}
	n.store.Update(func(c *Config) error { c.Friends = append(c.Friends, f); return nil })
	return f
}

func TestConnectWithOnlyAnInviteCode(t *testing.T) {
	board, stun := fakeBoard(t, "127.0.0.1:0"), fakeStun(t, "127.0.0.1:0")
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	goOnline(t, alice, board, stun)
	goOnline(t, bob, board, stun)

	if err := bob.Pair(useInvite(t, bob, alice.Invite())); err != nil {
		t.Fatal(err)
	}
	if _, ok := alice.store.FriendByKey(bob.id.Key); !ok {
		t.Fatal("Alice didn't get Bob as a friend")
	}
	// Bob tried several of Alice's addresses; she must only count the one he kept.
	alice.p2p.mu.Lock()
	links := len(alice.p2p.conns[bob.id.Key])
	alice.p2p.mu.Unlock()
	if links != 1 {
		t.Fatalf("Alice counts %d links to Bob, want 1", links)
	}

	data := make([]byte, 9<<20+5)
	rand.Read(data)
	for _, dir := range []struct{ from, to *Node }{{alice, bob}, {bob, alice}} {
		if _, err := dir.from.SendFile(dir.to.id.Key, "riff.wav", int64(len(data)), bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dir.to.store.Get().ReceiveDir, dir.from.store.Get().Name, "riff.wav"))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("content mismatch: %v", err)
		}
	}
	if via := alice.Status(bob.id.Key).Via; via != "internet" {
		t.Fatalf("went via %q", via)
	}

	bob.p2p.close()
	waitUntil(t, "Alice to notice Bob left", func() bool { return !alice.Status(bob.id.Key).Online })
}

func TestStrangerCannotLink(t *testing.T) {
	board, stun := fakeBoard(t, "127.0.0.1:0"), fakeStun(t, "127.0.0.1:0")
	alice, mallory := newTestNode(t, "Alice"), newTestNode(t, "Mallory")
	goOnline(t, alice, board, stun)
	goOnline(t, mallory, board, stun)
	// Mallory knows Alice's key but has a used-up invite code.
	inv, _ := decodeInvite(alice.Invite())
	alice.store.Update(func(c *Config) error { c.renewInvite(); return nil })
	inv.Relay, inv.Addr = nil, ""
	if err := mallory.Pair(useInvite(t, mallory, encodeInvite(inv))); err == nil {
		t.Fatal("a used invite code still worked")
	}
	// Even with Alice's address in hand, the link is closed on arrival.
	conf := mallory.clientTLS(alice.id.Key)
	conf.NextProtos = []string{quicProto}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := mallory.p2p.tr.Dial(ctx, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: alice.p2p.udp.LocalAddr().(*net.UDPAddr).Port}, conf, quicConf)
	if err != nil {
		return
	}
	select {
	case <-c.Context().Done():
	case <-ctx.Done():
		t.Fatal("Alice kept a link to a stranger")
	}
}

func TestNotesAreSealed(t *testing.T) {
	alice, bob, eve := newTestNode(t, "A"), newTestNode(t, "B"), newTestNode(t, "E")
	line := func(me, them *Node) channel {
		return newSignaler(me, nil).friendChannels(Friend{Key: them.id.Key})[0]
	}
	ab, ba := line(alice, bob), line(bob, alice)
	if ab.out != ba.in || ab.in != ba.out || ab.in == ab.out {
		t.Fatal("the two ends don't line up")
	}
	n := ab.sealNote(note{Kind: "call", From: alice.id.Key, ID: "x"})
	if got, err := ba.openNote(n); err != nil || got.ID != "x" {
		t.Fatalf("Bob can't read it: %v", err)
	}
	if _, err := ab.openNote(n); err == nil {
		t.Fatal("a note could be bounced back to its sender")
	}
	if _, err := line(eve, alice).openNote(n); err == nil {
		t.Fatal("Eve could read it")
	}
	if _, err := ba.openNote(ab.sealNote(note{Kind: "call", From: eve.id.Key})); err == nil {
		t.Fatal("accepted a note claiming to be from someone else")
	}
	n[len(n)-1] ^= 1
	if _, err := ba.openNote(n); err == nil {
		t.Fatal("tampered note accepted")
	}
}

func TestQueuedClipArrivesWhenFriendComesOnline(t *testing.T) {
	board, stun := fakeBoard(t, "127.0.0.1:0"), fakeStun(t, "127.0.0.1:0")
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	alice.store.Update(func(c *Config) error { c.Friends = []Friend{{Name: "Bob", Key: bob.id.Key}}; return nil })
	bob.store.Update(func(c *Config) error { c.Friends = []Friend{{Name: "Alice", Key: alice.id.Key}}; return nil })
	stop := make(chan struct{})
	defer close(stop)
	go alice.outboxLoop(stop)
	goOnline(t, alice, board, stun)

	clip := filepath.Join(t.TempDir(), "solo.wav")
	os.WriteFile(clip, []byte("twang"), 0o600)
	alice.outbox.add(&outItem{ID: randomHex(16), Key: bob.id.Key, Name: "solo.wav", Path: clip, Size: 5})
	waitUntil(t, "first attempt to give up", func() bool { l := alice.outbox.list(); return len(l) == 1 && !l[0].Sending })

	goOnline(t, bob, board, stun) // Bob opens Courier: nobody has to press anything
	got := filepath.Join(bob.store.Get().ReceiveDir, "Alice", "solo.wav")
	waitUntil(t, "the clip", func() bool { b, _ := os.ReadFile(got); return string(b) == "twang" })
	waitUntil(t, "the queue to empty", func() bool { return len(alice.outbox.list()) == 0 })
}

func TestFourWordCode(t *testing.T) {
	board, stun := fakeBoard(t, "127.0.0.1:0"), fakeStun(t, "127.0.0.1:0")
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	goOnline(t, alice, board, stun)
	goOnline(t, bob, board, stun)

	code := alice.store.Get().PairCode
	typed, err := parseCode("Let's use Courier! Type this in: " + strings.ToUpper(code) + "\nSee you there.")
	if err != nil || typed != code {
		t.Fatalf("read %q as %q (%v)", code, typed, err)
	}
	inv, err := bob.lookUpCode(typed)
	if err != nil || inv.Key != alice.id.Key {
		t.Fatalf("got %+v, %v", inv, err)
	}
	inv.Relay, inv.Addr = nil, ""
	if err := bob.Pair(useInvite(t, bob, encodeInvite(inv))); err != nil {
		t.Fatal(err)
	}
	if c := alice.store.Get().PairCode; c == code {
		t.Fatal("the code still works after being used")
	}
}

func TestParseCode(t *testing.T) {
	for in, want := range map[string]string{
		"guitar-tiger-river-moon": "guitar-tiger-river-moon", " Guitar  tiger, RIVER moon ": "guitar-tiger-river-moon", "guit tige rive moon": "guitar-tiger-river-moon",
	} {
		if got, err := parseCode(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := parseCode("giutar tiger river moon"); err == nil || !strings.Contains(err.Error(), `"guitar"`) {
		t.Errorf("no helpful suggestion: %v", err)
	}
	if _, err := parseCode("tiger river"); err == nil {
		t.Error("accepted two words")
	}
}
