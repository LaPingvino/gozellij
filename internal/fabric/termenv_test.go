package fabric

import (
	"os"
	"strings"
	"testing"
	"time"
)

// unsetenv takes key out of the environment for one test, the way the systemd unit leaves it
// out of the daemon's. t.Setenv(key, "") would not do: an empty TERM is a TERM.
func unsetenv(t *testing.T, key string) {
	t.Helper()
	if old, ok := os.LookupEnv(key); ok {
		t.Cleanup(func() { os.Setenv(key, old) })
	}
	os.Unsetenv(key)
}

// A service runs on a pty, so it has a terminal and has to be told what kind. Under the systemd
// unit the daemon has no TERM, and Accolade's --tui, added as a service, said "terminal entry
// not found: term not set" and exited.
func TestAServiceWithNoTermIsGivenOne(t *testing.T) {
	unsetenv(t, "TERM")
	unsetenv(t, "COLORTERM")
	p, err := Start(Service{Name: "tui", Command: "sh", Args: []string{"-c", `printf 'TERM=[%s] COLORTERM=[%s]\n' "$TERM" "$COLORTERM"`}}, StartOptions{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer p.Close()
	want := "TERM=[" + DefaultTERM + "] COLORTERM=[" + DefaultCOLORTERM + "]"
	waitFor(t, 5*time.Second, want, func() bool {
		out, _ := p.Output.Snapshot()
		return strings.Contains(string(out), want)
	})
}

// What the daemon has, and what the service says, win over the defaults - and an empty value is
// a choice, "no true colour here", not a gap to fill.
func TestTerminalDefaultsGiveWay(t *testing.T) {
	unsetenv(t, "TERM")
	unsetenv(t, "COLORTERM")
	env := serviceEnv(Service{Name: "a", Env: []string{"TERM=screen-256color", "COLORTERM="}}, StartOptions{})
	if got := lastValue(env, "TERM"); got != "screen-256color" {
		t.Errorf("TERM = %q, want the service's own", got)
	}
	if got, n := lastValue(env, "COLORTERM"), strings.Count(strings.Join(env, "\n"), "COLORTERM="); got != "" || n != 1 {
		t.Errorf("COLORTERM = %q in %d entries, want the service's empty one alone", got, n)
	}

	t.Setenv("TERM", "linux")
	t.Setenv("COLORTERM", "24bit")
	env = serviceEnv(Service{Name: "b"}, StartOptions{})
	if lastValue(env, "TERM") != "linux" || lastValue(env, "COLORTERM") != "24bit" {
		t.Errorf("the daemon's own TERM and COLORTERM were not kept: %q %q", lastValue(env, "TERM"), lastValue(env, "COLORTERM"))
	}
}
