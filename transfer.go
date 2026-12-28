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
	Time   time.Time
	Dir    string // "in" or "out"
	Friend string
	Key    string
	Text   string
}

// ───────────────────────────── receiving ─────────────────────────────

func (n *Node) receiveFile(br *bufio.Reader, enc *json.Encoder, friend Friend, h header) (keep bool) {
	ev := Event{Time: time.Now(), Dir: "in", Key: friend.Key, Friend: friend.Name, Name: h.Name, Size: h.Size}
	keep = true
	fail := func(err error, tell bool) {
		log.Printf("receive %q from %s: %v", h.Name, friend.Name, err)
		if !tell {
			keep = false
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
			fail(remoteError{fmt.Sprintf("not enough disk space on %s's device (needs %s, has %s free)",
				n.store.Get().Name, humanSize(uint64(need)), humanSize(free))}, true)
			return
		}
	}

	if err := enc.Encode(reply{OK: true, Offset: offset}); err != nil {
		return
	}
	n.busy(1)
	defer n.busy(-1)
	rx := n.rx.start(friend.Key, h.batchInfo, h.ID, rel, h.Size, offset)
	outcome := rxFailed
	defer func() { // success ends it earlier, before the sender hears back
		if outcome != rxDone {
			rx.end(outcome)
		}
	}()
	if offset > 0 {
		log.Printf("resuming %q from %s at %s", rel, friend.Name, humanSize(uint64(offset)))
	}

	if _, err := readChunks(&rxReader{r: br, h: rx, left: h.Size - offset}, part, offset, h.Size); err != nil {
		var re remoteError
		if errors.As(err, &re) {
			fail(err, true)
		} else {
			outcome = rxInterrupted
			fail(fmt.Errorf("interrupted — will resume: %w", err), false)
		}
		return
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
	ev.OK, ev.Name, ev.Path = true, filepath.ToSlash(rp), final
	n.addEvent(ev)
	outcome = rxDone
	rx.end(outcome)
	enc.Encode(reply{OK: true, Saved: ev.Name})
	n.notifyReceived(friend.Name, ev.Name)
	log.Printf("received %s from %s (%s)", final, friend.Name, humanSize(uint64(h.Size)))
	return true
}

func (n *Node) receiveText(br *bufio.Reader, enc *json.Encoder, friend Friend, h header) bool {
	if h.Size < 0 || h.Size > maxText {
		enc.Encode(reply{Error: "message too long"})
		return false
	}
	b := make([]byte, h.Size)
	if _, err := io.ReadFull(br, b); err != nil {
		return false
	}
	if !utf8.Valid(b) {
		enc.Encode(reply{Error: "message isn't valid text"})
		return true
	}
	n.addMessage(Message{Time: time.Now(), Dir: "in", Friend: friend.Name, Key: friend.Key, Text: string(b)})
	if n.notify != nil {
		body := string(b)
		if r := []rune(body); len(r) > 120 {
			body = string(r[:120]) + "…"
		}
		n.notify("Message from "+friend.Name, body)
	}
	enc.Encode(reply{OK: true})
	return true
}

// readChunks reads verified chunks from offset up to size into out.
// A corrupt chunk is a remoteError (retrying from scratch won't help the
// same bytes); a short read means the connection dropped.
func readChunks(br io.Reader, out io.Writer, offset, size int64) (int64, error) {
	buf := make([]byte, chunkSize)
	var sum [32]byte
	sync, _ := out.(interface{ Sync() error })
	for chunks := 0; offset < size; chunks++ {
		l := min(int64(chunkSize), size-offset)
		if _, err := io.ReadFull(br, buf[:l]); err != nil {
			return offset, err
		}
		if _, err := io.ReadFull(br, sum[:]); err != nil {
			return offset, err
		}
		if sha256.Sum256(buf[:l]) != sum {
			return offset, remoteError{"data corrupted in transit — retry to continue"}
		}
		if _, err := out.Write(buf[:l]); err != nil {
			return offset, remoteError{"can't write file: " + err.Error()}
		}
		offset += l
		if sync != nil && chunks%16 == 15 {
			sync.Sync() // make progress durable every 64 MiB
		}
	}
	return offset, nil
}

// writeChunks sends length bytes from r as verified chunks.
func writeChunks(w *bufio.Writer, r io.Reader, length int64) error {
	buf := make([]byte, chunkSize)
	for sent := int64(0); sent < length; {
		l := min(int64(chunkSize), length-sent)
		if _, err := io.ReadFull(r, buf[:l]); err != nil {
			return fmt.Errorf("reading file: %w", err) // e.g. browser upload dropped: retryable
		}
		sum := sha256.Sum256(buf[:l])
		if _, err := w.Write(buf[:l]); err != nil {
			return err
		}
		if _, err := w.Write(sum[:]); err != nil {
			return err
		}
		sent += l
	}
	return w.Flush()
}

// ───────────────────────────── connection pool ─────────────────────────────

// peerConn is an authenticated connection to a friend that can be reused
// for many requests — sending a folder of 2,000 files shouldn't cost 2,000
// TLS (and relay) handshakes.
type peerConn struct {
	c     interface{ Close() error }
	br    *bufio.Reader
	bw    *bufio.Writer
	enc   *json.Encoder
	fresh bool
	until time.Time
}

const poolIdle = 25 * time.Second // below the server's 60s idle timeout

func (n *Node) getConn(f Friend) (*peerConn, error) {
	n.mu.Lock()
	for len(n.pool[f.Key]) > 0 {
		l := len(n.pool[f.Key])
		pc := n.pool[f.Key][l-1]
		n.pool[f.Key] = n.pool[f.Key][:l-1]
		if time.Now().Before(pc.until) {
			n.mu.Unlock()
			pc.fresh = false
			return pc, nil
		}
		pc.c.Close()
	}
	n.mu.Unlock()
	c, err := n.dial(f, 10*time.Second)
	if err != nil {
		return nil, err
	}
	n.setStatus(f.Key, true, "")
	ic := idleConn{c}
	bw := bufio.NewWriterSize(ic, chunkSize+64)
	return &peerConn{c: c, br: bufio.NewReaderSize(ic, 4096), bw: bw, enc: json.NewEncoder(flushWriter{bw}), fresh: true}, nil
}

func (n *Node) putConn(key string, pc *peerConn) {
	pc.until = time.Now().Add(poolIdle)
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.pool[key]) >= 6 {
		pc.c.Close()
		return
	}
	n.pool[key] = append(n.pool[key], pc)
}

