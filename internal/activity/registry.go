package activity

import (
	"reflect"
	"sort"
	"sync"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/safego"
)

// tickInterval is how often the ticker polls activities for snapshot
// changes. 250ms is a good balance between UI liveness and wakeups.
const tickInterval = 250 * time.Millisecond

// maxTerminal is the cap on how many terminal-status activities the
// registry retains. Older ones are dropped (oldest by FinishedAt).
// Running / WaitingInput activities are never dropped by this cap.
const maxTerminal = 1000

// Registry owns the set of currently-tracked activities. One instance
// lives on appshell.Model and is shared across every tab in a session.
//
// Safe for concurrent use. Callers never mutate returned snapshots.
type Registry struct {
	mu         sync.Mutex
	activities map[string]Activity
	lastSnap   map[string]Snapshot
	subs       map[int64]chan Event
	nextSubID  int64

	tickerStop chan struct{}
	tickerMu   sync.Mutex // guards tickerStop
}

// NewRegistry builds a Registry.
func NewRegistry() *Registry {
	return &Registry{
		activities: make(map[string]Activity),
		lastSnap:   make(map[string]Snapshot),
		subs:       make(map[int64]chan Event),
	}
}

// Register adds a to the registry. The returned unregister func removes
// a immediately, regardless of status (bypasses the terminal-activity
// cap in Cleanup). Calling unregister twice is safe; later calls are
// no-ops.
func (r *Registry) Register(a Activity) (unregister func()) {
	r.mu.Lock()
	r.activities[a.ID()] = a
	r.lastSnap[a.ID()] = a.Snapshot()
	r.mu.Unlock()

	r.notify()
	r.maybeStartTicker()

	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			delete(r.activities, a.ID())
			delete(r.lastSnap, a.ID())
			r.mu.Unlock()
			r.notify()
		})
	}
}

// Snapshot returns a point-in-time view of every tracked activity with
// its most recent Snapshot. Safe to call from any goroutine.
func (r *Registry) Snapshot() []ActivityView {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]ActivityView, 0, len(r.activities))
	for _, a := range r.activities {
		out = append(out, ActivityView{Activity: a, Snapshot: a.Snapshot()})
	}
	return out
}

// Events returns a buffered per-caller event channel and a cancel func.
// Callers must invoke cancel() when done so the registry can remove the
// subscriber (otherwise the ticker keeps running with a phantom sub).
//
// Events fire at most once per tick (coalesced).
func (r *Registry) Events() (ch <-chan Event, cancel func()) {
	r.mu.Lock()
	id := r.nextSubID
	r.nextSubID++
	c := make(chan Event, 1)
	r.subs[id] = c
	r.mu.Unlock()

	r.maybeStartTicker()

	var once sync.Once
	return c, func() {
		once.Do(func() {
			r.mu.Lock()
			if _, ok := r.subs[id]; ok {
				delete(r.subs, id)
				close(c)
			}
			r.mu.Unlock()
			r.maybeStopTicker()
		})
	}
}

// Close releases the application's event observers and polling ticker.
// Individual subscriptions may still call their cancellation functions.
func (r *Registry) Close() {
	r.mu.Lock()
	for id, ch := range r.subs {
		close(ch)
		delete(r.subs, id)
	}
	r.mu.Unlock()
	r.maybeStopTicker()
}

// Cleanup applies the same retention limit as the periodic poll.
func (r *Registry) Cleanup() { r.tickOnce() }

func (r *Registry) trimLocked(terminalCount int) {
	ids := make([]string, 0, terminalCount)
	for id, snap := range r.lastSnap {
		if snap.Status.Terminal() {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return r.lastSnap[ids[i]].FinishedAt.Before(r.lastSnap[ids[j]].FinishedAt) })
	for _, id := range ids[:terminalCount-maxTerminal] {
		delete(r.activities, id)
		delete(r.lastSnap, id)
	}
}

func (r *Registry) notify() {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Unsubscribe closes channels under this same lock. Sends never block.
	for _, c := range r.subs {
		select {
		case c <- Event{}:
		default:
		}
	}
}

func (r *Registry) tickOnce() {
	r.mu.Lock()
	changed := false
	terminalCount := 0
	for id, a := range r.activities {
		// Terminal activities cannot transition again. Avoid reacquiring
		// their locks and comparing the same snapshots every quarter second.
		prev := r.lastSnap[id]
		if prev.Status.Terminal() {
			terminalCount++
			continue
		}
		cur := a.Snapshot()
		if cur.Status.Terminal() {
			terminalCount++
		}
		if !reflect.DeepEqual(prev, cur) {
			r.lastSnap[id] = cur
			changed = true
		}
	}
	if terminalCount > maxTerminal {
		r.trimLocked(terminalCount)
		changed = true
	}
	r.mu.Unlock()
	if changed {
		r.notify()
	}
}

func (r *Registry) maybeStartTicker() {
	r.tickerMu.Lock()
	defer r.tickerMu.Unlock()
	if r.tickerStop != nil {
		return
	}
	r.mu.Lock()
	haveSubs := len(r.subs) > 0
	r.mu.Unlock()
	if !haveSubs {
		return
	}

	stop := make(chan struct{})
	r.tickerStop = stop
	safego.Go(func() {
		t := time.NewTicker(tickInterval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				r.tickOnce()
			case <-stop:
				return
			}
		}
	})
}

func (r *Registry) maybeStopTicker() {
	r.tickerMu.Lock()
	defer r.tickerMu.Unlock()
	if r.tickerStop == nil {
		return
	}
	r.mu.Lock()
	haveSubs := len(r.subs) > 0
	r.mu.Unlock()
	if haveSubs {
		return
	}
	close(r.tickerStop)
	r.tickerStop = nil
}
