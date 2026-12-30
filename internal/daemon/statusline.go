package daemon

import (
	"fmt"
	"github.com/LaPingvino/gozellij/internal/ipc"
	"io"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/LaPingvino/gozellij/internal/status"
	"golang.org/x/term"
)

// lockedWriter serialises writes to the terminal.
//
// Two things draw there now - the service's output and the status line - and without this they
// interleave mid-escape-sequence, which is not a glitch but a corrupted screen: half a cursor
// movement followed by half a colour change is a sequence the terminal will happily obey.
//
// The lock keeps the status line out of the middle of one write. It cannot keep it out from
// between two, and the service's output arrives in frames cut wherever a pty read ended - so a
// frame can end inside an escape sequence and the next one finish it. seq follows the stream far
// enough to know when that is, so the status line can wait for the end (see between).
//
// guard keeps the service's bytes off the status row once a painter has reserved it, and erased
// is told, without blocking, when they have wiped the row instead. See regionGuard. rows is the
// terminal's height, asked on every write rather than remembered: after a resize the service is
// told its new size at once, and its redraw for a taller screen, clamped to the old height, would
// fold every row below it onto one. nil while nothing is reserved.
type lockedWriter struct {
	mu     sync.Mutex
	w      io.Writer
	seq    streamState
	guard  regionGuard
	erased chan<- struct{}
	rows   func() int
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rows != nil {
		l.guardRows(l.rows())
	} else {
		l.guard.bottom = 0
	}
	if l.guard.bottom == 0 && l.guard.idle() {
		l.seq.feed(p)
		return l.w.Write(p)
	}
	out, erased := l.guard.filter(p)
	l.seq.feed(out)
	if _, err := l.w.Write(out); err != nil {
		return 0, err
	}
	if erased {
		select {
		case l.erased <- struct{}{}:
		default:
		}
	}
	return len(p), nil
}

// guardRows sets the guard for a terminal of that many rows, the last of them the status row's.
// Called with l.mu held.
func (l *lockedWriter) guardRows(rows int) {
	if rows < 2 {
		l.guard.bottom = 0
		return
	}
	l.guard.bottom = rows - 1
}

// between runs f with the terminal to itself if the stream is between sequences, and reports
// whether it did. A tick that lands inside one has to wait: the terminal would take the status
// line's first ESC as the end of the half-read sequence and draw the rest of it as text - which a
// TUI that redraws only what changed then leaves on the screen.
//
// With force it runs f regardless, cancelling the sequence first with CAN: for a stream that has
// stopped inside one, whose end is not coming, so that the status line is not held up for ever.
func (l *lockedWriter) between(force bool, f func(io.Writer)) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seq.mid() {
		if !force {
			return false
		}
		_, _ = io.WriteString(l.w, "\x18")
		l.seq = streamState{}
		l.guard.reset()
	}
	f(l.w)
	return true
}

// midSequence reports whether the stream is inside a sequence now. A hint, for not doing work
// that between would refuse; between is what decides.
func (l *lockedWriter) midSequence() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seq.mid()
}

// streamState is how far into an escape sequence, or a UTF-8 character, a stream has got: the
// terminal's parser state, as far as anything written between two writes needs to know it.
type streamState struct {
	state uint8
	osc   bool // the string is an OSC, which BEL also ends
	utf8  int  // continuation bytes still to come
}

const (
	sGround uint8 = iota
	sEsc
	sEscInter // ESC and an intermediate byte, waiting for the final one: ESC ( B
	sCSI
	sStr // OSC, DCS, SOS, PM, APC: to BEL (OSC only) or ST
)

func (s *streamState) feed(p []byte) {
	for _, c := range p {
		if c == 0x18 || c == 0x1a {
			// CAN and SUB end any sequence, wherever they are.
			s.state, s.utf8 = sGround, 0
			continue
		}
		switch s.state {
		case sGround:
			if s.utf8 > 0 && c&0xc0 == 0x80 {
				s.utf8--
				continue
			}
			s.utf8 = 0
			switch {
			case c == 0x1b:
				s.state = sEsc
			case c >= 0xc2 && c <= 0xdf:
				s.utf8 = 1
			case c >= 0xe0 && c <= 0xef:
				s.utf8 = 2
			case c >= 0xf0 && c <= 0xf4:
				s.utf8 = 3
			}
		case sEsc:
			switch {
			case c == '[':
				s.state = sCSI
			case c == ']':
				s.state, s.osc = sStr, true
			case c == 'P' || c == 'X' || c == '^' || c == '_':
				s.state, s.osc = sStr, false
			case c >= 0x20 && c <= 0x2f:
				s.state = sEscInter
			case c < 0x20:
				// Another ESC starts again; any other control is carried out and the sequence
				// goes on.
			default:
				s.state = sGround
			}
		case sEscInter:
			switch {
			case c == 0x1b:
				s.state = sEsc
			case c >= 0x30 && c <= 0x7e:
				s.state = sGround
			}
		case sCSI:
			switch {
			case c == 0x1b:
				s.state = sEsc
			case c >= 0x40 && c <= 0x7e:
				s.state = sGround
			}
		case sStr:
			switch {
			case c == 0x07 && s.osc:
				s.state = sGround
			case c == 0x1b:
				// The ESC of ST - the backslash after it ends the sequence from sEsc - or one
				// that ends the string by starting something else.
				s.state = sEsc
			}
		}
	}
}

