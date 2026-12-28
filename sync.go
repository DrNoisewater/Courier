package main

// Shared folder sync.
//
// Each friend can have a shared folder: any folder or drive each person
// picks on their own PC. The two folders are mirrored both ways.
//
// How it works — each side only ever PULLS: it fetches the friend's file
// list, compares it with its own and with the "base" (what both sides last
// agreed on), and downloads, deletes or keeps accordingly. So each PC alone
// decides what gets written into its own folder.
//
//	changed on their side only    → download it
//	changed on my side only       → leave it (they'll pull it)
//	deleted on their side only    → move mine to .courier-trash
//	changed on both sides         → newer edit wins; the other copy is kept
//	                                as "name (conflict NAME DATE).ext"
//	deleted there, edited here    → keep the edit (they'll pull it back)
//
// Safety: deletions go to .courier-trash (never permanently), a missing or
// suddenly-empty folder stops sync instead of deleting the friend's files,
// mass deletions wait for a click, and nothing is written through symlinks
// or outside the folder.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Share struct {
	Path   string   `json:"path"`
	Ignore []string `json:"ignore,omitempty"` // empty = defaultIgnore
}

var defaultIgnore = []string{
	".git", "node_modules", "__pycache__", ".venv", ".vs", ".idea",
	"Thumbs.db", ".DS_Store", "desktop.ini", "$RECYCLE.BIN", "System Volume Information",
	"*.tmp", "~$*",
}

func (s *Share) patterns() []string {
	if len(s.Ignore) > 0 {
		return s.Ignore
	}
	return defaultIgnore
}

func ignored(name string, patterns []string) bool {
	if strings.HasPrefix(name, ".courier-") { // our own part files and trash
		return true
	}
	lname := strings.ToLower(name)
	for _, p := range patterns {
		if ok, _ := filepath.Match(strings.ToLower(p), lname); ok {
			return true
		}
	}
	return false
}

// IdxEntry describes one file: size, modified time (unix ns), SHA-256.
type IdxEntry struct {
	S int64  `json:"s"`
	M int64  `json:"m"`
	H string `json:"h"`
}

type shareState struct {
	mu    sync.Mutex
	file  string
	Path  string              `json:"path"`
	Local map[string]IdxEntry `json:"local"`
	Base  map[string]string   `json:"base"` // path → hash both sides last agreed on
	// Epoch changes whenever a share starts fresh (new folder, re-shared).
	// If the friend's epoch changes, our old agreements are void.
	Epoch       string `json:"epoch"`
	RemoteEpoch string `json:"remoteEpoch"`

	allowMassDelete bool
}

func (s *shareState) save() {
	if s.file == "" {
		return
	}
	b, _ := json.Marshal(s)
	tmp := s.file + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, s.file)
	}
}

type SyncStatus struct {
	State       string    `json:"state"` // off, waiting, syncing, ok, error, confirm
	Message     string    `json:"message,omitempty"`
	LastSync    time.Time `json:"lastSync,omitempty"`
	Files       int       `json:"files"`
	RemoteShare bool      `json:"remoteShare"`
	Conflicts   int       `json:"conflicts"`
}

// state returns the sync state for this friend's share, starting fresh
// whenever the chosen folder changes (an old base applied to a new folder
// would look like "everything was deleted").
func (n *Node) state(f Friend) *shareState {
	n.mu.Lock()
	defer n.mu.Unlock()
	st := n.shares[f.Key]
	if st != nil && st.Path == f.Share.Path {
		return st
	}
	st = &shareState{Path: f.Share.Path, Local: map[string]IdxEntry{}, Base: map[string]string{}, Epoch: randomHex(8)}
	if n.dataDir != "" {
		sum := sha256.Sum256([]byte(f.Key))
		dir := filepath.Join(n.dataDir, "sync")
		os.MkdirAll(dir, 0o700)
		st.file = filepath.Join(dir, hex.EncodeToString(sum[:8])+".json")
		var saved shareState
		if b, err := os.ReadFile(st.file); err == nil && json.Unmarshal(b, &saved) == nil && saved.Path == f.Share.Path {
			if saved.Local != nil {
				st.Local = saved.Local
			}
			if saved.Base != nil {
				st.Base = saved.Base
			}
			if saved.Epoch != "" {
				st.Epoch, st.RemoteEpoch = saved.Epoch, saved.RemoteEpoch
			}
		}
	}
	n.shares[f.Key] = st
	return st
}

