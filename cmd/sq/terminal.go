package main

import (
	"io"
	"sync"
	"unicode/utf8"

	"github.com/ostermayer/sparequeue/internal/text"
)

// A read from a child process can end in the middle of a character.
type terminal struct {
	to      io.Writer
	mu      sync.Mutex
	pending []byte
	marks   int
}

func (t *terminal) Write(data []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(data)
	if len(t.pending) > 0 {
		data = append(t.pending, data...)
		t.pending = nil
	}
	for i := max(0, len(data)-utf8.UTFMax+1); i < len(data); i++ {
		if utf8.RuneStart(data[i]) && !utf8.FullRune(data[i:]) {
			t.pending = append(t.pending, data[i:]...)
			data = data[:i]
			break
		}
	}
	_, err := io.WriteString(t.to, text.LimitMarks(text.Clean(string(data)), &t.marks))
	if err != nil {
		return 0, err
	}
	return n, nil
}

// JSON is a data protocol. Its consumer handles display escaping.
func raw(out io.Writer) io.Writer {
	if t, ok := out.(*terminal); ok {
		return t.to
	}
	return out
}

// writeStatusLine rewrites the current terminal line safely: only a single leading '\r'
// is emitted raw, while all line content passes through text.Line so untrusted text
// can never emit control characters or escape sequences.
func writeStatusLine(out io.Writer, cleanLine string, prevWidth int) int {
	clean := text.Line(cleanLine)
	w := text.Width(clean)
	pad := ""
	if w < prevWidth {
		pad = string(makeSpaces(prevWidth - w))
	}
	if t, ok := out.(*terminal); ok {
		t.mu.Lock()
		t.pending = nil
		t.marks = 0
		_, _ = io.WriteString(t.to, "\r"+clean+pad)
		t.mu.Unlock()
		return w
	}
	_, _ = io.WriteString(out, "\r"+clean+pad)
	return w
}

func makeSpaces(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = ' '
	}
	return b
}
