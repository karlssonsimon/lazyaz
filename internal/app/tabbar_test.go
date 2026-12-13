package app

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/keymap"
)

func TestTabBarContextAndClickTargets(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	m.tabs = []Tab{
		{Kind: TabBlob, Model: pimSubTab{sub: azure.Subscription{Name: "dev"}}},
		{Kind: TabBlob, Model: pimSubTab{sub: azure.Subscription{Name: "本番"}}},
		{Kind: TabBlob, Label: "Azurite (local)"},
	}
	render := func(width int) string {
		return ansi.Strip(renderTabBar(m.tabs, 2, m.styles.TabBar, m.icons, width, ""))
	}
	wide := render(100)
	for i, label := range []string{"Blob · dev", "Blob · 本番", "Azurite (local)"} {
		pos := strings.Index(wide, label)
		if pos < 0 {
			t.Fatalf("missing %s in %q", label, wide)
		}
		x := ansi.StringWidth(wide[:pos])
		if got := tabIndexAtX(m.tabs, 2, m.icons, 100, x); got != i {
			t.Fatalf("click %d got %d want %d", x, got, i)
		}
	}
	for width := 1; width < 100; width++ {
		line := render(width)
		if ansi.StringWidth(line) != width {
			t.Fatalf("width %d: %q", width, line)
		}
		if width >= 4 && !strings.Contains(line, " 3 ") {
			t.Fatalf("missing active tab at %d: %q", width, line)
		}
	}
	if got := tabIndexAtX(m.tabs, 2, m.icons, 12, 1); got != 2 {
		t.Fatalf("expected active tab, got %d", got)
	}
}

func TestNumberedTabJumpRecordsDeparture(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	m.tabs = []Tab{{ID: 1, Model: pimSubTab{}}, {ID: 2, Model: pimSubTab{}}}
	m.width, m.height = 90, 24
	updated, _ := m.Update(tea.KeyPressMsg{Code: '2', Mod: tea.ModAlt})
	m = updated.(Model)
	if m.activeIdx != 1 || len(m.jumps) != 1 || m.jumps[0].tabID != 1 {
		t.Fatal("numbered jump did not record the starting tab")
	}
	m.jumpBack()
	if m.activeIdx != 0 {
		t.Fatal("jump back missed starting tab")
	}
	m.jumpForward()
	if m.activeIdx != 1 {
		t.Fatal("jump forward missed destination")
	}
}
