package main

import (
	"syscall"
	"time"
)

const getTTY = syscall.TIOCGETA
const setTTY = syscall.TIOCSETA
const flushTTY = syscall.TIOCSETAF // set and drop waiting input

func fdReady(fd int, wait time.Duration) (bool, error) {
	var rfds syscall.FdSet
	rfds.Bits[fd/32] |= 1 << (uint(fd) % 32)
	tv := syscall.NsecToTimeval(wait.Nanoseconds())
	if err := syscall.Select(fd+1, &rfds, nil, nil, &tv); err != nil {
		return false, err
	}
	return rfds.Bits[fd/32]&(1<<(uint(fd)%32)) != 0, nil
}

const noKey = 0xff // _POSIX_VDISABLE

var stopKeys = []int{syscall.VQUIT, syscall.VSUSP, syscall.VDSUSP}
