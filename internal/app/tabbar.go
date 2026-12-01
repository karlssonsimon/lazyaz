package app

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/karlssonsimon/lazyaz/internal/ui"
)

const (
	tabGap       = "    " // four spaces between tabs
	tabBarHeight = 1
)

// renderTabBar paints a single-line bar:
//
//	1 ▦ Dashboard    2 ▲ Blob    3 ⌬ Key Vault         ↑ v0.36.0 available
//
// Active tab is marked by a selBg-highlighted card + bold name +
// accent-colored icon. Inactive tabs sit muted on the bar bg. hint is
// app-level status pinned to the right end; it is dropped when the bar
// is too narrow to hold it clear of the tabs.
func renderTabBar(tabs []Tab, activeIdx int, tabStyles ui.TabBarStyles, icons ui.Icons, width int, hint string) string {
	if len(tabs) == 0 {
		return padTabBar("", tabStyles, width, hint)
	}

	kindCount := map[TabKind]int{}
	for _, t := range tabs {
		if t.Label != "" {
			continue
		}
		kindCount[t.Kind]++
	}
	kindSeq := map[TabKind]int{}

	parts := make([]string, 0, 2*len(tabs))
	gap := tabStyles.Sep.Render(tabGap)
	for i, t := range tabs {
		var name string
		if t.Label != "" {
			name = t.Label
		} else {
			kindSeq[t.Kind]++
			name = t.Kind.String()
			if kindCount[t.Kind] > 1 {
				name = fmt.Sprintf("%s %d", name, kindSeq[t.Kind])
			}
		}
		number := fmt.Sprintf(" %d ", i+1)
		icon := t.Kind.Icon(icons)

		var rendered string
		if i == activeIdx {
			rendered = tabStyles.ActiveNumber.Render(number) +
				tabStyles.ActiveIcon.Render(icon) +
				tabStyles.Active.Render(" "+name+" ")
		} else {
			rendered = tabStyles.Number.Render(number) +
				tabStyles.InactiveIcon.Render(icon) +
				tabStyles.Inactive.Render(" "+name+" ")
		}
		if i > 0 {
			parts = append(parts, gap)
		}
		parts = append(parts, rendered)
	}

	return padTabBar(strings.Join(parts, ""), tabStyles, width, hint)
}

const (
	// tabHintGap is the least blank space between the last tab and the hint.
	tabHintGap = 2
	// tabHintMargin keeps the hint off the terminal's right edge.
	tabHintMargin = 1
)

// padTabBar fills line out to width with the bar background, placing
// hint at the right end when it fits.
func padTabBar(line string, tabStyles ui.TabBarStyles, width int, hint string) string {
	free := width - ansi.StringWidth(line)
	if free <= 0 {
		return line
	}
	hintWidth := ansi.StringWidth(hint)
	if hint == "" || free < tabHintGap+hintWidth+tabHintMargin {
		return line + tabStyles.Bar.Render(strings.Repeat(" ", free))
	}
	return line +
		tabStyles.Bar.Render(strings.Repeat(" ", free-hintWidth-tabHintMargin)) +
		tabStyles.Hint.Render(hint) +
		tabStyles.Bar.Render(strings.Repeat(" ", tabHintMargin))
}

// tabIndexAtX returns the tab index for a click at screen column x,
// or -1 if the click doesn't land on any tab label.
func tabIndexAtX(tabs []Tab, activeIdx int, tabStyles ui.TabBarStyles, icons ui.Icons, x int) int {
	if len(tabs) == 0 {
		return -1
	}

	kindCount := map[TabKind]int{}
	for _, t := range tabs {
		if t.Label != "" {
			continue
		}
		kindCount[t.Kind]++
	}
	kindSeq := map[TabKind]int{}

	cursor := 0
	for i, t := range tabs {
		var name string
		if t.Label != "" {
			name = t.Label
		} else {
			kindSeq[t.Kind]++
			name = t.Kind.String()
			if kindCount[t.Kind] > 1 {
				name = fmt.Sprintf("%s %d", name, kindSeq[t.Kind])
			}
		}
		number := fmt.Sprintf(" %d ", i+1)
		icon := t.Kind.Icon(icons)
		labelText := icon + " " + name + " "
		w := ansi.StringWidth(number) + ansi.StringWidth(labelText)
		if x >= cursor && x < cursor+w {
			return i
		}
		cursor += w
		if i < len(tabs)-1 {
			cursor += ansi.StringWidth(tabGap)
		}
	}
	return -1
}