func (s *streamState) mid() bool { return s.state != sGround || s.utf8 > 0 }

// atomically runs f with the terminal to itself.
func (l *lockedWriter) atomically(f func(io.Writer)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f(l.w)
}

// statusPainter draws the status line at the bottom of the terminal.
//
// It works by reserving the last row with a scrolling region (DECSTBM): the service's output
// scrolls inside rows 1..n-1 and row n is ours. This needs no terminal emulator, which is the
// whole reason it is possible at all in a program that proxies bytes - but it is also the reason
// it needs help. A program can reset the region, set one of its own, or move to a row it was never
// told about, and for as long as only the repaint put things right, the line was typed over
// between two ticks. The service's bytes now pass a regionGuard on their way to the terminal,
// which keeps them inside the region; what it cannot keep out - a cleared screen, the alternate
// one - erases the line rather than drawing on it, and is repainted at once.
//
// What remains is the thing a terminal emulator fixes properly by owning the grid: a program
// drawn for another size (two attaches of different heights) keeps its rows, but its layout is
// still the other size's.
// statusQueryTimeout bounds one status query. See StatusContext.
const statusQueryTimeout = 1500 * time.Millisecond

type statusPainter struct {
	out *lockedWriter
	// sizeOf overrides how the terminal's size is read. Only tests set it, and they set it to
	// check the invariant that matters here: that the size is read while the terminal lock is
	// held, so the sequence built from it cannot describe a screen that has since been resized.
	sizeOf func() (cols, rows int)
	in     *os.File
	// fd is in's descriptor, taken once: the painter runs beside the keyboard reader, and
	// File.Fd during its Read is a data race.
	fd   int
	cfg  status.Config
	info func() status.Context

	stop chan struct{}
	done chan struct{}
	once sync.Once
	// retrying is set while a paint that had to wait is scheduled, and waits counts the waits
	// since the last paint. See later.
	retrying atomic.Bool
	waits    atomic.Int32
	// erased hears from the writer when the service's output has wiped the status row - a
	// cleared screen, the alternate one - and mending is set while the repaint for it waits.
	erased  chan struct{}
	mending atomic.Bool

	// mu guards the message, which is written by whoever has something to say and read by the
	// painting goroutine.
	mu sync.Mutex
	// message is the last thing this attach had to tell the user, and said is when. Until this
	// existed the byte pipe could not say anything at all: every message went to standard error,
	// where the service's next repaint wrote over it. Three of them - a service exiting, a
	// keystroke going nowhere in a read-only attach, and the first-run greeting - were written
	// to a screen that erased them before anybody could read them.
	message string
	said    time.Time
}

// Say puts a line on the status row for a few seconds.
//
// The rendered screen has had this since it existed; this is the byte pipe catching up. Same
// linger, because it is the same question - long enough to read, short enough not to hide the
// thing it is drawn on.
func (p *statusPainter) Say(msg string) {
	if p == nil || msg == "" {
		return
	}
	// Nowhere to draw it? Then say it the old way. A painter exists as soon as standard input is
	// a terminal, but it refuses to draw on one whose size it cannot learn - and `script` makes
	// exactly that kind of pty when its own output is a pipe. Routing messages here without this
	// did not move them, it deleted them: the acceptance suite caught it as an attached client
	// that no longer reported reattaching after an upgrade.
	if cols, _ := p.size(); cols == 0 || p.cfg.Where != status.Bottom {
		sayToStderr(msg)
		return
	}
	p.mu.Lock()
	p.message, p.said = msg, time.Now()
	p.mu.Unlock()
	p.Repaint()
}

