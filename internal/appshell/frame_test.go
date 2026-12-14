package appshell

import (
	"image/color"
	"testing"

	"github.com/karlssonsimon/lazyaz/internal/ui"
)

func TestEmbeddedFrameMatchesStandaloneCanvas(t *testing.T) {
	var m Model
	m.Width, m.Height = 12, 4
	m.Styles.Bg = color.Black
	lines := []string{"header", "界\x1b[31mred\x1b[0m", "short\nlong line that clips"}
	standalone := m.RenderFrame(lines...)
	m.EmbeddedMode = true
	embedded := ui.RenderCanvas("tabs\n"+m.RenderFrame(lines...), m.Width, m.Height+1, m.Styles.Bg)
	want := ui.RenderCanvas("tabs", m.Width, 1, m.Styles.Bg) + "\n" + standalone
	if embedded != want {
		t.Fatalf("embedded frame %q, want %q", embedded, want)
	}
}
