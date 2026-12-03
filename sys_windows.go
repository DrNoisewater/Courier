package main

import (
	"syscall"
	"unsafe"
)

var (
	kernel32                    = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceExW     = kernel32.NewProc("GetDiskFreeSpaceExW")
	procSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
)

func diskFree(dir string) (uint64, error) {
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var free uint64
	r, _, e := procGetDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&free)), 0, 0)
	if r == 0 {
		return 0, e
	}
	return free, nil
}

// preventSleep resets Windows' idle-sleep timer (ES_SYSTEM_REQUIRED).
func preventSleep() {
	const esSystemRequired = 0x00000001
	procSetThreadExecutionState.Call(esSystemRequired)
}
