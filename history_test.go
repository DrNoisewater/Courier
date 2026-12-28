package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func historyItems(n *Node) []Entry {
	_, _, items := n.history.list(0)
	return items
}

// call makes a request to the control panel, without its network guard.
func call(t *testing.T, h http.HandlerFunc, url, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("POST", url, strings.NewReader(body)))
	return w
}

func TestHistoryFolderIsOneEntry(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	for _, name := range []string{"game/a.txt", "game/art/b.txt", "loose.txt"} {
		if _, err := alice.SendFile(bob.id.Key, name, 3, strings.NewReader("abc")); err != nil {
			t.Fatal(err)
		}
	}
	got := historyItems(bob)
	if len(got) != 2 || got[0].Name != "game/" || got[0].Count != 2 || got[0].Size != 6 || got[0].Rev <= got[0].ID {
		t.Fatalf("%+v", got)
	}
	want := filepath.Join(bob.store.Get().ReceiveDir, "Alice", "game")
	if got[0].Path != want || !got[0].CanOpen || got[0].Key != alice.id.Key || got[1].Count != 1 {
		t.Fatalf("%+v", got)
	}
	if out := historyItems(alice); len(out) != 2 || out[0].Dir != "out" || out[0].CanOpen || out[0].Count != 2 {
		t.Fatalf("%+v", out)
	}
	// Later than the window, or a failure, is its own entry.
	bob.history.add(Entry{Time: time.Now().Add(folderWindow), Kind: "file", Dir: "in", Key: alice.id.Key, Name: "game/c", OK: true, Path: filepath.Join(want, "c")})
	bob.history.add(Entry{Time: time.Now(), Kind: "file", Dir: "in", Key: alice.id.Key, Name: "game/d", Error: "no"})
	if got := historyItems(bob); len(got) != 4 || got[3].Name != "game/d" {
		t.Fatalf("%+v", got)
	}
}

func TestHistoryClearRemovesAndNothingIsOnDisk(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	const secret = "do not keep this"
	if err := alice.SendText(bob.id.Key, secret); err != nil {
		t.Fatal(err)
	}
	filepath.WalkDir(bob.dataDir, func(p string, d os.DirEntry, err error) error {
		if b, _ := os.ReadFile(p); strings.Contains(string(b), secret) {
			t.Fatalf("history written to %s", p)
		}
		return nil
	})
	u := &UI{node: bob}
	rev, reset, _ := bob.history.list(0)
	if w := call(t, u.historyClear, "/api/history/clear?key=somebody-else", ""); w.Code != 200 || len(historyItems(bob)) != 1 {
		t.Fatal("cleared the wrong friend")
	}
	call(t, u.historyClear, "/api/history/clear?key="+alice.id.Key, "")
	rev2, reset2, items := bob.history.list(0)
	if len(items) != 0 || len(bob.Messages()) != 0 || reset2 == reset || rev2 <= rev || bob.history.textBytes != 0 {
		t.Fatal(items, reset, reset2, rev, rev2)
	}
}

func TestHistoryLimits(t *testing.T) {
	h := newHistory()
	big := strings.Repeat("x", maxText)
	h.add(Entry{Kind: "pair"})
	for range historyMaxText/maxText + 3 {
		h.add(Entry{Kind: "text", Text: big})
	}
	if h.textBytes > historyMaxText || h.items[0].Kind != "pair" {
		t.Fatal(h.textBytes, h.items[0].Kind)
	}
	for range historyMax + 10 {
		h.add(Entry{Kind: "pair"})
	}
	if len(h.items) != historyMax {
		t.Fatal(len(h.items))
	}
}

func TestFriendEditSeenUnread(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	bob.store.Update(func(c *Config) error { c.Friends = append(c.Friends, Friend{Name: "Server", Key: "k2"}); return nil })
	u := &UI{node: bob}

	unread := func() int { _, _, m := bob.history.summary(); return m[alice.id.Key] }
	alice.SendText(bob.id.Key, "one")
	alice.SendText(bob.id.Key, "two")
	bob.SendText(alice.id.Key, "mine")
	if unread() != 2 {
		t.Fatal(unread())
	}
	call(t, u.seenFriend, "/api/friends/seen?key="+alice.id.Key, "")
	if unread() != 0 {
		t.Fatal(unread())
	}
	alice.SendText(bob.id.Key, "three")
	if unread() != 1 {
		t.Fatal(unread())
	}

	edit := func(body string) int {
		m := map[string]any{}
		json.Unmarshal([]byte(body), &m)
		m["key"] = alice.id.Key
		b, _ := json.Marshal(m)
		return call(t, u.editFriend, "/api/friends/edit", string(b)).Code
	}
	if edit(`{"name":"server"}`) == 200 || edit(`{"name":" "}`) == 200 || edit(`{"icon":"cat"}`) == 200 {
		t.Fatal("bad edit accepted")
	}
	if edit(`{"name":"Desk","pinned":true,"icon":"pc"}`) != 200 || edit(`{}`) != 200 {
		t.Fatal("edit refused")
	}
	if f, _ := bob.store.FriendByKey(alice.id.Key); f.Name != "Desk" || !f.Pinned || f.Icon != "pc" {
		t.Fatalf("%+v", f)
	}

	// Adding the same friend again keeps what was set up.
	inv := encodeInvite(Invite{Name: "Alice", Key: alice.id.Key, Addr: alice.Addr()})
	if w := call(t, u.addFriend, "/api/friends", `{"invite":"`+inv+`"}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if f, _ := bob.store.FriendByKey(alice.id.Key); f.Name != "Desk" || !f.Pinned || f.Icon != "pc" {
		t.Fatalf("%+v", f)
	}
}
