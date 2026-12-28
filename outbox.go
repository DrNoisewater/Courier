package main

// The outbox: files already on disk that go out as soon as the friend is
// reachable, even if that's after the control panel was closed or Courier
// restarted. Phones send everything this way (see shared.go).

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type outItem struct {
	ID        string    `json:"id"`
	Key       string    `json:"key"`
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	Added     time.Time `json:"added"`
	Error     string    `json:"error,omitempty"` // refused by the friend's side: needs a person
	Temp      bool      `json:"temp,omitempty"`  // Path is our own copy: delete it when done
	batchInfo           // files shared together, for the friend's progress bar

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

// drop takes an item off the list. The file itself stays, unless it was our own copy.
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
		_, err = n.sendFile(it.Key, it.Name, it.ID, it.Size, &outReader{File: f, o: o, it: it}, it.batchInfo)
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

func (u *UI) outboxAction(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if strings.HasSuffix(r.URL.Path, "/retry") {
		u.node.outbox.retry(id)
	} else {
		u.node.outbox.drop(id)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
