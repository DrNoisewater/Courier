package main

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Two friends on different networks (no direct address at all) pair with
// one pasted code and swap files through the relay in both directions.
func TestRelayPairAndTransfer(t *testing.T) {
	rid, _ := loadOrCreateIdentity(t.TempDir())
	rs := NewRelayServer(rid, "secret-token")
	if err := rs.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	relay := RelayInfo{Addrs: []string{rs.Addr()}, Key: rid.Key, Token: "secret-token"}

	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	stop := make(chan struct{})
	defer close(stop)
	alice.store.Update(func(c *Config) error { c.Relay = &relay; return nil })
	go alice.relayLoop(stop)
	go bob.relayLoop(stop)
	waitFor(t, "alice on relay", func() bool { ok, _ := alice.RelayState(); return ok })

	// Bob pastes Alice's invite. Strip the direct address to force the relay.
	inv, err := decodeInvite(alice.Invite())
	if err != nil {
		t.Fatal(err)
	}
	if inv.Relay == nil || inv.Secret == "" {
		t.Fatal("invite is missing relay or pairing secret")
	}
	f := Friend{Name: inv.Name, Key: inv.Key, PairSecret: inv.Secret}
	bob.store.Update(func(c *Config) error { c.Relay = inv.Relay; c.Friends = append(c.Friends, f); return nil })
	bob.kickRelay()
	waitFor(t, "bob on relay", func() bool { ok, _ := bob.RelayState(); return ok })

	if err := bob.Pair(f); err != nil {
		t.Fatal(err)
	}
	if _, ok := alice.store.FriendByKey(bob.id.Key); !ok {
		t.Fatal("alice didn't auto-add bob")
	}
	// Alice only knows Bob's (bogus test) address; force relay by clearing it.
	alice.store.Update(func(c *Config) error { c.Friends[0].Addr = ""; return nil })

	data := make([]byte, 2<<20)
	rand.Read(data)
	if _, err := bob.SendFile(alice.id.Key, "proj/a.bin", int64(len(data)), bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(alice.store.Get().ReceiveDir, "Bob", "proj", "a.bin"))
	if !bytes.Equal(got, data) {
		t.Fatal("relay transfer corrupted")
	}
	if _, err := alice.SendFile(bob.id.Key, "reply.txt", 2, strings.NewReader("hi")); err != nil {
		t.Fatal("alice → bob over relay:", err)
	}
	if s := alice.Status(bob.id.Key); s.Via != "relay" {
		t.Fatalf("expected relay route, got %q", s.Via)
	}

	// The invite secret is single-use: a third person can't reuse it.
	mallory := newTestNode(t, "Mallory")
	mallory.store.Update(func(c *Config) error { c.Relay = inv.Relay; return nil })
	if err := mallory.Pair(Friend{Name: "Alice", Key: inv.Key, PairSecret: inv.Secret}); err == nil {
		t.Fatal("reused invite code was accepted")
	}
	if _, ok := alice.store.FriendByKey(mallory.id.Key); ok {
		t.Fatal("mallory got added")
	}
}

func TestRelayRejectsWrongToken(t *testing.T) {
	rid, _ := loadOrCreateIdentity(t.TempDir())
	rs := NewRelayServer(rid, "right")
	rs.Listen("127.0.0.1:0")
	defer rs.Close()
	n := newTestNode(t, "X")
	_, err := n.relayOpen(RelayInfo{Addrs: []string{rs.Addr()}, Key: rid.Key, Token: "wrong"}, relayReq{Op: "listen"}, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("expected token error, got %v", err)
	}
	// Wrong relay key (impostor relay) is refused too.
	_, err = n.relayOpen(RelayInfo{Addrs: []string{rs.Addr()}, Key: n.id.Key, Token: "right"}, relayReq{Op: "listen"}, 2*time.Second)
	if err == nil {
		t.Fatal("connected to relay with wrong key")
	}
}

func TestRelayCodeRoundTrip(t *testing.T) {
	rid, _ := loadOrCreateIdentity(t.TempDir())
	r := RelayInfo{Addrs: []string{"home.example.com:47800", "192.168.1.5:47800"}, Key: rid.Key, Token: "t"}
	got, err := decodeRelayCode(encodeRelayCode(r))
	if err != nil || got.Key != r.Key || len(got.Addrs) != 2 {
		t.Fatal(got, err)
	}
}
