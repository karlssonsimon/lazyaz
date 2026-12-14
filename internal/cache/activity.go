package cache

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/karlssonsimon/lazyaz/internal/activity"
)

var nextFetchID atomic.Uint64

// Different resource lists often use the same subscription ID as a key.
// Bind the activity to one fetch so it cannot cancel a later refresh.
type fetchActivity[T any] struct {
	broker         *Broker[T]
	stream         *stream[T]
	key, id, title string
}

func newFetchActivity[T any](b *Broker[T], label, key string, s *stream[T]) *fetchActivity[T] {
	title := label
	if key != "" {
		title += " · " + strings.ReplaceAll(key, "\x00", " > ")
	}
	return &fetchActivity[T]{broker: b, stream: s, key: key, title: title, id: fmt.Sprintf("fetch:%d", nextFetchID.Add(1))}
}

func (a *fetchActivity[T]) ID() string          { return a.id }
func (a *fetchActivity[T]) Kind() activity.Kind { return activity.KindFetch }
func (a *fetchActivity[T]) Title() string       { return a.title }

func (a *fetchActivity[T]) Snapshot() activity.Snapshot {
	a.broker.mu.Lock()
	defer a.broker.mu.Unlock()
	s := a.stream
	snap := activity.Snapshot{
		Status:     mapBrokerStatus(s.status),
		StartedAt:  s.startedAt,
		FinishedAt: s.endedAt,
		Items:      s.itemCount,
		Err:        s.err,
	}
	if s.status == StreamActive {
		snap.Detail = fmt.Sprintf("%d subscribers", len(s.subs))
	}
	return snap
}

func (a *fetchActivity[T]) Cancel() { a.broker.cancelStream(a.key, a.stream) }

func mapBrokerStatus(s StreamStatus) activity.Status {
	switch s {
	case StreamActive:
		return activity.StatusRunning
	case StreamDone:
		return activity.StatusDone
	case StreamCancelled:
		return activity.StatusCancelled
	case StreamErrored:
		return activity.StatusErrored
	default:
		return activity.StatusRunning
	}
}