func checkShareRoot(root string) error {
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("shared folder %s isn't available (drive unplugged or folder moved?) — sync paused", root)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s isn't a folder", root)
	}
	return nil
}

// rescan updates the local index, re-hashing only files whose size or
// modified time changed. Returns whether anything changed.
func (st *shareState) rescan(root string, patterns []string) (bool, error) {
	if err := checkShareRoot(root); err != nil {
		return false, err
	}
	prev := st.Local
	out := make(map[string]IdxEntry, len(prev))
	now := time.Now()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if p == root {
			return nil
		}
		if ignored(d.Name(), patterns) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || (!d.IsDir() && !d.Type().IsRegular()) {
			return nil // never follow links out of the folder
		}
		if d.IsDir() {
			return nil
		}
		relp, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		rel := filepath.ToSlash(relp)
		if c, err := cleanRelPath(rel); err != nil || c != rel {
			return nil // a name we couldn't recreate safely on the other side
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		e := IdxEntry{S: info.Size(), M: info.ModTime().UnixNano()}
		old, had := prev[rel]
		switch {
		case had && old.S == e.S && old.M == e.M:
			e.H = old.H
		case now.Sub(info.ModTime()) < 2*time.Second:
			// Still being written: keep the last known version for now.
			if had {
				e = old
			} else {
				return nil
			}
		default:
			h, err := hashFile(p)
			if err != nil {
				if had {
					e = old
				} else {
					return nil
				}
			} else {
				e.H = h
			}
		}
		out[rel] = e
		return nil
	})
	if err != nil {
		return false, err
	}
	changed := len(out) != len(prev)
	if !changed {
		for k, v := range out {
			if prev[k] != v {
				changed = true
				break
			}
		}
	}
	st.Local = out
	return changed, nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// realWithin checks that dir, after resolving symlinks, is inside root.
func realWithin(root, dir string) bool {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	d, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	return d == r || within(r, d)
}

// ───────────────────────────── server side ─────────────────────────────

type indexMsg struct {
	Files map[string]IdxEntry `json:"files"`
	Base  map[string]string   `json:"base"`
	Epoch string              `json:"epoch"`
}

func (n *Node) serveIndex(bw *bufio.Writer, enc *json.Encoder, friend Friend) bool {
	if friend.Share == nil {
		enc.Encode(reply{Error: "noshare"})
		return true
	}
	st := n.state(friend)
	st.mu.Lock()
	_, err := st.rescan(friend.Share.Path, friend.Share.patterns())
	if err == nil && len(st.Local) == 0 && len(st.Base) >= emptyGuardMin {
		err = errEmptyShare
	}
	var b []byte
	if err == nil {
		b, _ = json.Marshal(indexMsg{Files: st.Local, Base: st.Base, Epoch: st.Epoch})
		st.save()
	}
	st.mu.Unlock()
	if err != nil {
		enc.Encode(reply{Error: "unavailable: " + err.Error()})
		return true
	}
	enc.Encode(reply{OK: true, Size: int64(len(b))})
	if _, err := bw.Write(b); err != nil {
		return false
	}
	return bw.Flush() == nil
}

