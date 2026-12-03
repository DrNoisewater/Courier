package main

// File transfer protocol (v2, resumable):
//
//	client → {"type":"file","name":"a/b.iso","size":N,"id":"<hex>"}\n
//	server → {"ok":true,"offset":X}\n   X = bytes already safely received
//	client → chunks from X to N: up to 4 MiB of data, then its 32-byte SHA-256
//	server → {"ok":true,"saved":"a/b.iso"}\n
//
// The receiver only writes chunks whose hash checks out, so a partial file
// is always good data and an interrupted transfer continues where it
// stopped. The id is derived from the file's path, size and modified time,
// so if the file changes, it starts over instead of mixing versions.

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	chunkSize   = 4 << 20
	maxText     = 256 << 10
	spaceMargin = 64 << 20 // keep at least this much free on the receiver's disk
	partMaxAge  = 7 * 24 * time.Hour
)

var transferID = regexp.MustCompile(`^[0-9a-f]{16,64}$`)

// remoteError is a refusal from the friend's side (e.g. disk full). Retrying
// won't help, unlike a dropped connection.
type remoteError struct{ msg string }

func (e remoteError) Error() string { return e.msg }

func retryable(err error) bool {
	var re remoteError
	return err != nil && !errors.As(err, &re)
}

type Message struct {
	Time   time.Time `json:"time"`
	Dir    string    `json:"dir"` // "in" or "out"
	Friend string    `json:"friend"`
	Key    string    `json:"key"`
	Text   string    `json:"text"`
}

// ───────────────────────────── receiving ─────────────────────────────

func (n *Node) receiveFile(br *bufio.Reader, enc *json.Encoder, friend Friend, h header) {
	ev := Event{Time: time.Now(), Dir: "in", Friend: friend.Name, Name: h.Name, Size: h.Size}
	fail := func(err error, tell bool) {
		log.Printf("receive %q from %s: %v", h.Name, friend.Name, err)
		if !tell {
			return // interrupted: the sender retries and resumes, so don't log a failure
		}
		enc.Encode(reply{Error: err.Error()})
		ev.Error = err.Error()
		n.addEvent(ev)
	}

	rel, err := cleanRelPath(h.Name)
	if err != nil {
		fail(err, true)
		return
	}
	ev.Name = rel
	if h.Size < 0 {
		fail(errors.New("bad size"), true)
		return
	}
	base := filepath.Join(n.store.Get().ReceiveDir, safeSegment(friend.Name))
	target := filepath.Join(base, filepath.FromSlash(rel))
	dir := filepath.Dir(target)
	if !within(base, target) {
		fail(errors.New("unsafe path"), true)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(fmt.Errorf("can't create folder: %w", err), true)
		return
	}

	// Open the partial file: a stable name if resumable, else a temp file.
	resumable := transferID.MatchString(h.ID)
	var part *os.File
	var offset int64
	if resumable {
		part, err = os.OpenFile(filepath.Join(dir, ".courier-"+h.ID+".part"), os.O_RDWR|os.O_CREATE, 0o600)
		if err == nil {
			st, _ := part.Stat()
			offset = st.Size() / chunkSize * chunkSize // only whole, verified chunks count
			if offset > h.Size {
				offset = 0
			}
			if err = part.Truncate(offset); err == nil {
				_, err = part.Seek(offset, io.SeekStart)
			}
		}
	} else {
		part, err = os.CreateTemp(dir, ".courier-*.part")
	}
	if err != nil {
		fail(fmt.Errorf("can't create file: %w", err), true)
		return
	}
	partName := part.Name()
	done := false
	defer func() {
		part.Close()
		if !done && !resumable {
			os.Remove(partName)
		}
	}()

	if need := h.Size - offset; need > 0 {
		if free, err := diskFree(dir); err == nil && uint64(need)+spaceMargin > free {
			fail(remoteError{fmt.Sprintf("not enough disk space on %s's PC (needs %s, has %s free)",
				n.store.Get().Name, humanSize(uint64(need)), humanSize(free))}, true)
			return
		}
	}

	if err := enc.Encode(reply{OK: true, Offset: offset}); err != nil {
		return
	}
	n.busy(1)
	defer n.busy(-1)
	if offset > 0 {
		log.Printf("resuming %q from %s at %s", rel, friend.Name, humanSize(uint64(offset)))
	}

	buf := make([]byte, chunkSize)
	var sum [32]byte
	for chunks := 0; offset < h.Size; chunks++ {
		l := min(int64(chunkSize), h.Size-offset)
		if _, err := io.ReadFull(br, buf[:l]); err != nil {
			fail(fmt.Errorf("interrupted at %s — will resume", humanSize(uint64(offset))), false)
			return
		}
		if _, err := io.ReadFull(br, sum[:]); err != nil {
			fail(fmt.Errorf("interrupted at %s — will resume", humanSize(uint64(offset))), false)
			return
		}
		if sha256.Sum256(buf[:l]) != sum {
			fail(errors.New("data corrupted in transit — retry to continue"), true)
			return
		}
		if _, err := part.Write(buf[:l]); err != nil {
			fail(remoteError{"can't write file: " + err.Error()}, true)
			return
		}
		offset += l
		if chunks%16 == 15 {
			part.Sync() // make progress durable every 64 MiB
		}
	}
	if err := part.Close(); err != nil {
		fail(err, true)
		return
	}
	final, err := placeFile(partName, target)
	if err != nil {
		fail(err, true)
		return
	}
	done = true
	rp, _ := filepath.Rel(base, final)
	enc.Encode(reply{OK: true, Saved: filepath.ToSlash(rp)})
	ev.OK, ev.Name = true, filepath.ToSlash(rp)
	n.addEvent(ev)
	log.Printf("received %s from %s (%s)", final, friend.Name, humanSize(uint64(h.Size)))
}

