package daemon

import (
	"io"
	"strings"
	"testing"

	"github.com/LaPingvino/gozellij/internal/status"
	"github.com/LaPingvino/gozellij/internal/vt/grid"
)

// The service's output must not reach the status row, whatever it sends.
//
// The service is told a screen one row shorter, and a program that keeps to that is fine. But the
// row is only kept by the scrolling region, and the region belongs to the terminal, which the
// service can reset: `\e[r`, RIS, DECSTR, a region of its own sized for a taller screen, or an
// absolute move to a row it was never told about (a replay recorded at another size, a second
// attach that made the pty taller). Every one of them let the next line feed land on the bar,
// and the one after that scroll the bar up into the service's text - the bar being typed over,
// as reported, until the next tick drew it again.
//
// The terminal here is gozellij's own emulator, fed exactly the bytes the real one would get: the
// painter's and the service's, through the same lockedWriter. No tick runs between them, so the
// bar on the last row is the one reserve and paint drew and nothing has been repaired since.
func TestTheServiceCannotReachTheStatusRow(t *testing.T) {
	const cols, rows = 40, 10
	// Two of these also erase the row - RIS clears the screen, and the alternate screen is one
	// the bar was never drawn on. Those cannot be kept out, only mended: the writer reports them
	// and the painter draws the bar again, which the second half checks.
	erases := map[string]bool{"a reset (RIS)": true, "the alternate screen": true}
	streams := map[string]string{
		"a margin reset":               "\x1b[r",
		"a reset (RIS)":                "\x1bc",
		"a soft reset (DECSTR)":        "\x1b[!p",
		"a region for the full screen": "\x1b[1;10r",
		"a region with no bottom":      "\x1b[3r",
		"a move to the last row":       "\x1b[10;1H",
		"a row move to the last row":   "\x1b[10d",
		"a move past the screen":       "\x1b[99;5f",
		"a reset cut between frames":   "\x1b[\x00r", // the NUL marks the cut; see below
		"the alternate screen":         "\x1b[?1049h",
	}
	for name, setup := range streams {
		t.Run(name, func(t *testing.T) {
			screen := grid.New(cols, rows)
			out := &lockedWriter{w: screen}
			p := &statusPainter{
				out:    out,
				sizeOf: func() (int, int) { return cols, rows },
				cfg:    status.Config{Where: status.Bottom, Left: []string{"session"}},
				info:   func() status.Context { return status.Context{Service: "web"} },
				stop:   make(chan struct{}),
				erased: make(chan struct{}, 1),
			}
			out.erased = p.erased
			p.reserve()
			p.paint()
			if bar := rowText(screen, rows-1); !strings.Contains(bar, "web") {
				t.Fatalf("no bar to protect: last row is %q", bar)
			}

			// The program's own setup, then a screenful and more of text, a line at a time,
			// the way a shell prints.
			for _, frame := range strings.Split(setup, "\x00") {
				_, _ = out.Write([]byte(frame))
			}
			for i := 0; i < rows*2; i++ {
				_, _ = out.Write([]byte("\r\nline " + string(rune('a'+i))))
			}
			_, _ = out.Write([]byte("typing"))

			bar := rowText(screen, rows-1)
			if strings.Contains(bar, "line") || strings.Contains(bar, "typing") {
				t.Errorf("the service drew on the status row: last row is %q", bar)
			}
			if erases[name] {
				select {
				case <-p.erased:
				default:
					t.Errorf("the row was erased and nobody was told: last row is %q", bar)
				}
			} else if !strings.Contains(bar, "web") {
				t.Errorf("the status row was lost: last row is %q", bar)
			}
			if cur := screen.Cursor(); cur.Row >= rows-1 {
				t.Errorf("the cursor is on the status row (row %d of %d), where line feeds no longer scroll", cur.Row+1, rows)
			}
			// And a paint afterwards keeps it so: paint restores the cursor where it found it.
			p.paint()
			_, _ = out.Write([]byte("\r\nmore"))
			if bar := rowText(screen, rows-1); strings.Contains(bar, "more") || !strings.Contains(bar, "web") {
				t.Errorf("after a paint, the status row is %q", bar)
			}
		})
	}
}

