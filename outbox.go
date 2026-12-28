package main

// Recorded clips. A clip is saved to disk the moment you press Send, then
// delivered as soon as the friend is reachable, even if that's after the
// control panel was closed or Courier restarted.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// recordingsDir sits inside the received-files folder, next to the friends' folders.
const recordingsDir = "My recordings"

// mediaTypes can be played in the control panel. Nothing else is served from
// disk, so a file a friend sends can never run as a web page.
var mediaTypes = map[string]string{
	".wav": "audio/wav", ".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".flac": "audio/flac",
	".ogg": "audio/ogg", ".opus": "audio/ogg", ".weba": "audio/webm",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/mp4", ".webm": "video/webm",
}

type outItem struct {
	ID    string    `json:"id"`
	Key   string    `json:"key"`
	Name  string    `json:"name"`
	Path  string    `json:"path"`
	Size  int64     `json:"size"`
	Added time.Time `json:"added"`
	Error string    `json:"error,omitempty"` // refused by the friend's side: needs a person
	Temp  bool      `json:"temp,omitempty"`  // Path is our own copy: delete it when done

	sent    int64
	sending bool
	removed bool
	next    time.Time
	wait    time.Duration
}

type outbox struct {
	mu    sync.Mutex
	path  string
	items []*outItem
	kick  chan struct{}
}

