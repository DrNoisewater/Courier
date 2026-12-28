package main

// Automatic updates. Each release carries update.json, which lists its files
// with their checksums, and a signature over it. Courier installs a release
// only if the signature was made with the project's own key, so neither GitHub
// nor anyone who gets hold of the account's name can slip in something else.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Replaced only by the tests, at build time.
var (
	updateURL = "https://github.com/DrNoisewater/Courier/releases"
	// Public half of the signing key. The private half is the repository
	// secret that also signs the Android app (see HANDOFF.md).
	updateKey = "MIICIjANBgkqhkiG9w0BAQEFAAOCAg8AMIICCgKCAgEAwxGqaUVE7u8wc9t/ftGQn4WAI1wYOJJcz3jrXUn7R4u9doh29tj8azDGwbxd7y0dn1oclUZhvzS6KrR+gKGEZtFv1k7wf43W7s4jUzuGtxfMt9cIf0l5as2nXpDNxGJ0UWmXFIXTOiX3cRbb4iqRECffsFXJM9VM6AXYD5mG7HmFV2mJAMhe69ZxCgnexwIu2PYv5Ydm329O0krxhkQh7E1hF1e31Z5/kBN8sT8ieseKihtZIfvq2ucXnzZuEYHM2742xPvsD1anHLonwcP1eN0114yJeM2x3IpDPM6TltQ+yGwMdTqdYoVHVD3++YqkbTHsKZBars9mYJI8YLmUheWLqZeBqLozE8037nD7vQMresBs3r8SKGK2vsRgQCp6M48OaZkhr0pbDjAEK+pLjCdjOTRRo3KuIgo2MId2fkZ7FoWJXI0TvI9C4CI9Rm4MuoLwPd7dTmK6uAgY+lnV5SK5lo1D6kf5EE3L25TaWeU9CJs6ZJ5vLgQgOnu+rUmg6D66qdPX5lwBXRGnA1QRVUESTRdxDnybBpde3/M3JNDTW1tlcKemAurMQXIQZQA2KEADGlLaKFYySNOCRenoEeWEXEo98QZ8WUg6IRD+uYwYTmncv33F12GiIb5M5tUqj/63yBvO33zQSonnSQUx0Gyq2j4vBHtREPuxmOWQM/MCAwEAAQ=="
)

const (
	updateFirst = 20 * time.Second // after starting
	updateEvery = 6 * time.Hour
	updateRetry = 30 * time.Minute // after a failed check
	updateQuiet = 30 * time.Second // no transfers for this long before restarting
	maxUpdate   = 200 << 20
)

type updateInfo struct {
	Version string                `json:"version"`
	Files   map[string]updateFile `json:"files"` // "windows-amd64" and so on
}

type updateFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type updater struct {
	n      *Node
	target string // where a finished download goes
	// install takes over a verified download. now = a person asked for it.
	install func(version, file string, now bool) error
	kick    chan bool // true = install, false = just check

	mu                  sync.Mutex
	status, latest, err string
	asked               bool // someone asked for this install; otherwise a phone waits until Courier is off screen
}

func newUpdater(n *Node, target string, install func(version, file string, now bool) error) *updater {
	u := &updater{n: n, target: target, install: install, kick: make(chan bool, 1), status: "current"}
	if _, ok := parseVersion(version); !ok {
		u.status = "dev"
	}
	return u
}

func (u *updater) set(status string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status, u.err = status, ""
}

func (u *updater) fail(err error) {
	log.Printf("update: %v", err)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status, u.err = "failed", err.Error()
}

func (u *updater) view() map[string]any {
	if u == nil { // only in tests
		return nil
	}
	busy := u.n.Busy()
	u.mu.Lock()
	defer u.mu.Unlock()
	return map[string]any{"version": version, "auto": u.n.store.Get().autoUpdate(), "latest": u.latest, "status": u.status, "error": u.err,
		"busy": busy, "asked": u.asked}
}

func (u *updater) ask(install bool) {
	select {
	case u.kick <- install:
	default: // already busy with it
	}
}

func (u *updater) loop(stop <-chan struct{}) {
	if u.view()["status"] == "dev" {
		return
	}
	// Go by the calendar clock: a phone's other clock stands still in its sleep.
	next := time.Now().Round(0).Add(updateFirst)
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		asked, now := false, false
		select {
		case <-stop:
			return
		case now = <-u.kick:
			asked = true
		case <-t.C:
			if time.Now().Round(0).Before(next) {
				continue
			}
		}
		next = time.Now().Round(0).Add(updateEvery)
		auto := u.n.store.Get().autoUpdate()
		if !asked && !auto {
			continue
		}
		if err := u.run(stop, now, auto); err != nil {
			u.fail(err)
			next = time.Now().Round(0).Add(updateRetry)
		}
	}
}

func (u *updater) run(stop <-chan struct{}, now, auto bool) error {
	preventSleep()
	u.set("checking")
	info, err := fetchUpdateInfo()
	if err != nil {
		return err
	}
	f, ok := info.Files[runtime.GOOS+"-"+runtime.GOARCH]
	if !ok || !newer(info.Version, version) {
		u.set("current")
		return nil
	}
	u.mu.Lock()
	u.latest = info.Version
	u.mu.Unlock()
	if !now && !auto {
		u.set("available")
		return nil
	}
	if bad, _ := os.ReadFile(u.badFile()); !now && string(bad) == info.Version {
		u.fail(fmt.Errorf("version %s didn't start here, so Courier went back to %s and will wait for the next one", bare(info.Version), bare(version)))
		return nil
	}
	u.set("downloading")
	if err := u.download(info.Version, f); err != nil {
		return err
	}
	if !now {
		u.set("waiting")
		if now, ok = u.waitQuiet(stop); !ok {
			u.set("available")
			return nil
		}
	}
	u.mu.Lock()
	u.asked = now
	u.mu.Unlock()
	u.set("installing")
	return u.install(info.Version, u.target, now)
}

