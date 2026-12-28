package main

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed ui
var uiFiles embed.FS

// UI is the local control panel, reachable only from this computer.
// Protections: binds to 127.0.0.1, checks the Host header (blocks DNS
// rebinding), requires a secret session cookie, and requires a custom
// header on every change (blocks other websites from posting to it).
type UI struct {
	node  *Node
	token string
	port  int
	quit  chan struct{}
	tray  bool
}

func NewUI(node *Node, port int, dataDir string) (*UI, error) {
	tok, err := loadOrCreateToken(filepath.Join(dataDir, "ui.token"))
	if err != nil {
		return nil, err
	}
	return &UI{node: node, token: tok, port: port, quit: make(chan struct{})}, nil
}

func loadOrCreateToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) == 64 {
		return strings.TrimSpace(string(b)), nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	return tok, os.WriteFile(path, []byte(tok), 0o600)
}

func (u *UI) URL() string { return fmt.Sprintf("http://127.0.0.1:%d/?t=%s", u.port, u.token) }

func (u *UI) Handler() http.Handler {
	static, _ := fs.Sub(uiFiles, "ui")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /api/state", u.state)
	mux.HandleFunc("POST /api/settings", u.settings)
	mux.HandleFunc("POST /api/friends", u.addFriend)
	mux.HandleFunc("POST /api/friends/remove", u.removeFriend)
	mux.HandleFunc("POST /api/friends/edit", u.editFriend)
	mux.HandleFunc("POST /api/friends/seen", u.seenFriend)
	mux.HandleFunc("GET /api/history", u.historyList)
	mux.HandleFunc("POST /api/history/open", u.historyOpen)
	mux.HandleFunc("POST /api/history/delete", u.historyDelete)
	mux.HandleFunc("POST /api/history/clear", u.historyClear)
	mux.HandleFunc("GET /api/words", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, codeWords) })
	mux.HandleFunc("POST /api/relay", u.setRelay)
	mux.HandleFunc("POST /api/pick-folder", u.pickFolder)
	mux.HandleFunc("POST /api/share", u.setShare)
	mux.HandleFunc("POST /api/share/confirm", u.shareAction)
	mux.HandleFunc("POST /api/share/open", u.shareAction)
	mux.HandleFunc("POST /api/share/sync", u.shareAction)
	mux.HandleFunc("POST /api/autostart", u.setAutostart)
	mux.HandleFunc("GET /favicon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(faviconOnce())
	})
	mux.HandleFunc("POST /api/invite/new", func(w http.ResponseWriter, r *http.Request) {
		u.node.store.Update(func(c *Config) error { c.renewInvite(); return nil })
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/outbox/remove", u.outboxAction)
	mux.HandleFunc("POST /api/outbox/retry", u.outboxAction)
	mux.HandleFunc("GET /api/shared", u.sharedList)
	mux.HandleFunc("POST /api/shared/send", u.sharedSend)
	mux.HandleFunc("POST /api/shared/clear", u.sharedClear)
	mux.HandleFunc("POST /api/update/check", u.updateAction)
	mux.HandleFunc("POST /api/update/install", u.updateAction)
	mux.HandleFunc("POST /api/update/auto", u.updateAction)
	mux.HandleFunc("POST /api/ping", func(w http.ResponseWriter, r *http.Request) {
		for _, f := range u.node.store.Get().Friends {
			u.node.wake(f.Key)
		}
		u.node.PingAll()
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/send/offer", u.offer)
	mux.HandleFunc("POST /api/send", u.send)
	mux.HandleFunc("POST /api/text", u.text)
	mux.HandleFunc("POST /api/open", u.openFolder)
	mux.HandleFunc("POST /api/quit", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]bool{"ok": true})
		select {
		case <-u.quit:
		default:
			close(u.quit)
		}
	})
	return u.guard(mux)
}

