//go:build windows

package main

// Windows integration with no third-party libraries: system tray icon and
// menu, toast/balloon notifications, "Start with Windows" (HKCU Run key),
// the native folder picker, and error message boxes.

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	ole32    = syscall.NewLazyDLL("ole32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	procRegisterClassExW         = user32.NewProc("RegisterClassExW")
	procCreateWindowExW          = user32.NewProc("CreateWindowExW")
	procDefWindowProcW           = user32.NewProc("DefWindowProcW")
	procDestroyWindow            = user32.NewProc("DestroyWindow")
	procGetMessageW              = user32.NewProc("GetMessageW")
	procTranslateMessage         = user32.NewProc("TranslateMessage")
	procDispatchMessageW         = user32.NewProc("DispatchMessageW")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procSendMessageW             = user32.NewProc("SendMessageW")
	procPostQuitMessage          = user32.NewProc("PostQuitMessage")
	procCreatePopupMenu          = user32.NewProc("CreatePopupMenu")
	procAppendMenuW              = user32.NewProc("AppendMenuW")
	procTrackPopupMenu           = user32.NewProc("TrackPopupMenu")
	procDestroyMenu              = user32.NewProc("DestroyMenu")
	procGetCursorPos             = user32.NewProc("GetCursorPos")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
	procRegisterWindowMessageW   = user32.NewProc("RegisterWindowMessageW")
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procLoadIconW                = user32.NewProc("LoadIconW")
	procMessageBoxW              = user32.NewProc("MessageBoxW")
	procShellNotifyIconW         = shell32.NewProc("Shell_NotifyIconW")
	procSHBrowseForFolderW       = shell32.NewProc("SHBrowseForFolderW")
	procSHGetPathFromIDListW     = shell32.NewProc("SHGetPathFromIDListW")
	procOleInitialize            = ole32.NewProc("OleInitialize")
	procOleUninitialize          = ole32.NewProc("OleUninitialize")
	procCoTaskMemFree            = ole32.NewProc("CoTaskMemFree")
	procGetModuleHandleW         = kernel32.NewProc("GetModuleHandleW")
	procRegOpenKeyExW            = advapi32.NewProc("RegOpenKeyExW")
	procRegCloseKey              = advapi32.NewProc("RegCloseKey")
	procRegQueryValueExW         = advapi32.NewProc("RegQueryValueExW")
	procRegSetValueExW           = advapi32.NewProc("RegSetValueExW")
	procRegDeleteValueW          = advapi32.NewProc("RegDeleteValueW")
)

const (
	wmNull       = 0x0000
	wmDestroy    = 0x0002
	wmClose      = 0x0010
	wmApp        = 0x8000
	wmTray       = wmApp + 1
	wmBalloon    = wmApp + 2
	wmLButtonUp  = 0x0202
	wmLButtonDbl = 0x0203
	wmRButtonUp  = 0x0205

	nimAdd     = 0
	nimModify  = 1
	nimDelete  = 2
	nifMessage = 0x01
	nifIcon    = 0x02
	nifTip     = 0x04
	nifInfo    = 0x10
	niifInfo   = 0x01

	mfString    = 0x0000
	mfChecked   = 0x0008
	mfSeparator = 0x0800
	tpmRightBtn = 0x0002
	tpmBottom   = 0x0020
	tpmReturn   = 0x0100
)

// NOTIFYICONDATAW (x64 size 976 — checked in tray_windows_test.go).
type notifyIconData struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type wndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type winMsg struct {
	Hwnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	PtX, PtY int32
	LPrivate uint32
}

type winPoint struct{ X, Y int32 }

type trayOptions struct {
	Tooltip      string
	OnOpen       func()
	OnFolder     func()
	OnQuit       func()
	AutoStart    func() bool
	SetAutoStart func(bool)
}

var tray struct {
	hwnd           uintptr
	nid            notifyIconData
	opts           trayOptions
	taskbarCreated uintptr
	balloons       chan [2]string
	done           chan struct{}
}

func copyUTF16(dst []uint16, s string) {
	u, _ := syscall.UTF16FromString(s)
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}

func u16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

