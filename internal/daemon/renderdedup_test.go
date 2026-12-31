package daemon

import (
	"bytes"
	"testing"

	"github.com/LaPingvino/gozellij/internal/vt/grid"
	"github.com/LaPingvino/gozellij/internal/vt/layout"
)

func TestRenderedScreenSkipsIdenticalRepaints(t *testing.T) {
	out := &bytes.Buffer{}
	s := newRenderedScreen(out, 20, 4, 0, nil)
	p := &livePane{
		service: "agy",
		term:    grid.New(20, 4),
		rect:    layout.Rect{Cols: 20, Rows: 4},
	}
	_, _ = p.term.Write([]byte("hello"))

	if err := s.PaintPanes([]layoutPane{p}, 0); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		t.Fatal("first paint wrote nothing")
	}
	out.Reset()

	// Identical frame writes nothing.
	if err := s.PaintPanes([]layoutPane{p}, 0); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("identical repaint wrote %d bytes, want 0", out.Len())
	}

	// Forget clears the cache so the next paint writes again.
	s.Forget()
	if err := s.PaintPanes([]layoutPane{p}, 0); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		t.Fatal("paint after Forget wrote nothing")
	}
}
