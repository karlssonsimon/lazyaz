package sbapp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/activity"
	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure/servicebus"

	tea "charm.land/bubbletea/v2"
)

func (m Model) handleMessagesReceived(msg messagesReceivedMsg) (Model, tea.Cmd) {
	// Stale receive: the user navigated away (or switched between the
	// active queue and the DLQ) while the lock receive was in flight.
	// Release the locks in the background instead of installing them
	// against whatever scope is now current.
	if msg.spinnerID != m.LoadingSpinnerID || !m.hasPeekTarget || m.deadLetter != msg.deadLetter || msg.namespace != m.currentNS ||
		msg.entityName != m.currentEntity.Name || msg.subName != m.currentSubName {
		msg.Discard()
		return m, nil
	}
	scope := "active"
	title := "Locked"
	if msg.deadLetter {
		scope = "DLQ"
		title = "DLQ Locked"
	}
	m.ClearLoading()
	if msg.err != nil {
		m.ResolveSpinner(m.LoadingSpinnerID, appshell.LevelError, fmt.Sprintf("Failed to receive %s messages: %s", scope, msg.err.Error()))
		return m, nil
	}

	if m.lockedMessages != nil && m.lockedMessages != msg.result {
		closeLockedAsync(m.lockedMessages)
	}
	m.lockedMessages = msg.result
	m.peekedMessages = msg.result.PeekedMessages()
	m.migrateMarksToLocks()

	m.messageList.ResetFilter()
	m.messageList.SetItems(m.messageItems())
	if len(m.peekedMessages) > 0 {
		m.messageList.Select(0)
	}
	m.messageList.Title = fmt.Sprintf("%s (%d)", title, len(m.peekedMessages))
	m.resize()
	status := fmt.Sprintf("Received %d %s messages with lock", len(m.peekedMessages), scope)
	if m.peekViaSessions() {
		status += fmt.Sprintf(" across %d sessions", distinctSessions(m.peekedMessages))
	}
	m.ResolveSpinner(m.LoadingSpinnerID, appshell.LevelSuccess, status)
	if len(m.peekedMessages) == 0 {
		return m, nil
	}
	locked := msg.result
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		err := locked.RenewLocks(ctx)
		if err == nil || errors.Is(err, context.Canceled) {
			return nil
		}
		if ctx.Err() == context.DeadlineExceeded {
			err = errors.New("five-minute renewal limit reached")
		}
		return renewalStoppedMsg{locked: locked, err: err}
	}
}

func (m Model) handleDLQComplete(msg dlqCompleteMsg) (Model, tea.Cmd) {
	if m.LoadingSpinnerID == msg.spinnerID {
		m.ClearLoading()
	}
	if msg.err != nil {
		partial := ""
		if len(msg.completed) > 0 {
			partial = fmt.Sprintf(" (%d completed before error)", len(msg.completed))
		}
		m.ResolveSpinner(msg.spinnerID, appshell.LevelError, fmt.Sprintf("Failed to complete messages%s: %s", partial, msg.err.Error()))
	} else {
		queueWord := "queue"
		if m.deadLetter {
			queueWord = "DLQ"
		}
		m.ResolveSpinner(msg.spinnerID, appshell.LevelSuccess, fmt.Sprintf("Completed %d message(s) (removed from %s)", len(msg.completed), queueWord))
	}
	return m.applySettled(msg.locked, msg.completed)
}

func (m Model) handleDLQRequeue(msg dlqRequeueMsg) (Model, tea.Cmd) {
	if m.LoadingSpinnerID == msg.spinnerID {
		m.ClearLoading()
	}
	if msg.err != nil {
		partial := ""
		if len(msg.requeued) > 0 {
			partial = fmt.Sprintf(" (%d requeued before error)", len(msg.requeued))
		}
		m.ResolveSpinner(msg.spinnerID, appshell.LevelError, fmt.Sprintf("Failed to requeue messages%s: %s", partial, msg.err.Error()))
	} else {
		m.ResolveSpinner(msg.spinnerID, appshell.LevelSuccess, fmt.Sprintf("Requeued %d message(s) to active queue", len(msg.requeued)))
	}
	return m.applySettled(msg.locked, msg.requeued)
}

func (m Model) handleDLQAbandon(msg dlqAbandonMsg) (Model, tea.Cmd) {
	if m.LoadingSpinnerID == msg.spinnerID {
		m.ClearLoading()
	}
	// Abandon also fires when the user navigates away from a locked
	// view (abandonLockedIfHeld nils lockedMessages first). Only clear
	// the pane when the released session is the one still displayed —
	// otherwise this late result would wipe whatever the user opened
	// since, including a fresh lock session on another entity.
	if msg.locked == m.lockedMessages {
		m.resetLockedView() // receiver already closed by the command
	}
	if msg.spinnerID == 0 && msg.err == nil {
		return m, nil
	}
	if msg.err != nil {
		m.ResolveSpinner(msg.spinnerID, appshell.LevelError, fmt.Sprintf("Failed to abandon: %s", msg.err.Error()))
	} else {
		m.ResolveSpinner(msg.spinnerID, appshell.LevelSuccess, "Locks released")
	}
	return m, nil
}

