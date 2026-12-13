package blobapp

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure/blob"
	"github.com/karlssonsimon/lazyaz/internal/keymap"
	"github.com/karlssonsimon/lazyaz/internal/ui"
	"github.com/karlssonsimon/lazyaz/internal/vim"

	tea "charm.land/bubbletea/v2"
)

func (m *Model) clearBlobSelectionState() {
	m.visual.Stop()
	m.refreshBlobSelectionDisplay()
	if m.marked.Items() == nil {
		m.marked = vim.NewMarkSet()
		return
	}
	m.marked.Clear()
}

func (m *Model) resetBlobLoadState() {
	if m.Loading {
		m.ClearLoading()
		m.DismissSpinner(m.LoadingSpinnerID)
	}
	m.blobLoadAll = false
	m.clearFilter()
}

func (m *Model) refreshItems() {
	entries := m.displayBlobs()
	// blobsPane is rightmost only when no child column is rendered;
	// the layout always reserves the preview slot so RightRule=true.
	w := ui.MillerColumnContentWidth(ui.MillerColumnFrame{
		Width:     m.paneWidths[blobsPane],
		RightRule: m.paneWidths[previewPane] > 0,
	})
	m.refreshItemsWithWidth(entries, w)
}

func (m *Model) refreshItemsWithWidth(entries []blob.BlobEntry, w int) {
	// SetItemsPreserveKey bumps the list's visible version, which is
	// what invalidates the visual anchor's cached index.
	ui.SetItemsPreserveKey(&m.blobsList, blobsToItems(entries, m.prefix, w), blobItemKey)
	m.refreshBlobSelectionDisplay()
}

// installBlobDelegate (re)builds the custom mark/visual delegate on the
// blobs list. Only needed when styles change — selection updates flow
// through the shared mark map and visual-range pointer, so the delegate
// itself never has to be re-set for them.
func (m *Model) installBlobDelegate() {
	d := ui.NewMarkDelegate(m.Styles.Delegate, m.Styles, blobMarkKey)
	d.Marked = m.marked.Items()
	d.VisualRange = m.visualRangeDisplay
	m.blobsList.SetDelegate(d)
}

// refreshBlobSelectionDisplay recomputes the visual range the delegate
// renders. It runs on every cursor move in visual mode, so it must not
// walk the list or touch the bubbles list model (SetDelegate recomputes
// pagination over all visible items).
func (m *Model) refreshBlobSelectionDisplay() {
	lo, hi, ok := m.visualRange()
	if !ok {
		lo, hi = 0, -1
	}
	m.visualRangeDisplay[0], m.visualRangeDisplay[1] = lo, hi
}

// sortOverlayState manages the sort picker popup.
type sortOverlayState struct {
	ui.SearchableOverlay[sortOption]
}

type sortOption struct {
	label string
	field blobSortField
	desc  bool
}

var sortOptions = []sortOption{
	{"1  Default", blobSortNone, false},
	{"2  Name ascending", blobSortName, false},
	{"3  Name descending", blobSortName, true},
	{"4  Size ascending", blobSortSize, false},
	{"5  Size descending", blobSortSize, true},
	{"6  Date ascending", blobSortDate, false},
	{"7  Date descending", blobSortDate, true},
}

func (s *sortOverlayState) open(currentField blobSortField, currentDesc bool) {
	s.Open(sortOptions, func(o sortOption) string { return o.label })
	for i, opt := range sortOptions {
		if opt.field == currentField && opt.desc == currentDesc {
			s.CursorIdx = i
			break
		}
	}
}

// handleKey processes a key press in the sort overlay. Returns true if
// a sort was applied (the caller should update the sort fields).
func (s *sortOverlayState) handleKey(key string, km keymap.Keymap) (applied bool, field blobSortField, desc bool) {
	switch {
	case km.ThemeUp.Matches(key):
		s.Move(-1)
		return false, blobSortNone, false
	case km.ThemeDown.Matches(key):
		s.Move(1)
		return false, blobSortNone, false
	case km.ThemeApply.Matches(key):
		if opt, ok := s.Selected(); ok {
			s.Close()
			return true, opt.field, opt.desc
		}
		return false, blobSortNone, false
	case km.ThemeCancel.Matches(key):
		s.Cancel()
		return false, blobSortNone, false
	case key == "ctrl+v":
		if text := ui.ReadClipboard(); text != "" {
			s.TypeText(text)
		}
		return false, blobSortNone, false
	}
	s.HandleQueryKey(key)
	return false, blobSortNone, false
}

func blobSortLabel(field blobSortField, desc bool) string {
	if field == blobSortNone {
		return "default"
	}
	dir := "ascending"
	if desc {
		dir = "descending"
	}
	switch field {
	case blobSortName:
		return "Name " + dir
	case blobSortSize:
		return "Size " + dir
	case blobSortDate:
		return "Date " + dir
	default:
		return "default"
	}
}

