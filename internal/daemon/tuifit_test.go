package daemon

import (
	"strings"
	"testing"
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

	for _, mode := range []RenderMode{RenderOff, RenderOn} {
		s := attachScreen(t, sock, "tui", 40, 6, AttachOptions{Replay: true, Mode: mode})
		s.Shows("TOPEND.")
		if strings.Contains(s.Text(), `\`) {
			t.Errorf("mode %v: a backslash on the screen:\n%s", mode, s.Text())
		}
		s.close()
	}
}
