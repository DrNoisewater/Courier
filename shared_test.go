package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSharedFilesAreSentAndCleanedUp(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	stale := filepath.Join(alice.dataDir, "outgoing", "left-by-a-crash")
	os.MkdirAll(stale, 0o700)
	stop := make(chan struct{})
	defer close(stop)
	go alice.outboxLoop(stop)
	waitUntil(t, "old leftovers to go", func() bool { _, err := os.Stat(stale); return os.IsNotExist(err) })

	ui, err := NewUI(alice, 47701, alice.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	post := func(path string) int {
		r := httptest.NewRequest("POST", path, nil)
		r.Host = "127.0.0.1:47701"
		r.Header.Set("X-Courier", "1")
		r.AddCookie(&http.Cookie{Name: "courier", Value: ui.token})
		w := httptest.NewRecorder()
		ui.Handler().ServeHTTP(w, r)
		return w.Code
	}
	put(t, alice.sharedDir(), "beach 🏖.jpg", "sand")
	put(t, alice.sharedDir(), ".half-copied.mp4", "not yet")
	if c := post("/api/shared/send?key=nobody"); c != 400 {
		t.Fatalf("sent to a stranger: %d", c)
	}
	if c := post("/api/shared/send?key=" + bob.id.Key); c != 200 {
		t.Fatalf("send: %d", c)
	}
	recv := filepath.Join(bob.store.Get().ReceiveDir, "Alice")
	waitUntil(t, "the photo", func() bool { return read(recv, "beach 🏖.jpg") == "sand" })
	waitUntil(t, "our copy to be deleted", func() bool {
		left, _ := os.ReadDir(filepath.Join(alice.dataDir, "outgoing"))
		return len(left) == 0 && len(alice.outbox.list()) == 0
	})
	if _, err := os.Stat(filepath.Join(recv, ".half-copied.mp4")); err == nil {
		t.Fatal("sent a file that was still being copied")
	}

	put(t, alice.sharedDir(), "no.txt", "changed my mind")
	if c := post("/api/shared/clear"); c != 200 || len(alice.sharedFiles()) != 0 {
		t.Fatalf("clear: %d, %v", c, alice.sharedFiles())
	}
}

func TestReconnectsAfterNetworkChange(t *testing.T) {
	board, stun := fakeBoard(t, "127.0.0.1:0"), fakeStun(t, "127.0.0.1:0")
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	alice.store.Update(func(c *Config) error { c.Friends = []Friend{{Name: "Bob", Key: bob.id.Key}}; return nil })
	bob.store.Update(func(c *Config) error { c.Friends = []Friend{{Name: "Alice", Key: alice.id.Key}}; return nil })
	goOnline(t, alice, board, stun)
	goOnline(t, bob, board, stun)
	waitUntil(t, "the first link", func() bool { return alice.p2p.live(bob.id.Key) != nil })
	old := alice.p2p.live(bob.id.Key)

	alice.networkChanged(true)
	if old.Context().Err() == nil {
		t.Fatal("kept a link over a network that's gone")
	}
	waitUntil(t, "a new link", func() bool { c := alice.p2p.live(bob.id.Key); return c != nil && c != old })
	if err := alice.SendText(bob.id.Key, "back again"); err != nil {
		t.Fatal(err)
	}
}
