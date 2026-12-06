package grid

import (
	"strings"
	"testing"
)

// An OSC ended by ST - ESC followed by a backslash - draws nothing, the backslash included.
//
// It drew the backslash. The ESC was taken as the end of the command and the parser went back to
// ground, where the backslash that completes the terminator is an ordinary character. tcell ends
// every OSC it writes this way - the clipboard, the title, hyperlinks - so a TUI that copied a
// link left a "\" on the screen of a rendered attach, and in the picture the daemon keeps of a
// full-screen program, which is what a byte-pipe attach is shown when it comes back.
func TestAnOSCEndedBySTDrawsNothing(t *testing.T) {
	for _, c := range []struct{ name, in string }{
		{"a clipboard write", "\x1b]52;c;aGVsbG8=\x1b\\"},
		{"a title", "\x1b]2;Accolade\x1b\\"},
		{"a hyperlink around text", "\x1b]8;;https://example.test\x1b\\\x1b]8;;\x1b\\"},
		{"an OSC nothing here knows", "\x1b]133;A\x1b\\"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, split := range []bool{false, true} {
				term := New(20, 2)
				if split {
					// The terminator cut in half, as a pty read can cut it.
					i := strings.LastIndex(c.in, "\\")
					term.Write([]byte(c.in[:i]))
					term.Write([]byte(c.in[i:] + "ok"))
				} else {
					term.Write([]byte(c.in + "ok"))
				}
				if got := rowText(t, term, 0); got != "ok" {
					t.Fatalf("split=%v: row 0 is %q, want %q", split, got, "ok")
				}
			}
		})
	}
}

// What follows an ESC that is not a backslash is a sequence of its own, and the OSC before it
// still counts - the leniency the old reading had, kept.
func TestAnOSCCutShortByAnotherSequence(t *testing.T) {
	term := New(20, 2)
	term.Write([]byte("\x1b]2;cut\x1b[1mB"))
	if got := term.Title(); got != "cut" {
		t.Fatalf("title %q, want %q", got, "cut")
	}
	if got := rowText(t, term, 0); got != "B" {
		t.Fatalf("row 0 is %q, want %q", got, "B")
	}
	if !term.Snapshot()[0][0].Style.Bold {
		t.Fatal("the CSI after the cut-short OSC was not applied")
	}
}
