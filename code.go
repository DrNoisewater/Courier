package main

// Four-word invite codes, like "guitar-tiger-river-moon".
//
// The words don't contain the invite, they unlock it. Both PCs turn them into
// the same secret, and that secret opens a private line on the message boards
// (signal.go) where the friend's Courier asks for the full invite and yours
// answers. Whoever has the words can become your friend, once, exactly as with
// the long code.
//
// A board could save the sealed notes and guess at the words offline. Four
// words from 2048 is 17.6 trillion combinations, and the slow derivation
// below makes each guess cost about two million hashes.

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
)

//go:embed words.txt
var wordFile string // the BIP-39 English list: common words, no two alike in the first four letters

var codeWords = strings.Fields(wordFile)

const (
	codeLen    = 4
	codeRounds = 1 << 20
)

func newCode() string {
	out := make([]string, codeLen)
	for i := range out {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(codeWords))))
		if err != nil {
			panic(err)
		}
		out[i] = codeWords[n.Int64()]
	}
	return strings.Join(out, "-")
}

func codeSecret(code string) string {
	b, err := pbkdf2.Key(sha256.New, code, []byte("courier/1 invite words"), codeRounds, 16)
	if err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// renewInvite replaces your invite code; the old one stops working.
func (c *Config) renewInvite() {
	c.PairCode = newCode()
	c.PairSecret = codeSecret(c.PairCode)
}

var (
	codeInText = regexp.MustCompile(`\b[a-z]+(?:-[a-z]+){3}\b`)
	notLetters = regexp.MustCompile(`[^a-z]+`)
)

// parseCode is forgiving: any case, spaces or dashes, the whole message the
// code came in, or just the first four letters of a word.
func parseCode(s string) (string, error) {
	s = strings.ToLower(s)
	if m := codeInText.FindString(s); m != "" {
		s = m
	}
	words := strings.Fields(notLetters.ReplaceAllString(s, " "))
	if len(words) != codeLen {
		return "", fmt.Errorf("an invite code is %d words, like guitar-tiger-river-moon", codeLen)
	}
	for i, w := range words {
		if _, ok := slices.BinarySearch(codeWords, w); ok {
			continue
		}
		near := slices.IndexFunc(codeWords, func(c string) bool { return len(w) >= 4 && strings.HasPrefix(c, w[:4]) })
		if near < 0 {
			best := slices.MinFunc(codeWords, func(a, b string) int { return editDistance(a, w) - editDistance(b, w) })
			if editDistance(best, w) <= 2 {
				return "", fmt.Errorf("%q isn't one of the code words. Did you mean %q?", w, best)
			}
			return "", fmt.Errorf("%q isn't one of the code words. Check it with your friend", w)
		}
		words[i] = codeWords[near]
	}
	return strings.Join(words, "-"), nil
}

func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diag := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}
			diag, row[j+1] = row[j+1], min(row[j+1]+1, row[j]+1, diag+cost)
		}
	}
	return row[len(b)]
}

// lookUpCode asks whoever made this code for the full invite.
func (n *Node) lookUpCode(code string) (Invite, error) {
	if n.p2p == nil || n.p2p.sig.connected() == 0 {
		return Invite{}, errors.New("not connected to the internet yet. Try again in a moment, or use the long code")
	}
	line, err := newChannel([]byte(codeSecret(code)), "guest", "host", "")
	if err != nil {
		return Invite{}, err
	}
	line.found = make(chan Invite, 1)
	s := n.p2p.sig
	s.mu.Lock()
	s.lookups[line.in] = line
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.lookups, line.in); s.mu.Unlock() }()
	for range 4 {
		s.post(line, note{Kind: "who", ID: randomHex(12)})
		select {
		case inv := <-line.found:
			return inv, nil
		case <-time.After(2500 * time.Millisecond):
		}
	}
	return Invite{}, errors.New("nobody answered to that code. Check the words, and that your friend has Courier open. Each code works once, so they may need to send you a new one")
}

// onLookup handles both ends of that question.
func (n *Node) onLookup(c channel, m note) {
	switch {
	case m.Kind == "who" && c.found == nil:
		n.p2p.sig.post(c, note{Kind: "me", ID: m.ID, Invite: n.Invite()})
	case m.Kind == "me" && c.found != nil:
		inv, err := decodeInvite(m.Invite)
		if err != nil || inv.Key != m.From {
			return
		}
		select {
		case c.found <- inv:
		default:
		}
	}
}