var trayWndProcCB = syscall.NewCallback(func(hwnd, umsg, wparam, lparam uintptr) uintptr {
	switch umsg {
	case wmTray:
		switch lparam & 0xffff {
		case wmLButtonUp, wmLButtonDbl:
			go tray.opts.OnOpen()
		case wmRButtonUp:
			showTrayMenu(hwnd)
		}
		return 0
	case wmBalloon:
		for {
			select {
			case b := <-tray.balloons:
				nid := tray.nid
				nid.UFlags = nifInfo | nifMessage | nifIcon | nifTip
				copyUTF16(nid.SzInfoTitle[:], b[0])
				copyUTF16(nid.SzInfo[:], b[1])
				nid.DwInfoFlags = niifInfo
				procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
			default:
				return 0
			}
		}
	case wmClose:
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&tray.nid)))
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	if tray.taskbarCreated != 0 && umsg == tray.taskbarCreated {
		// Explorer restarted: put the icon back.
		procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&tray.nid)))
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, umsg, wparam, lparam)
	return r
})

func showTrayMenu(hwnd uintptr) {
	m, _, _ := procCreatePopupMenu.Call()
	if m == 0 {
		return
	}
	defer procDestroyMenu.Call(m)
	add := func(flags uintptr, id uintptr, text string) {
		var p *uint16
		if text != "" {
			p = u16(text)
		}
		procAppendMenuW.Call(m, flags, id, uintptr(unsafe.Pointer(p)))
	}
	add(mfString, 1, "Open Courier")
	add(mfString, 2, "Open received folder")
	add(mfSeparator, 0, "")
	auto := uintptr(mfString)
	if tray.opts.AutoStart() {
		auto |= mfChecked
	}
	add(auto, 3, "Start with Windows")
	add(mfSeparator, 0, "")
	add(mfString, 4, "Quit Courier")

	var pt winPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(hwnd) // required, or the menu won't close on outside click
	cmd, _, _ := procTrackPopupMenu.Call(m, tpmReturn|tpmRightBtn|tpmBottom, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
	procPostMessageW.Call(hwnd, wmNull, 0, 0)
	switch cmd {
	case 1:
		go tray.opts.OnOpen()
	case 2:
		go tray.opts.OnFolder()
	case 3:
		go tray.opts.SetAutoStart(!tray.opts.AutoStart())
	case 4:
		go tray.opts.OnQuit()
	}
}

func makeTrayIcon() uintptr {
	png := appIconPNG(32)
	h, _, _ := procCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&png[0])), uintptr(len(png)), 1, 0x00030000, 32, 32, 0)
	runtime.KeepAlive(png)
	if h == 0 {
		h, _, _ = procLoadIconW.Call(0, 32512) // IDI_APPLICATION fallback
	}
	return h
}

// startTray shows the tray icon. The returned function shows a Windows
// notification (balloon/toast); it's safe to call from any goroutine.
func startTray(o trayOptions) (func(title, body string), error) {
	tray.opts = o
	tray.balloons = make(chan [2]string, 16)
	tray.done = make(chan struct{})
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread() // a window belongs to the thread that created it
		defer close(tray.done)
		hinst, _, _ := procGetModuleHandleW.Call(0)
		className := u16("CourierTrayWindow")
		wc := wndClassEx{LpfnWndProc: trayWndProcCB, HInstance: hinst, LpszClassName: className}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		if r, _, e := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			ready <- e
			return
		}
		hwnd, _, e := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(u16("Courier"))),
			0, 0, 0, 0, 0, 0, 0, hinst, 0)
		if hwnd == 0 {
			ready <- e
			return
		}
		tray.hwnd = hwnd
		tray.taskbarCreated, _, _ = procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(u16("TaskbarCreated"))))
		tray.nid.CbSize = uint32(unsafe.Sizeof(tray.nid))
		tray.nid.HWnd = hwnd
		tray.nid.UID = 1
		tray.nid.UFlags = nifMessage | nifIcon | nifTip
		tray.nid.UCallbackMessage = wmTray
		tray.nid.HIcon = makeTrayIcon()
		copyUTF16(tray.nid.SzTip[:], o.Tooltip)
		if r, _, e := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&tray.nid))); r == 0 {
			procDestroyWindow.Call(hwnd)
			ready <- e
			return
		}
		ready <- nil
		var m winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return func(title, body string) {
		select {
		case tray.balloons <- [2]string{title, body}:
			procPostMessageW.Call(tray.hwnd, wmBalloon, 0, 0)
		default:
		}
	}, nil
}

// stopTray removes the icon (otherwise a ghost icon lingers until hovered).
func stopTray() {
	if tray.hwnd == 0 {
		return
	}
	procPostMessageW.Call(tray.hwnd, wmClose, 0, 0)
	select {
	case <-tray.done:
	case <-time.After(time.Second):
	}
}