func (u *UI) guard(next http.Handler) http.Handler {
	allowedHosts := map[string]bool{
		fmt.Sprintf("127.0.0.1:%d", u.port): true,
		fmt.Sprintf("localhost:%d", u.port): true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowedHosts[r.Host] {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")

		if t := r.URL.Query().Get("t"); t != "" && r.URL.Path == "/" {
			if subtle.ConstantTimeCompare([]byte(t), []byte(u.token)) == 1 {
				http.SetCookie(w, &http.Cookie{Name: "courier", Value: u.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		}
		c, err := r.Cookie("courier")
		if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(u.token)) != 1 {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintln(w, "Courier: open this page using the link shown in the Courier window.")
			return
		}
		if r.Method != http.MethodGet && r.Header.Get("X-Courier") != "1" {
			http.Error(w, "missing X-Courier header", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (u *UI) state(w http.ResponseWriter, r *http.Request) {
	cfg := u.node.store.Get()
	addr := u.node.MyAddr()
	type friendOut struct {
		Name        string     `json:"name"`
		Key         string     `json:"key"`
		Addr        string     `json:"addr"`
		Pending     bool       `json:"pending"`
		Fingerprint string     `json:"fingerprint"`
		Share       *Share     `json:"share"`
		Sync        SyncStatus `json:"sync"`
		Pinned      bool       `json:"pinned"`
		Icon        string     `json:"icon"`
		Unread      int        `json:"unread"`
		Status
	}
	rev, reset, unread := u.node.history.summary()
	friends := []friendOut{}
	for _, f := range cfg.Friends {
		friends = append(friends, friendOut{f.Name, f.Key, f.Addr, f.PairSecret != "", fingerprint(f.Key), f.Share, u.node.SyncStatusFor(f.Key), f.Pinned, f.Icon, unread[f.Key], u.node.Status(f.Key)})
	}
	relayOK, relayErr := u.node.RelayState()
	var relay map[string]any
	if cfg.Relay != nil {
		relay = map[string]any{"addrs": cfg.Relay.Addrs, "connected": relayOK, "error": relayErr, "code": encodeRelayCode(*cfg.Relay)}
	}
	writeJSON(w, 200, map[string]any{
		"update": u.node.update.view(),
		"me": map[string]any{
			"name":          cfg.Name,
			"key":           u.node.id.Key,
			"fingerprint":   fingerprint(u.node.id.Key),
			"code":          cfg.PairCode,
			"invite":        u.node.Invite(),
			"relay":         relay,
			"net":           u.node.NetState(),
			"addr":          addr,
			"advertise":     cfg.Advertise,
			"detected":      detectAddress(cfg.Port),
			"port":          cfg.Port,
			"receiveDir":    cfg.ReceiveDir,
			"tray":          u.tray,
			"picker":        pickerSupported,
			"autostart":     map[string]bool{"supported": autostartSupported, "enabled": autostartSupported && autostartEnabled()},
			"defaultIgnore": defaultIgnore,
			"home":          homeDir(),
		},
		"friends":   friends,
		"history":   map[string]int64{"rev": rev, "reset": reset},
		"receiving": u.node.rx.list(),
		"outbox":    u.node.outbox.list(),
	})
}

func (u *UI) settings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name       string `json:"name"`
		Advertise  string `json:"advertise"`
		ReceiveDir string `json:"receiveDir"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	in.Name, in.Advertise, in.ReceiveDir = strings.TrimSpace(in.Name), strings.TrimSpace(in.Advertise), strings.TrimSpace(in.ReceiveDir)
	err := u.node.store.Update(func(c *Config) error {
		if in.Name == "" || len(in.Name) > 60 {
			return errors.New("name must be 1–60 characters")
		}
		if in.Advertise != "" {
			if err := validAddr(in.Advertise); err != nil {
				return err
			}
		}
		if !filepath.IsAbs(in.ReceiveDir) {
			return errors.New("receive folder must be a full path")
		}
		if err := os.MkdirAll(in.ReceiveDir, 0o755); err != nil {
			return fmt.Errorf("can't use that folder: %w", err)
		}
		c.Name, c.Advertise, c.ReceiveDir = in.Name, in.Advertise, in.ReceiveDir
		return nil
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) addFriend(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Invite string `json:"invite"`
		Name   string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	var inv Invite
	var err error
	if strings.Contains(in.Invite, invitePrefix) {
		inv, err = decodeInvite(in.Invite)
	} else {
		var code string
		if code, err = parseCode(in.Invite); err == nil {
			if code == u.node.store.Get().PairCode {
				err = errors.New("that's your own invite code — type your friend's")
			} else {
				inv, err = u.node.lookUpCode(code)
			}
		}
	}
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if inv.Key == u.node.id.Key {
		writeErr(w, 400, errors.New("that's your own invite code — paste your friend's"))
		return
	}
	name := strings.TrimSpace(in.Name)
	nickname := name != ""
	if name == "" {
		name = strings.TrimSpace(inv.Name)
	}
	if name == "" {
		name = "Friend"
	}
	if len(name) > 60 {
		name = name[:60]
	}
	f := Friend{Name: name, Key: inv.Key, Addr: inv.Addr, PairSecret: inv.Secret}
	adoptedRelay := false
	err = u.node.store.Update(func(c *Config) error {
		if c.Relay == nil && inv.Relay != nil { // use the relay your friend uses
			r := *inv.Relay
			c.Relay = &r
			adoptedRelay = true
		}
		for i := range c.Friends {
			if old := c.Friends[i]; old.Key == f.Key { // re-adding updates the address, keeps what you set up
				f.Share, f.Pinned, f.Icon = old.Share, old.Pinned, old.Icon
				if !nickname {
					f.Name = old.Name
				}
				c.Friends[i] = f
				return nil
			}
		}
		c.Friends = append(c.Friends, f)
		return nil
	})
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	if adoptedRelay {
		u.node.kickRelay()
	}
	go func() {
		if adoptedRelay {
			time.Sleep(1500 * time.Millisecond) // let the relay connection come up
		}
		u.node.wake(f.Key)
		if f.PairSecret != "" {
			u.node.Pair(f)
		} else {
			u.node.Ping(f)
		}
	}()
	writeJSON(w, 200, map[string]any{"ok": true, "fingerprint": fingerprint(f.Key)})
}

// editFriend renames, pins or gives an icon to a friend. Fields left out stay
// as they are. A new name only changes where new files go: nothing already on
// disk is moved.
func (u *UI) editFriend(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key    string  `json:"key"`
		Name   *string `json:"name"`
		Pinned *bool   `json:"pinned"`
		Icon   *string `json:"icon"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	err := u.node.store.Update(func(c *Config) error {
		i := slices.IndexFunc(c.Friends, func(f Friend) bool { return f.Key == in.Key })
		if i < 0 {
			return errors.New("unknown friend")
		}
		f := c.Friends[i]
		if in.Name != nil {
			name := strings.TrimSpace(*in.Name)
			if safeSegment(name) == "" || utf8.RuneCountInString(name) > 60 {
				return errors.New("name must be 1–60 characters, and not just dots")
			}
			// Compared as folder names, so two friends never share a received folder.
			for _, o := range c.Friends {
				if o.Key != f.Key && name != f.Name && strings.EqualFold(safeSegment(o.Name), safeSegment(name)) {
					return fmt.Errorf("you already have a friend called %s", o.Name)
				}
			}
			f.Name = name
		}
		if in.Pinned != nil {
			f.Pinned = *in.Pinned
		}
		if in.Icon != nil {
			if !slices.Contains([]string{"", "person", "pc", "phone", "server"}, *in.Icon) {
				return errors.New("unknown icon")
			}
			f.Icon = *in.Icon
		}
		c.Friends[i] = f
		return nil
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) seenFriend(w http.ResponseWriter, r *http.Request) {
	u.node.history.markSeen(r.URL.Query().Get("key"))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) setRelay(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	var relay *RelayInfo
	if strings.TrimSpace(in.Code) != "" {
		ri, err := decodeRelayCode(in.Code)
		if err != nil {
			writeErr(w, 400, err)
			return
		}
		relay = &ri
	}
	if err := u.node.store.Update(func(c *Config) error { c.Relay = relay; return nil }); err != nil {
		writeErr(w, 500, err)
		return
	}
	u.node.kickRelay()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) removeFriend(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	u.node.forgetShare(key)
	err := u.node.store.Update(func(c *Config) error {
		out := c.Friends[:0]
		for _, f := range c.Friends {
			if f.Key != key {
				out = append(out, f)
			}
		}
		c.Friends = out
		return nil
	})
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	u.node.outbox.dropFriend(key)
	if u.node.p2p != nil {
		u.node.p2p.hangUp(key)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func sendErr(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "retry": retryable(err)})
}

// offer asks the friend how much of the file they already have.
func (u *UI) offer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	size, err := strconv.ParseInt(q.Get("size"), 10, 64)
	if err != nil || size < 0 {
		writeErr(w, 400, errors.New("bad size"))
		return
	}
	files, _ := strconv.Atoi(q.Get("files")) // missing or odd numbers just mean "unknown"
	bytes, _ := strconv.ParseInt(q.Get("bytes"), 10, 64)
	batch := batchInfo{Batch: q.Get("batch"), Files: max(files, 0), Bytes: max(bytes, 0)}
	token, offset, err := u.node.offerFile(q.Get("key"), q.Get("path"), q.Get("id"), size, batch)
	if err != nil {
		sendErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"token": token, "offset": offset})
}

// send streams the request body: the rest of an offered file (?token=),
// or a whole file in one go (?key=&path=).
func (u *UI) send(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.ContentLength < 0 {
		writeErr(w, http.StatusLengthRequired, errors.New("file size unknown"))
		return
	}
	var saved string
	var err error
	if t := q.Get("token"); t != "" {
		saved, err = u.node.StreamFile(t, r.Body, r.ContentLength)
	} else {
		saved, err = u.node.SendFile(q.Get("key"), q.Get("path"), r.ContentLength, r.Body)
	}
	if err != nil {
		sendErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "saved": saved})
}

func (u *UI) text(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key  string `json:"key"`
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxText+4096)).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		writeErr(w, 400, errors.New("message is empty"))
		return
	}
	if err := u.node.SendText(in.Key, in.Text); err != nil {
		sendErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func homeDir() string { h, _ := os.UserHomeDir(); return h }

func (u *UI) pickFolder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Start string `json:"start"`
		Title string `json:"title"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in)
	if !pickerSupported {
		writeErr(w, http.StatusNotImplemented, errors.New("unsupported"))
		return
	}
	if in.Title == "" {
		in.Title = "Choose a folder"
	}
	p, err := pickFolder(in.Start, in.Title)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]any{"path": p, "cancelled": p == ""})
}

// setShare sets (or with an empty path, stops) the shared folder for a friend.
func (u *UI) setShare(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key    string   `json:"key"`
		Path   string   `json:"path"`
		Ignore []string `json:"ignore"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	f, ok := u.node.store.FriendByKey(in.Key)
	if !ok {
		writeErr(w, 404, errors.New("unknown friend"))
		return
	}
	path := strings.TrimSpace(in.Path)
	if path == "" {
		u.node.forgetShare(f.Key)
		u.node.store.Update(func(c *Config) error {
			for i := range c.Friends {
				if c.Friends[i].Key == f.Key {
					c.Friends[i].Share = nil
				}
			}
			return nil
		})
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	var ignore []string
	for _, p := range in.Ignore {
		if p = strings.TrimSpace(p); p != "" {
			if _, err := filepath.Match(p, "x"); err != nil {
				writeErr(w, 400, fmt.Errorf("bad ignore pattern %q", p))
				return
			}
			ignore = append(ignore, p)
		}
	}
	if err := u.validateSharePath(f.Key, path); err != nil {
		writeErr(w, 400, err)
		return
	}
	path = filepath.Clean(path)
	if err := os.MkdirAll(path, 0o755); err != nil {
		writeErr(w, 400, fmt.Errorf("can't use that folder: %w", err))
		return
	}
	err := u.node.store.Update(func(c *Config) error {
		for i := range c.Friends {
			if c.Friends[i].Key == f.Key {
				c.Friends[i].Share = &Share{Path: path, Ignore: ignore}
			}
		}
		return nil
	})
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	u.node.kickSync(f.Key)
	if nf, ok := u.node.store.FriendByKey(f.Key); ok {
		go u.node.poke(nf) // so their app notices right away
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// validateSharePath refuses folders that would sync into themselves or
// into Courier's own data.
func (u *UI) validateSharePath(key, p string) error {
	if !filepath.IsAbs(p) {
		return errors.New("choose a full folder path (like D:\\Projects\\Shared)")
	}
	p = filepath.Clean(p)
	overlaps := func(a, b string) bool {
		a, b = strings.ToLower(filepath.Clean(a)), strings.ToLower(filepath.Clean(b))
		return a == b || within(a, b) || within(b, a)
	}
	cfg := u.node.store.Get()
	if u.node.dataDir != "" && overlaps(p, u.node.dataDir) {
		return errors.New("that folder contains Courier's own settings — choose another")
	}
	if overlaps(p, cfg.ReceiveDir) {
		return errors.New("that overlaps your \"received files\" folder — choose a separate folder")
	}
	for _, f := range cfg.Friends {
		if f.Key != key && f.Share != nil && overlaps(p, f.Share.Path) {
			return fmt.Errorf("that overlaps the folder you share with %s — each friend needs a separate folder", f.Name)
		}
	}
	return nil
}

func (u *UI) shareAction(w http.ResponseWriter, r *http.Request) {
	f, ok := u.node.store.FriendByKey(r.URL.Query().Get("key"))
	if !ok || f.Share == nil {
		writeErr(w, 404, errors.New("no shared folder with that friend"))
		return
	}
	switch r.URL.Path {
	case "/api/share/confirm":
		u.node.AllowMassDelete(f)
	case "/api/share/open":
		if err := openPath(f.Share.Path); err != nil {
			writeErr(w, 500, err)
			return
		}
	case "/api/share/sync":
		u.node.kickSync(f.Key)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) setAutostart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in)
	if err := setAutostart(in.Enabled); err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (u *UI) openFolder(w http.ResponseWriter, r *http.Request) {
	dir := u.node.store.Get().ReceiveDir
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, 500, err)
		return
	}
	if err := openPath(dir); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func openPath(p string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer", p)
	case "darwin":
		cmd = exec.Command("open", p)
	default:
		cmd = exec.Command("xdg-open", p)
	}
	return cmd.Start()
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}
