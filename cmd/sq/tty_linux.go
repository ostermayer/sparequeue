package main

import (
	"syscall"
	"time"
	"unsafe"
)

const getTTY = syscall.TCGETS
const setTTY = syscall.TCSETS
const flushTTY = 0x5404 // TCSETSF: set and drop waiting input. syscall has no name for it.

func fdReady(fd int, wait time.Duration) (bool, error) {
	type pollfd struct {
		fd      int32
		events  int16
		revents int16
	}
	pfd := pollfd{fd: int32(fd), events: 1} // POLLIN
	ts := syscall.NsecToTimespec(wait.Nanoseconds())
	n, _, err := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&pfd)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	if err != 0 {
		return false, err
	}
	return n > 0, nil
}

const noKey = 0 // _POSIX_VDISABLE

var stopKeys = []int{syscall.VQUIT, syscall.VSUSP}