// ───────────────────────────── folder picker ─────────────────────────────

type browseInfo struct {
	Owner       uintptr
	Root        uintptr
	DisplayName *uint16
	Title       *uint16
	Flags       uint32
	Callback    uintptr
	LParam      uintptr
	Image       int32
}

var browseCB = syscall.NewCallback(func(hwnd, umsg, lparam, data uintptr) uintptr {
	if umsg == 1 { // BFFM_INITIALIZED: bring the dialog in front of the browser
		const swpNoSizeMove = 0x0001 | 0x0002
		procSetWindowPos.Call(hwnd, ^uintptr(0), 0, 0, 0, 0, swpNoSizeMove) // HWND_TOPMOST
		procSetWindowPos.Call(hwnd, ^uintptr(1), 0, 0, 0, 0, swpNoSizeMove) // HWND_NOTOPMOST
		procSetForegroundWindow.Call(hwnd)
		if data != 0 {
			procSendMessageW.Call(hwnd, 0x0467, 1, data) // BFFM_SETSELECTIONW
		}
	}
	return 0
})

const pickerSupported = true

// pickFolder shows Windows' folder picker. Returns "" if cancelled.
func pickFolder(start, title string) (string, error) {
	type result struct {
		path string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		procOleInitialize.Call(0)
		defer procOleUninitialize.Call()
		var display [260]uint16
		bi := browseInfo{
			DisplayName: &display[0],
			Title:       u16(title),
			Flags:       0x0001 | 0x0010 | 0x0040, // only folders, edit box, new dialog style (with "Make New Folder")
			Callback:    browseCB,
		}
		var startP *uint16
		if start != "" {
			startP = u16(start)
			bi.LParam = uintptr(unsafe.Pointer(startP))
		}
		pidl, _, _ := procSHBrowseForFolderW.Call(uintptr(unsafe.Pointer(&bi)))
		runtime.KeepAlive(startP)
		runtime.KeepAlive(&bi)
		if pidl == 0 {
			ch <- result{}
			return
		}
		defer procCoTaskMemFree.Call(pidl)
		var path [1024]uint16
		if r, _, _ := procSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&path[0]))); r == 0 {
			ch <- result{err: errors.New("that location isn't a regular folder (pick a folder or drive on this PC)")}
			return
		}
		ch <- result{path: syscall.UTF16ToString(path[:])}
	}()
	r := <-ch
	return r.path, r.err
}

// ───────────────────────────── start with Windows ─────────────────────────────

const (
	hkeyCurrentUser = 0x80000001
	keyQueryValue   = 0x0001
	keySetValue     = 0x0002
	regSZ           = 1
	runKeyPath      = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValueName    = "Courier"
)

const autostartSupported = true

func openRunKey(access uintptr) (uintptr, error) {
	var h uintptr
	if r, _, _ := procRegOpenKeyExW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(u16(runKeyPath))), 0, access, uintptr(unsafe.Pointer(&h))); r != 0 {
		return 0, syscall.Errno(r)
	}
	return h, nil
}

func autostartEnabled() bool {
	h, err := openRunKey(keyQueryValue)
	if err != nil {
		return false
	}
	defer procRegCloseKey.Call(h)
	r, _, _ := procRegQueryValueExW.Call(h, uintptr(unsafe.Pointer(u16(runValueName))), 0, 0, 0, 0)
	return r == 0
}

func setAutostart(on bool) error {
	h, err := openRunKey(keySetValue | keyQueryValue)
	if err != nil {
		return err
	}
	defer procRegCloseKey.Call(h)
	name := u16(runValueName)
	if !on {
		r, _, _ := procRegDeleteValueW.Call(h, uintptr(unsafe.Pointer(name)))
		if r != 0 && r != 2 { // 2 = already not there
			return syscall.Errno(r)
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	val, _ := syscall.UTF16FromString(`"` + exe + `" -no-browser`)
	r, _, _ := procRegSetValueExW.Call(h, uintptr(unsafe.Pointer(name)), 0, regSZ, uintptr(unsafe.Pointer(&val[0])), uintptr(len(val)*2))
	if r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

// showError is used when Courier can't start (there's no console window).
func showError(msg string) {
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(msg))), uintptr(unsafe.Pointer(u16("Courier"))), 0x10)
}
