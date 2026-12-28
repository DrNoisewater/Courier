// Courier — private, encrypted file sharing between friends. No cloud.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

var version = "dev"

// app is Courier itself: everything except the window dressing, which
// differs between a PC (main.go) and a phone (phone_android.go).
type app struct {
	node *Node
	ui   *UI
	stop func()
}

// startApp gets everything running, with the control panel on ln. Updates are
// downloaded to newVersion and then handed to install.
func startApp(dataDir string, ln net.Listener, newVersion string, install func(version, file string, now bool) error) (*app, error) {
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
	node.update = newUpdater(node, newVersion, install)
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
	go node.update.loop(ui.quit)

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
