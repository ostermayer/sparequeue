// Package tray implements the small part of the session bus used by the Linux icon.
package tray

import (
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const maxBody = 1 << 20
const maxHeader = 16 << 10

var malformed = errors.New("invalid session bus message")

// All outgoing values use little endian. Array lengths exclude initial padding.
type wire []byte

func (w *wire) align(n int) {
	for len(*w)%n != 0 {
		*w = append(*w, 0)
	}
}
func (w *wire) u(n uint32)   { w.align(4); *w = binary.LittleEndian.AppendUint32(*w, n) }
func (w *wire) str(s string) { w.u(uint32(len(s))); *w = append(*w, s...); *w = append(*w, 0) }
func (w *wire) sig(s string) {
	*w = append(*w, byte(len(s)))
	*w = append(*w, s...)
	*w = append(*w, 0)
}
func (w *wire) array(align int, write func()) {
	w.u(0)
	field := len(*w) - 4
	w.align(align)
	start := len(*w)
	write()
	binary.LittleEndian.PutUint32((*w)[field:], uint32(len(*w)-start))
}

type message struct {
	kind, flags                                 byte
	serial, reply                               uint32
	path, iface, member, failure, to, from, sig string
	body                                        wire
	order                                       binary.ByteOrder
}

func (m message) frame(serial uint32) wire {
	w := wire{'l', m.kind, m.flags, 1}
	w.u(uint32(len(m.body)))
	w.u(serial)
	w.array(8, func() {
		for i, s := range []string{m.path, m.iface, m.member, m.failure, "", m.to, m.from, m.sig} {
			code := byte(i + 1)
			if code == 5 && m.reply > 0 {
				w.align(8)
				w = append(w, 5)
				w.sig("u")
				w.u(m.reply)
				continue
			}
			if s == "" {
				continue
			}
			w.align(8)
			w = append(w, code)
			switch code {
			case 1:
				w.sig("o")
				w.str(s)
			case 8:
				w.sig("g")
				w.sig(s)
			default:
				w.sig("s")
				w.str(s)
			}
		}
	})
	w.align(8)
	return append(w, m.body...)
}

type reader struct {
	b     []byte
	i     int
	order binary.ByteOrder
	bad   bool
}

func (r *reader) align(n int) { r.i = (r.i + n - 1) & -n }
func (r *reader) take(n int) []byte {
	if r.bad || n < 0 || n > len(r.b)-r.i {
		r.bad = true
		return nil
	}
	start := r.i
	r.i += n
	return r.b[start:r.i]
}
func (r *reader) one() byte {
	if b := r.take(1); b != nil {
		return b[0]
	}
	return 0
}
func (r *reader) u() uint32 {
	r.align(4)
	if b := r.take(4); b != nil {
		return r.order.Uint32(b)
	}
	return 0
}
func (r *reader) stringN(n int) string {
	s := string(r.take(n))
	if r.one() != 0 || !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		r.bad = true
	}
	return s
}
func (r *reader) str() string   { return r.stringN(int(r.u())) }
func (r *reader) sig() string   { return r.stringN(int(r.one())) }
func (r *reader) end() bool     { return !r.bad && r.i == len(r.b) }
func (m message) read() *reader { return &reader{b: m.body, order: m.order} }

func readMessage(in io.Reader) (message, error) {
	var h [16]byte
	var m message
	if _, err := io.ReadFull(in, h[:]); err != nil {
		return m, err
	}
	switch h[0] {
	case 'l':
		m.order = binary.LittleEndian
	case 'B':
		m.order = binary.BigEndian
	default:
		return m, malformed
	}
	m.kind, m.flags, m.serial = h[1], h[2], m.order.Uint32(h[8:])
	n, f := int(m.order.Uint32(h[4:])), int(m.order.Uint32(h[12:]))
	if h[3] != 1 || m.kind < 1 || m.kind > 4 || m.serial == 0 || n > maxBody || f > maxHeader {
		return m, malformed
	}
	padded := (f + 7) & -8
	buf := make([]byte, padded+n)
	if _, err := io.ReadFull(in, buf); err != nil {
		return m, err
	}
	m.body = buf[padded:]
	r := reader{b: buf[:f], order: m.order}
	var seen [256]bool
	for r.i < f && !r.bad {
		r.align(8)
		code := r.one()
		if code == 0 || seen[code] {
			return m, malformed
		}
		seen[code] = true
		sig := r.sig()
		switch code {
		case 5, 9:
			if sig != "u" {
				return m, malformed
			}
			u := r.u()
			if code == 5 {
				m.reply = u
			} else if u != 0 {
				return m, malformed
			}
		case 8:
			if sig != "g" {
				return m, malformed
			}
			m.sig = r.sig()
		case 1, 2, 3, 4, 6, 7:
			if code == 1 && sig != "o" || code != 1 && sig != "s" {
				return m, malformed
			}
			field := []*string{nil, &m.path, &m.iface, &m.member, &m.failure, nil, &m.to, &m.from}
			*field[code] = r.str()
		default:
			return m, malformed
		}
	}
	if !r.end() {
		return m, malformed
	}
	return m, nil
}
