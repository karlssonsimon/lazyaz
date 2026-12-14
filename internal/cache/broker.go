package cache

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/karlssonsimon/lazyaz/internal/activity"
	"github.com/karlssonsimon/lazyaz/internal/safego"
)

// StreamStatus describes the lifecycle of a broker stream.
type StreamStatus int

const (
	StreamActive    StreamStatus = iota // fetch in progress
	StreamDone                          // fetch completed successfully
	StreamCancelled                     // user cancelled (data kept)
	StreamErrored                       // fetch ended with error
)

func (s StreamStatus) String() string {
	switch s {
	case StreamActive:
		return "active"
	case StreamDone:
		return "done"
	case StreamCancelled:
		return "cancelled"
	case StreamErrored:
		return "errored"
	default:
		return "unknown"
	}
}

// StreamInfo is a snapshot of a stream's state, intended for the UI
// layer that lists ongoing/completed fetches.
type StreamInfo struct {
	Key       string
	Status    StreamStatus
	Items     int
	Subs      int
	StartedAt time.Time
	EndedAt   time.Time // zero while active
	Err       error
}

// stream is the internal state for one in-flight (or recently completed)
// keyed fetch. The broker's mutex protects all fields.
type stream[T any] struct {
	itemCount int
	cancel    context.CancelFunc
	status    StreamStatus
	items     []T // latest merged snapshot
	subs      map[int64]chan Page[T]
	startedAt time.Time
	endedAt   time.Time
	err       error

	// activityUnreg removes the broker-adapter activity from the
	// registry. Set when a new stream is created if a registry is
	// configured. Reset removes the tracked activity after login.
	activityUnreg func()
}

// Broker coordinates shared, streaming fetches across multiple
// subscribers. Two tabs requesting the same key share a single API
// call; late joiners receive the accumulated snapshot immediately,
// then live updates as more pages arrive.
//
// Broker is safe for concurrent use. The underlying Store is only
// accessed from the worker goroutine (writes) and under the mutex
// (reads via Get).
type Broker[T any] struct {
	store    Store[T]
	keyOf    func(T) string
	mu       sync.Mutex
	streams  map[string]*stream[T]
	nextSub  atomic.Int64
	registry *activity.Registry
	label    string
	reset    chan struct{}
}

// NewBroker creates a Broker backed by the given Store. keyOf returns
// a stable identity for each item, used by FetchSession to merge
// streamed pages.
func NewBroker[T any](store Store[T], keyOf func(T) string) *Broker[T] {
	return &Broker[T]{
		store:   store,
		keyOf:   keyOf,
		streams: make(map[string]*stream[T]),
		reset:   make(chan struct{}),
	}
}

// SetRegistry wires this broker to an activity.Registry. Once set,
// every new stream gets a fetch activity registered on Subscribe
// and retained in history after completion. Safe to call more than
// once but typically called once at app startup.
func (b *Broker[T]) SetRegistry(r *activity.Registry, label string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.registry = r
	b.label = label
}

// Get returns cached items from the underlying store.
func (b *Broker[T]) Get(key string) ([]T, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.store.Get(key)
}

// Set writes items directly to the underlying store.
func (b *Broker[T]) Set(key string, items []T) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.store.Set(key, items)
}

// Streams returns a snapshot of all tracked streams for UI display.
func (b *Broker[T]) Streams() []StreamInfo {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]StreamInfo, 0, len(b.streams))
	for key, s := range b.streams {
		out = append(out, StreamInfo{
			Key:       key,
			Status:    s.status,
			Items:     s.itemCount,
			Subs:      len(s.subs),
			StartedAt: s.startedAt,
			EndedAt:   s.endedAt,
			Err:       s.err,
		})
	}
	return out
}

// Cancel stops an in-flight fetch for the given key. Accumulated data
// is preserved in the store and subscribers receive a final Done page.
// No-op if the key has no active stream.
func (b *Broker[T]) Cancel(key string) {
	b.cancelStream(key, nil)
}

