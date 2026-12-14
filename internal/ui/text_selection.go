package ui

import (
	"strings"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/x/ansi"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// TextSelection tracks mouse-driven text selection inside a viewport.
// Embed this in app models that have a preview pane with selectable text.
type TextSelection struct {
	Active   bool
	StartRow int // viewport-relative row where drag started
	StartCol int // viewport-relative column where drag started
	EndRow   int // viewport-relative row of current drag position
	EndCol   int // viewport-relative column of current drag position
}

// ViewportRegion describes where a viewport sits on screen so mouse
// coordinates can be translated to viewport-relative positions.
type ViewportRegion struct {
	X      int // screen column of viewport's top-left content cell
	Y      int // screen row of viewport's top-left content cell
	Width  int
	Height int
}

// Reset clears the selection state.
func (s *TextSelection) Reset() {
	*s = TextSelection{}
}

// HandleMouseClick starts a new selection if the click is inside the region.
// Returns true if the click was inside the viewport.
func (s *TextSelection) HandleMouseClick(msg tea.MouseClickMsg, region ViewportRegion) bool {
	if msg.Button != tea.MouseLeft {
		return false
	}
	row, col, inside := screenToViewport(msg.X, msg.Y, region)
	if !inside {
		return false
	}
	s.Active = true
	s.StartRow = row
	s.StartCol = col
	s.EndRow = row
	s.EndCol = col
	return true
}

// HandleMouseMotion updates the selection end position during a drag.
// Returns true if the motion was inside the viewport and the selection updated.
func (s *TextSelection) HandleMouseMotion(msg tea.MouseMotionMsg, region ViewportRegion) bool {
	if !s.Active {
		return false
	}
	row, col, _ := screenToViewport(msg.X, msg.Y, region)
	// Clamp to viewport bounds.
	if row < 0 {
		row = 0
	}
	if row >= region.Height {
		row = region.Height - 1
	}
	if col < 0 {
		col = 0
	}
	if col >= region.Width {
		col = region.Width - 1
	}
	s.EndRow = row
	s.EndCol = col
	return true
}

// HandleMouseRelease finalises the selection and copies the selected text
// to the clipboard. Returns the copied text and true if text was copied.
func (s *TextSelection) HandleMouseRelease(msg tea.MouseReleaseMsg, vp viewport.Model, region ViewportRegion) (string, bool) {
	if !s.Active {
		return "", false
	}
	defer s.Reset()

	text := s.extractText(vp)
	if text == "" {
		return "", false
	}
	return text, true
}

// HighlightContent uses the already rendered viewport so dragging
// doesn't render the same syntax-highlighted document twice.
func (s *TextSelection) HighlightContent(content string, width int, highlight lipgloss.Style) string {
	if !s.Active {
		return content
	}
	first, _, last, _ := s.ordered()
	byRow := make(map[int][]ColumnRange)
	row := 0
	for line := range strings.SplitSeq(content, "\n") {
		if row > last {
			break
		}
		if row >= first {
			_, start, end := s.selectedColumns(ansi.Strip(line), row, width)
			byRow[row] = []ColumnRange{{Start: start, End: end, Style: highlight}}
		}
		row++
	}
	return HighlightLines(content, width, byRow)
}

// Mouse positions count terminal cells. Expand a partial hit on a
// wide glyph to the whole grapheme for both highlighting and copying.
func (s *TextSelection) selectedColumns(line string, row, width int) (string, int, int) {
	first, left, last, right := s.ordered()
	start, end := 0, width
	if row == first {
		start = left
	}
	if row == last {
		end = min(width, right+1)
	}
	col := 0
	from, to := 0, 0
	for i := 0; i < len(line) && col < end; {
		glyph, w := ansi.FirstGraphemeCluster(line[i:], ansi.GraphemeWidth)
		i += len(glyph)
		if col+w <= start {
			from = i
		} else if col < start {
			start = col
		}
		col += w
		to = i
	}
	return line[from:to], start, col
}

func (s *TextSelection) extractText(vp viewport.Model) string {
	first, _, last, _ := s.ordered()
	row := -vp.YOffset()
	var out strings.Builder
	// Work from the original lines to exclude viewport padding.
	for line := range strings.SplitSeq(vp.GetContent(), "\n") {
		if row > last {
			break
		}
		if row >= first {
			if row > first {
				out.WriteByte('\n')
			}
			visible := ansi.Cut(line, vp.XOffset(), vp.XOffset()+vp.Width())
			text, _, _ := s.selectedColumns(ansi.Strip(visible), row, vp.Width())
			out.WriteString(text)
		}
		row++
	}
	return out.String()
}

func (s *TextSelection) ordered() (startRow, startCol, endRow, endCol int) {
	sr, sc, er, ec := s.StartRow, s.StartCol, s.EndRow, s.EndCol
	if sr > er || (sr == er && sc > ec) {
		sr, sc, er, ec = er, ec, sr, sc
	}
	return sr, sc, er, ec
}

// screenToViewport converts screen coordinates to viewport-relative row/col.
func screenToViewport(screenX, screenY int, r ViewportRegion) (row, col int, inside bool) {
	col = screenX - r.X
	row = screenY - r.Y
	inside = col >= 0 && col < r.Width && row >= 0 && row < r.Height
	return row, col, inside
}

// WriteClipboard writes text to the system clipboard.
func WriteClipboard(text string) error {
	return clipboard.WriteAll(text)
}