// newStatusPainter starts painting, or returns nil when there is nothing to paint on.
func newStatusPainter(out *lockedWriter, in *os.File, cfg status.Config, info func() status.Context) *statusPainter {
	if cfg.Where != status.Bottom && cfg.Where != status.Title {
		return nil
	}
	if !term.IsTerminal(int(in.Fd())) {
		// No terminal, no status line. A pipe gets the service's bytes and nothing of ours.
		return nil
	}
	p := &statusPainter{
		out:    out,
		in:     in,
		fd:     int(in.Fd()),
		cfg:    cfg,
		info:   info,
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
		erased: make(chan struct{}, 1),
	}
	out.atomically(func(io.Writer) { out.erased = p.erased })
	// Before the goroutine, not inside it. The replay of the service's screen begins as soon as
	// the attach request is answered, and "the painter usually wins that race" is not an
	// ordering. (This was claimed once in a commit message while the call was still the first
	// line of run(), because the edit had silently not matched. Hence the test for it.)
	p.reserve()

	go p.run()
	return p
}

// Reserved is how many rows of the terminal belong to the status line rather than to the service.
//
// The service must be told a screen that many rows shorter, and that is not a nicety. A program
// that believes it owns the last row will draw on it: less puts its prompt there, vim puts its
// command line there, and both were being overwritten by the next tick - the `:` vanishing from
// under the user's fingers two seconds after they typed it. Telling the service the truth about
// how much screen it has is what stops the collision; re-asserting our region afterwards only
// fights over the wreckage.
//
// It also keeps the cursor inside the scrolling region, which is what makes the save-and-restore
// in paint safe at all.
func (p *statusPainter) Reserved() int {
	if p == nil || p.cfg.Where != status.Bottom {
		return 0
	}
	return 1
}

func (p *statusPainter) run() {
	defer close(p.done)

	tick := time.NewTicker(p.cfg.Every)
	defer tick.Stop()

	// A resize moves the row the line lives on, and most terminals reset the margins when they
	// resize - so without this the line sits at the old row, in a terminal with no reserved
	// region, until the next tick happens to notice.
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	p.paint()
	for {
		select {
		case <-tick.C:
			p.paint()
		case <-winch:
			p.reserve()
			p.paint()
		case <-p.erased:
			p.mend()
		case <-p.stop:
			p.clear()
			return
		}
	}
}

// closeWait bounds how long detaching waits for the painter to notice.
//
// A paint can only be as slow as one status query, which is bounded - but "bounded" is not
// "instant", and nothing about letting go of a terminal should wait on a daemon that has stopped
// answering. If the painter has not finished by then, the terminal is put back from here instead;
// the painter's own clear afterwards is the same sequence again, which costs nothing.
const closeWait = statusQueryTimeout + time.Second

// Close stops painting and puts the terminal back.
func (p *statusPainter) Close() {
	if p == nil {
		return
	}
	p.once.Do(func() { close(p.stop) })
	select {
	case <-p.done:
	case <-time.After(closeWait):
		p.clear()
	}
}

// Repaint draws immediately, for when something has changed that a tick should not have to wait
// for - switching service, most obviously.
func (p *statusPainter) Repaint() {
	if p == nil {
		return
	}
	// Not after Close. Painting again would re-assert the scrolling region that Close just
	// released, and leave the terminal short by a row for whatever runs next - which is the
	// state a detach is supposed to get you out of.
	select {
	case <-p.stop:
		return
	default:
	}
	p.paint()
}

func (p *statusPainter) size() (cols, rows int) {
	if p.sizeOf != nil {
		return p.sizeOf()
	}
	c, r, err := term.GetSize(p.fd)
	if err != nil || c <= 0 || r <= 1 {
		return 0, 0
	}
	return c, r
}