func (b *Broker[T]) cancelStream(key string, expected *stream[T]) {
	b.mu.Lock()
	s, ok := b.streams[key]
	if !ok || s.status != StreamActive || (expected != nil && expected != s) {
		b.mu.Unlock()
		return
	}
	s.status = StreamCancelled
	s.endedAt = time.Now()
	b.mu.Unlock()
	// Do not unregister the activity; the registry retains terminal
	// activities (up to its entry cap) so the cancelled row stays
	// visible and the user sees what they just cancelled.
	s.cancel()
}

// Subscribe joins an existing stream or starts a new one. Returns a
// tea.Cmd that delivers Page[T] messages via wrapMsg.
//
// seed is the currently displayed items. For a new stream it seeds
// the merge session; for an existing stream it is ignored (the catch-up
// snapshot replaces it).
//
// fetchFn is only called when a new stream is started. If a stream for
// key is already active, the subscriber joins it and fetchFn is ignored.
//
// The returned int64 is the subscription ID (currently unused — the
// recv chain simply stops after the worker emits its final Done page).
func (b *Broker[T]) Subscribe(
	key string,
	seed []T,
	fetchFn func(ctx context.Context, send func([]T)) error,
	wrapMsg func(Page[T]) tea.Msg,
) (tea.Cmd, int64) {
	subID := b.nextSub.Add(1)
	ch := make(chan Page[T], 4)

	b.mu.Lock()
	reset := b.reset
	s, exists := b.streams[key]

	if exists && s.status == StreamActive {
		// Join existing active stream.
		s.subs[subID] = ch
		// Send catch-up snapshot. The channel is fresh, so this never
		// blocks; pushPage keeps it safe regardless.
		snapshot := append([]T(nil), s.items...)
		pushPage(ch, Page[T]{Key: key, Items: snapshot, Done: false})
		b.mu.Unlock()
		return b.recv(reset, ch, wrapMsg), subID
	}

	// Start new stream. Clean up any finished stream for this key.
	ctx, cancel := context.WithCancel(context.Background())
	s = &stream[T]{
		cancel:    cancel,
		status:    StreamActive,
		subs:      map[int64]chan Page[T]{subID: ch},
		startedAt: time.Now(),
	}
	registry, label := b.registry, b.label
	b.streams[key] = s
	b.mu.Unlock()

	var unreg func()
	if registry != nil {
		adapter := newFetchActivity(b, label, key, s)
		unreg = registry.Register(adapter)
	}

	b.mu.Lock()
	if b.streams[key] == s {
		s.activityUnreg = unreg
		unreg = nil
	}
	b.mu.Unlock()
	if unreg != nil {
		unreg()
	}

	safego.Go(func() { b.worker(ctx, key, seed, fetchFn, s) })

	return b.recv(reset, ch, wrapMsg), subID
}

