package appshell

import (
	"strings"

	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/ui"
)

// OverlayResult describes how HandleOverlayKeys consumed a key press.
//
// When Handled is true the caller MUST return early (no further key
// dispatch) and may need to take one of the follow-up actions encoded
// in the other fields:
//
//   - SelectSub != nil: the user picked a subscription in the sub overlay.
//     The app should call its own selectSubscription(*SelectSub) so that
//     resource-specific navigation/fetch can kick off.
//   - ThemeSelected: the user applied a theme. The app should call its
//     own ApplyScheme(schemes[ThemeOverlay.ActiveThemeIdx]) so that
//     list delegates are repainted, then ui.SaveThemeName.
//
// Both follow-ups are expressed as fields (rather than callbacks) because
// each app's selectSubscription returns a tea.Cmd and mutates resource
// state, which can't be expressed generically in Model.
type OverlayResult struct {
	Handled       bool
	SelectSub     *azure.Subscription
	ThemeSelected bool
}

// HandleOverlayKeys dispatches a key press to any active overlay (subscription
// picker, help, theme). Returns an OverlayResult describing what happened.
// Callers must check Handled first and return early.
func (m *Model) HandleOverlayKeys(key string) OverlayResult {
	if m.SubOverlay.Active {
		if sub, ok := m.SubOverlay.HandleKey(key, ui.ThemeKeyBindings{
			Up:     m.Keymap.ThemeUp,
			Down:   m.Keymap.ThemeDown,
			Apply:  m.Keymap.ThemeApply,
			Cancel: m.Keymap.Cancel,
			Erase:  m.Keymap.BackspaceUp,
		}, m.Subscriptions); ok {
			return OverlayResult{Handled: true, SelectSub: &sub}
		}
		return OverlayResult{Handled: true}
	}

	if !m.EmbeddedMode && m.HelpOverlay.Active {
		m.HelpOverlay.HandleKey(key, ui.HelpKeyBindings{
			Up:     m.Keymap.ThemeUp,
			Down:   m.Keymap.ThemeDown,
			Close:  m.Keymap.ToggleHelp,
			Cancel: m.Keymap.Cancel,
		})
		return OverlayResult{Handled: true}
	}

	if !m.EmbeddedMode && m.ThemeOverlay.Active {
		if m.ThemeOverlay.HandleKey(key, ui.ThemeKeyBindings{
			Up:     m.Keymap.ThemeUp,
			Down:   m.Keymap.ThemeDown,
			Apply:  m.Keymap.ThemeApply,
			Cancel: m.Keymap.Cancel,
			Erase:  m.Keymap.BackspaceUp,
		}, m.Schemes) {
			return OverlayResult{Handled: true, ThemeSelected: true}
		}
		return OverlayResult{Handled: true}
	}

	return OverlayResult{}
}

// RenderOverlays paints the standard overlays on top of the given base
// view, in the correct stacking order (subscription → theme → help).
// Apps should call this at the very end of their View() method.
func (m Model) RenderOverlays(view string) string {
	closeHint := m.Keymap.Cancel.Short()
	if m.SubOverlay.Active {
		view = ui.RenderSubscriptionOverlay(m.SubOverlay, closeHint, m.Cursor, m.Subscriptions, m.CurrentSub, m.Loading, m.LoadingStartedAt, m.Styles, &m.Keymap, m.Width, m.Height, view)
	}
	if !m.EmbeddedMode && m.ThemeOverlay.Active {
		view = ui.RenderThemeOverlay(m.ThemeOverlay, closeHint, m.Cursor, m.Schemes, m.Styles, &m.Keymap, m.Width, m.Height, view)
	}
	if !m.EmbeddedMode && m.HelpOverlay.Active {
		view = ui.RenderHelpOverlay(m.HelpOverlay, closeHint, m.Cursor, m.Styles, &m.Keymap, m.Width, m.Height, view)
	}
	return view
}

// RenderFrame leaves clipping and background fill to the parent when
// embedded. One canvas covers both the tab bar and the explorer.
func (m *Model) RenderFrame(lines ...string) string {
	frame := strings.Join(lines, "\n")
	if m.EmbeddedMode {
		return frame
	}
	return ui.RenderCanvas(frame, m.Width, m.Height, m.Styles.Bg)
}
