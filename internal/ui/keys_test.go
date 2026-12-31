package ui

import (
	"io"
	"slices"
	"testing"
	"time"
)

func TestKeyParserSplitReads(t *testing.T) {
	chunks := [][]byte{
		{0x1b}, {'['}, {'A'}, // Up split across 3 reads
		{0x1b}, {'['}, {'B'}, // Down split across 3 reads
		{0x1b, 'O'}, {'A'}, // SS3 Up split across 2 reads
		{0x1b, '['}, {'5'}, {'~'}, // PageUp split across 3 reads
		{0x1b, '[', '6', '~'}, // PageDown in one read
		{0x1b, 'q'},           // Esc followed immediately by q
		{'j', 'k', '\r', 'r', 'w', 'g', 'b', 's', 'y', 'n', '?', 3},
	}
	want := []Key{
		KeyUp, KeyDown, KeyUp, KeyPageUp, KeyPageDown,
		KeyEsc, KeyQuit,
		KeyDown, KeyUp, KeyEnter, KeyReal, KeyWrong, KeyGood, KeyBad, KeyStop, KeyYes, KeyNo, KeyHelp, KeyCtrlC,
	}
	var p keyParser
	var got []Key
	for _, chunk := range chunks {
		got = append(got, p.Feed(chunk)...)
	}
	if p.Pending() {
		t.Fatalf("parser still pending after complete sequences")
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestKeyParserUnknownAndOverlongCSI(t *testing.T) {
	var p keyParser
	// Unknown mouse/CSI sequence and an overlong garbage sequence must be dropped cleanly.
	got := p.Feed([]byte("\x1b[1;2;3;4;5;6;7;8;9;10;11;12;13;14;15;16q"))
	// After dropping at maxSeqBytes, trailing 'q' is parsed normally and never panics.
	if len(got) == 0 || got[len(got)-1] != KeyQuit {
		t.Fatalf("expected trailing q after overlong sequence, got %v", got)
	}
	got = p.Feed([]byte("\x1b[999~j"))
	if !slices.Equal(got, []Key{KeyDown}) {
		t.Fatalf("expected unknown CSI dropped and j kept, got %v", got)
	}
}

func TestReadKeysLoneEscAndSplitArrow(t *testing.T) {
	t.Run("lone esc", func(t *testing.T) {
		pr, pw := io.Pipe()
		keys := make(chan Key, 8)
		errCh := make(chan error, 1)
		done := make(chan struct{})
		defer close(done)
		go readKeys(pr, keys, errCh, done, 25*time.Millisecond)
		if _, err := pw.Write([]byte{0x1b}); err != nil {
			t.Fatal(err)
		}
		select {
		case k := <-keys:
			if k != KeyEsc {
				t.Fatalf("got %v, want KeyEsc", k)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for lone Esc")
		}
		_ = pw.Close()
		select {
		case err := <-errCh:
			if err != io.EOF {
				t.Fatalf("got err %v, want EOF", err)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for EOF")
		}
	})

	t.Run("split arrow", func(t *testing.T) {
		pr, pw := io.Pipe()
		keys := make(chan Key, 8)
		errCh := make(chan error, 1)
		done := make(chan struct{})
		defer close(done)
		// Generous timeout prevents scheduler jitter from splitting the escape sequence.
		go readKeys(pr, keys, errCh, done, 500*time.Millisecond)
		for _, b := range []byte{0x1b, '[', 'B'} {
			if _, err := pw.Write([]byte{b}); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case k := <-keys:
			if k != KeyDown {
				t.Fatalf("got %v, want KeyDown", k)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for split arrow")
		}
		_ = pw.Close()
	})
}
