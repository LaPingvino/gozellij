package daemon

import (
	"fmt"
	"strconv"
	"strings"
)

// regionGuard keeps the service's output off the status row.
//
// The byte pipe reserves the last row with a scrolling region and tells the service a screen one
// row shorter, and a program that keeps to that never touches the row. But the region is the
// terminal's, and the service's bytes go straight to the terminal: `\e[r`, RIS and DECSTR reset it
// to the whole screen, and a region or an absolute move sized for a taller screen reaches past it.
// A taller screen is not hypothetical - a replay recorded at another size, a second attach from a
// bigger terminal (the pty takes the last size it was given) or one with no status line. After any
// of them the cursor can stand on the status row, where a line feed no longer scrolls: the next
// line is written over the bar, and the one after scrolls the bar up into the service's text. The
// tick drew it back a moment later, which is why it read as the bar being typed over, again and
// again.
//
// So the few sequences that can move the region or the cursor past it are rewritten on their way
// through: a region's bottom is clamped to the last row the service has, a reset is followed by
// the region again, and an absolute move to a row below it goes to that row instead. Everything
// else passes untouched. What the terminal sees is what it would have seen had the service been
// the right size, which is the size it was told.
//
// Sequences that erase the row rather than draw on it - clearing the screen, switching to the
// alternate one - are passed as they are and reported, so that the painter can put the bar back
// without waiting for the next tick.
//
// A sequence cut between two writes is held back until its end arrives, so that it can be read
// whole. The terminal is then between sequences, which is also what the status line waits for.
type regionGuard struct {
	// bottom is the last row, counted from 1, that the service may use: the terminal's height
	// minus the status row. Zero switches the guard off.
	bottom int

	state uint8
	osc   bool
	// pend is the escape sequence being read, held back until it is whole.
	pend []byte
	out  []byte
}

const (
	gGround uint8 = iota
	gEsc
	gEscInter
	gCSI
	gCSIPass // a CSI too long to hold: passed on as it comes
	gStr
)

// maxHeld bounds what is held back of one CSI. Real ones are a few bytes; one longer than this is
// not one the guard rewrites, so it is let through rather than buffered without end.
const maxHeld = 64

func (g *regionGuard) idle() bool { return g.state == gGround && len(g.pend) == 0 }

// reset returns the guard to ground after an out-of-band CAN aborted an in-flight sequence.
func (g *regionGuard) reset() {
	g.state, g.osc, g.pend = gGround, false, g.pend[:0]
}

// filter returns the bytes to write for p, and whether they erase the status row.
func (g *regionGuard) filter(p []byte) (out []byte, erased bool) {
	g.out = g.out[:0]
	for _, c := range p {
		if c == 0x18 || c == 0x1a {
			// CAN and SUB end any sequence, wherever they are.
			g.out = append(append(g.out, g.pend...), c)
			g.pend, g.state = g.pend[:0], gGround
			continue
		}
		switch g.state {
		case gGround:
			if c == 0x1b {
				g.pend, g.state = append(g.pend[:0], c), gEsc
				continue
			}
			g.out = append(g.out, c)
		case gEsc:
			switch {
			case c == '[':
				g.pend, g.state = append(g.pend, c), gCSI
			case c == 'c':
				// RIS: everything reset, the region with it, and the screen cleared.
				g.out = append(append(g.out, g.pend...), c)
				g.pend, g.state = g.pend[:0], gGround
				if g.bottom > 0 {
					g.out = fmt.Appendf(g.out, "\x1b[1;%dr", g.bottom)
					erased = true
				}
			case c == 0x1b:
				g.out = append(g.out, g.pend...)
				g.pend = append(g.pend[:0], c)
			case c < 0x20:
				// Carried out where it stands; the sequence goes on.
				g.pend = append(g.pend, c)
			case c >= 0x20 && c <= 0x2f:
				g.out = append(append(g.out, g.pend...), c)
				g.pend, g.state = g.pend[:0], gEscInter
			case c == ']' || c == 'P' || c == 'X' || c == '^' || c == '_':
				g.out = append(append(g.out, g.pend...), c)
				g.pend, g.state, g.osc = g.pend[:0], gStr, c == ']'
			default:
				g.out = append(append(g.out, g.pend...), c)
				g.pend, g.state = g.pend[:0], gGround
			}
		case gEscInter:
			if c == 0x1b {
				g.pend, g.state = append(g.pend[:0], c), gEsc
				continue
			}
			g.out = append(g.out, c)
			if c >= 0x30 && c <= 0x7e {
				g.state = gGround
			}
		case gCSI:
			switch {
			case c == 0x1b:
				g.out = append(g.out, g.pend...)
				g.pend, g.state = append(g.pend[:0], c), gEsc
			case c >= 0x40 && c <= 0x7e:
				var e bool
				g.out, e = g.csi(g.out, g.pend, c)
				erased = erased || e
				g.pend, g.state = g.pend[:0], gGround
			default:
				g.pend = append(g.pend, c)
				if len(g.pend) > maxHeld {
					g.out = append(g.out, g.pend...)
					g.pend, g.state = g.pend[:0], gCSIPass
				}
			}
		case gCSIPass:
			if c == 0x1b {
				g.pend, g.state = append(g.pend[:0], c), gEsc
				continue
			}
			g.out = append(g.out, c)
			if c >= 0x40 && c <= 0x7e {
				g.state = gGround
			}
		case gStr:
			if c == 0x1b {
				// ST's ESC, or one that ends the string by starting something else: either way
				// the terminal is reading an escape sequence now.
				g.pend, g.state = append(g.pend[:0], c), gEsc
				continue
			}
			g.out = append(g.out, c)
			if c == 0x07 && g.osc {
				g.state = gGround
			}
		}
	}
	return g.out, erased
}