type outView struct {
	ID      string `json:"id"`
	Key     string `json:"key"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Sent    int64  `json:"sent"`
	Sending bool   `json:"sending"`
	Error   string `json:"error,omitempty"`
}

func (o *outbox) list() []outView {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := []outView{}
	for _, it := range o.items {
		out = append(out, outView{it.ID, it.Key, it.Name, it.Size, it.sent, it.sending, it.Error})
	}
	return out
}

// save must be called with o.mu held.
func (o *outbox) save() {
	if o.path == "" {
		return
	}
	b, _ := json.MarshalIndent(o.items, "", "  ")
	if err := os.WriteFile(o.path+".tmp", b, 0o600); err == nil {
		err = os.Rename(o.path+".tmp", o.path)
		if err != nil {
			log.Printf("saving outbox: %v", err)
		}
	}
}

func (o *outbox) poke() {
	select {
	case o.kick <- struct{}{}:
	default:
	}
}

func (o *outbox) friendOnline(key string) {
	o.mu.Lock()
	for _, it := range o.items {
		if it.Key == key {
			it.next, it.wait = time.Time{}, 0
		}
	}
	o.mu.Unlock()
	o.poke()
}

func (o *outbox) add(it *outItem) {
	o.mu.Lock()
	o.items = append(o.items, it)
	o.save()
	o.mu.Unlock()
	o.poke()
}

// drop takes an item off the list. A recording itself stays on disk.
func (o *outbox) drop(id string) { o.dropWhere(func(it *outItem) bool { return it.ID == id }) }

func (o *outbox) dropFriend(key string) {
	o.dropWhere(func(it *outItem) bool { return it.Key == key })
}

func (o *outbox) dropWhere(match func(*outItem) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	keep := o.items[:0]
	for _, it := range o.items {
		if match(it) {
			it.removed = true // stops it mid-send
			it.cleanUp()
			continue
		}
		keep = append(keep, it)
	}
	o.items = keep
	o.save()
}

func (it *outItem) cleanUp() {
	if it.Temp {
		os.RemoveAll(filepath.Dir(it.Path))
	}
}

func (o *outbox) retry(id string) {
	o.mu.Lock()
	for _, it := range o.items {
		if it.ID == id {
			it.Error, it.next, it.wait = "", time.Time{}, 0
		}
	}
	o.save()
	o.mu.Unlock()
	o.poke()
}

func (n *Node) outboxLoop(stop <-chan struct{}) {
	o := n.outbox
	o.mu.Lock()
	o.path = filepath.Join(n.dataDir, "outbox.json")
	if b, err := os.ReadFile(o.path); err == nil {
		var saved []*outItem
		if err := json.Unmarshal(b, &saved); err != nil {
			log.Printf("reading outbox: %v", err)
		}
		o.items = append(saved, o.items...)
	}
	outgoing := filepath.Join(n.dataDir, "outgoing")
	copies, _ := os.ReadDir(outgoing)
	for _, c := range copies { // left behind by a crash (see shared.go)
		if !slices.ContainsFunc(o.items, func(it *outItem) bool { return it.ID == c.Name() }) {
			os.RemoveAll(filepath.Join(outgoing, c.Name()))
		}
	}
	o.mu.Unlock()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		busy := map[string]bool{} // one at a time per friend, in order
		o.mu.Lock()
		for _, it := range o.items {
			if it.sending {
				busy[it.Key] = true
			}
		}
		for _, it := range o.items {
			if it.Error == "" && !busy[it.Key] && time.Now().After(it.next) {
				busy[it.Key], it.sending = true, true
				go n.sendQueued(it)
			}
		}
		o.mu.Unlock()
		select {
		case <-stop:
			return
		case <-o.kick:
		case <-t.C:
		}
	}
}

func (n *Node) sendQueued(it *outItem) {
	o := n.outbox
	err := func() error {
		f, err := os.Open(it.Path)
		if err != nil {
			return remoteError{"the file was moved or deleted"}
		}
		defer f.Close()
		_, err = n.SendFileID(it.Key, it.Name, it.ID, it.Size, &outReader{File: f, o: o, it: it})
		return err
	}()
	o.mu.Lock()
	defer o.mu.Unlock()
	it.sending, it.sent = false, 0
	if it.removed {
		return
	}
	switch {
	case err == nil:
		it.cleanUp()
		keep := o.items[:0]
		for _, x := range o.items {
			if x != it {
				keep = append(keep, x)
			}
		}
		o.items = keep
	case retryable(err):
		it.wait = min(max(it.wait*2, 10*time.Second), 5*time.Minute)
		it.next = time.Now().Add(it.wait)
	default:
		it.Error = err.Error()
	}
	o.save()
	o.poke()
}

// outReader reads a queued file, keeping count for the progress bar.
type outReader struct {
	*os.File
	o  *outbox
	it *outItem
}

func (r *outReader) Read(p []byte) (int, error) {
	n, err := r.File.Read(p)
	r.o.mu.Lock()
	defer r.o.mu.Unlock()
	if r.it.removed {
		return 0, errors.New("cancelled")
	}
	r.it.sent += int64(n)
	return n, err
}

func (r *outReader) Seek(off int64, whence int) (int64, error) {
	pos, err := r.File.Seek(off, whence)
	r.o.mu.Lock()
	r.it.sent = pos
	r.o.mu.Unlock()
	return pos, err
}

// ───────────────────────────── control panel ─────────────────────────────

func (u *UI) saveClip(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, ok := u.node.store.FriendByKey(q.Get("key"))
	if !ok {
		writeErr(w, 400, errors.New("unknown friend"))
		return
	}
	name := safeSegment(strings.TrimSpace(q.Get("name")))
	if mediaTypes[strings.ToLower(filepath.Ext(name))] == "" {
		writeErr(w, 400, errors.New("not a recording"))
		return
	}
	dir := filepath.Join(u.node.store.Get().ReceiveDir, recordingsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, 500, err)
		return
	}
	if free, err := diskFree(dir); err == nil && r.ContentLength > 0 && uint64(r.ContentLength)+spaceMargin > free {
		writeErr(w, 507, errors.New("not enough disk space to save the recording"))
		return
	}
	tmp, err := os.CreateTemp(dir, ".courier-*.part")
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	size, err := io.Copy(tmp, r.Body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	var final string
	if err == nil {
		final, err = placeFile(tmp.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		os.Remove(tmp.Name())
		writeErr(w, 500, fmt.Errorf("couldn't save the recording: %w", err))
		return
	}
	u.node.outbox.add(&outItem{ID: randomHex(16), Key: f.Key, Name: filepath.Base(final), Path: final, Size: size, Added: time.Now()})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) outboxAction(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if strings.HasSuffix(r.URL.Path, "/retry") {
		u.node.outbox.retry(id)
	} else {
		u.node.outbox.drop(id)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// clips lists the newest recordings and other playable files, yours and your friends'.
func (u *UI) clips(w http.ResponseWriter, r *http.Request) {
	type clip struct {
		Path  string    `json:"path"`
		Name  string    `json:"name"`
		From  string    `json:"from"` // "" = recorded here
		Video bool      `json:"video"`
		Size  int64     `json:"size"`
		Time  time.Time `json:"time"`
	}
	root := u.node.store.Get().ReceiveDir
	out := []clip{}
	visited := 0
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if visited++; visited > 20000 {
			return fs.SkipAll
		}
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		typ := mediaTypes[strings.ToLower(filepath.Ext(p))]
		rel, rerr := filepath.Rel(root, p)
		if typ == "" || rerr != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		from, name, ok := strings.Cut(rel, "/")
		if !ok {
			return nil
		}
		if from == recordingsDir {
			from = ""
		}
		out = append(out, clip{rel, name, from, strings.HasPrefix(typ, "video/"), info.Size(), info.ModTime()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	writeJSON(w, 200, out[:min(len(out), 30)])
}

func (u *UI) media(w http.ResponseWriter, r *http.Request) {
	root := u.node.store.Get().ReceiveDir
	rel := filepath.FromSlash(r.URL.Query().Get("path"))
	typ := mediaTypes[strings.ToLower(filepath.Ext(rel))]
	p := filepath.Join(root, rel)
	if typ == "" || !filepath.IsLocal(rel) || !realWithin(root, filepath.Dir(p)) {
		http.Error(w, "not found", 404)
		return
	}
	if st, err := os.Lstat(p); err != nil || !st.Mode().IsRegular() {
		http.Error(w, "not found", 404)
		return
	}
	w.Header().Set("Content-Type", typ)
	http.ServeFile(w, r, p)
}