// resetLockedView forgets the held locks and empties the message pane
// they were shown in. Releasing the locks is the caller's business.
func (m *Model) resetLockedView() {
	m.lockedMessages = nil
	m.peekedMessages = nil
	m.messageList.ResetFilter()
	m.messageList.SetItems(nil)
	m.messageList.Title = "Messages"
	if m.viewingMessage {
		m.closePreview()
		if m.focus == messagePreviewPane {
			m.transitionTo(messagesPane)
		}
	}
}

// A late settlement belongs only to its original receive. Preserve the
// unconfirmed marks and selection so partial failures remain visible.
func (m Model) applySettled(locked *servicebus.ReceivedMessages, ids []string) (Model, tea.Cmd) {
	if locked == nil || locked != m.lockedMessages || len(ids) == 0 {
		return m, nil
	}
	removed := make(map[string]bool, len(ids))
	marks := m.currentMarks().Items()
	for _, id := range ids {
		removed[id] = true
		delete(marks, id)
	}
	m.peekedMessages = slices.DeleteFunc(m.peekedMessages, func(pm servicebus.PeekedMessage) bool { return removed[messageOperationKey(pm)] })
	if len(m.peekedMessages) == 0 {
		m.resetLockedView()
		closeLockedAsync(locked)
	} else {
		m.refreshMessageItems()
		title := "Locked"
		if m.deadLetter {
			title = "DLQ Locked"
		}
		m.messageList.Title = fmt.Sprintf("%s (%d)", title, len(m.peekedMessages))
		m.syncPreviewToSelection()
	}
	if m.hasNamespace {
		return m, m.refreshCountsCmd()
	}
	return m, nil
}

func (m Model) handleDLQRequeueAll(msg dlqRequeueAllMsg) (Model, tea.Cmd) {
	if m.LoadingSpinnerID == msg.spinnerID {
		m.ClearLoading()
	}
	if errors.Is(msg.err, activity.ErrStopped) {
		m.ResolveSpinner(msg.spinnerID, appshell.LevelWarn, fmt.Sprintf("Stopped after requeuing %d messages", msg.requeued))
	} else if msg.err != nil {
		partial := ""
		if msg.requeued > 0 {
			partial = fmt.Sprintf(" (%d requeued before error)", msg.requeued)
		}
		m.ResolveSpinner(msg.spinnerID, appshell.LevelError, fmt.Sprintf("Failed to requeue DLQ messages%s: %s", partial, msg.err.Error()))
	} else {
		m.ResolveSpinner(msg.spinnerID, appshell.LevelSuccess, fmt.Sprintf("Requeued %d DLQ messages to active queue", msg.requeued))
	}
	// Refresh entity counts to reflect the change.
	if m.hasNamespace && m.currentNS == msg.source {
		return m, m.refreshCountsCmd()
	}
	return m, nil
}

func (m Model) handleMoveAllDone(msg moveAllDoneMsg) (Model, tea.Cmd) {
	if m.LoadingSpinnerID == msg.spinnerID {
		m.ClearLoading()
	}
	kind := "active"
	if msg.deadLetter {
		kind = "DLQ"
	}
	if errors.Is(msg.err, activity.ErrStopped) {
		m.ResolveSpinner(msg.spinnerID, appshell.LevelWarn, fmt.Sprintf("Stopped after moving %d messages", msg.moved))
	} else if msg.err != nil {
		partial := ""
		if msg.moved > 0 {
			partial = fmt.Sprintf(" (%d moved before error)", msg.moved)
		}
		m.ResolveSpinner(msg.spinnerID, appshell.LevelError, fmt.Sprintf("Failed to move %s messages%s: %s", kind, partial, msg.err.Error()))
	} else {
		m.ResolveSpinner(msg.spinnerID, appshell.LevelSuccess, fmt.Sprintf("Moved %d %s messages", msg.moved, kind))
	}
	if m.hasNamespace && m.currentNS == msg.source {
		return m, m.refreshCountsCmd()
	}
	return m, nil
}

func (m Model) handleMoveMarkedDone(msg moveMarkedDoneMsg) (Model, tea.Cmd) {
	if m.LoadingSpinnerID == msg.spinnerID {
		m.ClearLoading()
	}
	if msg.err != nil {
		partial := ""
		if len(msg.moved) > 0 {
			partial = fmt.Sprintf(" (%d moved before error)", len(msg.moved))
		}
		m.ResolveSpinner(msg.spinnerID, appshell.LevelError, fmt.Sprintf("Failed to move messages%s: %s", partial, msg.err.Error()))
	} else {
		m.ResolveSpinner(msg.spinnerID, appshell.LevelSuccess, fmt.Sprintf("Moved %d message(s)", len(msg.moved)))
	}
	return m.applySettled(msg.locked, msg.moved)
}

type renewalStoppedMsg struct {
	locked *servicebus.ReceivedMessages
	err    error
}

func (msg messagesReceivedMsg) Discard() { closeLockedAsync(msg.result) }
