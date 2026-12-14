package sbapp

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure/servicebus"
	"github.com/karlssonsimon/lazyaz/internal/keymap"
	"github.com/karlssonsimon/lazyaz/internal/safego"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
)

type actionID int

const (
	actionPeekMessages actionID = iota
	actionPeekMore
	actionClearMessages
	actionOpenBlobReference
	actionReceiveMessages
	actionRequeueCurrent
	actionCompleteCurrent
	actionAbandonAll
	actionRequeueAllDLQ
	actionMoveAll
	actionMoveCurrent
	actionSortEntities
	actionFilterDLQ
	actionToggleMark
	actionToggleVisualLine
	actionInspect
	actionMessageProperties
	actionRefresh
	actionSubscriptionPicker
	actionThemePicker
	actionHelp
)

type action struct {
	id    actionID
	label string
	hint  string // keybinding shown right-aligned in menu
}

type actionMenuState struct {
	ui.SearchableOverlay[action]
}

func (s *actionMenuState) open(actions []action) {
	s.Open(actions, func(a action) string { return a.label })
	s.KeepUnfiltered = func(query string) bool { return parseCount(query) > 0 }
}

// count is the number typed into the menu, or 0 when the query is
// empty or a search.
func (s *actionMenuState) count() int {
	return parseCount(s.Query)
}

// parseCount reads a query made only of digits as a positive count.
// Anything else, including a number too long to be a sane count, is 0.
func parseCount(query string) int {
	if query == "" || len(query) > 6 {
		return 0
	}
	for _, r := range query {
		if r < '0' || r > '9' {
			return 0
		}
	}
	n, err := strconv.Atoi(query)
	if err != nil {
		return 0
	}
	return n
}

func (s *actionMenuState) close() {
	s.Close()
}

// handleKey routes a key to the menu. On Enter it reports the chosen
// action and the count typed before it (0 if none); peek and receive
// take the count as how many messages to ask for.
func (s *actionMenuState) handleKey(key string, km keymap.Keymap) (selected bool, act action, count int) {
	switch {
	case km.ThemeUp.Matches(key):
		s.Move(-1)
		return false, action{}, 0
	case km.ThemeDown.Matches(key):
		s.Move(1)
		return false, action{}, 0
	case km.ThemeApply.Matches(key):
		if a, ok := s.Selected(); ok {
			count := s.count()
			s.close()
			return true, a, count
		}
		return false, action{}, 0
	case km.ThemeCancel.Matches(key):
		s.Cancel()
		return false, action{}, 0
	case key == "ctrl+v":
		if text := ui.ReadClipboard(); text != "" {
			s.TypeText(text)
		}
		return false, action{}, 0
	}
	s.HandleQueryKey(key)
	return false, action{}, 0
}

