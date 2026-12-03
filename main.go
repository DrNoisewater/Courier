// Courier — private, encrypted file sharing between friends. No cloud.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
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
	noBrowser := flag.Bool("no-browser", false, "don't open the control panel automatically")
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

	id, err := loadOrCreateIdentity(*dataDir)
	if err != nil {
		fail(err)
	}
	store, err := loadStore(*dataDir)
	if err != nil {
		fail(err)
	}
	cfg := store.Get()

	node := NewNode(id, store)
	if err := node.Listen(fmt.Sprintf(":%d", cfg.Port)); err != nil {
		fail(fmt.Errorf("can't listen on port %d (is Courier already running?): %w", cfg.Port, err))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go node.pingLoop(ctx)
	go node.relayLoop(ctx.Done())
	go node.keepAwakeLoop(ctx.Done())
	go cleanStaleParts(cfg.ReceiveDir)

	ui, err := NewUI(node, *uiPort, *dataDir)
	if err != nil {
		fail(err)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *uiPort))
	if err != nil {
		fail(fmt.Errorf("can't open control panel on port %d (is Courier already running?): %w", *uiPort, err))
	}
	srv := &http.Server{Handler: ui.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)

	fmt.Printf(`
  Courier %s
  ─────────────────────────────────────────────
  You are:        %s
  Fingerprint:    %s
  Listening on:   port %d (encrypted, friends only)
  Receive folder: %s

  Control panel:  %s

  Keep this window open while sharing. Close it to quit.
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
	node.Close()
	sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer scancel()
	srv.Shutdown(sctx)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "Courier error:", err)
	fmt.Fprintln(os.Stderr, "Press Enter to close.")
	fmt.Scanln()
	os.Exit(1)
}
