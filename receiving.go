package main

// Progress of what's coming in, for the receiver's progress bars. Files that
// belong to one send are a batch. An old sender says nothing about batches, so
// everything it has running counts as one, with unknown totals.
//
// The batch numbers come from another person's computer: they're checked,
// kept apart per friend, and never trusted to add up.

import (
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
)

const (
	rxStall       = 3 * time.Second // nothing for this long: "waiting"
	rxKeepWaiting = 3 * time.Minute
	rxKeepDone    = 6 * time.Second
	rxBatches     = 8      // per friend
	rxFiles       = 100000 // remembered per batch, so a resend isn't counted twice
)

// batchInfo is the optional part of a file header that describes the whole send.
type batchInfo struct {
	Batch string `json:"batch,omitempty"`
	Files int    `json:"files,omitempty"`
	Bytes int64  `json:"bytes,omitempty"`
}

type rxFile struct {
	name     string
	size     int64
	done     int64
	gen      int // a newer attempt at the same file replaces the older one
	complete bool
}

type rxBatch struct {
	id, key   string
	files     int // totals; 0 = unknown
	bytes     int64
	seen      map[string]*rxFile
	active    []*rxFile // being received now, oldest first
	current   *rxFile   // the last one that finished
	doneFiles int
	doneBytes int64
	last      time.Time // last sign of life
	dropped   bool      // the connection went; the sender will resume

	read, rateRead int64
	rate           float64
	rateAt         time.Time
}

type receiving struct {
	mu      sync.Mutex
	batches []*rxBatch // oldest first
}

type rxView struct {
	ID        string  `json:"id"`
	Key       string  `json:"key"`
	Files     int     `json:"files"`
	Bytes     int64   `json:"bytes"`
	DoneFiles int     `json:"doneFiles"`
	DoneBytes int64   `json:"doneBytes"`
	Name      string  `json:"name"`
	Size      int64   `json:"size"`
	Done      int64   `json:"done"`
	Rate      float64 `json:"rate"`
	State     string  `json:"state"` // "active", "waiting" or "done"
}

// rxHandle is one attempt at receiving one file.
type rxHandle struct {
	t   *receiving
	b   *rxBatch
	f   *rxFile
	gen int
}

type rxEnd int

const (
	rxInterrupted rxEnd = iota // will resume
	rxFailed                   // won't
	rxDone
)

func (t *receiving) start(key string, in batchInfo, transfer, name string, size, offset int64) *rxHandle {
	if !transferID.MatchString(in.Batch) {
		in = batchInfo{}
	}
	in.Files, in.Bytes = max(in.Files, 0), max(in.Bytes, 0)
	now := time.Now()

	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(now)
	b := t.batch(key, in.Batch, now)
	b.files, b.bytes = max(b.files, in.Files), max(b.bytes, in.Bytes)

	if !transferID.MatchString(transfer) {
		transfer = fmt.Sprintf("%s\x00%d", name, size)
	}
	f := b.seen[transfer]
	if f == nil {
		f = &rxFile{}
		if len(b.seen) < rxFiles {
			b.seen[transfer] = f
		}
	}
	// Take back whatever an earlier attempt added.
	b.doneBytes -= f.done
	if f.complete {
		b.doneFiles--
	}
	f.name, f.size, f.done, f.complete = name, size, offset, false
	f.gen++
	b.doneBytes += offset
	if !slices.Contains(b.active, f) {
		b.active = append(b.active, f)
	}
	b.dropped, b.last = false, now
	return &rxHandle{t, b, f, f.gen}
}

// batch must be called with t.mu held.
func (t *receiving) batch(key, id string, now time.Time) *rxBatch {
	if id == "" {
		id = "old" // one running batch per friend
	}
	count, stalest := 0, -1
	for i, b := range t.batches {
		if b.key != key {
			continue
		}
		if b.id == id {
			return b
		}
		count++
		if stalest < 0 || b.last.Before(t.batches[stalest].last) {
			stalest = i
		}
	}
	if count >= rxBatches {
		t.batches = slices.Delete(t.batches, stalest, stalest+1)
	}
	b := &rxBatch{id: id, key: key, seen: map[string]*rxFile{}, rateAt: now, last: now}
	t.batches = append(t.batches, b)
	return b
}