// request sends a header and reads the reply, transparently redialing once
// if a pooled connection turned out to be dead.
func (n *Node) request(f Friend, h header) (*peerConn, reply, error) {
	for attempt := 0; ; attempt++ {
		pc, err := n.getConn(f)
		if err != nil {
			return nil, reply{}, err
		}
		var rp reply
		err = pc.enc.Encode(h)
		if err == nil {
			err = readJSON(pc.br, &rp)
		}
		if err == nil {
			return pc, rp, nil
		}
		pc.c.Close()
		if pc.fresh || attempt > 0 {
			return nil, reply{}, fmt.Errorf("no answer from %s: %w", f.Name, err)
		}
	}
}

// closePool drops all waiting connections, dead or alive.
func (n *Node) closePool() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, list := range n.pool {
		for _, pc := range list {
			pc.c.Close()
		}
	}
	clear(n.pool)
}

func (n *Node) closeIdle() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, list := range n.pool {
		keep := list[:0]
		for _, pc := range list {
			if time.Now().Before(pc.until) {
				keep = append(keep, pc)
			} else {
				pc.c.Close()
			}
		}
		n.pool[k] = keep
	}
}

// ───────────────────────────── sending ─────────────────────────────

type outgoing struct {
	f       Friend
	pc      *peerConn
	name    string
	size    int64
	offset  int64
	expires *time.Timer
}

// OfferFile asks the friend how much of this file they already have.
// Stream the rest with StreamFile(token, …).
func (n *Node) OfferFile(key, name, id string, size int64) (token string, offset int64, err error) {
	return n.offerFile(key, name, id, size, batchInfo{})
}

