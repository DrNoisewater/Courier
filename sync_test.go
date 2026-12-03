package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var clock = time.Now().Add(-time.Hour)

// put writes a file with a distinct, settled modified time (the scanner
// ignores files changed in the last 2 seconds).
func put(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	os.Chtimes(p, clock, clock)
}

func read(root, rel string) string {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func share(t *testing.T, n *Node, friendKey, path string) {
	t.Helper()
	os.MkdirAll(path, 0o755)
	n.store.Update(func(c *Config) error {
		for i := range c.Friends {
			if c.Friends[i].Key == friendKey {
				c.Friends[i].Share = &Share{Path: path}
			}
		}
		return nil
	})
}

type pair struct {
	a, b       *Node
	aDir, bDir string
}

func newSyncPair(t *testing.T) *pair {
	a, b := newTestNode(t, "Alex"), newTestNode(t, "Sam")
	befriend(a, b)
	befriend(b, a)
	p := &pair{a: a, b: b, aDir: filepath.Join(t.TempDir(), "AlexShare"), bDir: filepath.Join(t.TempDir(), "SamShare")}
	share(t, a, b.id.Key, p.aDir)
	share(t, b, a.id.Key, p.bDir)
	return p
}

// round syncs both directions a couple of times, like the 10s timer would.
func (p *pair) round(t *testing.T) {
	t.Helper()
	for i := 0; i < 2; i++ {
		p.b.syncFriend(p.a.id.Key)
		p.a.syncFriend(p.b.id.Key)
	}
}

func TestSyncBasics(t *testing.T) {
	p := newSyncPair(t)
	put(t, p.aDir, "README.md", "hello")
	put(t, p.aDir, "src/main.go", "package main")
	put(t, p.aDir, "node_modules/huge/x.js", "ignored")
	put(t, p.bDir, "notes.txt", "from sam")
	p.round(t)

	if read(p.bDir, "src/main.go") != "package main" || read(p.aDir, "notes.txt") != "from sam" {
		t.Fatal("initial sync failed")
	}
	if read(p.bDir, "node_modules/huge/x.js") != "<missing>" {
		t.Fatal("ignored folder was synced")
	}
	if s := p.a.SyncStatusFor(p.b.id.Key); s.State != "ok" {
		t.Fatalf("status %+v", s)
	}

	// Edit on Sam's side flows to Alex.
	put(t, p.bDir, "src/main.go", "package main // v2")
	p.round(t)
	if read(p.aDir, "src/main.go") != "package main // v2" {
		t.Fatal("edit didn't sync")
	}

	// Delete on Alex's side → Sam's copy goes to trash, not erased.
	os.Remove(filepath.Join(p.aDir, "README.md"))
	p.round(t)
	if read(p.bDir, "README.md") != "<missing>" {
		t.Fatal("delete didn't sync")
	}
	trash, _ := filepath.Glob(filepath.Join(p.bDir, ".courier-trash", "*", "README.md"))
	if len(trash) != 1 {
		t.Fatal("deleted file not in trash")
	}
	// And it must not come back on the next rounds.
	p.round(t)
	if read(p.aDir, "README.md") != "<missing>" || read(p.bDir, "README.md") != "<missing>" {
		t.Fatal("deleted file resurrected")
	}
	// Trash is never synced.
	if _, err := os.Stat(filepath.Join(p.aDir, ".courier-trash")); err == nil {
		t.Fatal("trash folder synced")
	}
}

func TestSyncDeleteAfterPeerPulled(t *testing.T) {
	// Alex creates, Sam pulls, then SAM deletes — Alex must delete too.
	p := newSyncPair(t)
	put(t, p.aDir, "a.txt", "1")
	p.b.syncFriend(p.a.id.Key) // only Sam has recorded agreement
	os.Remove(filepath.Join(p.bDir, "a.txt"))
	p.round(t)
	if read(p.aDir, "a.txt") != "<missing>" || read(p.bDir, "a.txt") != "<missing>" {
		t.Fatalf("got alex=%q sam=%q", read(p.aDir, "a.txt"), read(p.bDir, "a.txt"))
	}
}

func TestSyncConflictKeepsBoth(t *testing.T) {
	p := newSyncPair(t)
	put(t, p.aDir, "plan.txt", "base")
	p.round(t)
	put(t, p.aDir, "plan.txt", "alex's edit")
	put(t, p.bDir, "plan.txt", "sam's edit (newer)")
	p.round(t)
	p.round(t)
	for _, dir := range []string{p.aDir, p.bDir} {
		if got := read(dir, "plan.txt"); got != "sam's edit (newer)" {
			t.Fatalf("%s: winner wrong: %q", dir, got)
		}
		copies, _ := filepath.Glob(filepath.Join(dir, "plan (conflict Alex *).txt"))
		if len(copies) != 1 || read(dir, filepath.Base(copies[0])) != "alex's edit" {
			t.Fatalf("%s: alex's version not kept as conflict copy: %v", dir, copies)
		}
	}
}

func TestSyncEditBeatsDelete(t *testing.T) {
	p := newSyncPair(t)
	put(t, p.aDir, "x.txt", "v1")
	p.round(t)
	os.Remove(filepath.Join(p.aDir, "x.txt"))
	put(t, p.bDir, "x.txt", "v2 edited")
	p.round(t)
	if read(p.aDir, "x.txt") != "v2 edited" || read(p.bDir, "x.txt") != "v2 edited" {
		t.Fatal("edit should win over delete")
	}
}

func TestSyncUnpluggedDriveDeletesNothing(t *testing.T) {
	p := newSyncPair(t)
	put(t, p.aDir, "keep1.txt", "1")
	put(t, p.aDir, "keep2.txt", "2")
	put(t, p.aDir, "keep3.txt", "3")
	p.round(t)
	os.Rename(p.aDir, p.aDir+"-unplugged") // drive gone
	p.round(t)
	if read(p.bDir, "keep1.txt") != "1" {
		t.Fatal("friend's files deleted when my folder vanished")
	}
	if s := p.a.SyncStatusFor(p.b.id.Key); s.State != "error" || !strings.Contains(s.Message, "isn't available") {
		t.Fatalf("expected paused status, got %+v", s)
	}
	if s := p.b.SyncStatusFor(p.a.id.Key); s.State != "error" {
		t.Fatalf("friend should see the pause too, got %+v", s)
	}
	// Folder exists but is empty (e.g. wrong drive letter): also paused.
	os.MkdirAll(p.aDir, 0o755)
	p.round(t)
	if read(p.bDir, "keep2.txt") != "2" {
		t.Fatal("friend's files deleted when my folder was empty")
	}
	if s := p.a.SyncStatusFor(p.b.id.Key); !strings.Contains(s.Message, "empty") {
		t.Fatalf("expected empty-folder warning, got %+v", s)
	}
}

func TestSyncMassDeleteNeedsConfirmation(t *testing.T) {
	p := newSyncPair(t)
	for i := 0; i < 20; i++ {
		put(t, p.aDir, "f"+string(rune('a'+i))+".txt", "x")
	}
	put(t, p.aDir, "stay.txt", "x")
	p.round(t)
	for i := 0; i < 20; i++ {
		os.Remove(filepath.Join(p.aDir, "f"+string(rune('a'+i))+".txt"))
	}
	p.b.syncFriend(p.a.id.Key)
	if s := p.b.SyncStatusFor(p.a.id.Key); s.State != "confirm" {
		t.Fatalf("expected confirm, got %+v", s)
	}
	if read(p.bDir, "fa.txt") != "x" {
		t.Fatal("mass delete applied without confirmation")
	}
	f, _ := p.b.store.FriendByKey(p.a.id.Key)
	p.b.AllowMassDelete(f)
	p.b.syncFriend(p.a.id.Key)
	if read(p.bDir, "fa.txt") != "<missing>" || read(p.bDir, "stay.txt") != "x" {
		t.Fatal("confirmed deletion not applied correctly")
	}
}

func TestSyncFriendSwitchesToNewEmptyFolder(t *testing.T) {
	p := newSyncPair(t)
	put(t, p.aDir, "a.txt", "1")
	put(t, p.aDir, "b.txt", "2")
	p.round(t)
	newDir := filepath.Join(t.TempDir(), "SamNewFolder")
	share(t, p.b, p.a.id.Key, newDir) // Sam picks a different, empty folder
	p.round(t)
	if read(p.aDir, "a.txt") != "1" {
		t.Fatal("Alex's files were deleted because Sam started fresh")
	}
	if read(newDir, "b.txt") != "2" {
		t.Fatal("Sam's new folder wasn't filled")
	}
}

func TestSyncSymlinksCantEscape(t *testing.T) {
	p := newSyncPair(t)
	secret := t.TempDir()
	put(t, secret, "passwords.txt", "secret")
	// Sam has a link inside the share pointing outside it.
	os.Symlink(secret, filepath.Join(p.bDir, "outside"))
	// Alex has a same-named link in his share pointing elsewhere outside.
	target := t.TempDir()
	os.Symlink(target, filepath.Join(p.aDir, "linked"))
	put(t, p.bDir, "linked/evil.txt", "should not be written through Alex's link")
	put(t, p.bDir, "ok.txt", "fine")
	p.round(t)
	if read(p.aDir, "outside/passwords.txt") != "<missing>" {
		t.Fatal("file outside Sam's share leaked through a symlink")
	}
	if read(target, "evil.txt") != "<missing>" {
		t.Fatal("wrote through a symlink outside Alex's share")
	}
	if read(p.aDir, "ok.txt") != "fine" {
		t.Fatal("normal file didn't sync")
	}
}

func TestPlanIgnoresUnsafeRemoteNames(t *testing.T) {
	for _, bad := range []string{"../x", "a/../../x", "/abs", "C:/x"} {
		if c, err := cleanRelPath(bad); err == nil && c == bad {
			t.Fatalf("%q accepted as-is", bad)
		}
	}
}

func TestPooledConnectionsAreReused(t *testing.T) {
	a, b := newTestNode(t, "A"), newTestNode(t, "B")
	befriend(a, b)
	befriend(b, a)
	for i := 0; i < 50; i++ {
		if _, err := a.SendFile(b.id.Key, "many/"+strings.Repeat("x", i%5+1)+".txt", 3, strings.NewReader("abc")); err != nil {
			t.Fatal(err)
		}
	}
	a.mu.Lock()
	pooled := len(a.pool[b.id.Key])
	a.mu.Unlock()
	if pooled != 1 {
		t.Fatalf("expected 1 reused connection, have %d", pooled)
	}
	// A dead pooled connection is replaced transparently.
	a.mu.Lock()
	a.pool[b.id.Key][0].c.Close()
	a.mu.Unlock()
	if _, err := a.SendFile(b.id.Key, "after.txt", 1, strings.NewReader("z")); err != nil {
		t.Fatal("didn't recover from dead pooled connection:", err)
	}
}
