package appshell

import (
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
)

// ClipboardResult carries only the write status. Copied configuration
// values and message bodies must stay out of notification history.
type ClipboardResult struct {
	err error
}

func CopyCmd(text string) tea.Cmd {
	return func() tea.Msg {
		return ClipboardResult{err: ui.WriteClipboard(text)}
	}
}

func (r ClipboardResult) Notification() (NotificationLevel, string) {
	if r.err != nil {
		return LevelError, "Clipboard: " + r.err.Error()
	}
	return LevelSuccess, "Copied to clipboard"
}