// worker runs the fetch on a background goroutine and fans out
// snapshots to all subscribers.
//
// The worker enforces an idle timeout: if no data arrives within
// DefaultIdleTimeout the context is cancelled. As long as pages keep
// flowing the fetch runs indefinitely.
func (b *Broker[T]) worker(
	ctx context.Context,
	key string,
	seed []T,
	fetchFn func(ctx context.Context, send func([]T)) error,
	s *stream[T],
) {
	// Idle timeout: cancel the fetch if no data arrives for too long.
	idleTimer := time.NewTimer(DefaultIdleTimeout)
	defer idleTimer.Stop()
	idleCtx, idleCancel := context.WithCancel(ctx)
	defer idleCancel()
	go func() {
		select {
		case <-idleTimer.C:
			idleCancel()
		case <-idleCtx.Done():
		}
	}()

	session := NewFetchSession(seed, b.keyOf)
	var lastFlush time.Time

	emit := func(items []T, done bool, err error) {
		b.mu.Lock()
		// Reset or a new subscription can replace a cancelled worker
		// before its last page arrives. Only the current stream owns the cache.
		if b.streams[key] == s {
			b.store.Set(key, items)
		}
		s.itemCount = len(items)
		s.items = items
		if done {
			if err != nil && s.status == StreamActive {
				s.status = StreamErrored
				s.err = err
			} else if s.status == StreamActive {
				s.status = StreamDone
			}
			s.endedAt = time.Now()
			// Do NOT unregister the activity here. The registry retains
			// terminal activities (up to its entry cap) so finished
			// fetches stay visible in the Activity overlay, matching
			// how upload activities linger.
		}
		// A nonblocking push under the lock orders each subscriber's
		// initial snapshot before any later page, including Done.
		page := Page[T]{Key: key, Items: items, Done: done, Err: err}
		for _, ch := range s.subs {
			pushPage(ch, page)
		}
		if done {
			// History needs only the final count. Abandoned subscribers can
			// otherwise retain several complete copies of a large list.
			s.items = nil
			s.subs = nil
		}
		b.mu.Unlock()
		lastFlush = time.Now()
	}

	send := func(items []T) {
		// Reset idle timer — data is still flowing.
		if !idleTimer.Stop() {
			select {
			case <-idleTimer.C:
			default:
			}
		}
		idleTimer.Reset(DefaultIdleTimeout)

		session.Apply(items)
		if lastFlush.IsZero() || time.Since(lastFlush) >= CoalesceInterval {
			snapshot := append([]T(nil), session.Items()...)
			emit(snapshot, false, nil)
		}
	}

	err := fetchFn(idleCtx, send)

	// Cancellation keeps the partial merge, including cached rows
	// that the server hasn't returned yet.
	if ctx.Err() != nil {
		emit(session.Items(), true, nil)
		return
	}
	if err != nil {
		emit(session.Items(), true, err)
		return
	}
	emit(session.Finalize(), true, nil)
}

// pushPage delivers a page without ever blocking the producer: when the
// buffer is full, the oldest queued page is dropped to make room. Pages
// are cumulative snapshots, so a dropped intermediate page is superseded
// by the one replacing it, and the final Done page always lands.
//
// This matters because subscribers legitimately stop draining: handlers
// drop msg.Next for stale scopes and the parent drops pages addressed
// to closed tabs. Before this, one abandoned subscriber's full channel
// blocked the worker forever — the stream stayed "active", every later
// Subscribe for the key joined the wedged stream, and the goroutine
// leaked.
func pushPage[T any](ch chan Page[T], page Page[T]) {
	for {
		select {
		case ch <- page:
			return
		default:
		}
		select {
		case <-ch:
		default:
		}
	}
}

// recv builds the chained tea.Cmd that delivers pages from a
// subscriber's channel: each delivered page carries a Next cmd that
// waits for the following page, until the final Done page.
func (b *Broker[T]) recv(
	reset <-chan struct{},
	ch <-chan Page[T],
	wrapMsg func(Page[T]) tea.Msg,
) tea.Cmd {
	return func() tea.Msg {
		var page Page[T]
		select {
		case <-reset:
			return nil
		case page = <-ch:
		}
		// Reset may have raced a buffered page from a previous login.
		select {
		case <-reset:
			return nil
		default:
		}
		if !page.Done {
			page.Next = b.recv(reset, ch, wrapMsg)
		}
		return wrapMsg(page)
	}
}

// Reset cancels all active streams, clears all cached data from the
// store, and removes all stream tracking. Used after an az login to
// invalidate everything.
func (b *Broker[T]) Reset() {
	b.mu.Lock()
	unregs := make([]func(), 0, len(b.streams))
	for _, s := range b.streams {
		if s.status == StreamActive {
			s.status = StreamCancelled
			s.endedAt = time.Now()
			s.cancel()
		}
		if s.activityUnreg != nil {
			unregs = append(unregs, s.activityUnreg)
			s.activityUnreg = nil
		}
	}
	close(b.reset)
	b.reset = make(chan struct{})
	b.streams = make(map[string]*stream[T])
	b.store.Clear()
	b.mu.Unlock()
	for _, u := range unregs {
		u()
	}
}
