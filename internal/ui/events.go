package ui

import (
	"io"
	"time"
)

const defaultQuietWait = 300 * time.Millisecond

type inputEvent struct {
	key Key
	raw byte
}

type drainResult struct {
	dropped bool
	ctrlC   bool
}

type drainReq struct {
	quiet time.Duration
	reply chan drainResult
}

// inputReader owns the single goroutine that reads terminal input so both
// normal event decoding and quiet-window paste draining share one reader.
type inputReader struct {
	events   chan inputEvent
	errs     chan error
	drainCh  chan drainReq
	done     chan struct{}
	exited   chan struct{}
	readDone chan struct{}
	fd       int
	isTTY    bool
}

func startInputReader(in io.Reader, done chan struct{}, escWait time.Duration) *inputReader {
	fd, isTTY := isTerminalReader(in)
	r := &inputReader{
		events:   make(chan inputEvent, 64),
		errs:     make(chan error, 1),
		drainCh:  make(chan drainReq),
		done:     done,
		exited:   make(chan struct{}),
		readDone: make(chan struct{}),
		fd:       fd,
		isTTY:    isTTY,
	}
	go r.loop(in, escWait)
	return r
}

func (r *inputReader) drainBufferedEvents() drainResult {
	var res drainResult
	for {
		select {
		case ev := <-r.events:
			res.dropped = true
			if ev.raw == 3 || ev.key == KeyCtrlC {
				res.ctrlC = true
			}
		default:
			return res
		}
	}
}

// drain drops all buffered and arriving input until quiet passes with no new bytes.
// There is no total time limit: a long paste is consumed completely before returning.
func (r *inputReader) drain(quiet time.Duration) bool {
	return r.drainAll(quiet).dropped
}

func (r *inputReader) drainAll(quiet time.Duration) drainResult {
	if quiet <= 0 {
		quiet = defaultQuietWait
	}
	reply := make(chan drainResult, 1)
	select {
	case r.drainCh <- drainReq{quiet: quiet, reply: reply}:
		select {
		case d := <-reply:
			return d
		case <-r.exited:
			return r.drainBufferedEvents()
		}
	case <-r.exited:
		return r.drainBufferedEvents()
	case <-r.done:
		return drainResult{}
	}
}

func (r *inputReader) loop(in io.Reader, escWait time.Duration) {
	defer close(r.exited)
	chunks := make(chan readChunk, 8)
	go func() {
		defer close(r.readDone)
		if r.isTTY {
			readTerminalChunks(r.fd, r.done, chunks)
			return
		}
		readStreamChunks(in, r.done, chunks)
	}()

	var parser keyParser
	var timer *time.Timer
	var timerCh <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
			timer = nil
			timerCh = nil
		}
	}
	defer stopTimer()

	emit := func(ev inputEvent, hasMore bool) (ok, drained bool) {
		select {
		case r.events <- ev:
			return true, false
		case req := <-r.drainCh:
			stopTimer()
			r.doDrain(req, drainResult{dropped: true, ctrlC: ev.raw == 3 || ev.key == KeyCtrlC}, chunks, &parser)
			return false, true
		case <-r.done:
			return false, false
		}
	}

	for {
		select {
		case <-r.done:
			return
		case req := <-r.drainCh:
			stopTimer()
			r.doDrain(req, drainResult{}, chunks, &parser)
		case chunk := <-chunks:
			stopTimer()
			drained := false
			for idx, b := range chunk.data {
				select {
				case req := <-r.drainCh:
					r.doDrain(req, drainResult{dropped: true, ctrlC: hasCtrlC(chunk.data[idx:])}, chunks, &parser)
					drained = true
				default:
				}
				if drained {
					break
				}
				wasEmpty := len(parser.buf) == 0
				keys := parser.Feed([]byte{b})
				more := idx+1 < len(chunk.data)
				if len(keys) == 0 {
					if wasEmpty && len(parser.buf) == 0 && b != 0x1b {
						ok, d := emit(inputEvent{raw: b}, more)
						if d {
							drained = true
							break
						}
						if !ok {
							return
						}
					}
					continue
				}
				for i, k := range keys {
					raw := byte(0)
					if i == len(keys)-1 && (wasEmpty || (len(keys) == 2 && k != KeyEsc)) && b != 0x1b {
						raw = b
					}
					ok, d := emit(inputEvent{key: k, raw: raw}, more || i+1 < len(keys))
					if d {
						drained = true
						break
					}
					if !ok {
						return
					}
				}
				if drained {
					break
				}
			}
			if drained {
				continue
			}
			if chunk.err != nil {
				if key := parser.Flush(); key != KeyNone {
					ok, d := emit(inputEvent{key: key}, false)
					if d {
						continue
					}
					if !ok {
						return
					}
				}
				select {
				case r.errs <- chunk.err:
				case req := <-r.drainCh:
					r.doDrain(req, drainResult{}, chunks, &parser)
				case <-r.done:
				}
				return
			}
			if parser.Pending() {
				timer = time.NewTimer(escWait)
				timerCh = timer.C
			}
		case <-timerCh:
			timer = nil
			timerCh = nil
			if key := parser.Flush(); key != KeyNone {
				if ok, d := emit(inputEvent{key: key}, false); !ok && !d {
					return
				}
			}
		}
	}
}

func hasCtrlC(data []byte) bool {
	for _, b := range data {
		if b == 3 {
			return true
		}
	}
	return false
}

func (r *inputReader) doDrain(req drainReq, res drainResult, chunks <-chan readChunk, parser *keyParser) {
	if len(parser.buf) > 0 {
		parser.buf = parser.buf[:0]
		res.dropped = true
	}
	bufRes := r.drainBufferedEvents()
	res.dropped = res.dropped || bufRes.dropped
	res.ctrlC = res.ctrlC || bufRes.ctrlC
	timer := time.NewTimer(req.quiet)
	defer timer.Stop()
	for {
		select {
		case chunk := <-chunks:
			if len(chunk.data) > 0 {
				res.dropped = true
				if hasCtrlC(chunk.data) {
					res.ctrlC = true
				}
			}
			if chunk.err != nil {
				req.reply <- res
				return
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(req.quiet)
		case <-timer.C:
			req.reply <- res
			return
		case <-r.done:
			req.reply <- res
			return
		}
	}
}

// readKeys reads bytes from in and emits parsed Keys, flushing a lone Esc after escWait.
func readKeys(in io.Reader, out chan<- Key, errCh chan<- error, done <-chan struct{}, escWait time.Duration) {
	evDone := make(chan struct{})
	r := startInputReader(in, evDone, escWait)
	defer close(evDone)
	for {
		select {
		case <-done:
			return
		case ev := <-r.events:
			if ev.key != KeyNone {
				select {
				case out <- ev.key:
				case <-done:
					return
				}
			}
		case err := <-r.errs:
			select {
			case errCh <- err:
			case <-done:
			}
			return
		}
	}
}
