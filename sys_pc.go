//go:build !windows && !android

package main

func preventSleep() {} // not needed on the desktops we ship for
