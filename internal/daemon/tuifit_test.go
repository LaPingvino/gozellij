package daemon

import (
	"fmt"
	"strings"
	"syscall"
	"testing"

	"github.com/LaPingvino/gozellij/internal/ipc"
	"github.com/LaPingvino/gozellij/internal/vt"
)

// The fit of a full-screen TUI in gozellij, the one this was found with being Accolade's
// `--tui` (tcell). Each case is a plain escape-sequence fixture, so none of it needs Accolade.

// tcell ends every OSC with ST. The daemon's picture of a full-screen program drew the backslash
// of each one, so a byte-pipe attach coming back to Accolade after it had copied a link was shown
// a "\" that Accolade never drew.
func TestTUIFitAnOSCEndedBySTLeavesNoBackslashInTheReplay(t *testing.T) {
	screenEnv(t)
	_, _, sock := newTestDaemon(t)
	addRunning(t, sock, "tui", "sh", "-c",
		`printf '\033[?1049h\033[H\033[2JTOP\033]52;c;aGk=\033\\END\033]2;title\033\\.\r\n'; exec cat`)

	bothModes(t, func(t *testing.T, mode RenderMode) {
		s := attachScreen(t, sock, "tui", 40, 6, AttachOptions{Replay: true, Mode: mode})
		s.Shows("TOPEND.")
		if strings.Contains(s.Text(), `\`) {
			t.Errorf("mode %v: a backslash on the screen:\n%s", mode, s.Text())
		}
	})
}

// cellStyle is the style of one cell of the terminal standing in for the user's.
func cellStyle(s *testScreen, row, col int) vt.Style {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, _ := s.term.Cell(row, col)
	return c.Style
}

// A co-writer's cursor in Accolade is an underlined cell, and a TUI may give its line a style
// and a colour (tcell writes "4:3" and "58:2::R:G:B"). They reach the terminal live through the
// byte pipe untouched; what has to keep them is the picture a re-attach is shown, and the
// rendered attach, both of which read the stream. Both read "4:3" as a reset.
func TestTUIFitUnderlineStylesAndColoursSurviveReattach(t *testing.T) {
	screenEnv(t)
	_, _, sock := newTestDaemon(t)
	addRunning(t, sock, "tui", "sh", "-c",
		`printf '\033[?1049h\033[H\033[2J\033[1;4:3;58:2::255:0:0mPEER\033[0m \033[38;2;10;20;30;48;2;40;50;60mRGB\033[0m\033[1;4;48;2;0;0;255m \033[0m\r\n'; exec cat`)

	bothModes(t, func(t *testing.T, mode RenderMode) {
		s := attachScreen(t, sock, "tui", 40, 6, AttachOptions{Replay: true, Mode: mode})
		s.Shows("PEER RGB")
		peer := cellStyle(s, 0, 0)
		if !peer.Bold || peer.Underline != vt.UnderlineCurly ||
			peer.UnderlineColor != (vt.Color{Kind: vt.ColorRGB, R: 255}) {
			t.Errorf("mode %v: the underlined cell arrived as %+v", mode, peer)
		}
		rgb := cellStyle(s, 0, 5)
		if rgb.Fg != (vt.Color{Kind: vt.ColorRGB, R: 10, G: 20, B: 30}) || rgb.Bg != (vt.Color{Kind: vt.ColorRGB, R: 40, G: 50, B: 60}) {
			t.Errorf("mode %v: the true-colour cell arrived as %+v", mode, rgb)
		}
		// An underlined blank at the end of the text, which is how Accolade marks a co-writer's
		// cursor after the last character of a line: a blank is easy to lose as "nothing there".
		if end := cellStyle(s, 0, 8); end.Underline != vt.UnderlineSingle || !end.Bold || end.Bg != (vt.Color{Kind: vt.ColorRGB, B: 255}) {
			t.Errorf("mode %v: the underlined blank after the text arrived as %+v", mode, end)
		}
	})
}

// bothModes runs f for the byte pipe and for the rendered attach, each a subtest of its own so
// that its attach is detached when it ends.
func bothModes(t *testing.T, f func(t *testing.T, mode RenderMode)) {
	for _, m := range []struct {
		name string
		mode RenderMode
	}{{"byte pipe", RenderOff}, {"rendered", RenderOn}} {
		t.Run(m.name, func(t *testing.T) { f(t, m.mode) })
	}
}

// Accolade's :edit-together puts the link to share on the clipboard with OSC 52, the only way a
// program reached over ssh has to the clipboard of the machine the user sits at. The byte pipe
// passes it; the rendered attach dropped it and drew its terminator's backslash instead. And a
// copy made before an attach is not made again by it: replaying it put old text back on the
// clipboard, over whatever the user had copied since, every time they came back.
func TestTUIFitClipboardWritesReachTheTerminalOnceAndAreNotReplayed(t *testing.T) {
	screenEnv(t)
	_, _, sock := newTestDaemon(t)
	// base64 of OLD-COPY and NEW-COPY.
	const old, fresh = "T0xELUNPUFk=", "TkVXLUNPUFk="
	addRunning(t, sock, "copier", "sh", "-c", `stty -echo; printf '\033]52;c;`+old+`\033\\COPIED-BEFORE\r\n'
while read x; do printf '\033]52;c;`+fresh+`\033\\COPIED-NOW\r\n'; done`)

	bothModes(t, func(t *testing.T, mode RenderMode) {
		s, raw := cAttachRecorded(t, sock, "copier", 40, 6, AttachOptions{Replay: true, Mode: mode})
		s.Shows("COPIED-BEFORE")
		s.Type("\r")
		s.Shows("COPIED-NOW")
		s.Until("the new copy passed to the terminal", func() bool { return raw.Has(fresh) })
		if n := strings.Count(raw.String(), "\x1b]52;c;"+fresh+"\x1b\\"); n != 1 {
			t.Errorf("the copy reached the terminal %d times, want once: %q", n, raw.String())
		}
		if raw.Has(old) {
			t.Errorf("the copy made before the attach was made again by it")
		}
		if strings.Contains(s.Text(), `\`) {
			t.Errorf("a backslash on the screen:\n%s", s.Text())
		}
	})
}

// A program that edits with a bar sets the shape once, at startup. A byte-pipe attach that
// arrives later used to show the terminal's own block, and a detach left the bar in the shell it
// returned to; the rendered attach already did both.
func TestTUIFitCursorShapeComesBackAndIsTakenAway(t *testing.T) {
	screenEnv(t)
	_, _, sock := newTestDaemon(t)
	addRunning(t, sock, "editor", "sh", "-c", `printf '\033[?1049h\033[6 qEDITING\r\n'; exec cat`)

	bothModes(t, func(t *testing.T, mode RenderMode) {
		s := attachScreen(t, sock, "editor", 40, 6, AttachOptions{Replay: true, Mode: mode})
		s.Shows("EDITING")
		s.Until("the bar the program asked for", func() bool { return bShape(s) == 6 })
		s.Prefix('d')
		if err := s.Ended(); err != nil {
			t.Fatalf("detach: %v", err)
		}
		// Read by the terminal a moment after the client has gone, so waited for.
		s.Until("the terminal's own cursor back after the detach", func() bool { return bShape(s) == 0 })
	})
}

// A TUI learns its size from the pty and hears about a change from SIGWINCH, which the kernel
// sends when the pty is resized. Both have to follow the terminal attached: when it is resized,
// and when an attach comes back from a different one - the Chromebook that rebooted and opened a
// window of another size. The status row is the terminal's last, so the service has one less.
func TestTUIFitTheServiceHearsEverySizeItIsGiven(t *testing.T) {
	screenEnv(t)
	_, _, sock := newTestDaemon(t)
	addRunning(t, sock, "sizer", "sh", "-c",
		`trap 'printf "WINCH %s\r\n" "$(stty size)"' WINCH; while :; do sleep 0.05; done`)

	bothModes(t, func(t *testing.T, mode RenderMode) {
		// Sizes of each mode's own, or the second mode would find the first one's lines in the
		// replay and pass for nothing.
		w := 50
		if mode == RenderOn {
			w = 51
		}
		first := attachScreen(t, sock, "sizer", w, 12, AttachOptions{Replay: true, Mode: mode})
		first.Shows(fmt.Sprintf("WINCH 11 %d", w))
		first.Resize(w+14, 18)
		first.Shows(fmt.Sprintf("WINCH 17 %d", w+14))
		first.Prefix('d')
		if err := first.Ended(); err != nil {
			t.Fatalf("detach: %v", err)
		}

		again := attachScreen(t, sock, "sizer", w+40, 30, AttachOptions{Replay: true, Mode: mode})
		again.Shows(fmt.Sprintf("WINCH 29 %d", w+40))
	})
}

// What a terminal sends for the keys Accolade uses, and for the mouse, focus and a paste, reaches
// the service byte for byte in both modes. Ctrl+S included: the service's pty in raw mode is
// what decides about flow control, not the attach.
func TestTUIFitKeysMouseFocusAndPasteReachTheService(t *testing.T) {
	screenEnv(t)
	_, _, sock := newTestDaemon(t)
	addRunning(t, sock, "keys", "sh", "-c", `stty raw -echo; printf 'READY\r\n'; exec cat -v`)

	keys := []struct{ name, in, shown string }{
		{"Alt+Up", "\x1b[1;3A", "^[[1;3A"},
		{"Shift+Alt+Down", "\x1b[1;4B", "^[[1;4B"},
		{"F8", "\x1b[19~", "^[[19~"},
		{"Shift+F8", "\x1b[19;2~", "^[[19;2~"},
		{"F10", "\x1b[21~", "^[[21~"},
		{"Ctrl+S", "\x13", "^S"},
		{"a click", "\x1b[<0;5;3M", "^[[<0;5;3M"},
		{"focus", "\x1b[I", "^[[I"},
		{"a paste", "\x1b[200~hi\x1b[201~", "^[[200~hi^[[201~"},
	}
	bothModes(t, func(t *testing.T, mode RenderMode) {
		s := attachScreen(t, sock, "keys", 120, 12, AttachOptions{Replay: true, Mode: mode})
		s.Shows("READY")
		mark := fmt.Sprintf("<%v>", mode)
		s.Type(mark)
		want := mark
		for _, k := range keys {
			s.Type(k.in)
			want += k.shown
		}
		s.Until("every key, in order", func() bool {
			return strings.Contains(strings.ReplaceAll(s.Text(), "\n", ""), want)
		})
	})
}

// The Chromebook that rebooted: its old attach is still there - the ssh connection is half open
// until the server notices - when the new one arrives at another size. The service takes the new
// terminal's size, and keeps it when the old attach's connection finally goes, rather than being
// put back to a size nobody is looking at.
//
// The old attach is a bare connection, because what the daemon sees of a client killed by the
// hangup is exactly that: an attach at one size, and then the connection closing.
func TestTUIFitAStaleAttachDoesNotTakeTheSizeBack(t *testing.T) {
	screenEnv(t)
	_, _, sock := newTestDaemon(t)
	// SIGUSR1 asks for the size now, so the check below is an answer rather than a silence.
	addRunning(t, sock, "sizer", "sh", "-c", `trap 'printf "WINCH %s\r\n" "$(stty size)"' WINCH
trap 'printf "NOW %s\r\n" "$(stty size)"' USR1
while :; do sleep 0.05; done`)

	bothModes(t, func(t *testing.T, mode RenderMode) {
		w := 50
		if mode == RenderOn {
			w = 52
		}
		old := dial(t, sock)
		if _, err := old.Call(ipc.OpAttach, "sizer", ipc.AttachRequest{Cols: w, Rows: 11}); err != nil {
			t.Fatal(err)
		}
		fresh := attachScreen(t, sock, "sizer", w+40, 30, AttachOptions{Replay: true, Mode: mode})
		fresh.Shows(fmt.Sprintf("WINCH 29 %d", w+40))

		old.Close()
		eventually(t, "the daemon to see the old attach go", func() bool {
			st, err := dial(t, sock).Status("sizer")
			return err == nil && st.Viewers == 1
		})
		st, err := dial(t, sock).Status("sizer")
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(st.Pid, syscall.SIGUSR1); err != nil {
			t.Fatal(err)
		}
		fresh.Shows(fmt.Sprintf("NOW 29 %d", w+40))
	})
}