// csi appends a whole CSI sequence - seq is ESC [ and what followed, final its last byte - to out,
// rewritten if it would reach the status row.
func (g *regionGuard) csi(out, seq []byte, final byte) ([]byte, bool) {
	whole := func() []byte { return append(append(out, seq...), final) }
	body := string(seq[2:])
	if g.bottom <= 0 || strings.ContainsFunc(body, func(r rune) bool { return r < 0x20 }) {
		return whole(), false
	}
	private := ""
	if body != "" && body[0] >= 0x3c && body[0] <= 0x3f {
		private, body = body[:1], body[1:]
	}
	inter := strings.TrimLeft(body, "0123456789;:")
	body = body[:len(body)-len(inter)]

	if private == "?" && inter == "" && (final == 'h' || final == 'l') {
		// The alternate screen, either way, shows a screen the status line was never drawn on.
		for _, m := range strings.Split(body, ";") {
			if m == "47" || m == "1047" || m == "1049" {
				return whole(), true
			}
		}
		return whole(), false
	}
	if private != "" {
		return whole(), false
	}
	if inter == "!" && final == 'p' && body == "" {
		// DECSTR resets the margins without moving the cursor, so the region goes back inside a
		// save and restore. DECSTR has just reset the saved cursor anyway.
		return fmt.Appendf(whole(), "\x1b7\x1b[1;%dr\x1b8", g.bottom), false
	}
	if inter != "" {
		return whole(), false
	}
	if final == 'J' {
		// Erase in display: all of it but "to the start" reaches the last row.
		return whole(), body != "1"
	}
	if final != 'r' && final != 'H' && final != 'f' && final != 'd' {
		return whole(), false
	}
	ps, ok := params(body)
	if !ok {
		return whole(), false
	}
	arg := func(i int) int {
		if i < len(ps) {
			return ps[i]
		}
		return 0
	}
	switch final {
	case 'r':
		top, bot := max(arg(0), 1), arg(1)
		if bot == 0 || bot > g.bottom {
			bot = g.bottom
		}
		if top >= bot {
			// Nothing a terminal could do with it that would keep the row: dropped, and the
			// region stays as it is.
			return out, false
		}
		if len(ps) == 2 && arg(0) == top && arg(1) == bot {
			return whole(), false
		}
		return fmt.Appendf(out, "\x1b[%d;%dr", top, bot), false
	default: // CUP, HVP, VPA: the row is the first parameter.
		if arg(0) <= g.bottom {
			return whole(), false
		}
		rest := ""
		if i := strings.IndexByte(body, ';'); i >= 0 {
			rest = body[i:]
		}
		return append(fmt.Appendf(out, "\x1b[%d%s", g.bottom, rest), final), false
	}
}

// params reads CSI parameters, a missing one as zero. ok is false for anything but plain numbers.
func params(body string) ([]int, bool) {
	if body == "" {
		return nil, true
	}
	var ps []int
	for _, f := range strings.Split(body, ";") {
		if f == "" {
			ps = append(ps, 0)
			continue
		}
		n, err := strconv.Atoi(f)
		if err != nil {
			return nil, false
		}
		ps = append(ps, n)
	}
	return ps, true
}
