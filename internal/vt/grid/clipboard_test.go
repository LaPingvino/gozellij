package grid

import (
	"strings"
	"testing"
)

// OSC 52 is how a program in a terminal reaches the clipboard of the machine the user sits at.
// The grid keeps the newest write for whoever draws it to pass on, refuses to answer a query,
// and drops rather than cuts short what it cannot keep whole.
func TestClipboardWritesAreKeptToPassOn(t *testing.T) {
	long := "c;" + strings.Repeat("QUFB", MaxClipboard/4)
	for _, c := range []struct {
		name, in, want, unknown string
	}{
		{"tcell's spelling, ST", "\x1b]52;c;aGk=\x1b\\", "c;aGk=", ""},
		{"BEL", "\x1b]52;c;aGk=\x07", "c;aGk=", ""},
		{"the newest of two", "\x1b]52;c;b25l\x07\x1b]52;p;dHdv\x07", "p;dHdv", ""},
		{"no selection named", "\x1b]52;;aGk=\x07", ";aGk=", ""},
		{"a clear", "\x1b]52;c;\x07", "c;", ""},
		{"a query is not answered", "\x1b]52;c;?\x07", "", "OSC 52 clipboard query"},
		{"not base64", "\x1b]52;c;a\x01b\x07", "", "OSC 52 that is not base64"},
		{"too long is dropped, not cut", "\x1b]52;" + long + "\x07", "", "OSC 52 longer than gozellij keeps"},
	} {
		t.Run(c.name, func(t *testing.T) {
			term := New(20, 2)
			term.Write([]byte(c.in + "ok"))
			got, ok := term.TakeClipboard()
			if got != c.want || ok != (c.want != "") {
				t.Fatalf("TakeClipboard() = %q, %v; want %q", got, ok, c.want)
			}
			if _, again := term.TakeClipboard(); again {
				t.Fatal("taken twice")
			}
			if row := rowText(t, term, 0); row != "ok" {
				t.Fatalf("row 0 is %q", row)
			}
			unknown := term.Unknown()
			if c.unknown == "" && len(unknown) != 0 {
				t.Fatalf("reported %v", unknown)
			}
			if c.unknown != "" && unknown[c.unknown] == 0 {
				t.Fatalf("reported %v, want %q", unknown, c.unknown)
			}
		})
	}
}

// A long write split across many reads, the way a pty hands it over, arrives whole.
func TestClipboardWriteSplitAcrossReads(t *testing.T) {
	body := "c;" + strings.Repeat("QUJD", 20000)
	in := "\x1b]52;" + body + "\x1b\\"
	term := New(20, 2)
	for i := 0; i < len(in); i += 4093 {
		term.Write([]byte(in[i:min(i+4093, len(in))]))
	}
	if got, _ := term.TakeClipboard(); got != body {
		t.Fatalf("got %d bytes, want %d", len(got), len(body))
	}
}