// reserve sets the scrolling region up once, before anything else is drawn.
//
// It also puts the cursor inside the region, and that is the point. Whatever was on the terminal
// before the attach - a shell prompt at the bottom of the screen, most likely - may have left the
// cursor on the last row, which is about to be outside the region. A cursor below the bottom
// margin does not scroll on a line feed, so the screen simply stops moving: the user types and
// nothing happens, which reads as a hang rather than as a bug. Measured on a real terminal: three
// commands typed, nothing shown, the rows never moved.
//
// This runs before the service's output is replayed, so moving the cursor costs nothing.
func (p *statusPainter) reserve() {
	if p.cfg.Where != status.Bottom {
		return
	}
	// The guard first, and whether or not the region can be set now: the service's next bytes
	// must be kept to the terminal's size even if they arrive before the region does.
	p.out.atomically(func(io.Writer) {
		p.out.rows = func() int { _, rows := p.size(); return rows }
	})
	// The size is read inside the lock, with the write that uses it.
	//
	// Read outside, it can be stale by the time the sequence built from it reaches the terminal:
	// a SIGWINCH in that gap - which is exactly what splitting a window delivers - means a
	// scrolling region is set for a screen that no longer exists. Holding the lock does not stop
	// the terminal being resized, but it does stop the gap being wide enough to matter, and it
	// costs one ioctl on a path that already writes to the terminal.
	//
	// Only between sequences, like paint. Skipped inside one rather than waited for: on a resize
	// the paint after it sets the region again, and at the start nothing has been written yet.
	p.out.between(false, func(w io.Writer) {
		_, rows := p.size()
		if rows < 2 {
			return
		}
		// Make room before taking the row, rather than landing on whatever is there.
		//
		// Reserving the bottom row and then putting the cursor on the row above it meant that on
		// a full screen - a terminal you have been using, which is the ordinary case - the cursor
		// landed on the last line of your content and the replayed prompt printed over it.
		// Measured: `o$ : LINEHEAD-42; /tm` became `[joop@host ~]$ p`, and the original was in
		// neither the screen nor the scrollback. It was simply gone.
		//
		// Two line-scrolls instead: the content moves up two rows, which is what would have
		// happened if the shell had printed two more lines, so it goes to scrollback rather than
		// nowhere. That leaves the last row free for the status line and the one above it free
		// for whatever the service replays.
		fmt.Fprintf(w, "\x1b[2S\x1b[1;%dr\x1b[%d;1H", rows-1, rows-1)
	})
}

func (p *statusPainter) paint() {
	// The status query runs before the size is known, and on a terminal whose size cannot be
	// learned its answer is thrown away. That is a bounded query per tick on a pty that no
	// status line can be drawn on at all - accepted rather than hidden, because avoiding it
	// needs a size read outside the lock, and an unlocked size read is the defect this whole
	// arrangement exists to prevent.
	//
	// Not while the stream is inside a sequence: the paint would have to wait anyway, and the
	// query is a connection to the daemon - asked on every retry, that was fifty a second for as
	// long as a stream stayed stopped inside one.
	force := p.waits.Load() >= statusWaits
	if !force && p.out.midSequence() {
		p.later()
		return
	}
	ctx := p.info()
	ctx.Prefix = p.cfg.Prefix

	if p.cfg.Where == status.Title {
		// OSC 2. Nothing can draw over a title bar, which is the whole appeal; the cost is that
		// you only see it if your terminal shows one.
		if !p.out.between(force, func(w io.Writer) {
			// The size is not used to build this sequence - a title has no width - but it is
			// still asked for, because this file's rule is that nothing draws on a terminal
			// whose size cannot be learned. Say() says so at the top and routes to stderr
			// instead; `script` makes exactly that kind of pty when its output is a pipe.
			// Moving the size read under the lock briefly lost this, silently.
			if cols, _ := p.size(); cols == 0 {
				return
			}
			fmt.Fprintf(w, "\x1b]2;%s\x07", status.Render(ctx, p.cfg.Left, p.cfg.Right, 0))
		}) {
			p.later()
		} else {
			p.waits.Store(0)
		}
		return
	}

	p.mu.Lock()
	msg, said := p.message, p.said
	p.mu.Unlock()

	if !p.out.between(force, func(w io.Writer) {
		// The size is read here, under the lock, for the reason given in reserve - and the line
		// is rendered from it here too, because the width it is trimmed to has to be the width
		// of the screen it is about to be written to. Only p.info() stays outside: it can be
		// slow, and it is the one part that does not depend on the size.
		cols, rows := p.size()
		if cols == 0 || rows < 2 {
			return
		}
		bar := func(width int) string { return status.Render(ctx, p.cfg.Left, p.cfg.Right, width) }
		line := bar(cols)
		if msg != "" && time.Since(said) < messageLinger {
			line = withMessage(bar, msg, cols)
		}
		// Save the cursor, re-assert the region (a full-screen program that has exited will have
		// reset it), go to the last row, draw, and put the cursor back. The service never sees
		// any of this: it is written to the terminal, not to the pty.
		fmt.Fprintf(w, "\x1b7\x1b[1;%dr\x1b[%d;1H\x1b[2K\x1b[7m%s\x1b[0m\x1b8", rows-1, rows, line)
	}) {
		p.later()
	} else {
		p.waits.Store(0)
	}
}