// The guard follows the terminal's size at once. A resize tells the service its new size straight
// away, while the painter may still be waiting on a status query, and the redraw for a taller
// screen must not be clamped to the height it had before.
func TestTheGuardFollowsAResizeBeforeThePainterDoes(t *testing.T) {
	cols, rows := 40, 10
	screen := grid.New(40, 20)
	out := &lockedWriter{w: screen}
	p := &statusPainter{
		out:    out,
		sizeOf: func() (int, int) { return cols, rows },
		cfg:    status.Config{Where: status.Bottom, Left: []string{"session"}},
		info:   func() status.Context { return status.Context{Service: "web"} },
		stop:   make(chan struct{}),
	}
	p.reserve()
	p.paint()

	rows = 20 // the window grew; neither reserve nor paint has run since
	_, _ = out.Write([]byte("\x1b[r\x1b[15;1Hx"))
	if got := rowText(screen, 14); got != "x" {
		t.Errorf("row 15 of the taller screen is %q, want \"x\"", got)
	}
}

func rowText(g *grid.Term, row int) string {
	var b strings.Builder
	for _, c := range g.Snapshot()[row] {
		b.WriteString(c.Content)
	}
	return strings.TrimRight(b.String(), " ")
}

// The rewrites themselves, byte for byte, for the cases an emulator cannot show: DECSTR, which
// gozellij's own grid does not implement, and that a guard switched off changes nothing.
func TestTheRegionGuardRewritesOnlyWhatReachesTheRow(t *testing.T) {
	cases := []struct{ in, want string }{
		{"\x1b[r", "\x1b[1;23r"},
		{"\x1b[5r", "\x1b[5;23r"},
		{"\x1b[2;24r", "\x1b[2;23r"},
		{"\x1b[2;20r", "\x1b[2;20r"},
		{"\x1b[24;24r", ""},
		{"\x1b[24;7H", "\x1b[23;7H"},
		{"\x1b[30f", "\x1b[23f"},
		{"\x1b[12;7H", "\x1b[12;7H"},
		{"\x1b[H", "\x1b[H"},
		{"\x1b[24d", "\x1b[23d"},
		{"\x1b[!p", "\x1b[!p\x1b7\x1b[1;23r\x1b8"},
		{"\x1bc", "\x1bc\x1b[1;23r"},
		{"\x1b[?25l\x1b[38;5;1mred", "\x1b[?25l\x1b[38;5;1mred"},
		{"\x1b]0;\x1b[r\x07", "\x1b]0;\x1b[1;23r\x07"},
		{"\x1b]2;title\x1b\\x", "\x1b]2;title\x1b\\x"},
		{"\x1b(B\x1b[24H", "\x1b(B\x1b[23H"},
		{"\x1b[24\x18H", "\x1b[24\x18H"},
	}
	for _, c := range cases {
		g := regionGuard{bottom: 23}
		got, _ := g.filter([]byte(c.in))
		if string(got) != c.want {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
		// Cut at every byte, the result is the same: a sequence split between two frames is held
		// until its end arrives.
		for cut := 1; cut < len(c.in); cut++ {
			g := regionGuard{bottom: 23}
			a, _ := g.filter([]byte(c.in[:cut]))
			first := string(a)
			b, _ := g.filter([]byte(c.in[cut:]))
			if first+string(b) != c.want {
				t.Errorf("%q cut at %d: got %q, want %q", c.in, cut, first+string(b), c.want)
			}
		}
	}

	var rec syncBuffer
	l := &lockedWriter{w: &rec}
	in := "\x1b[r\x1b[99;1H\x1bc"
	_, _ = l.Write([]byte(in))
	if rec.String() != in {
		t.Errorf("with no status row reserved the bytes were changed: %q", rec.String())
	}
}

// When between(true, ...) aborts a stalled string sequence with CAN, the regionGuard must return
// to ground with the terminal so later writes are still guarded.
func TestForcedBetweenResetsTheRegionGuard(t *testing.T) {
	screen := grid.New(40, 10)
	out := &lockedWriter{w: screen, rows: func() int { return 10 }}
	_, _ = out.Write([]byte("\x1b]0;unterminated"))
	if !out.between(true, func(w io.Writer) { _, _ = io.WriteString(w, "\x1b[1;9r") }) {
		t.Fatal("forced between refused to run")
	}
	// A bare CSI after the CAN must still be clamped, not swallowed as string body.
	_, _ = out.Write([]byte("\x1b[10;1Hx"))
	if got := rowText(screen, 9); got != "" {
		t.Errorf("status row was written after forced CAN: %q", got)
	}
	if got := rowText(screen, 8); got != "x" {
		t.Errorf("row 9 = %q, want \"x\"", got)
	}
}
