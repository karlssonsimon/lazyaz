package app

import (
	"time"

	"github.com/karlssonsimon/lazyaz/internal/activity"
	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/keymap"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func (m Model) View() tea.View {
	if m.width == 0 || m.height == 0 {
		v := tea.NewView("loading...")
		v.AltScreen = true
		return v
	}

	tabBar := renderTabBar(m.tabs, m.activeIdx, m.styles.TabBar, m.icons, m.width, m.updateHint())

	childView := ""
	if len(m.tabs) > 0 {
		childView = m.tabs[m.activeIdx].Model.View().Content
	}

	view := lipgloss.JoinVertical(lipgloss.Left, tabBar, childView)

	// Toasts paint before any modal overlays so the picker/help still
	// covers them when open — modals are deliberate user actions and
	// should win over passive notifications.
	if active := m.notifier.Active(time.Now()); len(active) > 0 {
		view = ui.RenderToasts(notifierToToasts(active), m.styles, m.width, m.height, view)
	}

	closeHint := m.keymap.Cancel.Short()
	if m.cmdPalette.active {
		view = renderCommandPalette(&m.cmdPalette, closeHint, m.cursor, m.styles, &m.keymap, m.width, m.height, view)
	}
	if m.tabPicker.active {
		view = renderTabPickerOverlay(&m.tabPicker, closeHint, m.cursor, m.styles, &m.keymap, m.width, m.height, view)
	}
	if m.connStringPrompt.Active {
		view = ui.RenderTextInputOverlay(m.connStringPrompt, m.cursor, m.styles, m.width, m.height, view)
	}
	if m.tenantPicker.active {
		title := "Switch Tenant"
		if m.tenantPicker.loading {
			title += " ..."
		}
		view = ui.RenderOverlayList(ui.OverlayListConfig{
			Title:       title,
			Query:       m.tenantPicker.query,
			QueryCursor: m.tenantPicker.queryCaret,
			Cursor:      m.cursor,
			CloseHint:   closeHint,
			MaxVisible:  12,
			Center:      true,
			Bindings: &ui.OverlayBindings{
				MoveUp:   m.keymap.ThemeUp,
				MoveDown: m.keymap.ThemeDown,
				Apply:    m.keymap.ThemeApply,
				Cancel:   m.keymap.Cancel,
				Erase:    m.keymap.BackspaceUp,
			},
		}, m.tenantPicker.visibleItems(), m.tenantPicker.cursor, m.styles, m.width, m.height, view)
	}
	if m.themeOverlay.Active {
		view = ui.RenderThemeOverlay(m.themeOverlay, closeHint, m.cursor, m.schemes, m.styles, &m.keymap, m.width, m.height, view)
	}
	if m.helpOverlay.Active {
		view = ui.RenderHelpOverlay(m.helpOverlay, closeHint, m.cursor, m.styles, &m.keymap, m.width, m.height, view)
	}
	if m.notificationsOverlay.Active {
		view = ui.RenderNotificationsOverlay(m.notificationsOverlay, closeHint, m.keymap.PreviewYank.Short(), notifierToEntries(m.notifier.Snapshot()), m.styles, m.width, m.height, view)
	}
	if m.activityOverlay.Active {
		rows := activityRowsFromRegistry(m.sharedActivities)
		cfg := ui.ActivityOverlayConfig{
			Tick:      m.activityTick,
			CloseHint: closeHint,
			Bindings: &ui.OverlayBindings{
				MoveUp:   m.keymap.ThemeUp,
				MoveDown: m.keymap.ThemeDown,
				Apply:    m.keymap.ThemeApply,
				Cancel:   m.keymap.Cancel,
			},
		}
		view = ui.RenderActivityOverlay(&m.activityOverlay, rows, cfg, m.styles, m.width, m.height, view)
	}
	// PIM takes every key while open (see updateInner), so it paints
	// above the other overlays; the form sits on top of its list.
	if m.pim.active {
		view = renderPIMOverlay(&m.pim, closeHint, m.cursor, m.styles, &m.keymap, time.Now(), m.width, m.height, view)
	}
	if m.pimForm.Active {
		view = ui.RenderFormOverlay(m.pimForm, m.cursor, m.styles, m.width, m.height, view)
	}

	// The upload conflict prompt is rendered LAST so it sits above
	// every other overlay including the activity overlay — it's a blocking
	// modal that must always be answerable.
	if len(m.tabs) > 0 {
		if child, ok := m.tabs[m.activeIdx].Model.(uploadConflictTab); ok && child.HasPendingUploadConflict() {
			view = child.RenderUploadConflictPrompt(view, m.width, m.height)
		}
	}

	out := tea.NewView(ui.RenderCanvas(view, m.width, m.height, m.styles.Bg))
	out.AltScreen = true
	out.MouseMode = tea.MouseModeCellMotion
	return out
}