func (m Model) toggleBlobLoadAllMode() (Model, tea.Cmd) {
	if !m.hasContainer {
		m.Notify(appshell.LevelInfo, "Open a container before loading blobs")
		return m, nil
	}

	savedPrefix := m.filter.prefixQuery
	m.clearFilter()
	// The continuation marker belongs to the limited hierarchy view;
	// mode switches invalidate it (the refetch repopulates it).
	m.blobNextMarker = ""

	if m.blobLoadAll {
		// Switching back to hierarchy mode.
		m.blobLoadAll = false

		if cached, ok := m.cache.blobs.Get(blobsCacheKey(m.CurrentSub.ID, m.currentAccount.Name, m.containerName, m.prefix, false)); ok {
			m.blobs = cached
			m.blobsList.Title = fmt.Sprintf("Blobs (%d)", len(cached))
			m.refreshItems()
		}

		m.StartLoading(blobsPane, fmt.Sprintf("Loading up to %d entries under %q", defaultHierarchyBlobLoadLimit, displayPrefix(m.prefix)))
		return m, tea.Batch(m.Spinner.Tick, fetchHierarchyBlobsCmd(m.service, m.cache.blobs, m.currentAccount, m.containerName, m.prefix, defaultHierarchyBlobLoadLimit, m.blobs))
	}

	// Switching to load-all mode.
	m.blobLoadAll = true

	if savedPrefix != "" {
		// Prefix was active — load all blobs under that prefix.
		// Keep showing current data while the fetch runs.
		effectivePrefix := blobSearchPrefix(m.prefix, savedPrefix)
		m.StartLoading(blobsPane, fmt.Sprintf("Loading all blobs under %q", effectivePrefix))
		return m, tea.Batch(m.Spinner.Tick,
			fetchAllBlobsWithPrefixCmd(m.service, m.currentAccount, m.containerName, m.prefix, savedPrefix))
	}

	if cached, ok := m.cache.blobs.Get(blobsCacheKey(m.CurrentSub.ID, m.currentAccount.Name, m.containerName, m.prefix, true)); ok {
		m.blobs = cached
		m.blobsList.Title = fmt.Sprintf("Blobs (%d)", len(cached))
		m.refreshItems()
	}

	scope := m.currentAccount.Name + "/" + m.containerName
	if m.prefix != "" {
		scope += " under " + m.prefix
	}
	m.StartLoading(blobsPane, fmt.Sprintf("Loading all blobs in %s", scope))
	return m, tea.Batch(m.Spinner.Tick, fetchAllBlobsCmd(m.service, m.cache.blobs, m.currentAccount, m.containerName, m.prefix, m.blobs))
}

func (m *Model) toggleVisualLineMode() {
	if !m.hasContainer {
		m.Notify(appshell.LevelInfo, "Open a container before visual selection")
		return
	}

	if m.visual.Active() {
		m.commitVisualSelection()
		m.visual.Stop()
		m.refreshBlobSelectionDisplay()
		m.Notify(appshell.LevelInfo, fmt.Sprintf("Visual mode off. %d marked.", m.marked.Len()))
		return
	}

	m.visual.Start(m.currentBlobName())
	m.refreshBlobSelectionDisplay()
	if m.visual.Anchor() == "" {
		m.Notify(appshell.LevelInfo, "Visual mode on. Move up/down to select a range.")
		return
	}
	m.Notify(appshell.LevelInfo, fmt.Sprintf("Visual mode on. %d in range.", m.visualRangeCount()))
}

// commitVisualSelection merges the current visual range into the marks.
func (m *Model) commitVisualSelection() {
	lo, hi, ok := m.visualRange()
	if !ok {
		return
	}
	visible := m.blobsList.VisibleItems()
	if hi >= len(visible) {
		hi = len(visible) - 1
	}
	for i := lo; i <= hi; i++ {
		if b, ok := visible[i].(blobItem); ok && !b.blob.IsPrefix {
			m.marked.Add(b.blob.Name)
		}
	}
}

// swapVisualAnchor moves the cursor to the visual anchor position and sets
// the anchor to the old cursor position. Lets you extend the range from
// either end. No-op when the anchor is filtered out of view.
func (m *Model) swapVisualAnchor() {
	if !m.visual.Active() || m.visual.Anchor() == "" {
		return
	}
	anchorIdx := m.visual.AnchorIdx(m.blobsList.VisibleVersion(), m.findBlobIdx)
	if anchorIdx < 0 {
		return
	}
	newAnchor := m.currentBlobName()
	if newAnchor == "" || newAnchor == m.visual.Anchor() {
		return
	}
	// Both ends are in hand and the visible set didn't change, so the
	// swap keeps the anchor cache warm instead of forcing a rescan.
	m.visual.SetAnchorWithIdx(newAnchor, m.blobsList.Index(), m.blobsList.VisibleVersion())
	m.blobsList.Select(anchorIdx)
}

