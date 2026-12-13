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

func (t Tab) contextLabel() string {
	if t.Label != "" {
		return t.Label
	}
	name := t.Kind.String()
	if child, ok := t.Model.(subscriptionTab); ok {
		if sub, ok := child.CurrentSubscription(); ok {
			return name + " · " + ui.SubscriptionDisplayName(sub)
		}
	}
	return name
}

type tabCell struct {
	index, width       int
	number, icon, name string
}

// Drawing and mouse hit testing must agree on which tabs fit. Prefer
// subscription names for repeated explorers, then compact the labels
// before scrolling the active tab into view.
func tabCells(tabs []Tab, active int, icons ui.Icons, width int) []tabCell {
	if len(tabs) == 0 {
		return nil
	}
	counts := map[TabKind]int{}
	for _, t := range tabs {
		if t.Label == "" {
			counts[t.Kind]++
		}
	}
	cells := make([]tabCell, len(tabs))
	total := (len(tabs) - 1) * len(tabGap)
	for i, t := range tabs {
		name := t.Kind.String()
		if t.Label != "" || counts[t.Kind] > 1 {
			name = t.contextLabel()
		}
		c := tabCell{index: i, number: fmt.Sprintf(" %d ", i+1), icon: t.Kind.Icon(icons), name: name}
		c.width = len(c.number) + ansi.StringWidth(c.icon) + ansi.StringWidth(name) + 2
		total += c.width
		cells[i] = c
	}
	if width <= 0 || total <= width {
		return cells
	}
	for i, t := range tabs {
		if t.Label == "" && counts[t.Kind] > 1 {
			c := &cells[i]
			short := t.Kind.String()
			c.width -= ansi.StringWidth(c.name) - ansi.StringWidth(short)
			c.name = short
		}
	}
	active = max(0, min(active, len(cells)-1))
	first, last := active, active+1
	used := cells[active].width
	for first > 0 && used+len(tabGap)+cells[first-1].width <= width {
		first--
		used += len(tabGap) + cells[first].width
	}
	for last < len(cells) && used+len(tabGap)+cells[last].width <= width {
		used += len(tabGap) + cells[last].width
		last++
	}
	return cells[first:last]
}

// renderTabBar paints a single-line bar:
//
//	1 ▦ Dashboard    2 ▲ Blob    3 ⌬ Key Vault         ↑ v0.36.0 available
//
// Active tab is marked by a selBg-highlighted card + bold name +
// accent-colored icon. Inactive tabs sit muted on the bar bg. hint is
// app-level status pinned to the right end; it is dropped when the bar
// is too narrow to hold it clear of the tabs.
func renderTabBar(tabs []Tab, activeIdx int, tabStyles ui.TabBarStyles, icons ui.Icons, width int, hint string) string {
	cells := tabCells(tabs, activeIdx, icons, width)
	parts := make([]string, 0, 2*len(cells))
	gap := tabStyles.Sep.Render(tabGap)
	for i, c := range cells {
		number, icon, name := c.number, c.icon, c.name
		var rendered string
		if c.index == activeIdx {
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

	line := strings.Join(parts, "")
	if width > 0 && len(cells) == 1 && cells[0].width > width {
		line = ansi.Truncate(line, width, "…")
	}
	return padTabBar(line, tabStyles, width, hint)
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
func tabIndexAtX(tabs []Tab, active int, icons ui.Icons, width, x int) int {
	if x < 0 || x >= width {
		return -1
	}
	for _, c := range tabCells(tabs, active, icons, width) {
		if x < c.width {
			return c.index
		}
		x -= c.width + len(tabGap)
		if x < 0 {
			return -1
		}
	}
	return -1
}
