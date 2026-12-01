package acapp

import (
	"fmt"

	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure/appconfig"
	"github.com/karlssonsimon/lazyaz/internal/vim"
)

// Marks and visual-line selection over the settings list, keyed by
// SettingKey (key + label). Marks feed the promote action; they are
// scoped to the open store and cleared when it changes.

func (m *Model) clearSelectionState() {
	m.visual.Stop()
	if m.marked.Items() == nil {
		m.marked = vim.NewMarkSet()
		return
	}
	m.marked.Clear()
}

// refreshSelectionDisplay rebuilds the settings delegate with the
// current mark and visual sets so the bars render.
func (m *Model) refreshSelectionDisplay() {
	d := newSettingDelegate(m.Styles.Delegate, m.Styles)
	d.marks.Marked = m.marked.Items()
	d.marks.Visual = m.visualSelectionKeys()
	m.settingsList.SetDelegate(d)
}

func (m *Model) toggleVisualLineMode() {
	if !m.hasStore || m.focus != settingsPane {
		return
	}
	if m.visual.Active() {
		m.commitVisualSelection()
		m.visual.Stop()
		m.refreshSelectionDisplay()
		m.Notify(appshell.LevelInfo, fmt.Sprintf("Visual mode off. %d marked.", m.marked.Len()))
		return
	}
	m.visual.Start(m.currentSettingKey())
	m.refreshSelectionDisplay()
	m.Notify(appshell.LevelInfo, fmt.Sprintf("Visual mode on. %d in range.", len(m.visualSelectionKeys())))
}

func (m *Model) commitVisualSelection() {
	if !m.visual.Active() {
		return
	}
	for _, item := range m.visualSelectionItems() {
		m.marked.Add(appconfig.SettingKey(item.setting))
	}
}

func (m *Model) swapVisualAnchor() {
	if !m.visual.Active() || m.visual.Anchor() == "" {
		return
	}
	anchorIdx := m.visual.AnchorIdx(m.settingsList.VisibleVersion(), m.findSettingIdx)
	if anchorIdx < 0 {
		return
	}
	oldCursor := m.currentSettingKey()
	if oldCursor == "" || oldCursor == m.visual.Anchor() {
		return
	}
	m.visual.SetAnchorWithIdx(oldCursor, m.settingsList.Index(), m.settingsList.VisibleVersion())
	m.settingsList.Select(anchorIdx)
}

func (m *Model) findSettingIdx(key string) int {
	for i, it := range m.settingsList.VisibleItems() {
		if settingItemKey(it) == key {
			return i
		}
	}
	return -1
}

func (m *Model) toggleCurrentMark() {
	item, ok := m.settingsList.SelectedItem().(settingItem)
	if !ok {
		return
	}
	key := appconfig.SettingKey(item.setting)
	if m.marked.Toggle(key) {
		m.Notify(appshell.LevelInfo, fmt.Sprintf("Marked %s (%d marked)", item.setting.DisplayKey(), m.marked.Len()))
	} else {
		m.Notify(appshell.LevelInfo, fmt.Sprintf("Unmarked %s (%d marked)", item.setting.DisplayKey(), m.marked.Len()))
	}
	m.refreshSelectionDisplay()
}

func (m Model) currentSettingKey() string {
	return settingItemKey(m.settingsList.SelectedItem())
}

func (m Model) visualSelectionItems() []settingItem {
	if m.currentSettingKey() == "" {
		return nil
	}
	visible := m.settingsList.VisibleItems()
	if len(visible) == 0 {
		return nil
	}
	start, end, ok := m.visual.Range(m.settingsList.Index(), m.settingsList.VisibleVersion(), m.findSettingIdx)
	if !ok {
		return nil
	}
	items := make([]settingItem, 0, end-start+1)
	for _, it := range visible[start : end+1] {
		if s, ok := it.(settingItem); ok {
			items = append(items, s)
		}
	}
	return items
}

func (m Model) visualSelectionKeys() map[string]struct{} {
	items := m.visualSelectionItems()
	if len(items) == 0 {
		return nil
	}
	keys := make(map[string]struct{}, len(items))
	for _, it := range items {
		keys[appconfig.SettingKey(it.setting)] = struct{}{}
	}
	return keys
}

// pruneMarks drops marks whose setting is no longer in the list, so
// the count shown and the set an action applies to always agree.
func (m *Model) pruneMarks() {
	if m.marked.Len() == 0 {
		return
	}
	present := make(map[string]struct{}, len(m.settings))
	for _, s := range m.settings {
		present[appconfig.SettingKey(s)] = struct{}{}
	}
	changed := false
	for _, key := range m.marked.Sorted() {
		if _, ok := present[key]; !ok {
			m.marked.Toggle(key)
			changed = true
		}
	}
	if changed {
		m.refreshSelectionDisplay()
	}
}

// markedSettings returns the marked settings in list order.
func (m Model) markedSettings() []appconfig.Setting {
	if m.marked.Len() == 0 {
		return nil
	}
	var out []appconfig.Setting
	for _, s := range m.settings {
		if m.marked.Contains(appconfig.SettingKey(s)) {
			out = append(out, s)
		}
	}
	return out
}

// settingMarkKey is the mark delegate's key function.
func settingMarkKey(item interface{ FilterValue() string }) (string, bool) {
	if si, ok := item.(settingItem); ok {
		return appconfig.SettingKey(si.setting), true
	}
	return "", false
}
