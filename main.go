//go:build !android

package main

// Courier on a PC: command line, tray icon, restarting after an update.

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "relay" {
		runRelay(os.Args[2:])
		return
	}
	dataDir := flag.String("data", "", "folder for keys and settings (default: your config folder/Courier)")
	uiPort := flag.Int("ui-port", 47701, "port for the local control panel")
	noBrowser := flag.Bool("no-browser", false, "don't open the control panel (used when starting with Windows)")
	updated := flag.Bool("updated", false, "this version was just installed by an update")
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

	// Updates: the new version is swapped in while we run, then we make way for it.
	exe, exeErr := ownPath()
	replaced := make(chan string, 1)
	app, err := startApp(*dataDir, ln, exe+".new", func(v, file string, _ bool) error {
		if exeErr != nil {
			return exeErr
		}
		if err := swapIn(file, exe); err != nil {
			return err
		}
		replaced <- v
		return nil
	})
	if err != nil {
		fail(err)
	}
	defer app.stop()
	if exeErr == nil {
		go cleanUpdate(exe)
	}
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
	if *updated {
		os.Remove(node.update.badFile())
		if node.notify != nil {
			node.notify("Courier was updated", "You now have version "+bare(version)+".")
		}
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	select {
	case <-sig:
	case <-ui.quit:
	case v := <-replaced:
		log.Printf("restarting as %s", v)
		stopTray()
		app.stop()
		restart(exe, v, node.update.badFile(), *uiPort)
		os.Exit(0)
	}
	log.Println("shutting down")
	stopTray()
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
