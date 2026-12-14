package ui

import (
	"testing"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
)

type navItem string

func (n navItem) FilterValue() string { return string(n) }
func (n navItem) Title() string       { return string(n) }
func (n navItem) Description() string { return "" }

func navItems(names ...string) []list.Item {
	items := make([]list.Item, len(names))
	for i, n := range names {
		items[i] = navItem(n)
	}
	return items
}

// Repro: user presses "/" (Filtering, empty query), then a background
// refresh replaces the items via SetItemsPreserveKey.
func TestSetItemsPreserveKeyDuringEmptyFiltering(t *testing.T) {
	l := NewList(navItems("alpha", "beta"), list.NewDefaultDelegate(), 40, 20)
	l.SetFilteringEnabled(true)

	m2, _ := l.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	l = m2
	if l.FilterState() != list.Filtering {
		t.Fatalf("expected Filtering after /, got %v", l.FilterState())
	}
	if got := len(l.VisibleItems()); got != 2 {
		t.Fatalf("empty filter should show all: got %d", got)
	}

	SetItemsPreserveKey(&l, navItems("alpha", "beta", "gamma"), func(it list.Item) string { return string(it.(navItem)) })

	if got := len(l.VisibleItems()); got != 3 {
		t.Fatalf("after refresh during empty Filtering: %d visible, want 3", got)
	}
}

func TestFilterEditingSurvivesTypingAndRefresh(t *testing.T) {
	l := NewList(navItems("界beta", "alpha"), list.NewDefaultDelegate(), 40, 20)
	l.Filter = ListFilter
	l.SetFilterText("界ta")
	l.SetFilterState(list.Filtering)
	l.FilterInput.SetCursor(1)
	UpdateListSyncFilter(&l, tea.KeyPressMsg{Code: 'b', Text: "b"})
	if l.FilterValue() != "界bta" || l.FilterInput.Position() != 2 {
		t.Errorf("after typing: %q at %d", l.FilterValue(), l.FilterInput.Position())
	}
	l.FilterInput.SetCursor(2)
	SetItemsPreserveKey(&l, navItems("alpha", "界beta"), func(it list.Item) string { return it.FilterValue() })
	if l.FilterInput.Position() != 2 {
		t.Errorf("refresh moved caret to %d", l.FilterInput.Position())
	}
	UpdateListSyncFilter(&l, tea.KeyPressMsg{Code: 'e', Text: "e"})
	if l.FilterValue() != "界beta" || len(l.VisibleItems()) != 1 {
		t.Errorf("after refresh: %q, %d hits", l.FilterValue(), len(l.VisibleItems()))
	}
}

func TestBlankFilterStaysClearedAfterRefresh(t *testing.T) {
	l := NewList(navItems("one", "two"), list.NewDefaultDelegate(), 40, 20)
	l.SetFilterText(" ")
	l.SetFilterState(list.Filtering)
	ApplyFilterState(&l)
	SetItemsPreserveKey(&l, navItems("one", "two", "three"), func(it list.Item) string { return it.FilterValue() })
	if l.FilterState() != list.Unfiltered || l.FilterValue() != "" || len(l.VisibleItems()) != 3 {
		t.Fatalf("blank filter returned after refresh: %q, %d rows", l.FilterValue(), len(l.VisibleItems()))
	}
}

func TestClearAppliedFilterPreservesDuplicateRow(t *testing.T) {
	l := NewList(navItems("first", "same", "middle", "same"), list.NewDefaultDelegate(), 40, 20)
	l.SetFilterText("same")
	l.Select(1)
	if !l.ClearAppliedFilter() || l.Index() != 3 || l.ClearAppliedFilter() {
		t.Fatalf("expected second duplicate at index 3, got %d", l.Index())
	}
	l.SetFilterText("missing")
	if !l.ClearAppliedFilter() || l.Index() != 0 {
		t.Fatal("empty results should return to first row")
	}
}