func (n *Node) offerFile(key, name, id string, size int64, batch batchInfo) (token string, offset int64, err error) {
	f, ok := n.store.FriendByKey(key)
	if !ok {
		return "", 0, remoteError{"unknown friend"}
	}
	fail := func(err error) (string, int64, error) {
		if !retryable(err) { // dropped connections are retried, not failures
			n.addEvent(Event{Time: time.Now(), Dir: "out", Key: f.Key, Friend: f.Name, Name: name, Size: size, Error: err.Error()})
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
	n.wake(f.Key)
	pc, rp, err := n.request(f, header{Type: "file", Name: rel, Size: size, ID: id, batchInfo: batch})
	if err != nil {
		return fail(err)
	}
	if !rp.OK {
		n.putConn(f.Key, pc) // a refusal leaves the connection usable
		return fail(remoteError{rp.Error})
	}
	token = randomHex(16)
	o := &outgoing{f: f, pc: pc, name: rel, size: size, offset: rp.Offset}
	o.expires = time.AfterFunc(60*time.Second, func() {
		if n.takeOutgoing(token) != nil {
			pc.c.Close()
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
	ev := Event{Time: time.Now(), Dir: "out", Key: o.f.Key, Friend: o.f.Name, Name: o.name, Size: o.size}
	saved, err := n.stream(o, r, length)
	if err == nil {
		n.putConn(o.f.Key, o.pc)
		ev.OK, ev.Name = true, saved
		n.addEvent(ev)
	} else {
		o.pc.c.Close()
		if !retryable(err) {
			ev.Error = err.Error()
			n.addEvent(ev)
		}
	}
	return saved, err
}

func (n *Node) stream(o *outgoing, r io.Reader, length int64) (string, error) {
	if length != o.size-o.offset {
		return "", fmt.Errorf("expected %d bytes, got %d", o.size-o.offset, length)
	}
	n.busy(1)
	defer n.busy(-1)
	if err := writeChunks(o.pc.bw, r, length); err != nil {
		var re remoteError
		if errors.As(err, &re) {
			return "", err
		}
		return "", fmt.Errorf("connection to %s lost: %w", o.f.Name, err)
	}
	var rp reply
	if err := readJSON(o.pc.br, &rp); err != nil {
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
	return n.sendFile(key, name, id, size, r, batchInfo{})
}

func (n *Node) sendFile(key, name, id string, size int64, r io.Reader, batch batchInfo) (string, error) {
	token, offset, err := n.offerFile(key, name, id, size, batch)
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
	n.wake(key)
	f, ok := n.store.FriendByKey(key)
	if !ok {
		return remoteError{"unknown friend"}
	}
	if len(text) > maxText {
		return remoteError{"message too long (max 256 KB)"}
	}
	for attempt := 0; ; attempt++ {
		pc, err := n.getConn(f)
		if err != nil {
			return err
		}
		pc.bw.Write(mustJSON(header{Type: "text", Size: int64(len(text))}))
		pc.bw.WriteString(text)
		var rp reply
		if err = pc.bw.Flush(); err == nil {
			err = readJSON(pc.br, &rp)
		}
		if err != nil {
			pc.c.Close()
			if pc.fresh || attempt > 0 {
				return err
			}
			continue
		}
		n.putConn(f.Key, pc)
		if !rp.OK {
			return remoteError{rp.Error}
		}
		n.addMessage(Message{Time: time.Now(), Dir: "out", Friend: f.Name, Key: f.Key, Text: text})
		return nil
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return append(b, '\n')
}

// ───────────────────────────── helpers ─────────────────────────────

func (n *Node) addMessage(m Message) {
	n.history.add(Entry{Time: m.Time, Kind: "text", Dir: m.Dir, Key: m.Key, Friend: m.Friend, Text: m.Text, Size: int64(len(m.Text)), OK: true})
}

func (n *Node) busy(d int) {
	n.mu.Lock()
	n.active += d
	first := d > 0 && n.active == 1
	n.mu.Unlock()
	if first {
		preventSleep() // a phone may be about to doze off; keepAwakeLoop does the rest
	}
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
