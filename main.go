// Courier — private, encrypted file sharing between friends. No cloud.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "relay" {
		runRelay(os.Args[2:])
		return
	}
	dataDir := flag.String("data", "", "folder for keys and settings (default: your config folder/Courier)")
	uiPort := flag.Int("ui-port", 47701, "port for the local control panel")
	noBrowser := flag.Bool("no-browser", false, "don't open the control panel (used when starting with Windows)")
	flag.Parse()

	if *dataDir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			fail(err)
		}
		*dataDir = filepath.Join(base, "Courier")
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		fail(err)
	}
	setupLog(*dataDir)

	// Already running? Then just bring up its control panel and exit, so
	// double-clicking Courier.exe again does the obvious thing.
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *uiPort))
	if err != nil {
		if tok, terr := os.ReadFile(filepath.Join(*dataDir, "ui.token")); terr == nil {
			if !*noBrowser {
				openBrowser(fmt.Sprintf("http://127.0.0.1:%d/?t=%s", *uiPort, strings.TrimSpace(string(tok))))
			}
			return
		}
		fail(fmt.Errorf("can't open control panel on port %d: %w", *uiPort, err))
	}

	app, err := startApp(*dataDir, ln)
	if err != nil {
		fail(err)
	}
	defer app.stop()
	node, ui, store := app.node, app.ui, app.node.store
	id, cfg := node.id, store.Get()

	// Keep the "Start with Windows" entry pointing at this exe if it moved.
	if autostartSupported && autostartEnabled() {
		setAutostart(true)
	}

	quit := func() {
		select {
		case <-ui.quit:
		default:
			close(ui.quit)
		}
	}
	notify, err := startTray(trayOptions{
		Tooltip:  "Courier — " + cfg.Name,
		OnOpen:   func() { openBrowser(ui.URL()) },
		OnFolder: func() { dir := store.Get().ReceiveDir; os.MkdirAll(dir, 0o755); openPath(dir) },
		OnQuit:   quit,
		AutoStart: func() bool {
			return autostartEnabled()
		},
		SetAutoStart: func(on bool) {
			if err := setAutostart(on); err != nil {
				log.Printf("start with Windows: %v", err)
			}
		},
	})
	if err == nil {
		node.notify = notify
		ui.tray = true
	} else if runtime.GOOS == "windows" {
		log.Printf("tray icon unavailable: %v", err)
	}

	log.Printf("Courier %s started — %s (%s), port %d", version, cfg.Name, fingerprint(id.Key), cfg.Port)
	fmt.Printf(`
  Courier %s
  ─────────────────────────────────────────────
  You are:        %s
  Fingerprint:    %s
  Listening on:   port %d (encrypted, friends only)
  Receive folder: %s

  Control panel:  %s
`, version, cfg.Name, fingerprint(id.Key), cfg.Port, cfg.ReceiveDir, ui.URL())

	if !*noBrowser {
		openBrowser(ui.URL())
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	select {
	case <-sig:
	case <-ui.quit:
	}
	log.Println("shutting down")
	stopTray()
}

// app is Courier itself: everything except the window dressing, which
// differs between a PC (main) and a phone (jni_android.go).
type app struct {
	node *Node
	ui   *UI
	stop func()
}

// startApp gets everything running, with the control panel on ln.
func startApp(dataDir string, ln net.Listener) (*app, error) {
	id, err := loadOrCreateIdentity(dataDir)
	if err != nil {
		return nil, err
	}
	store, err := loadStore(dataDir)
	if err != nil {
		return nil, err
	}
	cfg := store.Get()

	node := NewNode(id, store)
	node.dataDir = dataDir
	ui, err := NewUI(node, ln.Addr().(*net.TCPAddr).Port, dataDir)
	if err != nil {
		return nil, err
	}
	if err := node.Listen(fmt.Sprintf(":%d", cfg.Port)); err != nil {
		return nil, fmt.Errorf("can't listen on port %d (another program is using it): %w", cfg.Port, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if !cfg.LANOnly {
		boards, stun := cfg.Boards, cfg.StunServers
		if len(boards) == 0 {
			boards = defaultBoards
		}
		if len(stun) == 0 {
			stun = defaultStun
		}
		if err := node.startP2P(ctx, cfg.Port, boards, stun); err != nil {
			log.Printf("internet connections unavailable: %v", err)
		}
	}
	go node.outboxLoop(ctx.Done())
	go node.pingLoop(ctx)
	go node.relayLoop(ctx.Done())
	go node.keepAwakeLoop(ctx.Done())
	go node.syncLoop(ctx.Done())
	go cleanStaleParts(cfg.ReceiveDir)

	srv := &http.Server{Handler: ui.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	return &app{node, ui, func() {
		node.Close()
		sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer scancel()
		srv.Shutdown(sctx)
		cancel()
	}}, nil
}

// setupLog writes the log to courier.log in the data folder too — on
// Windows there's no console window, so that's where to look for problems.
func setupLog(dir string) {
	p := filepath.Join(dir, "courier.log")
	if info, err := os.Stat(p); err == nil && info.Size() > 5<<20 {
		os.Rename(p, p+".old")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	log.SetOutput(io.MultiWriter(os.Stderr, f))
}

func fail(err error) {
	log.Println("fatal:", err)
	showError(err.Error())
	if runtime.GOOS != "windows" {
		fmt.Fprintln(os.Stderr, "Press Enter to close.")
		fmt.Scanln()
	}
	os.Exit(1)
}
