package sbapp

import (
	"context"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/activity"
	"github.com/karlssonsimon/lazyaz/internal/azure/servicebus"
	"github.com/karlssonsimon/lazyaz/internal/cache"

	tea "charm.land/bubbletea/v2"
)

func fetchNamespacesCmd(svc *servicebus.Service, broker *cache.Broker[servicebus.Namespace], subscriptionID string, seed []servicebus.Namespace) tea.Cmd {
	cmd, _ := broker.Subscribe(subscriptionID, seed, func(ctx context.Context, send func([]servicebus.Namespace)) error {
		return svc.ListNamespaces(ctx, subscriptionID, send)
	}, func(p cache.Page[servicebus.Namespace]) tea.Msg {
		return namespacesLoadedMsg{subscriptionID: subscriptionID, namespaces: p.Items, done: p.Done, err: p.Err, next: p.Next}
	})
	return cmd
}

func fetchEntitiesCmd(svc *servicebus.Service, broker *cache.Broker[servicebus.Entity], ns servicebus.Namespace, cacheKey string, seed []servicebus.Entity) tea.Cmd {
	cmd, _ := broker.Subscribe(cacheKey, seed, func(ctx context.Context, send func([]servicebus.Entity)) error {
		return svc.ListEntities(ctx, ns, send)
	}, func(p cache.Page[servicebus.Entity]) tea.Msg {
		return entitiesLoadedMsg{namespace: ns, entities: p.Items, done: p.Done, err: p.Err, next: p.Next}
	})
	return cmd
}

func fetchTopicSubscriptionsCmd(svc *servicebus.Service, broker *cache.Broker[servicebus.TopicSubscription], ns servicebus.Namespace, topicName string, cacheKey string, seed []servicebus.TopicSubscription) tea.Cmd {
	cmd, _ := broker.Subscribe(cacheKey, seed, func(ctx context.Context, send func([]servicebus.TopicSubscription)) error {
		return svc.ListTopicSubscriptions(ctx, ns, topicName, send)
	}, func(p cache.Page[servicebus.TopicSubscription]) tea.Msg {
		return topicSubscriptionsLoadedMsg{namespace: ns, topicName: topicName, subs: p.Items, done: p.Done, err: p.Err, next: p.Next}
	})
	return cmd
}

// peekTimeout bounds one peek. A session walk accepts sessions one by
// one and waits out an accept timeout at the end, so it gets longer.
func peekTimeout(sessions bool) time.Duration {
	if sessions {
		return 120 * time.Second
	}
	return 30 * time.Second
}

func peekQueueMessagesCmd(svc *servicebus.Service, ns servicebus.Namespace, queueName string, deadLetter, sessions, repeek, preserveCursor bool, fromSeqNo int64, maxCount int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), receiveTimeout(sessions, maxCount))
		defer cancel()
		var messages []servicebus.PeekedMessage
		err := svc.PeekQueueMessages(ctx, ns, queueName, maxCount, deadLetter, sessions, fromSeqNo, func(batch []servicebus.PeekedMessage) {
			messages = append(messages, batch...)
		})
		return messagesLoadedMsg{namespace: ns, source: queueName, entityName: queueName, messages: messages, deadLetter: deadLetter, repeek: repeek, preserveCursor: preserveCursor, err: err}
	}
}

func peekSubscriptionMessagesCmd(svc *servicebus.Service, ns servicebus.Namespace, topicName, subName string, deadLetter, sessions, repeek, preserveCursor bool, fromSeqNo int64, maxCount int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), receiveTimeout(sessions, maxCount))
		defer cancel()
		var messages []servicebus.PeekedMessage
		err := svc.PeekSubscriptionMessages(ctx, ns, topicName, subName, maxCount, deadLetter, sessions, fromSeqNo, func(batch []servicebus.PeekedMessage) {
			messages = append(messages, batch...)
		})
		return messagesLoadedMsg{namespace: ns, source: topicName + "/" + subName, entityName: topicName, subName: subName, messages: messages, deadLetter: deadLetter, repeek: repeek, preserveCursor: preserveCursor, err: err}
	}
}

// receiveTimeout is the base budget plus ten seconds for every batch
// of messages beyond the first, since a larger peek or receive takes
// more round trips.
func receiveTimeout(sessions bool, maxCount int) time.Duration {
	extra := max(maxCount-peekMaxMessages, 0) / peekMaxMessages
	return peekTimeout(sessions) + time.Duration(extra)*10*time.Second
}

