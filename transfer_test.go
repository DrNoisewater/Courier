package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// failAfter reads normally, then fails — like a Wi-Fi drop mid-transfer.
type failAfter struct {
	r    io.Reader
	left int64
}

func (f *failAfter) Read(p []byte) (int, error) {
	if f.left <= 0 {
		return 0, errors.New("simulated connection drop")
	}
	if int64(len(p)) > f.left {
		p = p[:f.left]
	}
	n, err := f.r.Read(p)
	f.left -= int64(n)
	return n, err
}

func TestResumeAfterDrop(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	data := make([]byte, 21<<20+123) // ~21 MB: 5 full chunks + a partial
	rand.Read(data)
	id := "0123456789abcdef0123456789abcdef"

	// First attempt dies after ~13 MB.
	token, off, err := alice.OfferFile(bob.id.Key, "big/movie.mkv", id, int64(len(data)))
	if err != nil || off != 0 {
		t.Fatal(off, err)
	}
	_, err = alice.StreamFile(token, &failAfter{bytes.NewReader(data), 13 << 20}, int64(len(data)))
	if err == nil || !retryable(err) {
		t.Fatalf("expected retryable failure, got %v", err)
	}
	time.Sleep(200 * time.Millisecond) // let the receiver notice the drop

	// Second attempt resumes from the last verified chunk (12 MB).
	saved, err := alice.SendFileID(bob.id.Key, "big/movie.mkv", id, int64(len(data)), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(bob.store.Get().ReceiveDir, "Alice", filepath.FromSlash(saved)))
	if !bytes.Equal(got, data) {
		t.Fatal("resumed file differs from original")
	}
	leftovers, _ := filepath.Glob(filepath.Join(bob.store.Get().ReceiveDir, "Alice", "big", ".courier-*.part"))
	if len(leftovers) != 0 {
		t.Fatalf("partial file left behind: %v", leftovers)
	}
}

func TestResumeOffsetIsChunkAligned(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	data := make([]byte, 10<<20)
	id := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	token, _, _ := alice.OfferFile(bob.id.Key, "x.bin", id, int64(len(data)))
	alice.StreamFile(token, &failAfter{bytes.NewReader(data), 9 << 20}, int64(len(data)))
	time.Sleep(200 * time.Millisecond)
	token, off, err := alice.OfferFile(bob.id.Key, "x.bin", id, int64(len(data)))
	if err != nil || off == 0 || off%chunkSize != 0 {
		t.Fatalf("offset %d should be a non-zero multiple of %d, %v", off, chunkSize, err)
	}
	alice.takeOutgoing(token)
}

func TestNotEnoughSpaceIsRefusedUpFront(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	_, _, err := alice.OfferFile(bob.id.Key, "huge.bin", "", 1<<62)
	if err == nil || retryable(err) || !strings.Contains(err.Error(), "disk space") {
		t.Fatalf("expected disk space refusal, got %v", err)
	}
}

func TestTextMessages(t *testing.T) {
	alice, bob := newTestNode(t, "Alice"), newTestNode(t, "Bob")
	befriend(alice, bob)
	befriend(bob, alice)
	snippet := "func main() {\n\tfmt.Println(\"hi\")\n}\n"
	if err := alice.SendText(bob.id.Key, snippet); err != nil {
		t.Fatal(err)
	}
	m := bob.Messages()
	if len(m) != 1 || m[0].Text != snippet || m[0].Friend != "Alice" {
		t.Fatalf("%+v", m)
	}
	if err := alice.SendText(bob.id.Key, strings.Repeat("x", maxText+1)); err == nil {
		t.Fatal("oversized message accepted")
	}
}
