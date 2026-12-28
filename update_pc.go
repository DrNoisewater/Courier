//go:build !android

package main

// Swapping the running program for a new version. A running program can't be
// overwritten on Windows, but it can be renamed. The old one stays next to the
// new one until the new one has proven that it starts.

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
)

const updateStart = 30 * time.Second // for the new version to come up

func ownPath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// swapIn puts the new version in our place, while we're still running.
func swapIn(file, exe string) error {
	os.Remove(exe + ".old")
	if err := renameRetry(exe, exe+".old"); err != nil {
		return fmt.Errorf("can't replace Courier: %w", err)
	}
	if err := renameRetry(file, exe); err != nil {
		return errors.Join(fmt.Errorf("can't replace Courier: %w", err), renameRetry(exe+".old", exe))
	}
	return nil
}

// renameRetry gives a virus scanner a moment to let go of a new file.
func renameRetry(from, to string) (err error) {
	for range 20 {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return err
}

// restart runs the new version, after everything here has stopped. If it
// doesn't come up, the old one is put back and started again.
func restart(exe, newVersion, badFile string, port int) {
	p, err := launch(exe, "-updated")
	if err == nil {
		if err = cameUp(p, port); err == nil {
			os.Remove(exe + ".old") // on Windows the new version does this once we're gone
			return
		}
		p.Process.Kill()
		time.Sleep(500 * time.Millisecond)
	}
	log.Printf("update: %s didn't start (%v): going back to %s", newVersion, err, version)
	os.WriteFile(badFile, []byte(newVersion), 0o600)
	os.Remove(exe + ".bad")
	if err := errors.Join(renameRetry(exe, exe+".bad"), renameRetry(exe+".old", exe)); err != nil {
		log.Printf("update: putting the old version back: %v", err)
	}
	os.Remove(exe + ".bad")
	if _, err := launch(exe); err != nil {
		log.Printf("update: starting the old version again: %v", err)
	}
}

func launch(exe string, extra ...string) (*exec.Cmd, error) {
	args := slices.DeleteFunc(slices.Clone(os.Args[1:]), func(a string) bool { return a == "-updated" || a == "-no-browser" })
	c := exec.Command(exe, append(append(args, "-no-browser"), extra...)...)
	return c, c.Start()
}

// cameUp waits for the new version's control panel to answer, and for the
// program to still be there a moment later.
func cameUp(p *exec.Cmd, port int) error {
	died := make(chan error, 1)
	go func() { died <- p.Wait() }()
	client := &http.Client{Timeout: 2 * time.Second}
	answered := time.Time{}
	for end := time.Now().Add(updateStart); time.Now().Before(end); {
		select {
		case err := <-died:
			return fmt.Errorf("it stopped right away: %v", err)
		case <-time.After(250 * time.Millisecond):
		}
		if !answered.IsZero() {
			if time.Since(answered) > 2*time.Second {
				return nil
			}
			continue
		}
		if r, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", port)); err == nil {
			r.Body.Close()
			answered = time.Now()
		}
	}
	return errors.New("it didn't answer")
}

// cleanUpdate removes the version we replaced, once it has surely ended.
func cleanUpdate(exe string) {
	time.Sleep(updateStart + 30*time.Second)
	os.Remove(exe + ".old")
	os.Remove(exe + ".bad")
}