func (n *Node) serveGet(bw *bufio.Writer, enc *json.Encoder, friend Friend, h header) bool {
	if friend.Share == nil {
		enc.Encode(reply{Error: "noshare"})
		return true
	}
	root := friend.Share.Path
	rel, err := cleanRelPath(h.Name)
	if err != nil || rel != h.Name {
		enc.Encode(reply{Error: "bad path"})
		return true
	}
	for _, seg := range strings.Split(rel, "/") {
		if ignored(seg, friend.Share.patterns()) {
			enc.Encode(reply{Error: "not shared"})
			return true
		}
	}
	p := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || !within(root, p) || !realWithin(root, filepath.Dir(p)) {
		enc.Encode(reply{Error: "gone"})
		return true
	}
	f, err := os.Open(p)
	if err != nil {
		enc.Encode(reply{Error: "gone"})
		return true
	}
	defer f.Close()
	size, off := info.Size(), h.Size
	if off < 0 || off > size {
		off = 0
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		enc.Encode(reply{Error: "gone"})
		return true
	}
	enc.Encode(reply{OK: true, Size: size, Offset: off})
	n.busy(1)
	defer n.busy(-1)
	return writeChunks(bw, f, size-off) == nil
}

// ───────────────────────────── client side ─────────────────────────────

var errNoShare = errors.New("noshare")

const emptyGuardMin = 3

// An empty folder that used to have files is far more likely a missing
// drive or wrong folder than a deliberate wipe. It may still RECEIVE files,
// but is never offered as "the truth" — so it can't delete anything on the
// friend's side.
var errEmptyShare = errors.New("shared folder is empty but had files before (drive missing or wrong folder?) — paused so nothing gets deleted on the other side. To really start over: Stop syncing, then choose the folder again")

func (n *Node) fetchIndex(f Friend) (*indexMsg, error) {
	pc, rp, err := n.request(f, header{Type: "index"})
	if err != nil {
		return nil, err
	}
	if !rp.OK {
		n.putConn(f.Key, pc)
		if rp.Error == "noshare" {
			return nil, errNoShare
		}
		return nil, remoteError{f.Name + "'s side: " + strings.TrimPrefix(rp.Error, "unavailable: ")}
	}
	if rp.Size < 0 || rp.Size > 512<<20 {
		pc.c.Close()
		return nil, errors.New("file list too large")
	}
	b := make([]byte, rp.Size)
	if _, err := io.ReadFull(pc.br, b); err != nil {
		pc.c.Close()
		return nil, err
	}
	n.putConn(f.Key, pc)
	var idx indexMsg
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, err
	}
	// Never trust names from the other side as-is.
	clean := make(map[string]IdxEntry, len(idx.Files))
	for p, e := range idx.Files {
		if c, err := cleanRelPath(p); err == nil && c == p && e.S >= 0 && len(e.H) == 64 {
			clean[p] = e
		}
	}
	idx.Files = clean
	return &idx, nil
}

type syncPlan struct {
	downloads []string
	deletes   []string
	conflicts []string // remote wins: keep our copy under a conflict name, then download
	agreed    map[string]string
	forget    []string
}

// plan decides what to do for every path. Pure function — easy to test.
func plan(local map[string]IdxEntry, remote map[string]IdxEntry, base, remoteBase map[string]string, myKey, theirKey string, patterns []string) syncPlan {
	pl := syncPlan{agreed: map[string]string{}}
	paths := map[string]bool{}
	for p := range local {
		paths[p] = true
	}
	for p := range remote {
		paths[p] = true
	}
	for p := range base {
		paths[p] = true
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)

	for _, p := range sorted {
		skip := false
		for _, seg := range strings.Split(p, "/") {
			if ignored(seg, patterns) {
				skip = true
			}
		}
		if skip {
			continue
		}
		l, lok := local[p]
		r, rok := remote[p]
		b, bok := base[p]
		// If we never recorded agreement but they did, on exactly our
		// version, that is agreement too (they pulled it from us).
		if !bok && lok {
			if rb, ok := remoteBase[p]; ok && rb == l.H {
				b, bok = rb, true
			}
		}
		switch {
		case lok && rok && l.H == r.H:
			pl.agreed[p] = r.H
		case !lok && !rok:
			if _, had := base[p]; had {
				pl.forget = append(pl.forget, p)
			}
		case rok && !lok:
			if bok && b == r.H {
				// We deleted it and they haven't touched it: they'll delete theirs.
			} else {
				pl.downloads = append(pl.downloads, p) // new there, or edited there after our delete
			}
		case lok && !rok:
			if bok && b == l.H {
				pl.deletes = append(pl.deletes, p) // they deleted it; ours is unchanged
			}
			// else: new or edited here — they'll pull it.
		default: // both exist, different content
			localChanged := !bok || b != l.H
			remoteChanged := !bok || b != r.H
			switch {
			case !localChanged && remoteChanged:
				pl.downloads = append(pl.downloads, p)
			case localChanged && !remoteChanged:
				// they'll pull ours
			default:
				if r.M > l.M || (r.M == l.M && theirKey > myKey) {
					pl.conflicts = append(pl.conflicts, p)
				}
				// else ours wins; they'll keep theirs as a conflict copy
			}
		}
	}
	return pl
}

