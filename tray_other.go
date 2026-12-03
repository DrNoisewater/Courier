//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
)

type trayOptions struct {
	Tooltip      string
	OnOpen       func()
	OnFolder     func()
	OnQuit       func()
	AutoStart    func() bool
	SetAutoStart func(bool)
}

var errUnsupported = errors.New("not supported on this system")

func startTray(trayOptions) (func(title, body string), error) { return nil, errUnsupported }
func stopTray()                                               {}

const pickerSupported = false

func pickFolder(start, title string) (string, error) { return "", errUnsupported }

const autostartSupported = false

func autostartEnabled() bool     { return false }
func setAutostart(on bool) error { return errUnsupported }
func showError(msg string)       { fmt.Fprintln(os.Stderr, "Courier error:", msg) }
