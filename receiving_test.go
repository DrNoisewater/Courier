package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

// pauseAt hands out n bytes, then waits to be told whether to go on or drop.
type pauseAt struct {
	r    io.Reader
	n    int64
	at   chan struct{}
	drop chan bool
}

func (p *pauseAt) Read(b []byte) (int, error) {
	if p.n == 0 {
		p.at <- struct{}{}
		if <-p.drop {
			return 0, io.ErrUnexpectedEOF
		}
		p.n = 1 << 62
	}
	n, err := p.r.Read(b[:min(int64(len(b)), p.n)])
	p.n -= int64(n)
	return n, err
}

// waitRx polls until the receiver's only batch looks right.
func waitRx(t *testing.T, n *Node, ok func(rxView) bool) rxView {
	t.Helper()
	var v []rxView
	for range 500 {
		if v = n.rx.list(); len(v) == 1 && ok(v[0]) {
			return v[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("receiving: %+v", v)
	return rxView{}
}

func TestBatchProgressAndResume(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	data := make([]byte, 10<<20)
	id := strings.Repeat("a", 32)
	batch := batchInfo{Batch: strings.Repeat("b", 32), Files: 2, Bytes: int64(len(data)) + 3}

	send := func(drop bool) {
		token, off, err := alice.offerFile(bob.id.Key, "d/big", id, int64(len(data)), batch)
		if err != nil {
			t.Fatal(err)
		}
		// Stop 9 MB in, part way through the third chunk.
		p := &pauseAt{r: bytes.NewReader(data[off:]), n: 9<<20 - off, at: make(chan struct{}), drop: make(chan bool)}
		result := make(chan error)
		go func() {
			_, err := alice.StreamFile(token, p, int64(len(data))-off)
			result <- err
		}()
		<-p.at
		// Some of it is still in the sender's buffer; at least one chunk isn't.
		v := waitRx(t, bob, func(v rxView) bool { return v.DoneBytes >= 4<<20 })
		if v.State != "active" || v.Name != "d/big" || v.Done != v.DoneBytes || v.Done > 9<<20 || v.Files != 2 || v.DoneFiles != 0 || v.Key != alice.id.Key {
			t.Fatalf("%+v", v)
		}
		p.drop <- drop
		if err := <-result; (err != nil) != drop {
			t.Fatal(err)
		}
	}
	send(true)
	waitRx(t, bob, func(v rxView) bool { return v.State == "waiting" })
	send(false)
	waitRx(t, bob, func(v rxView) bool { return v.DoneFiles == 1 && v.DoneBytes == int64(len(data)) })
	if _, err := alice.sendFile(bob.id.Key, "d/small", "", 3, strings.NewReader("abc"), batch); err != nil {
		t.Fatal(err)
	}
	waitRx(t, bob, func(v rxView) bool { return v.State == "done" && v.DoneFiles == 2 && v.DoneBytes == v.Bytes })
}

func TestOldSenderAndHostileNumbers(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	for range 2 {
		if _, err := alice.SendFile(bob.id.Key, "f", 3, strings.NewReader("abc")); err != nil {
			t.Fatal(err)
		}
	}
	// The same file again within one unnamed batch isn't counted twice.
	v := bob.rx.list()
	if len(v) != 1 || v[0].Files != 0 || v[0].Bytes != 0 || v[0].DoneFiles != 1 || v[0].DoneBytes != 3 {
		t.Fatalf("%+v", v)
	}

	var rx receiving
	for i := range 20 {
		rx.start("k", batchInfo{Batch: strings.Repeat("a", 16+i), Files: -1, Bytes: -5}, "", "x", 10, 0)
	}
	rx.start("other", batchInfo{Batch: strings.Repeat("a", 16), Files: 1, Bytes: 4}, "", "x", 10, 0).add(10)
	got := rx.list()
	if len(got) != rxBatches+1 {
		t.Fatal(len(got))
	}
	for _, v := range got {
		if v.Files < 0 || v.Bytes < 0 || (v.Key == "other" && v.DoneBytes != 4) {
			t.Fatalf("%+v", v)
		}
	}
}
