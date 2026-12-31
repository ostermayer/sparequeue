package ui

import (
	"io"
	"os"
	"syscall"
	"time"
)

func isTerminalReader(in io.Reader) (int, bool) {
	f, ok := in.(*os.File)
	if !ok {
		return 0, false
	}
	fd := int(f.Fd())
	return fd, isTerminal(fd)
}

// readTerminalChunks polls fd with fdReady before reading so closing done exits cleanly
// without holding the kernel TTY read lock across terminal restoration.
func readTerminalChunks(fd int, done <-chan struct{}, chunks chan<- readChunk) {
	buf := make([]byte, 4096)
	for {
		select {
		case <-done:
			return
		default:
		}
		ready, err := fdReady(fd, 25*time.Millisecond)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			sendChunk(done, chunks, readChunk{err: err})
			return
		}
		if !ready {
			continue
		}
		n, rerr := syscall.Read(fd, buf)
		if rerr == syscall.EINTR {
			continue
		}
		if n > 0 {
			cp := make([]byte, n)
			copy(cp, buf[:n])
			if !sendChunk(done, chunks, readChunk{data: cp}) {
				return
			}
		}
		if rerr != nil {
			sendChunk(done, chunks, readChunk{err: rerr})
			return
		}
		if n == 0 {
			sendChunk(done, chunks, readChunk{err: io.EOF})
			return
		}
	}
}

func readStreamChunks(in io.Reader, done <-chan struct{}, chunks chan<- readChunk) {
	buf := make([]byte, 4096)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			cp := make([]byte, n)
			copy(cp, buf[:n])
			if !sendChunk(done, chunks, readChunk{data: cp}) {
				return
			}
		}
		if err != nil {
			sendChunk(done, chunks, readChunk{err: err})
			return
		}
	}
}

func sendChunk(done <-chan struct{}, chunks chan<- readChunk, c readChunk) bool {
	select {
	case chunks <- c:
		return true
	case <-done:
		return false
	}
}
