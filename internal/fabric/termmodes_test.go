package fabric

import "testing"

func TestTermModesFollowWhatAFullScreenProgramSwitchesOn(t *testing.T) {
	var m TermModes
	// Claude Code's startup, as found in a real log, then a long stretch of drawing.
	m.Feed([]byte("\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h\x1b[?1004h"))
	m.Feed([]byte("\x1b[?25l\x1b[Hdrawing\x1b[?25h\x1b[H more"))
	if got, want := string(m.Preamble()), "\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1004h\x1b[?1006h"; got != want {
		t.Errorf("preamble %q\nwant     %q", got, want)
	}
	if got, want := string(m.Reset()), "\x1b[?1006l\x1b[?1004l\x1b[?1003l\x1b[?1002l\x1b[?1000l\x1b[?1049l"; got != want {
		t.Errorf("reset %q\nwant  %q", got, want)
	}
	if got := m.Preamble(); len(got) != 0 {
		t.Errorf("after a reset the state is still %q", got)
	}
}

// A mode switch cut in two by the pty's read boundaries is still seen.
func TestTermModesAcrossASplitWrite(t *testing.T) {
	var m TermModes
	m.Feed([]byte("text\x1b[?10"))
	m.Feed([]byte("49h more"))
	if got := string(m.Preamble()); got != "\x1b[?1049h" {
		t.Errorf("split sequence: preamble %q", got)
	}
}

// Switching a mode back off, in a combined sequence, leaves nothing to restore; untracked modes and
// other sequences are ignored; the cursor hidden at the end is put back hidden.
func TestTermModesEndState(t *testing.T) {
	var m TermModes
	m.Feed([]byte("\x1b[?1000;2004h\x1b[?1000l\x1b[?9999h\x1b[31m\x1b]0;title\x07\x1b=\x1b[?25l"))
	if got, want := string(m.Preamble()), "\x1b[?25l\x1b[?2004h\x1b="; got != want {
		t.Errorf("preamble %q, want %q", got, want)
	}
	if got, want := string(m.Reset()), "\x1b[?2004l\x1b[?25h\x1b>"; got != want {
		t.Errorf("reset %q, want %q", got, want)
	}
}

// Synchronized output (?2026) must never be replayed on attach (which would pause the terminal),
// but detaching mid-frame must still turn it off; RIS (\x1bc) resets every tracked mode.
func TestTermModesSyncOutputAndRIS(t *testing.T) {
	var m TermModes
	m.Feed([]byte("\x1b[?1049h\x1b[?2026h"))
	if got, want := string(m.Preamble()), "\x1b[?1049h"; got != want {
		t.Errorf("preamble = %q, want %q (must not replay ?2026h)", got, want)
	}
	if got, want := string(m.Reset()), "\x1b[?1049l\x1b[?2026l"; got != want {
		t.Errorf("reset = %q, want %q", got, want)
	}

	m.Feed([]byte("\x1b[?1049h\x1b[?1000h\x1b=\x1b[6 q\x1b[?2026h"))
	m.Feed([]byte("\x1b"))
	m.Feed([]byte("c"))
	if m.AltScreen() {
		t.Error("AltScreen still true after RIS")
	}
	if got := string(m.Preamble()); got != "" {
		t.Errorf("preamble after RIS = %q, want empty", got)
	}
	if got := string(m.Reset()); got != "" {
		t.Errorf("reset after RIS = %q, want empty", got)
	}
}

// The cursor's shape belongs to the terminal like a mode does: set once by a program that edits
// with a bar, and lost by a terminal that arrives later - or left behind as a bar in the shell a
// detach returns to.
func TestCursorShapeIsPutBackAndTakenAway(t *testing.T) {
	var m TermModes
	m.Feed([]byte("\x1b[?1049h\x1b[6 q"))
	if got, want := string(m.Preamble()), "\x1b[?1049h\x1b[6 q"; got != want {
		t.Errorf("Preamble = %q, want %q", got, want)
	}
	if got, want := string(m.Reset()), "\x1b[?1049l\x1b[0 q"; got != want {
		t.Errorf("Reset = %q, want %q", got, want)
	}

	// Split across feeds, at every byte, as a pty hands it over.
	in := "x\x1b[4 qy"
	for i := 1; i < len(in); i++ {
		var s TermModes
		s.Feed([]byte(in[:i]))
		s.Feed([]byte(in[i:]))
		if got := string(s.Preamble()); got != "\x1b[4 q" {
			t.Errorf("split at %d: Preamble = %q", i, got)
		}
	}

	// Back to the default is nothing to put back; other sequences ending in q are not shapes.
	var d TermModes
	d.Feed([]byte("\x1b[5 q\x1b[ q\x1b[2q\x1b[1;2H"))
	if got := string(d.Preamble()); got != "" {
		t.Errorf("Preamble = %q, want nothing", got)
	}
}
