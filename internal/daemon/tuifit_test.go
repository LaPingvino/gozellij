package daemon

import (
	"strings"
	"testing"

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
		`printf '\033[?1049h\033[H\033[2J\033[1;4:3;58:2::255:0:0mPEER\033[0m \033[38;2;10;20;30;48;2;40;50;60mRGB\033[0m\r\n'; exec cat`)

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
