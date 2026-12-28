package main

// Files picked or shared on a phone. Android only lends the app a file for a
// moment, so the app copies it into "shared" first. Once a friend is chosen it
// moves to "outgoing" and waits in the outbox, which sends it even if the app
// is closed or the phone restarts in between.

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type sharedFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func (n *Node) sharedDir() string { return filepath.Join(n.dataDir, "shared") }

func (n *Node) sharedFiles() []sharedFile {
	out := []sharedFile{}
	entries, _ := os.ReadDir(n.sharedDir())
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || strings.HasPrefix(e.Name(), ".") { // "." = still being copied
			continue
		}
		out = append(out, sharedFile{e.Name(), info.Size()})
	}
	return out
}

func (u *UI) sharedList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"files": u.node.sharedFiles()})
}

func (u *UI) sharedSend(w http.ResponseWriter, r *http.Request) {
	n := u.node
	f, ok := n.store.FriendByKey(r.URL.Query().Get("key"))
	if !ok {
		writeErr(w, 400, errors.New("unknown friend"))
		return
	}
	files := n.sharedFiles()
	batch := batchInfo{Batch: randomHex(16), Files: len(files)} // so their end shows one progress bar
	for _, s := range files {
		batch.Bytes += s.Size
	}
	for _, s := range files {
		id := randomHex(16)
		dir := filepath.Join(n.dataDir, "outgoing", id) // one folder each, so names never clash
		if err := os.MkdirAll(dir, 0o700); err != nil {
			writeErr(w, 500, err)
			return
		}
		p := filepath.Join(dir, s.Name)
		if err := os.Rename(filepath.Join(n.sharedDir(), s.Name), p); err != nil {
			os.RemoveAll(dir)
			writeErr(w, 500, err)
			return
		}
		n.outbox.add(&outItem{ID: id, Key: f.Key, Name: s.Name, Path: p, Size: s.Size, Added: time.Now(), Temp: true, batchInfo: batch})
	}
	n.wake(f.Key)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) sharedClear(w http.ResponseWriter, r *http.Request) {
	if err := os.RemoveAll(u.node.sharedDir()); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