// waitQuiet waits until nothing has been transferring for a while. It gives
// up if Courier quits or automatic updates are turned off meanwhile.
func (u *updater) waitQuiet(stop <-chan struct{}) (now, ok bool) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for quiet := time.Now(); time.Since(quiet) < updateQuiet; {
		select {
		case <-stop:
			return false, false
		case install := <-u.kick:
			if install {
				return true, true
			}
		case <-t.C:
			if !u.n.store.Get().autoUpdate() {
				return false, false
			}
			if u.n.Busy() {
				quiet = time.Now()
			}
		}
	}
	return false, true
}

// badFile remembers a version that didn't start, so it isn't tried again.
func (u *updater) badFile() string { return filepath.Join(u.n.dataDir, "bad-update") }

func getUpdate(ctx context.Context, path string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", updateURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Courier")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("can't reach GitHub: %w", err)
	}
	if r.StatusCode != 200 {
		r.Body.Close()
		return nil, fmt.Errorf("GitHub answered %q for %s", r.Status, filepath.Base(path))
	}
	return r.Body, nil
}

func fetchUpdateInfo() (updateInfo, error) {
	var info updateInfo
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var parts [2][]byte
	for i, name := range []string{"update.json", "update.json.sig"} {
		body, err := getUpdate(ctx, "/latest/download/"+name)
		if err != nil {
			return info, err
		}
		parts[i], err = io.ReadAll(io.LimitReader(body, 64<<10))
		body.Close()
		if err != nil {
			return info, err
		}
	}
	if err := checkSignature(parts[0], parts[1]); err != nil {
		return info, err
	}
	if err := json.Unmarshal(parts[0], &info); err != nil {
		return info, fmt.Errorf("reading update.json: %w", err)
	}
	if _, ok := parseVersion(info.Version); !ok {
		return info, fmt.Errorf("update.json has an odd version %q", info.Version)
	}
	return info, nil
}

func checkSignature(data, sig []byte) error {
	der, err := base64.StdEncoding.DecodeString(updateKey)
	if err != nil {
		return err
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return err
	}
	key, ok := pub.(*rsa.PublicKey)
	if !ok {
		return errors.New("unexpected kind of update key")
	}
	sum := sha256.Sum256(data)
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return errors.New("the update isn't signed with Courier's key, so it was refused")
	}
	return nil
}

var updateName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// download leaves the checked file at u.target. One that's already there from
// an earlier try is used again.
func (u *updater) download(version string, f updateFile) error {
	want, err := hex.DecodeString(f.SHA256)
	if err != nil || len(want) != sha256.Size || !updateName.MatchString(f.Name) || f.Size <= 0 || f.Size > maxUpdate {
		return errors.New("update.json doesn't make sense")
	}
	if have, err := fileSum(u.target); err == nil && bytes.Equal(have, want) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(u.target), 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	body, err := getUpdate(ctx, "/download/"+version+"/"+f.Name)
	if err != nil {
		return err
	}
	defer body.Close()
	part := u.target + ".part"
	out, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return fmt.Errorf("can't save the update next to Courier (move Courier to a folder you can write to): %w", err)
	}
	defer os.Remove(part) // gone already if all went well
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), io.LimitReader(&awakeReader{r: body}, f.Size+1))
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("downloading the update: %w", err)
	}
	if !bytes.Equal(h.Sum(nil), want) {
		return errors.New("the update arrived damaged")
	}
	return os.Rename(part, u.target)
}

// awakeReader keeps the device from dozing off during a slow download.
type awakeReader struct {
	r    io.Reader
	last time.Time
}

func (a *awakeReader) Read(p []byte) (int, error) {
	if time.Since(a.last) > 20*time.Second {
		a.last = time.Now()
		preventSleep()
	}
	return a.r.Read(p)
}

func fileSum(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return h.Sum(nil), err
}

var versionPattern = regexp.MustCompile(`^v(\d{1,6})\.(\d{1,6})\.(\d{1,6})$`)

// parseVersion reads "v1.2.3". Anything else is a test build.
func parseVersion(s string) (v [3]int, ok bool) {
	m := versionPattern.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

func newer(a, b string) bool {
	x, ok1 := parseVersion(a)
	y, ok2 := parseVersion(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func bare(v string) string { return strings.TrimPrefix(v, "v") }

// ───────────────────────────── control panel ─────────────────────────────

func (u *UI) updateAction(w http.ResponseWriter, r *http.Request) {
	up := u.node.update
	switch {
	case strings.HasSuffix(r.URL.Path, "/auto"):
		var in struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil {
			writeErr(w, 400, err)
			return
		}
		if err := u.node.store.Update(func(c *Config) error { c.NoAutoUpdate = !in.Enabled; return nil }); err != nil {
			writeErr(w, 500, err)
			return
		}
		if in.Enabled {
			up.ask(false)
		}
	default:
		up.ask(strings.HasSuffix(r.URL.Path, "/install"))
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