// notifierToToasts converts the notifier's domain types to the
// renderer's leaf types so the ui package stays free of an appshell
// import (which would cycle).
func notifierToToasts(ns []appshell.Notification) []ui.Toast {
	out := make([]ui.Toast, len(ns))
	for i, n := range ns {
		out[i] = ui.Toast{Level: notifierLevelToToast(n.Level), Message: n.Message, Spinner: n.Spinner, Time: n.Time}
	}
	return out
}

func notifierToEntries(ns []appshell.Notification) []ui.NotificationEntry {
	out := make([]ui.NotificationEntry, len(ns))
	for i, n := range ns {
		out[i] = ui.NotificationEntry{
			Time:    n.Time,
			Level:   notifierLevelToToast(n.Level),
			Message: n.Message,
		}
	}
	return out
}

func notifierLevelToToast(l appshell.NotificationLevel) ui.ToastLevel {
	switch l {
	case appshell.LevelError:
		return ui.ToastError
	case appshell.LevelWarn:
		return ui.ToastWarn
	case appshell.LevelSuccess:
		return ui.ToastSuccess
	default:
		return ui.ToastInfo
	}
}

func (m Model) activeHelpSections() []ui.HelpSection {
	var childSections []ui.HelpSection
	if len(m.tabs) > 0 {
		if child, ok := m.tabs[m.activeIdx].Model.(helpTab); ok {
			childSections = child.HelpSections()
		}
	}
	km := m.keymap
	tabSection := ui.HelpSection{
		Title: "Tabs",
		Items: []string{
			keymap.HelpEntry(km.CommandPalette, "command palette"),
			keymap.HelpEntry(km.NewTab, "new tab"),
			keymap.HelpEntry(km.CloseTab, "close tab"),
			keymap.HelpEntry(km.PrevTab, "prev tab"),
			keymap.HelpEntry(km.NextTab, "next tab"),
			"alt+1..9  jump to tab",
			keymap.HelpEntry(km.ToggleThemePicker, "theme picker"),
			keymap.HelpEntry(km.PIMOverlay, "PIM: activate role"),
			keymap.HelpEntry(km.ToggleActivity, "activity"),
			keymap.HelpEntry(km.ToggleHelp, "help"),
			keymap.HelpEntry(km.Quit, "quit"),
		},
	}
	jumpSection := ui.HelpSection{
		Title: "Cross-tab jump list",
		Items: []string{
			keymap.HelpEntry(km.JumpBack, "jump back"),
			keymap.HelpEntry(km.JumpForward, "jump forward"),
		},
	}
	return append([]ui.HelpSection{tabSection, jumpSection}, childSections...)
}

// activityRowsFromRegistry converts the registry's snapshot into the
// ui-package-friendly ActivityRow slice.
func activityRowsFromRegistry(r *activity.Registry) []ui.ActivityRow {
	if r == nil {
		return nil
	}
	views := r.Snapshot()
	rows := make([]ui.ActivityRow, 0, len(views))
	for _, v := range views {
		rows = append(rows, ui.ActivityRow{
			ID:       v.Activity.ID(),
			Kind:     v.Activity.Kind(),
			Title:    v.Activity.Title(),
			Status:   v.Snapshot.Status,
			Snapshot: v.Snapshot,
		})
	}
	return rows
}