func (m Model) buildActions() []action {
	km := m.Keymap
	var actions []action

	// Entities pane — sort and filter.
	if m.focus == entitiesPane && m.hasNamespace {
		actions = append(actions, action{actionSortEntities, "Sort entities", km.ToggleDLQFilter.Short()})
		if m.entityDLQFilter {
			actions = append(actions, action{actionFilterDLQ, "Show all entities", ""})
		} else {
			actions = append(actions, action{actionFilterDLQ, "Filter: only with dead letters", ""})
		}
	}

	// Queue type pane — offer bulk operations when a queue type is selected.
	if m.focus == queueTypePane && m.hasPeekTarget {
		if item, ok := m.queueTypeList.SelectedItem().(queueTypeItem); ok && item.count > 0 {
			if item.deadLetter {
				actions = append(actions, action{
					actionRequeueAllDLQ,
					fmt.Sprintf("Requeue all DLQ messages (%d)", item.count),
					"",
				})
			}
			label := "active"
			if item.deadLetter {
				label = "DLQ"
			}
			actions = append(actions, action{
				actionMoveAll,
				fmt.Sprintf("Move all %s messages to... (%d)", label, item.count),
				"",
			})
		}
	}

	// Messages pane — peek, DLQ, and selection actions. From the
	// preview pane only the blob-ref jump is relevant; everything
	// else is a list-cursor operation that doesn't fit a
	// "viewing one message" context.
	if m.focus == messagePreviewPane && m.hasPeekTarget {
		actions = append(actions, action{
			actionMessageProperties,
			"Show " + m.msgView.next().String(),
			km.MessageProperties.Short(),
		})
		if item, ok := m.messageList.SelectedItem().(messageItem); ok {
			if ref, ok := parseBlobReference(item.message.FullBody); ok {
				actions = append(actions, action{
					actionOpenBlobReference,
					fmt.Sprintf("Open blob in explorer (%s/%s)", ref.ContainerName, ref.LeafPath()),
					"",
				})
			}
		}
	}
	if m.focus == messagesPane && m.hasPeekTarget {
		label := "active"
		if m.deadLetter {
			label = "DLQ"
		}

		// Peek actions (read-only, always available).
		if len(m.peekedMessages) == 0 && m.lockedMessages == nil {
			actions = append(actions, action{actionPeekMessages, fmt.Sprintf("Peek %s messages", label), ""})
		} else if m.lockedMessages == nil {
			actions = append(actions, action{actionPeekMore, fmt.Sprintf("Peek more %s messages", label), ""})
			actions = append(actions, action{actionPeekMessages, fmt.Sprintf("Peek %s messages (fresh)", label), ""})
			actions = append(actions, action{actionClearMessages, "Clear messages", ""})
		}

		// Cross-tab: if the selected message is an Event Grid blob event,
		// surface a jump action that opens the Blob explorer pre-positioned
		// on that exact blob.
		if item, ok := m.messageList.SelectedItem().(messageItem); ok {
			if ref, ok := parseBlobReference(item.message.FullBody); ok {
				actions = append(actions, action{
					actionOpenBlobReference,
					fmt.Sprintf("Open blob in explorer (%s/%s)", ref.ContainerName, ref.LeafPath()),
					"",
				})
			}
		}

		// Receive-with-lock actions — available for both the active
		// queue and the DLQ. Requeue only exists in DLQ mode: from the
		// active queue it would degenerate into "re-send to the same
		// queue and complete the original", i.e. move-to-back.
		// On a session-enabled active queue the receive walks sessions
		// and locks them whole; the label says so.
		if m.lockedMessages == nil {
			how := "with lock"
			if m.peekViaSessions() {
				how = "with lock, walking sessions"
			}
			actions = append(actions, action{actionReceiveMessages, fmt.Sprintf("Receive %s messages (%s), up to %d", label, how, m.receiveCount()), ""})
		} else {
			n := m.currentMarks().Len()
			if n == 0 {
				n = 1
			}
			queueWord := "queue"
			if m.deadLetter {
				queueWord = "DLQ"
				actions = append(actions, action{actionRequeueCurrent, fmt.Sprintf("Requeue %d message(s)", n), ""})
			}
			actions = append(actions,
				action{actionMoveCurrent, fmt.Sprintf("Move %d message(s) to...", n), ""},
				action{actionCompleteCurrent, fmt.Sprintf("Complete %d message(s) (remove from %s)", n, queueWord), ""},
				action{actionAbandonAll, "Abandon all (release locks)", ""},
			)
		}

		// Selection.
		actions = append(actions,
			action{actionToggleMark, "Toggle mark", km.ToggleMark.Short()},
			action{actionToggleVisualLine, "Toggle visual line selection", km.ToggleVisualLine.Short()},
		)
	}

	// App-wide actions — available from any pane. Refresh and the
	// inspect-strip toggle are skipped from the preview pane: refresh
	// would re-peek the list (pulling the user out of preview) and
	// toggleInspect targets list panes only, so neither has a visible
	// effect from preview.
	if m.focus != messagePreviewPane {
		actions = append(actions,
			action{actionRefresh, "Refresh", km.RefreshScope.Short()},
			action{actionInspect, "Toggle details panel", km.Inspect.Short()},
		)
	}
	actions = append(actions,
		action{actionSubscriptionPicker, "Change subscription", km.SubscriptionPicker.Short()},
	)
	if !m.EmbeddedMode {
		actions = append(actions,
			action{actionThemePicker, "Open theme picker", km.ToggleThemePicker.Short()},
			action{actionHelp, "Toggle help", km.ToggleHelp.Short()},
		)
	}

	return actions
}