// SyncNow runs one sync cycle with a friend.
func (n *Node) syncOnce(f Friend) error {
	sh := f.Share
	st := n.state(f)
	st.mu.Lock()
	changed, err := st.rescan(sh.Path, sh.patterns())
	emptyGuard := err == nil && len(st.Local) == 0 && len(st.Base) >= emptyGuardMin
	local := make(map[string]IdxEntry, len(st.Local))
	for k, v := range st.Local {
		local[k] = v
	}
	base := make(map[string]string, len(st.Base))
	for k, v := range st.Base {
		base[k] = v
	}
	st.save()
	st.mu.Unlock()
	if err != nil {
		return err
	}
	if changed {
		go n.poke(f) // tell them right away instead of waiting for their timer
	}

	idx, err := n.fetchIndex(f)
	if err != nil {
		return err
	}
	n.setRemoteShare(f.Key, true)
	st.mu.Lock()
	if st.RemoteEpoch != idx.Epoch {
		if st.RemoteEpoch != "" {
			// They started fresh (new folder, re-shared, reinstalled). Our old
			// agreements no longer hold — forget them so nothing looks
			// "deleted" and both sides' files simply flow to each other.
			log.Printf("sync: %s started their share fresh; re-comparing everything", f.Name)
			base = map[string]string{}
			st.Base = map[string]string{}
		}
		st.RemoteEpoch = idx.Epoch
	}
	st.mu.Unlock()
	pl := plan(local, idx.Files, base, idx.Base, n.id.Key, f.Key, sh.patterns())

	// Mass-deletion guard: ask before removing lots of files at once.
	if len(pl.deletes) > 10 && len(pl.deletes)*2 > len(local) {
		st.mu.Lock()
		ok := st.allowMassDelete
		st.allowMassDelete = false
		st.mu.Unlock()
		if !ok {
			n.setSync(f.Key, func(s *SyncStatus) {
				s.State = "confirm"
				s.Message = fmt.Sprintf("%s deleted %d files from the shared folder. Apply the deletions here too? (They'd go to .courier-trash, not be erased.)", f.Name, len(pl.deletes))
			})
			pl.deletes = nil
		}
	}

	total := len(pl.downloads) + len(pl.deletes) + len(pl.conflicts)
	done := 0
	progress := func() {
		n.setSync(f.Key, func(s *SyncStatus) {
			s.State = "syncing"
			s.Message = fmt.Sprintf("Syncing %d of %d changes from %s…", done+1, total, f.Name)
		})
	}

	apply := func(fn func(*shareState)) {
		st.mu.Lock()
		fn(st)
		st.mu.Unlock()
	}
	apply(func(st *shareState) {
		for p, h := range pl.agreed {
			st.Base[p] = h
		}
		for _, p := range pl.forget {
			delete(st.Base, p)
		}
	})

	var errs []string
	var got []string
	conflicts := 0
	for _, p := range pl.conflicts {
		progress()
		l := local[p]
		cp, err := keepConflictCopy(sh.Path, p, n.store.Get().Name)
		if err != nil {
			errs = append(errs, p+": "+err.Error())
			continue
		}
		apply(func(st *shareState) { delete(st.Local, p) })
		if err := n.syncDownload(f, st, p, idx.Files[p], nil); err != nil {
			errs = append(errs, p+": "+err.Error())
		} else {
			conflicts++
			got = append(got, p)
			n.addEvent(Event{Time: time.Now(), Dir: "sync", Key: f.Key, Friend: f.Name, Name: fmt.Sprintf("conflict in %s — kept your version as %s", p, cp), Size: l.S, OK: true})
		}
		done++
	}
	for _, p := range pl.downloads {
		progress()
		var expect *IdxEntry
		if l, ok := local[p]; ok {
			expect = &l
		}
		if err := n.syncDownload(f, st, p, idx.Files[p], expect); err != nil {
			errs = append(errs, p+": "+err.Error())
		} else {
			got = append(got, p)
		}
		done++
	}
	deleted := 0
	for _, p := range pl.deletes {
		progress()
		if err := moveToTrash(sh.Path, p, local[p]); err != nil {
			errs = append(errs, p+": "+err.Error())
		} else {
			deleted++
			apply(func(st *shareState) { delete(st.Local, p); delete(st.Base, p) })
		}
		done++
	}
	apply(func(st *shareState) { st.save() })

	if len(got)+deleted > 0 {
		summary := fmt.Sprintf("%d file(s) updated", len(got))
		if deleted > 0 {
			summary += fmt.Sprintf(", %d moved to trash", deleted)
		}
		n.addEvent(Event{Time: time.Now(), Dir: "sync", Key: f.Key, Friend: f.Name, Name: summary, OK: true})
		if n.notify != nil {
			body := summary
			if len(got) == 1 {
				body = got[0]
			}
			n.notify("Shared folder updated from "+f.Name, body)
		}
	}
	n.setSync(f.Key, func(s *SyncStatus) {
		s.Conflicts += conflicts
		st.mu.Lock()
		s.Files = len(st.Local)
		st.mu.Unlock()
	})
	if len(errs) > 0 {
		return fmt.Errorf("%d file(s) couldn't sync (will retry): %s", len(errs), errs[0])
	}
	if emptyGuard && len(got) == 0 {
		return remoteError{errEmptyShare.Error()}
	}
	return nil
}

