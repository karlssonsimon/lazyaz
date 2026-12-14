package ui

import (
	"testing"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
)

func TestMouseSelectionUsesVisibleColumns(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		width, x, y   int
		selection     TextSelection
		want          string
	}{
		{"scroll", "first\n0123456789", 4, 3, 1, TextSelection{StartCol: 1, EndCol: 2}, "45"},
		{"wide", "\x1b[34m界\x1b[0mabc", 8, 0, 0, TextSelection{StartCol: 2, EndCol: 3}, "ab"},
		{"second cell", "a界b", 8, 0, 0, TextSelection{StartCol: 2, EndCol: 2}, "界"},
		{"combining", "a\u0301b", 8, 0, 0, TextSelection{}, "a\u0301"},
		{"emoji", "👩‍💻abc", 8, 0, 0, TextSelection{EndCol: 1}, "👩‍💻"},
		{"reverse", "0123456789\nabcdefghij", 4, 3, 0, TextSelection{StartRow: 1, StartCol: 1, EndCol: 2}, "56\nde"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := viewport.New()
			v.SetWidth(tc.width)
			v.SetHeight(1 + max(tc.selection.StartRow, tc.selection.EndRow))
			v.SetContent(tc.content)
			v.SetXOffset(tc.x)
			v.SetYOffset(tc.y)
			s := tc.selection
			s.Active = true
			got, ok := s.HandleMouseRelease(tea.MouseReleaseMsg{}, v, ViewportRegion{})
			if !ok || got != tc.want || s.Active {
				t.Fatalf("got %q, want %q; active=%v", got, tc.want, s.Active)
			}
		})
	}
}