func (m Model) executeAction(act action) (Model, tea.Cmd) {
	return m.executeActionWithCount(act, 0)
}

// executeActionWithCount runs act with the count typed in the action
// menu, 0 for none. Only peek and receive use it.
func (m Model) executeActionWithCount(act action, count int) (Model, tea.Cmd) {
	switch act.id {
	case actionPeekMessages:
		m.clearLockedMessages()
		m.peekedMessages = nil
		m.messageList.ResetFilter()
		m.messageList.SetItems(nil)
		return m.doPeek(false, count)

	case actionPeekMore:
		return m.doPeek(true, count)

	case actionOpenBlobReference:
		item, ok := m.messageList.SelectedItem().(messageItem)
		if !ok {
			return m, nil
		}
		ref, ok := parseBlobReference(item.message.FullBody)
		if !ok {
			return m, nil
		}
		return m, openBlobReferenceCmd(m.resolveSubscription(ref.SubscriptionID), ref)

	case actionClearMessages:
		m.clearLockedMessages()
		m.peekedMessages = nil
		m.messageList.ResetFilter()
		m.messageList.SetItems(nil)
		m.messageList.Title = "Messages"
		if m.viewingMessage {
			m.closePreview()
		}
		m.Notify(appshell.LevelInfo, "Messages cleared")
		return m, nil

	case actionReceiveMessages:
		scope := "active"
		if m.deadLetter {
			scope = "DLQ"
		}
		if m.peekViaSessions() {
			scope += " (walking sessions)"
		}
		want := m.receiveCount()
		if count > 0 {
			want = min(count, receiveMaxMessages)
		}
		m.StartLoading(m.focus, fmt.Sprintf("Receiving %s messages with lock...", scope))
		return m, tea.Batch(m.Spinner.Tick,
			receiveCmd(m.service, m.currentNS, m.currentEntity.Name, m.currentSubName, m.deadLetter, m.peekViaSessions(), want))

	case actionRequeueCurrent:
		return m.openRequeueConfirm()

	case actionCompleteCurrent:
		if m.lockedMessages == nil {
			return m, nil
		}
		targets := m.lockedMessageTargets()
		if len(targets) == 0 {
			return m, nil
		}
		queueWord := "queue"
		if m.deadLetter {
			queueWord = "DLQ"
		}
		m.confirmModal.OpenWithBreadcrumb(
			fmt.Sprintf("Complete %d message(s)", len(targets)),
			m.entityBreadcrumb(),
			fmt.Sprintf("%d message(s) will be permanently removed from the %s.", len(targets), queueWord),
			"complete", "cancel", true)
		m.confirmAction = func(m Model) (Model, tea.Cmd) {
			if m.lockedMessages == nil {
				return m, nil
			}
			targets := m.lockedMessageTargets()
			if len(targets) == 0 {
				return m, nil
			}
			m.StartLoading(m.focus, fmt.Sprintf("Completing %d message(s)...", len(targets)))
			return m, tea.Batch(m.Spinner.Tick,
				completeDLQMarkedCmd(m.LoadingSpinnerID, m.lockedMessages, targets))
		}
		return m, nil

	case actionRequeueAllDLQ:
		_, dead := m.currentMessageCounts()
		m.confirmModal.OpenWithBreadcrumb(
			"Requeue all DLQ messages",
			m.entityBreadcrumb(),
			fmt.Sprintf("%d message(s) will be resent to %s and removed from the DLQ.", int(dead), m.currentEntity.Name),
			"requeue", "cancel", true)
		m.confirmAction = func(m Model) (Model, tea.Cmd) {
			m.StartLoading(m.focus, "Requeuing all DLQ messages...")
			_, dead := m.currentMessageCounts()
			return m, tea.Batch(m.Spinner.Tick,
				requeueAllDLQCmd(m.LoadingSpinnerID, m.Activities, m.service, m.currentNS, m.currentEntity.Name, m.currentSubName, int(dead)))
		}
		return m, nil

	case actionMoveAll:
		m.openTargetPicker(actionMoveAll)
		return m, nil

	case actionMoveCurrent:
		if m.lockedMessages == nil {
			return m, nil
		}
		targets := m.lockedMessageTargets()
		if len(targets) == 0 {
			return m, nil
		}
		m.openTargetPicker(actionMoveCurrent)
		return m, nil

	case actionAbandonAll:
		if m.lockedMessages == nil {
			return m, nil
		}
		m.StartLoading(m.focus, "Abandoning locks...")
		return m, tea.Batch(m.Spinner.Tick,
			abandonDLQCmd(m.LoadingSpinnerID, m.lockedMessages))

	case actionSortEntities:
		m.entitySortOverlay.open(m.entitySortField, m.entitySortDesc)
		return m, nil

	case actionFilterDLQ:
		m.entityDLQFilter = !m.entityDLQFilter
		m.applyEntitySort()
		return m, nil

	case actionToggleMark:
		if m.focus == messagesPane {
			item, ok := m.messageList.SelectedItem().(messageItem)
			if !ok {
				return m, nil
			}
			marks := m.ensureMarks()
			id := messageOperationKey(item.message)
			if marks.Toggle(id) {
				m.Notify(appshell.LevelInfo, fmt.Sprintf("Marked %s (%d marked)", ui.EmptyToDash(item.message.MessageID), marks.Len()))
			} else {
				m.Notify(appshell.LevelInfo, fmt.Sprintf("Unmarked %s (%d marked)", ui.EmptyToDash(item.message.MessageID), marks.Len()))
			}
			m.refreshMessageSelectionDisplay()
		}
		return m, nil

	case actionToggleVisualLine:
		if m.focus == messagesPane {
			m.toggleVisualLineMode()
		}
		return m, nil

	case actionRefresh:
		return m.refresh()

	case actionMessageProperties:
		return m.cycleMsgView()

	case actionInspect:
		m.toggleInspect()
		return m, nil

	case actionSubscriptionPicker:
		m.SubOverlay.Open()
		m.StartLoading(-1, "Refreshing subscriptions...")
		return m, tea.Batch(m.Spinner.Tick, appshell.FetchSubscriptionsCmd(m.service, m.cache.subscriptions, m.Tenant, m.Subscriptions))

	case actionThemePicker:
		if !m.EmbeddedMode && !m.ThemeOverlay.Active {
			m.ThemeOverlay.Open()
		}
		return m, nil

	case actionHelp:
		if !m.EmbeddedMode {
			if m.HelpOverlay.Active {
				m.HelpOverlay.Close()
			} else {
				m.HelpOverlay.Open("Service Bus Explorer Help", m.HelpSections())
			}
		}
		return m, nil
	}

	return m, nil
}