// statusRetry is how soon a paint that had to wait for the end of a sequence tries again. The
// rest of a sequence cut between two frames is in the very next one.
const statusRetry = 20 * time.Millisecond

// statusWaits is how many times a paint waits before deciding the end is not coming - a program
// stopped, or killed, halfway through writing one - and cancels the sequence to paint anyway.
// Half a second: far longer than the gap between two frames of one write, and short enough that
// the status line does not freeze.
const statusWaits = 25

// mendDelay is how long a repaint for an erased status row waits. Long enough for the program
// that cleared the screen to draw the rest of its frame - the bar drawn into the middle of it would
// only be cleared again - and a bound on how often a program that clears on every frame can ask
// for a status query.
const mendDelay = 100 * time.Millisecond

// mend paints again soon, once, because the service's output has erased the status row.
func (p *statusPainter) mend() {
	if p.mending.Swap(true) {
		return
	}
	time.AfterFunc(mendDelay, func() {
		p.mending.Store(false)
		p.Repaint()
	})
}

// later paints again shortly, once: see lockedWriter.between.
func (p *statusPainter) later() {
	if p.retrying.Swap(true) {
		return
	}
	p.waits.Add(1)
	time.AfterFunc(statusRetry, func() {
		p.retrying.Store(false)
		p.Repaint()
	})
}

// clear releases the reserved row and puts the scrolling region back to the whole screen.
func (p *statusPainter) clear() {
	if p.cfg.Where == status.Title {
		p.out.atomically(func(w io.Writer) { fmt.Fprint(w, "\x1b]2;\x07") })
		return
	}
	p.out.atomically(func(w io.Writer) {
		// The row is given back, so the service's output goes through as it is again.
		p.out.rows, p.out.guard.bottom = nil, 0
		_, rows := p.size()
		if rows == 0 {
			return
		}
		if p.out.seq.mid() {
			// Leaving for good, so there is no end of the sequence to wait for: CAN cancels it,
			// or the terminal takes this as its end and the shell that comes back finds the
			// rest of it on the screen.
			_, _ = io.WriteString(w, "\x18")
			p.out.seq = streamState{}
			p.out.guard.reset()
		}
		// The region reset goes *inside* the save and restore. DECSTBM homes the cursor like
		// any other DECSTBM, so resetting after the restore undid it: every detach put the
		// cursor at the top of the screen, and the next shell prompt printed over whatever was
		// already there. Measured on a real terminal, row 24 to row 1.
		fmt.Fprintf(w, "\x1b7\x1b[%d;1H\x1b[2K\x1b[r\x1b8", rows)
	})
}

// StatusContext gathers what only the daemon knows, for the widgets that need it.
//
// On a fresh connection each time rather than a held one: the status line is a bystander, and a
// bystander that keeps a connection open across a daemon upgrade would be one more thing to
// reconnect. A local socket round trip every couple of seconds is not the expensive part of
// anything.
func StatusContext(socket, service string) status.Context {
	ctx := status.Context{Service: service, StateDir: StateDir()}

	c, err := Dial(socket)
	if err != nil {
		// The daemon is being replaced, most likely. The host widgets still work, so draw what
		// can be drawn rather than blanking the line.
		return ctx
	}
	defer c.Close()

	// A short deadline, not the ordinary thirty second one. This runs on the painter's goroutine
	// and Close waits for that goroutine, so a daemon that has stopped answering would turn
	// detaching into a wait. A status line is a bystander: if it cannot get an answer promptly it
	// should draw what it has and try again on the next tick.
	//
	// Through ListWithin rather than by setting a deadline and then calling List: Call replaces
	// the connection's deadline with its own, so the first version of this was bounded at thirty
	// seconds while saying one and a half in a comment and in a commit message. Measured at
	// 30.11s against a socket that accepted and never answered.
	list, err := c.ListWithin(statusQueryTimeout)
	if err != nil {
		return ctx
	}

	names := make([]string, 0, len(list.Services))
	ordered := append([]ipc.StatusReply(nil), list.Services...)
	TabOrder(ordered)
	for _, svc := range ordered {
		names = append(names, svc.Service)
		ctx.LogBytes += svc.LogBytes
		if svc.State == "running" {
			ctx.Running++
		}
		if svc.Service == service {
			ctx.Viewers = svc.Viewers
		}
	}
	ctx.Services = len(names)

	for i, n := range names {
		if n == service {
			ctx.Position = i + 1
			break
		}
	}
	ctx.Of = len(names)
	ctx.Names = names
	return ctx
}
