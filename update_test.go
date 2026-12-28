//go:build !android

package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v0.6.1", "v0.6.0", true}, {"v0.10.0", "v0.9.9", true}, {"v1.0.0", "v0.99.99", true},
		{"v0.6.0", "v0.6.0", false}, {"v0.5.9", "v0.6.0", false}, {"v0.7.0", "dev", false}, {"latest", "v0.6.0", false}, {"v0.7.0-rc1", "v0.6.0", false},
	} {
		if newer(c.a, c.b) != c.want {
			t.Errorf("newer(%s, %s) = %v", c.a, c.b, !c.want)
		}
	}
}

func TestReleaseKeyIsReadable(t *testing.T) {
	if err := checkSignature([]byte("x"), []byte("y")); err == nil || !strings.Contains(err.Error(), "isn't signed") {
		t.Fatalf("got %v", err)
	}
}

// fakeReleases stands in for the GitHub releases page.
type fakeReleases struct {
	url    string
	pubKey string
	key    *rsa.PrivateKey
	mu     sync.Mutex
	files  map[string][]byte
}

func newFakeReleases(t *testing.T) *fakeReleases {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeReleases{url: "http://" + ln.Addr().String(), pubKey: base64.StdEncoding.EncodeToString(der), key: key, files: map[string][]byte{}}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		b, ok := r.files[req.URL.Path]
		r.mu.Unlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Write(b)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return r
}

func (r *fakeReleases) publish(ver string, program []byte, key *rsa.PrivateKey) {
	sum := sha256.Sum256(program)
	info, _ := json.Marshal(updateInfo{ver, map[string]updateFile{runtime.GOOS + "-" + runtime.GOARCH: {"courier", hex.EncodeToString(sum[:]), int64(len(program))}}})
	digest := sha256.Sum256(info)
	sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files["/latest/download/update.json"] = info
	r.files["/latest/download/update.json.sig"] = sig
	r.files["/download/"+ver+"/courier"] = program
}

func TestOnlySignedUpdatesAreAccepted(t *testing.T) {
	r := newFakeReleases(t)
	oldURL, oldKey := updateURL, updateKey
	updateURL, updateKey = r.url, r.pubKey
	defer func() { updateURL, updateKey = oldURL, oldKey }()
	u := newUpdater(newTestNode(t, "Alice"), filepath.Join(t.TempDir(), "new"), nil)

	r.publish("v1.0.1", []byte("program"), r.key)
	info, err := fetchUpdateInfo()
	if err != nil || info.Version != "v1.0.1" {
		t.Fatalf("%+v, %v", info, err)
	}
	f := info.Files[runtime.GOOS+"-"+runtime.GOARCH]
	if err := u.download("v1.0.1", f); err != nil {
		t.Fatal(err)
	}
	os.Remove(u.target)
	r.files["/download/v1.0.1/courier"] = []byte("evil!!!")
	if err := u.download("v1.0.1", f); err == nil {
		t.Fatal("accepted a file that was swapped after signing")
	}
	if _, err := os.Stat(u.target); err == nil {
		t.Fatal("left a bad download behind")
	}
	f.Name = "../../somewhere"
	if err := u.download("v1.0.1", f); err == nil {
		t.Fatal("accepted a path as a file name")
	}

	stranger, _ := rsa.GenerateKey(rand.Reader, 2048)
	r.publish("v9.0.0", []byte("program"), stranger)
	if _, err := fetchUpdateInfo(); err == nil {
		t.Fatal("accepted a stranger's signature")
	}
	r.publish("v1.0.2", []byte("program"), r.key)
	r.files["/latest/download/update.json"] = bytes.Replace(r.files["/latest/download/update.json"], []byte("v1.0.2"), []byte("v1.0.3"), 1)
	if _, err := fetchUpdateInfo(); err == nil {
		t.Fatal("accepted a changed version number")
	}
}

// A real Courier updates itself to a new version, then survives a broken one.
func TestUpdatesItself(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs whole programs")
	}
	r := newFakeReleases(t)
	dir, err := os.MkdirTemp("", "courier-update")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) }) // best effort: Windows may still hold a file
	build := func(ver string) string {
		out := filepath.Join(dir, "built-"+ver+".exe")
		b, err := exec.Command("go", "build", "-o", out, "-ldflags",
			fmt.Sprintf("-X main.version=%s -X main.updateURL=%s -X main.updateKey=%s", ver, r.url, r.pubKey), ".").CombinedOutput()
		if err != nil {
			t.Fatalf("build: %v\n%s", err, b)
		}
		return out
	}
	first, second := build("v1.0.0"), build("v1.0.1")
	exe := filepath.Join(dir, "My Courier.exe") // people rename things
	if err := os.Rename(first, exe); err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}

	free := func() int {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		return ln.Addr().(*net.TCPAddr).Port
	}
	data, port := filepath.Join(dir, "data"), free()
	os.MkdirAll(data, 0o700)
	cfg, _ := json.Marshal(Config{Name: "Updater", Port: free(), ReceiveDir: filepath.Join(dir, "received"), LANOnly: true})
	os.WriteFile(filepath.Join(data, "config.json"), cfg, 0o600)

	call := func(method, path string) map[string]any {
		tok, _ := os.ReadFile(filepath.Join(data, "ui.token"))
		req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
		req.Header.Set("X-Courier", "1")
		req.AddCookie(&http.Cookie{Name: "courier", Value: strings.TrimSpace(string(tok))})
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
		if err != nil {
			return nil
		}
		defer resp.Body.Close()
		var out struct{ Update map[string]any }
		json.NewDecoder(resp.Body).Decode(&out)
		return out.Update
	}
	until := func(what string, ok func(u map[string]any) bool) {
		t.Helper()
		var last map[string]any
		for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if last = call("GET", "/api/state"); last != nil && ok(last) {
				return
			}
		}
		b, _ := os.ReadFile(filepath.Join(data, "courier.log"))
		t.Fatalf("timed out waiting for %s; last state %v\n%s", what, last, b)
	}

	p := exec.Command(exe, "-data", data, "-ui-port", fmt.Sprint(port), "-no-browser")
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	go p.Wait()
	t.Cleanup(func() { call("POST", "/api/quit"); time.Sleep(3 * time.Second) })
	until("the first version", func(u map[string]any) bool { return u["version"] == "v1.0.0" })
	before, _ := os.ReadFile(filepath.Join(data, "identity.key"))

	r.publish("v1.0.1", program, r.key)
	call("POST", "/api/update/install")
	until("the new version", func(u map[string]any) bool { return u["version"] == "v1.0.1" })
	if now, _ := os.ReadFile(exe); !bytes.Equal(now, program) {
		t.Fatal("the program on disk isn't the new one")
	}
	if after, _ := os.ReadFile(filepath.Join(data, "identity.key")); len(before) == 0 || !bytes.Equal(before, after) {
		t.Fatal("the update changed who we are")
	}

	time.Sleep(3 * time.Second) // let the old one finish leaving
	r.publish("v1.0.2", []byte("this is not a program"), r.key)
	call("POST", "/api/update/install")
	bad := filepath.Join(data, "bad-update")
	until("the broken version to be undone", func(u map[string]any) bool {
		b, _ := os.ReadFile(bad)
		return string(b) == "v1.0.2" && u["version"] == "v1.0.1"
	})
	if now, _ := os.ReadFile(exe); !bytes.Equal(now, program) {
		t.Fatal("the working version wasn't put back")
	}
}