// openRequeueConfirm opens the confirm modal for requeuing the current
// locked-message targets (marks, or the cursor row when nothing is
// marked). Shared by the action menu's "Requeue" entry and the
// RequeueDLQ key.
func (m Model) openRequeueConfirm() (Model, tea.Cmd) {
	if m.lockedMessages == nil {
		return m, nil
	}
	targets := m.lockedMessageTargets()
	if len(targets) == 0 {
		return m, nil
	}
	m.confirmModal.OpenWithBreadcrumb(
		fmt.Sprintf("Requeue %d message(s)", len(targets)),
		m.entityBreadcrumb(),
		fmt.Sprintf("%d message(s) will be resent to %s and removed from the DLQ.", len(targets), m.currentEntity.Name),
		"requeue", "cancel", true)
	m.confirmAction = func(m Model) (Model, tea.Cmd) {
		if m.lockedMessages == nil {
			return m, nil
		}
		targets := m.lockedMessageTargets()
		if len(targets) == 0 {
			return m, nil
		}
		m.StartLoading(m.focus, fmt.Sprintf("Requeuing %d message(s)...", len(targets)))
		return m, tea.Batch(m.Spinner.Tick,
			requeueDLQMarkedCmd(m.LoadingSpinnerID, m.service, m.currentNS, m.currentEntity.Name, m.lockedMessages, targets))
	}
	return m, nil
}

