//go:build windows

package main

import (
	"testing"
	"unsafe"
)

// Struct layouts must match the Windows SDK exactly or the shell rejects them.
func TestWin32StructSizes(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		if s := unsafe.Sizeof(notifyIconData{}); s != 976 {
			t.Fatalf("NOTIFYICONDATAW is %d bytes, want 976", s)
		}
		if s := unsafe.Sizeof(wndClassEx{}); s != 80 {
			t.Fatalf("WNDCLASSEXW is %d bytes, want 80", s)
		}
		if s := unsafe.Sizeof(browseInfo{}); s != 64 {
			t.Fatalf("BROWSEINFOW is %d bytes, want 64", s)
		}
		if s := unsafe.Sizeof(winMsg{}); s != 48 {
			t.Fatalf("MSG is %d bytes, want 48", s)
		}
	}
}