func (m *Model) toggleCurrentBlobMark() {
	if !m.hasContainer {
		m.Notify(appshell.LevelInfo, "Open a container before marking blobs")
		return
	}

	item, ok := m.blobsList.SelectedItem().(blobItem)
	if !ok {
		m.Notify(appshell.LevelInfo, "No blob selected")
		return
	}
	if item.blob.IsPrefix {
		m.Notify(appshell.LevelInfo, "Folder selection is not supported yet")
		return
	}

	if m.marked.Toggle(item.blob.Name) {
		m.refreshBlobSelectionDisplay()
		m.Notify(appshell.LevelInfo, fmt.Sprintf("Marked %s (%d marked)", item.displayName, m.marked.Len()))
		return
	}
	m.refreshBlobSelectionDisplay()
	m.Notify(appshell.LevelInfo, fmt.Sprintf("Unmarked %s (%d marked)", item.displayName, m.marked.Len()))
}

func (m Model) currentBlobName() string {
	item, ok := m.blobsList.SelectedItem().(blobItem)
	if !ok {
		return ""
	}
	return item.blob.Name
}

// visualRange returns the visual selection bounds as indices into the
// visible list. ok is false when visual mode is off or the list has no
// items. The range covers exactly what the user sees — with a filter
// applied, hidden rows between the endpoints stay unselected (matches
// kvapp) — and an anchor filtered out of view collapses the range to
// the cursor row.
func (m *Model) visualRange() (lo, hi int, ok bool) {
	if len(m.blobsList.Items()) == 0 {
		return 0, 0, false
	}
	return m.visual.Range(m.blobsList.Index(), m.blobsList.VisibleVersion(), m.findBlobIdx)
}

// findBlobIdx locates a blob name in the visible list, -1 when absent.
// This is the scan vim.Visual caches per visible version.
func (m *Model) findBlobIdx(name string) int {
	for i, it := range m.blobsList.VisibleItems() {
		if b, ok := it.(blobItem); ok && b.blob.Name == name {
			return i
		}
	}
	return -1
}

// visualRangeCount is the row count shown in visual-mode notifications.
// Folder rows count too; commitVisualSelection skips them when marking.
func (m *Model) visualRangeCount() int {
	lo, hi, ok := m.visualRange()
	if !ok {
		return 0
	}
	return hi - lo + 1
}

// selectedBlobNames resolves the blob names a selection-wide action
// operates on: an active visual range is committed into the marks
// first, the marks win when any exist, and otherwise the cursor row
// alone is used. Folder rows never count. Returns nil when there is
// nothing to act on.
func (m *Model) selectedBlobNames() []string {
	if m.visual.Active() {
		m.commitVisualSelection()
		m.visual.Stop()
		m.refreshBlobSelectionDisplay()
	}

	if names := m.marked.Sorted(); len(names) > 0 {
		return names
	}
	item, ok := m.blobsList.SelectedItem().(blobItem)
	if !ok || item.blob.IsPrefix {
		return nil
	}
	return []string{item.blob.Name}
}

// selectionCount is how many names selectedBlobNames would return,
// without committing the visual range. Used for menu labels.
func (m Model) selectionCount() int {
	if n := m.marked.Len(); n > 0 || !m.visual.Active() {
		return n
	}
	lo, hi, ok := m.visualRange()
	if !ok {
		return 0
	}
	visible := m.blobsList.VisibleItems()
	if hi >= len(visible) {
		hi = len(visible) - 1
	}
	n := 0
	for i := lo; i <= hi; i++ {
		if b, ok := visible[i].(blobItem); ok && !b.blob.IsPrefix {
			n++
		}
	}
	return n
}

// yankBlobNames returns the selection's names joined one per line,
// resolved the same way the download path resolves its targets.
func (m Model) yankBlobNames() (string, Model) {
	return strings.Join(m.selectedBlobNames(), "\n"), m
}

func (m Model) startDownloadMarkedBlobs() (Model, tea.Cmd) {
	if !m.hasAccount || !m.hasContainer {
		m.Notify(appshell.LevelInfo, "Open a container before downloading")
		return m, nil
	}

	blobNames := m.selectedBlobNames()
	if len(blobNames) == 0 {
		m.Notify(appshell.LevelInfo, "Select blobs with space or visual mode before downloading")
		return m, nil
	}

	return m.startDownloadBlobs(blobNames)
}

// startDownloadBlobs dispatches a download for the given blob names
// without touching marks — "Download current blob" goes through here
// directly so it can't inflate the marked set.
func (m Model) startDownloadBlobs(blobNames []string) (Model, tea.Cmd) {
	if m.downloadDir == "" {
		m.Notify(appshell.LevelError, "no download directory available — set download_dir in ~/.config/lazyaz/config.json")
		return m, nil
	}
	destinationRoot := filepath.Join(m.downloadDir, m.currentAccount.Name, m.containerName)
	m.StartLoading(blobsPane, fmt.Sprintf("Downloading %d blob(s) to %s", len(blobNames), destinationRoot))
	return m, tea.Batch(m.Spinner.Tick, downloadBlobsCmd(m.Activities, m.LoadingSpinnerID, m.service, m.currentAccount, m.containerName, blobNames, destinationRoot))
}