// lockedMessageTargets returns the set of message operation keys to operate on.
// If marks exist, returns those. Otherwise returns the currently
// selected message as a single-element set.
func (m Model) lockedMessageTargets() map[string]struct{} {
	marks := m.currentMarks()
	if marks.Len() > 0 {
		return marks.Items()
	}
	item, ok := m.messageList.SelectedItem().(messageItem)
	if !ok {
		return nil
	}
	return map[string]struct{}{messageOperationKey(item.message): {}}
}

// lockReleaseTimeout bounds the AMQP round-trip that abandons and closes
// a receiver. Releasing locks is fire-and-forget cleanup, so it gets a
// shorter leash than an operation the user is waiting on.
const lockReleaseTimeout = 10 * time.Second

// closeLockedAsync abandons and closes a set of locked messages off the
// UI thread. Close is a network call, and every caller reaches this
// point having already detached locked from the model, so there is
// nothing left to report back to.
func closeLockedAsync(locked *servicebus.ReceivedMessages) {
	if locked == nil {
		return
	}
	safego.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), lockReleaseTimeout)
		defer cancel()
		locked.Close(ctx)
	})
}

// clearLockedMessages abandons and closes any active locked messages
// asynchronously to avoid blocking the UI thread.
func (m *Model) clearLockedMessages() {
	locked := m.lockedMessages
	m.lockedMessages = nil
	closeLockedAsync(locked)
}

// HoldsLocks reports whether this explorer holds messages received
// with lock.
func (m Model) HoldsLocks() bool {
	return m.lockedMessages != nil
}

// ReleaseLocks abandons any messages held with lock and closes their
// receivers, blocking until done or ctx ends. It is for shutdown, when
// there is no event loop left to run a command: without it the broker
// keeps the messages locked for the entity's full lock duration after
// lazyaz has gone.
func (m Model) ReleaseLocks(ctx context.Context) {
	m.lockedMessages.Close(ctx)
}

// ReleaseLocksAsync is ReleaseLocks off the calling goroutine, for a
// tab that is closed while the program carries on.
func (m Model) ReleaseLocksAsync() {
	closeLockedAsync(m.lockedMessages)
}

// abandonLockedIfHeld returns a tea.Cmd that abandons and closes any
// held locked messages. Use this when navigating away from the messages
// pane so the UI doesn't block on network calls.
func (m *Model) abandonLockedIfHeld() tea.Cmd {
	if m.lockedMessages == nil {
		return nil
	}
	locked := m.lockedMessages
	m.lockedMessages = nil
	return abandonDLQCmd(0, locked)
}

