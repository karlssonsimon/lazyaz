package sbapp

import (
	"context"
	"fmt"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure/servicebus"
	"github.com/karlssonsimon/lazyaz/internal/cache"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
)

func (m Model) refresh() (Model, tea.Cmd) {
	if !m.HasSubscription {
		m.SubOverlay.Open()
		m.StartLoading(-1, "Refreshing subscriptions...")
		return m, tea.Batch(m.Spinner.Tick, appshell.FetchSubscriptionsCmd(m.service, m.cache.subscriptions, m.Tenant, m.Subscriptions))
	}

	if !m.hasNamespace || m.focus == namespacesPane {
		m.StartLoading(m.focus, fmt.Sprintf("Loading namespaces in %s", ui.SubscriptionDisplayName(m.CurrentSub)))
		return m, tea.Batch(m.Spinner.Tick, fetchNamespacesCmd(m.service, m.cache.namespaces, m.CurrentSub.ID, m.namespaces))
	}

	if m.focus == subscriptionsPane && m.isTopicSelected() {
		return m, m.refreshCountsCmd()
	}
	if m.focus == entitiesPane || !m.hasPeekTarget {
		m.StartLoading(m.focus, fmt.Sprintf("Loading entities in %s", m.currentNS.Name))
		entityCacheKey := cache.Key(m.CurrentSub.ID, m.currentNS.Name)
		return m, tea.Batch(m.Spinner.Tick, fetchEntitiesCmd(m.service, m.cache.entities, m.currentNS, entityCacheKey, m.entities))
	}

	if m.focus == queueTypePane {
		return m, m.refreshCountsCmd()
	}

	if m.focus == messagesPane || m.focus == messagePreviewPane {
		if m.lockedMessages != nil {
			// Locked DLQ messages can't be re-peeked; refresh entity counts instead.
			return m, m.refreshCountsCmd()
		}
		return m.rePeekMessages(true)
	}

	return m, nil
}

func (m Model) rePeekMessages(preserveCursor bool) (Model, tea.Cmd) {
	if !m.hasPeekTarget {
		return m, nil
	}
	dlqLabel := "active"
	if m.deadLetter {
		dlqLabel = "DLQ"
	}

	if m.currentSubName == "" {
		m.StartLoading(m.focus, fmt.Sprintf("Peeking %s messages from queue %s", dlqLabel, m.currentEntity.Name))
		return m, tea.Batch(m.Spinner.Tick, peekQueueMessagesCmd(m.service, m.currentNS, m.currentEntity.Name, m.deadLetter, m.peekViaSessions(), false, preserveCursor, 0, peekMaxMessages))
	}

	m.StartLoading(m.focus, fmt.Sprintf("Peeking %s messages from %s/%s", dlqLabel, m.currentEntity.Name, m.currentSubName))
	return m, tea.Batch(m.Spinner.Tick, peekSubscriptionMessagesCmd(m.service, m.currentNS, m.currentEntity.Name, m.currentSubName, m.deadLetter, m.peekViaSessions(), false, preserveCursor, 0, peekMaxMessages))
}

// Topic rollups cannot tell us how many messages remain in one subscription.
func (m Model) refreshCountsCmd() tea.Cmd {
	svc, ns := m.service, m.currentNS
	topic := ""
	if m.isTopicSelected() {
		topic = m.currentEntity.Name
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		msg := entitiesRefreshedMsg{namespace: ns, topic: topic}
		if topic != "" {
			msg.err = svc.ListTopicSubscriptions(ctx, ns, topic, func(batch []servicebus.TopicSubscription) { msg.subs = append(msg.subs, batch...) })
		} else {
			msg.err = svc.ListEntities(ctx, ns, func(batch []servicebus.Entity) { msg.entities = append(msg.entities, batch...) })
		}
		return msg
	}
}
