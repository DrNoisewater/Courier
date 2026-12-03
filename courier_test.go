package main

import (
	"bytes"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestNode(t *testing.T, name string) *Node {
	t.Helper()
	dir := t.TempDir()
	id, err := loadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := loadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Update(func(c *Config) error { c.Name = name; c.ReceiveDir = filepath.Join(dir, "recv"); return nil })
	n := NewNode(id, st)
	n.dataDir = dir
	if err := n.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.Close() })
	return n
}

func befriend(a, b *Node) {
	a.store.Update(func(c *Config) error {
		c.Friends = append(c.Friends, Friend{Name: b.store.Get().Name, Key: b.id.Key, Addr: b.Addr()})
		return nil
	})
}

func TestSendFileRoundTrip(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)

	data := make([]byte, 3<<20+17)
	rand.Read(data)
	saved, err := alice.SendFile(bob.id.Key, "project/src/main.go", int64(len(data)), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if saved != "project/src/main.go" {
		t.Fatalf("saved as %q", saved)
	}
	got, err := os.ReadFile(filepath.Join(bob.store.Get().ReceiveDir, "Alice", "project", "src", "main.go"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("content mismatch: %v", err)
	}

	// Sending again must not overwrite.
	saved, err = alice.SendFile(bob.id.Key, "project/src/main.go", 5, strings.NewReader("hello"))
	if err != nil || saved != "project/src/main (1).go" {
		t.Fatalf("second send: %q %v", saved, err)
	}

	// Empty files work too.
	if _, err := bob.SendFile(alice.id.Key, "empty.txt", 0, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}

	bob.Ping(Friend{Name: "Alice", Key: alice.id.Key, Addr: alice.Addr()})
	if s := bob.Status(alice.id.Key); !s.Online || s.RemoteName != "Alice" {
		t.Fatalf("ping status %+v", s)
	}
}

func TestStrangerIsRejected(t *testing.T) {
	bob, mallory := newTestNode(t, "Bob"), newTestNode(t, "Mallory")
	befriend(mallory, bob) // Mallory knows Bob's code, but Bob never added Mallory.
	if _, err := mallory.SendFile(bob.id.Key, "evil.exe", 4, strings.NewReader("evil")); err == nil {
		t.Fatal("stranger was able to send a file")
	}
	entries, _ := os.ReadDir(bob.store.Get().ReceiveDir)
	if len(entries) != 0 {
		t.Fatal("stranger's file landed on disk")
	}
}

func TestImpostorAtFriendsAddressIsRejected(t *testing.T) {
	alice, bob, mallory := newTestNode(t, "Alice"), newTestNode(t, "Bob"), newTestNode(t, "Mallory")
	befriend(mallory, alice)
	// Alice thinks Bob lives at Mallory's address.
	alice.store.Update(func(c *Config) error {
		c.Friends = append(c.Friends, Friend{Name: "Bob", Key: bob.id.Key, Addr: mallory.Addr()})
		return nil
	})
	_, err := alice.SendFile(bob.id.Key, "secret.txt", 6, strings.NewReader("secret"))
	if err == nil {
		t.Fatal("sent a file to an impostor")
	}
}

func TestCleanRelPath(t *testing.T) {
	ok := map[string]string{
		"a.txt":              "a.txt",
		"dir/sub/a.go":       "dir/sub/a.go",
		`dir\win\a.go`:       "dir/win/a.go",
		"/abs/path.txt":      "abs/path.txt",
		"./x/./y":            "x/y",
		"CON.txt":            "_CON.txt",
		"what?.txt":          "what_.txt",
		"C:/Windows/sys.dll": "C_/Windows/sys.dll",
		"trailing. ":         "trailing",
	}
	for in, want := range ok {
		got, err := cleanRelPath(in)
		if err != nil || got != want {
			t.Errorf("cleanRelPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "..", "../x", "a/../../x", `..\x`, "...", "/"} {
		if got, err := cleanRelPath(bad); err == nil {
			t.Errorf("cleanRelPath(%q) = %q, expected error", bad, got)
		}
	}
}

func TestInviteRoundTrip(t *testing.T) {
	n := newTestNode(t, "Alice")
	code := encodeInvite(Invite{Name: "Alice", Key: n.id.Key, Addr: "100.64.1.2:47700"})
	inv, err := decodeInvite(code[:20] + "\n " + code[20:])
	if err != nil || inv.Key != n.id.Key || inv.Addr != "100.64.1.2:47700" {
		t.Fatalf("%+v %v", inv, err)
	}
	if _, err := decodeInvite("courier1-garbage!!"); err == nil {
		t.Fatal("accepted garbage")
	}
}

func TestUIGuard(t *testing.T) {
	n := newTestNode(t, "Alice")
	u, _ := NewUI(n, 47701, t.TempDir())
	h := u.Handler()
	do := func(method, target, host string, cookie bool, hdr bool) int {
		r := httptest.NewRequest(method, target, nil)
		r.Host = host
		if cookie {
			r.AddCookie(&http.Cookie{Name: "courier", Value: u.token})
		}
		if hdr {
			r.Header.Set("X-Courier", "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	good := "127.0.0.1:47701"
	if c := do("GET", "/api/state", good, true, false); c != 200 {
		t.Errorf("legit request got %d", c)
	}
	if c := do("GET", "/api/state", good, false, false); c != 403 {
		t.Errorf("no cookie got %d", c)
	}
	if c := do("GET", "/api/state", "evil.com:47701", true, false); c != 403 {
		t.Errorf("rebinding host got %d", c)
	}
	if c := do("POST", "/api/quit", good, true, false); c != 403 {
		t.Errorf("POST without header got %d", c)
	}
	if c := do("GET", "/?t="+u.token, good, false, false); c != 303 {
		t.Errorf("login link got %d", c)
	}
	if c := do("GET", "/?t=wrong", good, false, false); c != 403 {
		t.Errorf("bad token got %d", c)
	}
}
