package appshell

import (
	"errors"
	"testing"
)

func TestClipboardNotifications(t *testing.T) {
	n := NewNotifier(4)
	n.Push(ClipboardResult{}.Notification())
	n.Push(ClipboardResult{err: errors.New("unavailable")}.Notification())
	log := n.Snapshot()
	if len(log) != 2 || log[0].Level != LevelSuccess || log[0].Message != "Copied to clipboard" || log[1].Level != LevelError || log[1].Message != "Clipboard: unavailable" {
		t.Fatalf("unexpected copy history: %+v", log)
	}
}
