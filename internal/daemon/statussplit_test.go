package daemon

import (
	"bytes"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LaPingvino/gozellij/internal/status"
	"github.com/LaPingvino/gozellij/internal/vt/grid"
)

// The service's output reaches the client in frames cut wherever a pty read ended, so one frame
// can end inside an escape sequence and the next one finish it. The lock keeps a status line
// from landing inside a frame; this is about landing between two. A tick there put the status
// line's own escape into the middle of the service's: the terminal dropped the half-read
// sequence and drew its other half as text - "20;30mX" on the screen of a TUI that redraws only
// what it changed, so it stayed.
func TestTheStatusLineWaitsForASequenceCutBetweenFrames(t *testing.T) {
	for _, c := range []struct{ name, first, rest string }{
		{"a colour", "\x1b[38;2;10;", "20;30mX"},
		{"a clipboard write", "\x1b]52;c;aGk", "=\x1b\\X"},
		{"just the ESC", "\x1b", "[1mX"},
		{"a character", "\xc3", "\xa9X"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			out := &lockedWriter{w: &buf}
			p := &statusPainter{
				out:    out,
				cfg:    status.Config{Where: status.Bottom, Left: status.DefaultLeft},
				sizeOf: func() (int, int) { return 40, 5 },
				info:   func() status.Context { return status.Context{Service: "svc"} },
				stop:   make(chan struct{}),
			}
			defer close(p.stop)
			_, _ = out.Write([]byte("\x1b[H" + c.first))
			p.paint() // the tick, between the two frames
			_, _ = out.Write([]byte(c.rest))
			p.paint() // and a later one, which may draw

			// The property itself: nothing between the two halves. The screen below is how it
			// shows, as far as this emulator shows it - it is lenient where a real terminal is
			// not, and keeps a clipboard write an escape cut short, where xterm drops it.
			if !strings.Contains(buf.String(), c.first+c.rest) {
				t.Errorf("something was written between the halves: %q", buf.String())
			}
			term := grid.New(40, 5)
			_, _ = term.Write(buf.Bytes())
			row := strings.TrimRight(rowString(term, 0), " ")
			if !strings.HasSuffix(row, "X") || len([]rune(row)) > 2 {
				t.Fatalf("row 0 is %q; the stream was %q", row, buf.String())
			}
			if !strings.Contains(rowString(term, 4), "svc") {
				t.Fatalf("the status line was never drawn: %q", rowString(term, 4))
			}
		})
	}
}

func rowString(term *grid.Term, r int) string {
	var b strings.Builder
	for _, c := range term.Snapshot()[r] {
		b.WriteString(c.Content)
	}
	return b.String()
}

// A stream that stops inside a sequence - a program killed halfway through writing one, or a
// lone ESC at the end of a `cat` - has no end coming. The status line waited for it for ever,
// asking the daemon for its widgets fifty times a second while it did. It gives up after a while,
// cancels the sequence, paints, and asks only when it paints.
func TestTheStatusLineDoesNotWaitForeverForAnEndThatIsNotComing(t *testing.T) {
	var (
		mu    sync.Mutex
		buf   bytes.Buffer
		asked atomic.Int32
	)
	out := &lockedWriter{w: writerFunc(func(b []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(b)
	})}
	p := &statusPainter{
		out:    out,
		cfg:    status.Config{Where: status.Bottom, Left: status.DefaultLeft},
		sizeOf: func() (int, int) { return 40, 5 },
		info: func() status.Context {
			asked.Add(1)
			return status.Context{Service: "svc"}
		},
		stop: make(chan struct{}),
	}
	defer close(p.stop)
	_, _ = out.Write([]byte("text\x1b"))
	p.paint()

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		drawn := strings.Contains(buf.String(), "\x18") && strings.Contains(buf.String(), "[svc]")
		mu.Unlock()
		if drawn {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the status line was never drawn: %q", buf.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := asked.Load(); n > 2 {
		t.Errorf("the daemon was asked %d times for one status line", n)
	}
	// And the next paint, with nothing cut off, goes straight ahead.
	p.paint()
	if n := p.waits.Load(); n != 0 {
		t.Errorf("waits = %d after painting, want 0", n)
	}
}
