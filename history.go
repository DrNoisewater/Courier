package main

// History: what was sent, received and said. It lives in memory only, on
// purpose: it's gone when Courier closes, and nothing about it is written to
// disk. Received files stay where they are.

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	historyMax     = 5000
	historyMaxText = 8 << 20         // message text kept, all entries together
	folderWindow   = 2 * time.Minute // files arriving this close together are one folder transfer
)

// Entry is one line of history, as the page gets it.
type Entry struct {
	ID      int64     `json:"id"`
	Rev     int64     `json:"rev"` // goes up every time the entry changes
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"` // "file", "text", "pair" or "sync"
	Dir     string    `json:"dir"`  // "in" or "out"
	Key     string    `json:"key"`
	Friend  string    `json:"friend"` // their name at the time
	Name    string    `json:"name"`   // a folder ends in "/"
	Size    int64     `json:"size"`
	Count   int       `json:"count"`
	OK      bool      `json:"ok"`
	Error   string    `json:"error"`
	Text    string    `json:"text"`
	Path    string    `json:"path"` // where a received file or folder is on this device
	CanOpen bool      `json:"canOpen"`
}

type history struct {
	mu        sync.Mutex
	items     []*Entry // oldest first
	textBytes int
	rev       int64            // the newest id or rev handed out
	reset     int64            // changes when entries are removed
	seen      map[string]int64 // per friend: the newest incoming rev that's been looked at
}

func newHistory() *history {
	h := &history{seen: map[string]int64{}}
	h.reset = h.next() // differs from before a restart, so an open page starts over
	return h
}

// next must be called with h.mu held. Based on the clock, so ids keep going
// up after a restart or a clear, and small enough for JavaScript numbers.
func (h *history) next() int64 {
	h.rev = max(time.Now().UnixMicro(), h.rev+1)
	return h.rev
}

func (h *history) add(e Entry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	e.Count = 1
	if top, rest, ok := strings.Cut(e.Name, "/"); ok && e.Kind == "file" && e.OK {
		e.Name = top + "/"
		if e.Path != "" { // from the file's path up to the folder's
			for range strings.Count(rest, "/") + 1 {
				e.Path = filepath.Dir(e.Path)
			}
		}
		if old := h.folder(e); old != nil {
			old.Count++
			old.Size += e.Size
			old.Time, old.Rev = e.Time, h.next()
			return
		}
	}
	e.ID = h.next()
	e.Rev = e.ID
	h.items = append(h.items, &e)
	h.textBytes += len(e.Text)
	h.trim()
}

// folder finds the folder transfer that e is another file of. The same path is
// required, so a renamed friend or a new receive folder starts a new entry.
func (h *history) folder(e Entry) *Entry {
	for _, x := range slices.Backward(h.items) {
		if x.Kind == "file" && x.OK && x.Key == e.Key && x.Dir == e.Dir && x.Name == e.Name {
			if x.Path == e.Path && e.Time.Sub(x.Time) < folderWindow {
				return x
			}
			return nil // only the newest one counts
		}
	}
	return nil
}

// trim drops the oldest entries past the limits. The page may keep showing
// those, so this doesn't count as a removal (which would make it refetch).
func (h *history) trim() {
	for len(h.items) > historyMax {
		h.textBytes -= len(h.items[0].Text)
		h.items = slices.Delete(h.items, 0, 1)
	}
	for i := 0; h.textBytes > historyMaxText; {
		if l := len(h.items[i].Text); l > 0 {
			h.textBytes -= l
			h.items = slices.Delete(h.items, i, i+1)
		} else {
			i++
		}
	}
}

func (e Entry) view() Entry {
	e.CanOpen = e.Kind == "file" && e.OK && e.Path != ""
	return e
}

// list returns everything that changed after rev, oldest first.
func (h *history) list(after int64) (rev, reset int64, out []Entry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out = []Entry{}
	for _, x := range h.items {
		if x.Rev > after {
			out = append(out, x.view())
		}
	}
	return h.rev, h.reset, out
}

func (h *history) get(id int64) (Entry, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, x := range h.items {
		if x.ID == id {
			return x.view(), true
		}
	}
	return Entry{}, false
}

func (h *history) remove(match func(*Entry) bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	before := len(h.items)
	h.items = slices.DeleteFunc(h.items, func(x *Entry) bool {
		if !match(x) {
			return false
		}
		h.textBytes -= len(x.Text)
		return true
	})
	if len(h.items) != before {
		h.reset = h.next()
	}
}

func incoming(x *Entry) bool { return x.Dir == "in" && (x.Kind == "file" || x.Kind == "text") }

// summary is what the page polls: whether anything changed, and what's unread.
func (h *history) summary() (rev, reset int64, unread map[string]int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	unread = map[string]int{}
	for _, x := range h.items {
		if incoming(x) && x.Rev > h.seen[x.Key] {
			unread[x.Key]++
		}
	}
	return h.rev, h.reset, unread
}

// markSeen marks everything from a friend so far as read.
func (h *history) markSeen(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen[key] = h.rev
}

// Messages lists the text messages, newest first.
func (n *Node) Messages() []Message {
	_, _, all := n.history.list(0)
	out := []Message{}
	for _, e := range slices.Backward(all) {
		if e.Kind == "text" {
			out = append(out, Message{Time: e.Time, Dir: e.Dir, Friend: e.Friend, Key: e.Key, Text: e.Text})
		}
	}
	return out
}

// ───────────────────────────── control panel ─────────────────────────────

func (u *UI) historyList(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	rev, reset, items := u.node.history.list(after)
	writeJSON(w, 200, map[string]any{"rev": rev, "reset": reset, "items": items})
}

// historyOpen shows the folder that holds a received file.
func (u *UI) historyOpen(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	e, ok := u.node.history.get(id)
	if !ok || !e.CanOpen {
		writeErr(w, 404, errors.New("there's nothing to open for that one"))
		return
	}
	if _, err := os.Stat(e.Path); err != nil {
		writeErr(w, 404, errors.New("that file has been moved or deleted"))
		return
	}
	dir := e.Path
	if !strings.HasSuffix(e.Name, "/") {
		dir = filepath.Dir(dir)
	}
	if err := openPath(dir); err != nil {
		writeErr(w, 500, errors.New("couldn't open the folder"))
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) historyDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	u.node.history.remove(func(x *Entry) bool { return x.ID == id })
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) historyClear(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	u.node.history.remove(func(x *Entry) bool { return key == "" || x.Key == key })
	writeJSON(w, 200, map[string]bool{"ok": true})
}
