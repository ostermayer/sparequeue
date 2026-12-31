package ui

// Key is one logical key press decoded from raw terminal input.
type Key int

const (
	KeyNone Key = iota
	KeyUp
	KeyDown
	KeyPageUp
	KeyPageDown
	KeyEnter
	KeyEsc
	KeyQuit
	KeyHelp
	KeyReal
	KeyWrong
	KeyGood
	KeyBad
	KeyStop
	KeyYes
	KeyNo
	KeyCtrlC
	KeyInvite
	KeyModel
	KeyAvailable
	KeyPause
	KeyPower
	KeyContinue
	KeyAlways
	KeyAlwaysPause
	KeyLeave
	KeyLeft
	KeyRight
	KeyBackspace
	KeyHistory
	KeyTryAgain
	KeySetup
	KeyApprove
)

const maxSeqBytes = 16 // bound unknown escape sequences so hostile input can't grow memory

// keyParser turns raw bytes into Keys, even when escape sequences arrive across several reads.
type keyParser struct {
	buf []byte
}

// Feed consumes data and returns every complete key decoded so far.
func (p *keyParser) Feed(data []byte) []Key {
	var out []Key
	for _, b := range data {
		out = p.step(b, out)
	}
	return out
}

// Pending reports whether an incomplete escape sequence waits for more bytes.
func (p *keyParser) Pending() bool {
	return len(p.buf) > 0
}

// Flush resolves a lone Escape byte after a short timeout.
func (p *keyParser) Flush() Key {
	if len(p.buf) == 1 && p.buf[0] == 0x1b {
		p.buf = p.buf[:0]
		return KeyEsc
	}
	p.buf = p.buf[:0]
	return KeyNone
}

func (p *keyParser) step(b byte, out []Key) []Key {
	if len(p.buf) == 0 {
		if b == 0x1b {
			p.buf = append(p.buf, b)
			return out
		}
		return appendKey(out, singleByteKey(b))
	}
	// Second byte after ESC decides between CSI, SS3, or a lone Esc followed by a regular key.
	if len(p.buf) == 1 {
		if b == '[' || b == 'O' {
			p.buf = append(p.buf, b)
			return out
		}
		p.buf = p.buf[:0]
		out = append(out, KeyEsc)
		if b == 0x1b {
			p.buf = append(p.buf, b)
			return out
		}
		return appendKey(out, singleByteKey(b))
	}
	p.buf = append(p.buf, b)
	if p.buf[1] == 'O' {
		key := decodeSS3(b)
		p.buf = p.buf[:0]
		return appendKey(out, key)
	}
	// CSI sequence ends on a final byte in 0x40..0x7E.
	if b >= 0x40 && b <= 0x7e {
		key := decodeCSI(p.buf[2:])
		p.buf = p.buf[:0]
		return appendKey(out, key)
	}
	if len(p.buf) >= maxSeqBytes {
		p.buf = p.buf[:0]
	}
	return out
}

func appendKey(out []Key, key Key) []Key {
	if key != KeyNone {
		return append(out, key)
	}
	return out
}

func singleByteKey(b byte) Key {
	switch b {
	case 3:
		return KeyCtrlC
	case '\r', '\n':
		return KeyEnter
	case 'k', 'K':
		return KeyUp
	case 'j', 'J':
		return KeyDown
	case 'q', 'Q':
		return KeyQuit
	case '?':
		return KeyHelp
	case 'r', 'R':
		return KeyReal
	case 'w', 'W':
		return KeyWrong
	case 'g', 'G':
		return KeyGood
	case 'b', 'B':
		return KeyBad
	case 's', 'S':
		return KeyStop
	case 'y', 'Y':
		return KeyYes
	case 'n', 'N':
		return KeyNo
	case 'i', 'I':
		return KeyInvite
	case 'm', 'M':
		return KeyModel
	case 'a', 'A':
		return KeyAvailable
	case 'p', 'P':
		return KeyPause
	case 'o', 'O':
		return KeyPower
	case 'c', 'C':
		return KeyContinue
	case 'd', 'D':
		return KeyAlways
	case 'x', 'X':
		return KeyAlwaysPause
	case 'l', 'L':
		return KeyLeave
	case 'h', 'H':
		return KeyHistory
	case 't', 'T':
		return KeyTryAgain
	case 'u', 'U':
		return KeySetup
	case 'v', 'V':
		return KeyApprove
	case 0x7f, 0x08:
		return KeyBackspace
	default:
		return KeyNone
	}
}

func decodeSS3(b byte) Key {
	switch b {
	case 'A':
		return KeyUp
	case 'B':
		return KeyDown
	default:
		return KeyNone
	}
}

func decodeCSI(seq []byte) Key {
	switch string(seq) {
	case "A":
		return KeyUp
	case "B":
		return KeyDown
	case "C":
		return KeyRight
	case "D":
		return KeyLeft
	case "5~":
		return KeyPageUp
	case "6~":
		return KeyPageDown
	default:
		return KeyNone
	}
}

type readChunk struct {
	data []byte
	err  error
}
