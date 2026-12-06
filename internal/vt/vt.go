// Package vt is the seam between gozellij and a terminal emulator.
//
// Nothing here implements an emulator yet, and that is deliberate. Phase 1 of the plan (see
// DESIGN.md) has no emulator at all: a single-pane attach proxies the child's PTY bytes straight
// to your terminal, so your terminal *is* the emulator. Only splitting the screen needs a grid.
//
// The interface exists this early for one reason: the research says whichever emulator we pick,
// we will end up running two of them side by side and diffing their output. Both candidate
// backends have serious caveats:
//
//   - charmbracelet/x/vt: pure Go, real grid model, actively developed - but in a repo labelled
//     experimental, with no tagged release, no reflow on resize, a fixed 4 MiB parser buffer per
//     emulator, and open correctness bugs including a panic on scroll-after-shrink.
//   - go.mitchellh.com/libghostty: Ghostty's VT semantics including reflow, via cgo - at the cost
//     of CGO_ENABLED=0, easy cross-compilation, and a Zig toolchain, with an API the author says
//     is not yet stable.
//
// The one Go multiplexer with real users forked the former, tripled it, and still ships releases
// on the latter, keeping both behind an interface with a differential fuzz harness between them.
// We are taking the hint and putting the interface in before the implementation, so that the
// oracle (Phase 2) can be built against it rather than retrofitted.
package vt

// Cell is one character cell of a terminal grid.
//
// Content is a grapheme cluster, not a rune: "é" may be two code points and a flag emoji may be
// several, and they occupy one cell together. Width is the display width in columns (0 for a
// combining mark that belongs to the previous cell, 1 normally, 2 for wide East Asian glyphs).
// Getting this wrong is the single most common way a multiplexer corrupts a screen.
type Cell struct {
	Content string
	Width   int
	Style   Style
}

// Style is the presentation of a cell. Colours are kept as an opaque 32-bit value plus a tag so
// that indexed, 256-colour and truecolour all round-trip without loss.
type Style struct {
	// Link is the URL of the hyperlink this cell is part of, from OSC 8, and empty for the
	// ordinary case. It lives on the style rather than beside it because that is how it behaves:
	// a program opens one, writes some text, and closes it, exactly the way it turns bold on and
	// off again. Carrying it here means every place that already copies a style - writing a
	// character, composing panes, reflowing a resize - carries the link with no further thought.
	//
	// Deliberately not part of the signature the conformance oracle compares, because tmux's
	// capture-pane does not report hyperlinks at all: a recording of a terminal that keeps them
	// and one that drops them are the same bytes. What checks this is the renderer's own test and
	// the survey in internal/vt/grid/probe_test.go.
	Link   string
	Fg, Bg Color
	Bold   bool
	Faint  bool
	Italic bool
	// Underline is how the cell is underlined, UnderlineNone for not at all. Not a bool: a
	// program can ask for a double, curly, dotted or dashed line (SGR 4:2 to 4:5), and a line in a
	// colour of its own (SGR 58) - Accolade underlines a co-writer's cursor and selection, and a
	// spell checker draws a curly red line. A bool kept the line and lost everything about it.
	Underline UnderlineStyle
	// UnderlineColor is the line's own colour; ColorDefault means the text's colour.
	UnderlineColor Color
	Blink          bool
	Reverse        bool
	Strikethrough  bool
	// Hyperlink is the OSC 8 target, empty when the cell is not part of a link.
	Hyperlink string
}

// UnderlineStyle is the kind of line under a cell, numbered the way SGR 4:N numbers them.
type UnderlineStyle uint8

const (
	UnderlineNone UnderlineStyle = iota
	UnderlineSingle
	UnderlineDouble
	UnderlineCurly
	UnderlineDotted
	UnderlineDashed
)

// ColorKind distinguishes how a Color should be interpreted.
type ColorKind uint8

const (
	ColorDefault ColorKind = iota // the terminal's default fg/bg
	ColorIndexed                  // 0-255 palette
	ColorRGB
)

// Color is a colour in one of the three forms a terminal can express.
type Color struct {
	Kind ColorKind
	// Index is meaningful when Kind is ColorIndexed.
	Index uint8
	// R, G, B are meaningful when Kind is ColorRGB.
	R, G, B uint8
}

// Cursor is where the cursor is and what it looks like.
type Cursor struct {
	Row, Col int
	Visible  bool
	// Shape is the DECSCUSR shape (0 = default).
	Shape int
	// Pending is the deferred wrap: a character has filled the last column and the cursor is
	// waiting there, so the *next* character wraps but a cursor movement or an erase does not.
	//
	// It is real state, not an implementation detail, which is why it is on the interface. A
	// program that writes exactly to the right margin and then moves the cursor must not have
	// scrolled the screen in between, and an emulator that collapses this into "the cursor is in
	// the last column" scrolls a line early. tmux reports the same state by putting the cursor at
	// the column past the last one, and the conform harness compares the two - which is how this
	// field came to exist rather than being guessed at.
	Pending bool
}

// A Grid is anything that can show a screen: an emulator, or several of them composed into one.
//
// Narrower than Terminal on purpose. Drawing a screen and owning one are different jobs - a
// renderer has no business writing to what it draws, and a composition of panes has no Write to
// give it. Insisting on the whole of Terminal would mean a composed frame pretending to be an
// emulator in order to be looked at.
type Grid interface {
	// Size returns the screen size in cells.
	Size() (cols, rows int)
	// Snapshot returns a copy of the visible grid, row-major.
	Snapshot() [][]Cell
	// Cursor returns where the cursor is and what it looks like.
	Cursor() Cursor
}

// Terminal is a terminal emulator: bytes in, a grid out.
//
// Implementations are not required to be safe for concurrent use; the caller serialises access.
// (x/vt has an open data race on its closed flag, which is a reason to be explicit about this
// rather than hopeful.)
type Terminal interface {
	Grid

	// Write feeds output from the child process to the emulator. It must never fail in a way
	// that loses the rest of the stream: malformed escape sequences are the normal case, not an
	// error, and a multiplexer that dies on one is useless.
	Write(p []byte) (int, error)

	// Resize changes the grid size. Whether wrapped lines are re-wrapped is
	// implementation-defined and is precisely the behaviour the differential harness compares,
	// because it is where the candidate backends disagree most.
	Resize(cols, rows int) error

	// Cell returns the cell at a position. Out-of-range positions return the zero Cell and
	// false rather than panicking - see the scroll-after-shrink panic in the survey.
	Cell(row, col int) (Cell, bool)

	// Close releases the emulator's resources.
	Close() error
}