func (n *Node) receiveText(br *bufio.Reader, enc *json.Encoder, friend Friend, h header) {
	if h.Size < 0 || h.Size > maxText {
		enc.Encode(reply{Error: "message too long"})
		return
	}
	b := make([]byte, h.Size)
	if _, err := io.ReadFull(br, b); err != nil {
		return
	}
	if !utf8.Valid(b) {
		enc.Encode(reply{Error: "message isn't valid text"})
		return
	}
	n.addMessage(Message{Time: time.Now(), Dir: "in", Friend: friend.Name, Key: friend.Key, Text: string(b)})
	enc.Encode(reply{OK: true})
}

// ───────────────────────────── sending ─────────────────────────────

type outgoing struct {
	f       Friend
	conn    interface{ Close() error }
	rw      io.Writer
	br      *bufio.Reader
	name    string
	size    int64
	offset  int64
	expires *time.Timer
}

// OfferFile connects to the friend and asks how much of this file they
// already have. Stream the rest with StreamFile(token, …).
func (n *Node) OfferFile(key, name, id string, size int64) (token string, offset int64, err error) {
	f, ok := n.store.FriendByKey(key)
	if !ok {
		return "", 0, remoteError{"unknown friend"}
	}
	fail := func(err error) (string, int64, error) {
		if !retryable(err) { // dropped connections are retried, not failures
			n.addEvent(Event{Time: time.Now(), Dir: "out", Friend: f.Name, Name: name, Size: size, Error: err.Error()})
		}
		return "", 0, err
	}
	rel, err := cleanRelPath(name)
	if err != nil {
		return fail(remoteError{err.Error()})
	}
	if id != "" && !transferID.MatchString(id) {
		return fail(remoteError{"bad transfer id"})
	}
	c, err := n.dial(f, 10*time.Second)
	if err != nil {
		return fail(err)
	}
	n.setStatus(f.Key, true, "")
	ic := idleConn{c}
	br := bufio.NewReaderSize(ic, 4096)
	if err := json.NewEncoder(ic).Encode(header{Type: "file", Name: rel, Size: size, ID: id}); err != nil {
		c.Close()
		return fail(err)
	}
	var rp reply
	if err := readJSON(br, &rp); err != nil {
		c.Close()
		return fail(fmt.Errorf("no answer from %s: %w", f.Name, err))
	}
	if !rp.OK {
		c.Close()
		return fail(remoteError{rp.Error})
	}
	token = randomHex(16)
	o := &outgoing{f: f, conn: c, rw: ic, br: br, name: rel, size: size, offset: rp.Offset}
	o.expires = time.AfterFunc(60*time.Second, func() {
		if n.takeOutgoing(token) != nil {
			c.Close()
		}
	})
	n.mu.Lock()
	n.outgoing[token] = o
	n.mu.Unlock()
	return token, rp.Offset, nil
}

func (n *Node) takeOutgoing(token string) *outgoing {
	n.mu.Lock()
	defer n.mu.Unlock()
	o := n.outgoing[token]
	delete(n.outgoing, token)
	return o
}

// StreamFile sends the remaining bytes (size - offset) of an offered file.
func (n *Node) StreamFile(token string, r io.Reader, length int64) (string, error) {
	o := n.takeOutgoing(token)
	if o == nil {
		return "", errors.New("transfer expired — retrying")
	}
	o.expires.Stop()
	defer o.conn.Close()
	ev := Event{Time: time.Now(), Dir: "out", Friend: o.f.Name, Name: o.name, Size: o.size}
	saved, err := n.stream(o, r, length)
	if err == nil {
		ev.OK, ev.Name = true, saved
		n.addEvent(ev)
	} else if !retryable(err) {
		ev.Error = err.Error()
		n.addEvent(ev)
	}
	return saved, err
}