// doPeek fires a peek command for the current scope, for count
// messages or one default batch when count is 0. When append is true,
// new messages are appended to the existing set.
func (m Model) doPeek(append bool, count int) (Model, tea.Cmd) {
	if !m.hasPeekTarget {
		return m, nil
	}
	if count <= 0 {
		count = peekMaxMessages
	}
	count = min(count, peekCountLimit)

	var fromSeqNo int64
	if append && len(m.peekedMessages) > 0 {
		fromSeqNo = m.peekedMessages[len(m.peekedMessages)-1].SequenceNumber + 1
	}

	label := "active"
	if m.deadLetter {
		label = "DLQ"
	}
	sessions := m.peekViaSessions()
	if sessions {
		label += " (walking sessions)"
	}
	if m.currentSubName == "" {
		m.StartLoading(m.focus, fmt.Sprintf("Peeking %s messages from queue %s", label, m.currentEntity.Name))
		return m, tea.Batch(m.Spinner.Tick, peekQueueMessagesCmd(m.service, m.currentNS, m.currentEntity.Name, m.deadLetter, sessions, append, false, fromSeqNo, count))
	}

	m.StartLoading(m.focus, fmt.Sprintf("Peeking %s messages from %s/%s", label, m.currentEntity.Name, m.currentSubName))
	return m, tea.Batch(m.Spinner.Tick, peekSubscriptionMessagesCmd(m.service, m.currentNS, m.currentEntity.Name, m.currentSubName, m.deadLetter, sessions, append, false, fromSeqNo, count))
}

// currentRequiresSession is the session flag of the open queue or
// topic subscription.
func (m Model) currentRequiresSession() bool {
	if m.currentSubName == "" {
		return m.currentEntity.RequiresSession
	}
	for _, s := range m.subscriptions {
		if s.Name == m.currentSubName {
			return s.RequiresSession
		}
	}
	return false
}

// peekViaSessions is true when the open scope must be peeked through
// sessions: a session-enabled entity's active queue. Its DLQ is not
// session-aware and peeks plainly.
func (m Model) peekViaSessions() bool {
	return m.currentRequiresSession() && !m.deadLetter
}

func (m Model) renderActionMenu(base string) string {
	s := &m.actionMenu
	visible := s.Visible()
	items := make([]ui.OverlayItem, len(visible))
	for i, action := range visible {
		items[i] = ui.OverlayItem{
			Label: action.label,
			Hint:  action.hint,
		}
	}
	title := "Actions"
	if n := s.count(); n > 0 {
		title = fmt.Sprintf("Actions · count %d for peek/receive", n)
	}
	cfg := ui.OverlayListConfig{
		Title:       title,
		Query:       s.Query,
		QueryCursor: s.QueryCaret,
		Cursor:      m.Cursor,
		CloseHint:   m.Keymap.Cancel.Short(),
		Bindings: &ui.OverlayBindings{

			MoveUp: m.Keymap.ThemeUp,

			MoveDown: m.Keymap.ThemeDown,

			Apply: m.Keymap.ThemeApply,

			Cancel: m.Keymap.ThemeCancel,

			Erase: m.Keymap.BackspaceUp,
		},
		MaxVisible: 10,
		Center:     true,
	}
	return ui.RenderOverlayList(cfg, items, s.CursorIdx, m.Styles, m.Width, m.Height, base)
}

// receiveCount is how many messages a receive-with-lock asks for.
//
// With messages marked (or a visual range active) it is the position of
// the last selected row: the broker hands out messages from the head of
// the queue, so reaching that row means locking everything up to it,
// and nothing past it is locked needlessly. With nothing selected it is
// as many as are peeked into the list, never fewer than one peek batch.
// Either way it is capped at receiveMaxMessages.
func (m Model) receiveCount() int {
	n := max(len(m.peekedMessages), peekMaxMessages)
	if last := m.lastSelectedPosition(); last > 0 {
		n = last
	}
	return min(n, receiveMaxMessages)
}

// lastSelectedPosition is the 1-based position in the peeked list of
// the last marked or visually selected message, or 0 with no selection.
func (m Model) lastSelectedPosition() int {
	marks := m.currentMarks()
	visual := m.visualSelectionSet()
	if marks.Len() == 0 && len(visual) == 0 {
		return 0
	}
	last := 0
	for i, msg := range m.peekedMessages {
		key := messageOperationKey(msg)
		if _, ok := visual[key]; ok || marks.Contains(key) {
			last = i + 1
		}
	}
	return last
}