// syncDownload fetches one file into the share, resuming partial downloads,
// verifying the whole-file hash, and refusing to clobber a local edit made
// while it downloaded.
func (n *Node) syncDownload(f Friend, st *shareState, rel string, r IdxEntry, expect *IdxEntry) error {
	root := f.Share.Path
	target := filepath.Join(root, filepath.FromSlash(rel))
	dir := filepath.Dir(target)
	if !within(root, target) {
		return errors.New("unsafe path")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if !realWithin(root, dir) {
		return errors.New("folder is a link to outside the shared folder — skipped")
	}
	partPath := filepath.Join(dir, ".courier-sync-"+r.H[:32]+".part")
	part, err := os.OpenFile(partPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	keepPart := true
	defer func() {
		part.Close()
		if !keepPart {
			os.Remove(partPath)
		}
	}()
	pst, _ := part.Stat()
	offset := pst.Size() / chunkSize * chunkSize
	if offset > r.S {
		offset = 0
	}
	if err := part.Truncate(offset); err != nil {
		return err
	}
	if _, err := part.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	if free, err := diskFree(dir); err == nil && uint64(r.S-offset)+spaceMargin > free {
		return remoteError{"not enough disk space"}
	}

	pc, rp, err := n.request(f, header{Type: "get", Name: rel, Size: offset})
	if err != nil {
		return err
	}
	if !rp.OK {
		n.putConn(f.Key, pc)
		return errors.New("changed on their side — will retry")
	}
	if rp.Size != r.S || rp.Offset != offset {
		pc.c.Close()
		keepPart = false
		return errors.New("changed on their side — will retry")
	}
	n.busy(1)
	_, err = readChunks(pc.br, part, offset, r.S)
	n.busy(-1)
	if err != nil {
		pc.c.Close()
		return err
	}
	n.putConn(f.Key, pc)
	if err := part.Close(); err != nil {
		return err
	}
	if h, err := hashFile(partPath); err != nil || h != r.H {
		keepPart = false
		return errors.New("file changed while downloading — will retry")
	}

	// Last check: has the local file changed since we decided to replace it?
	cur, err := os.Lstat(target)
	switch {
	case expect == nil && err == nil:
		return errors.New("a local copy appeared meanwhile — will re-check")
	case expect != nil && (err != nil || cur.Size() != expect.S || cur.ModTime().UnixNano() != expect.M):
		return errors.New("edited locally meanwhile — will re-check")
	}
	mt := time.Unix(0, r.M)
	os.Chtimes(partPath, mt, mt)
	if err := os.Rename(partPath, target); err != nil {
		return err
	}
	keepPart = true // renamed away; nothing to remove
	st.mu.Lock()
	st.Local[rel] = IdxEntry{S: r.S, M: r.M, H: r.H}
	st.Base[rel] = r.H
	st.mu.Unlock()
	if info, err := os.Stat(target); err == nil && info.ModTime().UnixNano() != r.M {
		// Filesystem rounded the time (e.g. FAT/exFAT drives): record what it stored.
		st.mu.Lock()
		st.Local[rel] = IdxEntry{S: r.S, M: info.ModTime().UnixNano(), H: r.H}
		st.mu.Unlock()
	}
	return nil
}

func keepConflictCopy(root, rel, myName string) (string, error) {
	src := filepath.Join(root, filepath.FromSlash(rel))
	ext := filepath.Ext(src)
	stem := strings.TrimSuffix(src, ext)
	stamp := time.Now().Format("2006-01-02 1504")
	for i := 0; i < 100; i++ {
		suffix := fmt.Sprintf(" (conflict %s %s)", safeSegment(myName), stamp)
		if i > 0 {
			suffix = fmt.Sprintf(" (conflict %s %s %d)", safeSegment(myName), stamp, i)
		}
		dst := stem + suffix + ext
		if _, err := os.Lstat(dst); errors.Is(err, os.ErrNotExist) {
			if err := os.Rename(src, dst); err != nil {
				return "", err
			}
			r, _ := filepath.Rel(root, dst)
			return filepath.ToSlash(r), nil
		}
	}
	return "", errors.New("too many conflict copies")
}

// moveToTrash moves a file into <share>/.courier-trash/<date>/… instead of
// deleting it, but only if it's still exactly the version we planned on.
func moveToTrash(root, rel string, expect IdxEntry) error {
	src := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Size() != expect.S || info.ModTime().UnixNano() != expect.M {
		return errors.New("edited locally meanwhile — kept")
	}
	dst := filepath.Join(root, ".courier-trash", time.Now().Format("2006-01-02"), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		dst += "." + time.Now().Format("150405")
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	// Tidy up folders the deletion left empty (but never the root).
	for d := filepath.Dir(src); d != root && within(root, d); d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			break
		}
	}
	return nil
}

func (n *Node) poke(f Friend) {
	pc, rp, err := n.request(f, header{Type: "poke"})
	if err == nil {
		_ = rp
		n.putConn(f.Key, pc)
	}
}

// ───────────────────────────── loop & status ─────────────────────────────

func (n *Node) kickSync(key string) {
	select {
	case n.syncKick <- key:
	default:
	}
}

func (n *Node) syncLoop(stop <-chan struct{}) {
	t := time.NewTicker(5 * time.Second) // local changes are noticed within ~5s, then the friend is poked
	defer t.Stop()
	running := map[string]bool{}
	var mu sync.Mutex
	start := func(key string) {
		mu.Lock()
		if running[key] {
			mu.Unlock()
			return
		}
		running[key] = true
		mu.Unlock()
		go func() {
			defer func() { mu.Lock(); delete(running, key); mu.Unlock() }()
			n.syncFriend(key)
		}()
	}
	for {
		select {
		case <-stop:
			return
		case key := <-n.syncKick:
			start(key)
		case <-t.C:
			n.closeIdle()
			for _, f := range n.store.Get().Friends {
				if f.Share != nil {
					start(f.Key)
				}
			}
		}
	}
}

func (n *Node) syncFriend(key string) {
	f, ok := n.store.FriendByKey(key)
	if !ok || f.Share == nil || f.PairSecret != "" {
		return
	}
	err := n.syncOnce(f)
	n.setSync(key, func(s *SyncStatus) {
		switch {
		case s.State == "confirm" && err == nil:
			// keep showing the question
		case errors.Is(err, errNoShare):
			s.State, s.Message, s.RemoteShare = "waiting", "Waiting for "+f.Name+" to pick a folder for this share on their PC.", false
		case err != nil && !retryable(err):
			s.State, s.Message = "error", err.Error()
		case err != nil && strings.Contains(err.Error(), "offline"):
			s.State, s.Message = "waiting", f.Name+" is offline — will sync when they're back."
		case err != nil:
			s.State, s.Message = "error", err.Error()
		default:
			s.State, s.Message, s.LastSync = "ok", "", time.Now()
		}
	})
	if err != nil && !errors.Is(err, errNoShare) {
		log.Printf("sync with %s: %v", f.Name, err)
	}
}

func (n *Node) setSync(key string, fn func(*SyncStatus)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	s := n.syncStat[key]
	if s == nil {
		s = &SyncStatus{State: "waiting"}
		n.syncStat[key] = s
	}
	fn(s)
}

func (n *Node) SyncStatusFor(key string) SyncStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	if s := n.syncStat[key]; s != nil {
		return *s
	}
	return SyncStatus{State: "waiting"}
}