func (n *Node) stream(o *outgoing, r io.Reader, length int64) (string, error) {
	if length != o.size-o.offset {
		return "", fmt.Errorf("expected %d bytes, got %d", o.size-o.offset, length)
	}
	n.busy(1)
	defer n.busy(-1)
	bw := bufio.NewWriterSize(o.rw, chunkSize+64)
	buf := make([]byte, chunkSize)
	for sent := int64(0); sent < length; {
		l := min(int64(chunkSize), length-sent)
		if _, err := io.ReadFull(r, buf[:l]); err != nil {
			return "", fmt.Errorf("reading file: %w", err)
		}
		sum := sha256.Sum256(buf[:l])
		if _, err := bw.Write(buf[:l]); err != nil {
			return "", fmt.Errorf("connection to %s lost: %w", o.f.Name, err)
		}
		if _, err := bw.Write(sum[:]); err != nil {
			return "", fmt.Errorf("connection to %s lost: %w", o.f.Name, err)
		}
		sent += l
	}
	if err := bw.Flush(); err != nil {
		return "", fmt.Errorf("connection to %s lost: %w", o.f.Name, err)
	}
	var rp reply
	if err := readJSON(o.br, &rp); err != nil {
		return "", fmt.Errorf("no confirmation from %s: %w", o.f.Name, err)
	}
	if !rp.OK {
		return "", remoteError{o.f.Name + ": " + rp.Error}
	}
	return rp.Saved, nil
}

// SendFile is offer + stream for callers that have the whole file as a
// seekable reader (tests, future CLI).
func (n *Node) SendFile(key, name string, size int64, r io.Reader) (string, error) {
	return n.SendFileID(key, name, "", size, r)
}

func (n *Node) SendFileID(key, name, id string, size int64, r io.Reader) (string, error) {
	token, offset, err := n.OfferFile(key, name, id, size)
	if err != nil {
		return "", err
	}
	if offset > 0 {
		s, ok := r.(io.Seeker)
		if !ok {
			n.takeOutgoing(token)
			return "", errors.New("can't resume from a non-seekable source")
		}
		if _, err := s.Seek(offset, io.SeekStart); err != nil {
			return "", err
		}
	}
	return n.StreamFile(token, r, size-offset)
}

func (n *Node) SendText(key, text string) error {
	f, ok := n.store.FriendByKey(key)
	if !ok {
		return remoteError{"unknown friend"}
	}
	if len(text) > maxText {
		return remoteError{"message too long (max 256 KB)"}
	}
	c, err := n.dial(f, 10*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	ic := idleConn{c}
	if err := json.NewEncoder(ic).Encode(header{Type: "text", Size: int64(len(text))}); err != nil {
		return err
	}
	if _, err := io.WriteString(ic, text); err != nil {
		return err
	}
	var rp reply
	if err := readJSON(bufio.NewReader(ic), &rp); err != nil {
		return err
	}
	if !rp.OK {
		return remoteError{rp.Error}
	}
	n.addMessage(Message{Time: time.Now(), Dir: "out", Friend: f.Name, Key: f.Key, Text: text})
	return nil
}

// ───────────────────────────── helpers ─────────────────────────────

func (n *Node) addMessage(m Message) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.messages = append(n.messages, m)
	if len(n.messages) > 200 {
		n.messages = n.messages[len(n.messages)-200:]
	}
}

func (n *Node) Messages() []Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]Message, len(n.messages))
	for i, m := range n.messages {
		out[len(out)-1-i] = m
	}
	return out
}

func (n *Node) busy(d int) {
	n.mu.Lock()
	n.active += d
	n.mu.Unlock()
}

func (n *Node) Busy() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.active > 0
}

// keepAwakeLoop stops the PC from sleeping while anything is transferring.
func (n *Node) keepAwakeLoop(stop <-chan struct{}) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if n.Busy() {
				preventSleep()
			}
		}
	}
}

// cleanStaleParts removes partial downloads nobody resumed within a week.
func cleanStaleParts(root string) {
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), ".courier-") || !strings.HasSuffix(d.Name(), ".part") {
			return nil
		}
		if info, err := d.Info(); err == nil && time.Since(info.ModTime()) > partMaxAge {
			os.Remove(p)
		}
		return nil
	})
}

func humanSize(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for x := b / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}