func (h *rxHandle) add(n int64) {
	h.t.mu.Lock()
	defer h.t.mu.Unlock()
	if h.f.gen != h.gen {
		return
	}
	h.f.done += n
	h.b.doneBytes += n
	h.b.read += n
	h.b.last = time.Now()
}

func (h *rxHandle) end(how rxEnd) {
	h.t.mu.Lock()
	defer h.t.mu.Unlock()
	b, f := h.b, h.f
	if f.gen != h.gen {
		return
	}
	b.active = slices.DeleteFunc(b.active, func(x *rxFile) bool { return x == f })
	b.last = time.Now()
	switch how {
	case rxDone:
		b.doneBytes += f.size - f.done
		f.done, f.complete = f.size, true
		b.doneFiles++
		b.current = f
	case rxInterrupted:
		b.dropped = true
		b.current = f
	case rxFailed:
		b.doneBytes -= f.done
		f.done = 0
		if b.doneFiles == 0 && len(b.active) == 0 {
			h.t.batches = slices.DeleteFunc(h.t.batches, func(x *rxBatch) bool { return x == b })
		}
	}
}

func (b *rxBatch) state(now time.Time) string {
	idle := now.Sub(b.last)
	switch {
	case len(b.active) > 0:
		if idle >= rxStall {
			return "waiting"
		}
	case b.files > 0 && b.doneFiles >= b.files:
		return "done"
	case b.dropped:
		return "waiting"
	case b.files == 0: // unknown total: done once nothing else turns up
		if idle >= time.Second {
			return "done"
		}
	case idle >= rxStall:
		return "waiting"
	}
	return "active"
}

// prune must be called with t.mu held.
func (t *receiving) prune(now time.Time) {
	t.batches = slices.DeleteFunc(t.batches, func(b *rxBatch) bool {
		keep := rxKeepWaiting
		if b.state(now) == "done" {
			keep = rxKeepDone
		}
		return now.Sub(b.last) > keep
	})
}

func (t *receiving) list() []rxView {
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(now)
	out := []rxView{}
	for _, b := range t.batches {
		if dt := now.Sub(b.rateAt); dt >= 400*time.Millisecond {
			rate := float64(b.read-b.rateRead) / dt.Seconds()
			if b.rate > 0 {
				rate = (b.rate + rate) / 2
			}
			b.rate, b.rateRead, b.rateAt = rate, b.read, now
		}
		v := rxView{ID: b.id, Key: b.key, Files: b.files, Bytes: b.bytes, DoneFiles: b.doneFiles, DoneBytes: b.doneBytes, State: b.state(now)}
		if v.ID == "old" {
			v.ID = "old-" + b.key
		}
		if b.files > 0 || b.bytes > 0 { // never show more than the whole
			v.DoneFiles, v.DoneBytes = min(v.DoneFiles, v.Files), min(v.DoneBytes, v.Bytes)
		}
		f := b.current
		if len(b.active) > 0 {
			f = b.active[0]
		}
		if f != nil {
			v.Name, v.Size, v.Done = f.name, f.size, min(f.done, f.size)
		}
		if v.State == "active" {
			v.Rate = b.rate
		}
		out = append(out, v)
	}
	return out
}

// rxReader counts a file's bytes as they arrive, leaving out the checksum
// that follows every chunk on the wire.
type rxReader struct {
	r    io.Reader
	h    *rxHandle
	wire int64 // bytes read so far
	data int64 // of which file contents
	left int64 // file contents expected
}

func (r *rxReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.wire += int64(n)
	const stride = chunkSize + 32
	data := min(r.wire/stride*chunkSize+min(r.wire%stride, chunkSize), r.left)
	if data > r.data {
		r.h.add(data - r.data)
		r.data = data
	}
	return n, err
}