func (n *Node) setRemoteShare(key string, v bool) {
	n.setSync(key, func(s *SyncStatus) { s.RemoteShare = v })
}

func (n *Node) AllowMassDelete(f Friend) {
	if f.Share == nil {
		return
	}
	st := n.state(f)
	st.mu.Lock()
	st.allowMassDelete = true
	st.mu.Unlock()
	n.setSync(f.Key, func(s *SyncStatus) { s.State, s.Message = "syncing", "" })
	n.kickSync(f.Key)
}

// notifyReceived batches "file received" balloons so a 300-file folder
// produces one notification, not 300.
func (n *Node) notifyReceived(friend, name string) {
	if n.notify == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.pendingNote == nil {
		n.pendingNote = map[string][]string{}
		time.AfterFunc(3*time.Second, func() {
			n.mu.Lock()
			batch := n.pendingNote
			n.pendingNote = nil
			n.mu.Unlock()
			for who, names := range batch {
				if len(names) == 1 {
					n.notify(who+" sent you a file", names[0])
				} else {
					n.notify(fmt.Sprintf("%s sent you %d files", who, len(names)), names[0]+" and more")
				}
			}
		})
	}
	n.pendingNote[friend] = append(n.pendingNote[friend], name)
}

// forgetShare drops sync state, so choosing a folder again starts fresh.
func (n *Node) forgetShare(key string) {
	n.mu.Lock()
	st := n.shares[key]
	delete(n.shares, key)
	delete(n.syncStat, key)
	n.mu.Unlock()
	if st != nil && st.file != "" {
		os.Remove(st.file)
	}
	if n.dataDir != "" {
		sum := sha256.Sum256([]byte(key))
		os.Remove(filepath.Join(n.dataDir, "sync", hex.EncodeToString(sum[:8])+".json"))
	}
}
