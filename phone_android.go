package main

// Courier on Android. The app (android/) loads this program as a library,
// calls startPhone, and shows the control panel in a web view. What a tray
// icon does on a PC arrives in the app as events.

import (
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

var phone struct {
	mu   sync.Mutex
	node *Node
	ips  []net.IP
}

var phoneEvents = make(chan string, 64)

// tell queues an event for the app. If it has stopped listening, drop it.
func tell(event string) {
	select {
	case phoneEvents <- event:
	default:
	}
}

// startPhone returns the control panel's address, or "error: …".
func startPhone(dataDir, receiveDir, name, zone, addrs string) string {
	if loc, err := time.LoadLocation(zone); err == nil {
		time.Local = loc // Go doesn't know the phone's time zone by itself
	}
	phoneName, phoneReceiveDir = name, receiveDir
	phoneNetwork(addrs)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "error: " + err.Error()
	}
	setupLog(dataDir)
	ln, err := net.Listen("tcp", "127.0.0.1:47701")
	if err != nil { // another app has it
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return "error: " + err.Error()
		}
	}
	app, err := startApp(dataDir, ln, filepath.Join(dataDir, "update", "Courier.apk"), func(v, file string, now bool) error {
		how := "auto"
		if now {
			how = "now"
		}
		tell("update\n" + how + "\n" + bare(v) + "\n" + file) // the phone installs it and restarts us
		return nil
	})
	if err != nil {
		ln.Close()
		log.Println("fatal:", err)
		return "error: " + err.Error()
	}
	app.node.notify = func(title, body string) {
		tell("notify\n" + strings.ReplaceAll(title, "\n", " ") + "\n" + body)
	}
	app.ui.tray = true
	phone.mu.Lock()
	phone.node = app.node
	phone.mu.Unlock()
	go watchSleep(app.node)
	go func() {
		<-app.ui.quit
		log.Println("shutting down")
		app.stop()
		phoneEvents <- "quit"
	}()
	log.Printf("Courier %s started on Android, port %d", version, app.node.store.Get().Port)
	return app.ui.URL()
}

// phoneNetwork takes the phone's current addresses, comma separated.
func phoneNetwork(addrs string) {
	var now []net.IP
	for _, s := range strings.Split(addrs, ",") {
		if ip := net.ParseIP(strings.TrimSpace(s)); ip != nil {
			now = append(now, ip)
		}
	}
	phone.mu.Lock()
	old, n := phone.ips, phone.node
	phone.ips = now
	phone.mu.Unlock()
	// Joining Wi-Fi while on mobile data breaks nothing until the old network goes.
	lost := len(old) == 0 || slices.ContainsFunc(old, func(o net.IP) bool { return !slices.ContainsFunc(now, o.Equal) })
	if n != nil && len(now) > 0 && lost {
		log.Println("network changed: reconnecting")
		preventSleep()
		n.networkChanged(true)
	}
}

// localIPs: Android 11 and newer refuse to list these to Go, so the app does.
func localIPs() []net.IP {
	phone.mu.Lock()
	defer phone.mu.Unlock()
	return phone.ips
}

// watchSleep gets us back online after the phone slept: by then the message
// boards have given up on us, and friends couldn't call.
func watchSleep(n *Node) {
	for last := time.Now(); ; {
		time.Sleep(5 * time.Second)
		now := time.Now()
		// Go's timer clock stands still during sleep; the calendar clock doesn't.
		if now.Round(0).Sub(last.Round(0))-now.Sub(last) > time.Minute {
			preventSleep()
			n.networkChanged(false)
		}
		last = now
	}
}

func preventSleep() { tell("awake") }

func main() {} // a library needs one, but nothing calls it