func receiveCmd(svc *servicebus.Service, ns servicebus.Namespace, entityName, subName string, deadLetter, sessions bool, maxCount int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), receiveTimeout(sessions, maxCount))
		defer cancel()
		result, err := svc.Receive(ctx, ns, entityName, subName, deadLetter, sessions, maxCount)
		return messagesReceivedMsg{namespace: ns, entityName: entityName, subName: subName, deadLetter: deadLetter, result: result, err: err}
	}
}

func completeDLQMarkedCmd(locked *servicebus.ReceivedMessages, markedIDs map[string]struct{}) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		var ids []string
		for _, msg := range locked.MessagesSnapshot() {
			key := msg.OperationID()
			if _, ok := markedIDs[key]; ok {
				ids = append(ids, key)
			}
		}
		if len(ids) == 0 {
			return dlqCompleteMsg{locked: locked}
		}
		completed, err := locked.CompleteByIDs(ctx, ids)
		return dlqCompleteMsg{locked: locked, completed: completed, err: err}
	}
}

func requeueDLQMarkedCmd(svc *servicebus.Service, ns servicebus.Namespace, entityName string, locked *servicebus.ReceivedMessages, markedIDs map[string]struct{}) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		requeued, err := svc.RequeueLockedByID(ctx, ns, entityName, locked, markedIDs)
		return dlqRequeueMsg{locked: locked, requeued: requeued, err: err}
	}
}

func abandonDLQCmd(locked *servicebus.ReceivedMessages) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		locked.Close(ctx)
		return dlqAbandonMsg{locked: locked}
	}
}

func requeueAllDLQCmd(reg *activity.Registry, svc *servicebus.Service, ns servicebus.Namespace, entityName, subName string, count int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()

		a := activity.StartTransfer(reg, activity.KindServiceBus, "Requeue "+ns.Name+"/"+entityName, nil)
		total, err := svc.ResendAllFromSource(ctx, ns, entityName, subName, true, false, ns, entityName, count, a.Progress)
		a.Finish(err)
		return dlqRequeueAllMsg{requeued: total, err: err}
	}
}

func refreshEntitiesCmd(svc *servicebus.Service, ns servicebus.Namespace) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		var entities []servicebus.Entity
		err := svc.ListEntities(ctx, ns, func(batch []servicebus.Entity) {
			entities = append(entities, batch...)
		})
		return entitiesRefreshedMsg{namespace: ns, entities: entities, err: err}
	}
}

// moveAllCmd receives all messages (from DLQ or active queue) and
// sends them to a different target queue/topic, then completes the originals.
func moveAllCmd(reg *activity.Registry, svc *servicebus.Service, sourceNS servicebus.Namespace, entityName, subName string, deadLetter, sessions bool, targetNS servicebus.Namespace, targetEntity string, count int) tea.Cmd {
	return func() tea.Msg {
		// A session walk accepts, drains and releases one session at a
		// time, so it gets a far longer budget than a single-receiver
		// move.
		timeout := 120 * time.Second
		if sessions {
			timeout = 10 * time.Minute
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		a := activity.StartTransfer(reg, activity.KindServiceBus, "Move "+sourceNS.Name+"/"+entityName+" → "+targetNS.Name+"/"+targetEntity, nil)
		total, err := svc.ResendAllFromSource(ctx, sourceNS, entityName, subName, deadLetter, sessions, targetNS, targetEntity, count, a.Progress)
		a.Finish(err)
		return moveAllDoneMsg{moved: total, deadLetter: deadLetter, err: err}
	}
}

// moveMarkedCmd sends marked locked messages to a different target queue/topic,
// then completes the originals.
func moveMarkedCmd(svc *servicebus.Service, targetNS servicebus.Namespace, targetEntity string, locked *servicebus.ReceivedMessages, markedIDs map[string]struct{}) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		moved, err := svc.RequeueLockedByID(ctx, targetNS, targetEntity, locked, markedIDs)
		return moveMarkedDoneMsg{locked: locked, moved: moved, err: err}
	}
}

// fetchTargetEntitiesCmd loads entities from a namespace for the target picker.
func fetchTargetEntitiesCmd(svc *servicebus.Service, ns servicebus.Namespace) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var entities []servicebus.Entity
		err := svc.ListEntities(ctx, ns, func(batch []servicebus.Entity) {
			entities = append(entities, batch...)
		})
		return targetEntitiesLoadedMsg{namespace: ns, entities: entities, err: err}
	}
}
