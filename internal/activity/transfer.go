package activity

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

var transferID atomic.Uint64
var ErrStopped = errors.New("transfer stopped")

type Transfer struct {
	id, title string
	kind      Kind
	cancel    context.CancelFunc
	mu        sync.Mutex
	stopping  bool
	snapshot  Snapshot
}

// StartTransfer registers an item counter. Operations without a cancel
// function check Progress between batches to stop safely.
func StartTransfer(reg *Registry, kind Kind, title string, cancel context.CancelFunc) *Transfer {
	a := &Transfer{
		id:       fmt.Sprintf("transfer-%d", transferID.Add(1)),
		kind:     kind,
		cancel:   cancel,
		title:    title,
		snapshot: Snapshot{StartedAt: time.Now(), Status: StatusRunning},
	}
	if cancel == nil {
		a.snapshot.Detail = "Cancel stops after the current batch"
	}
	if reg != nil {
		reg.Register(a)
	}
	return a
}

func (a *Transfer) ID() string    { return a.id }
func (a *Transfer) Title() string { return a.title }
func (a *Transfer) Kind() Kind    { return a.kind }
func (a *Transfer) Snapshot() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snapshot
}

func (a *Transfer) Cancel() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.snapshot.Status.Terminal() {
		a.stopping = true
		if a.cancel != nil {
			a.snapshot.Detail = "Cancelling"
			a.cancel()
		} else {
			a.snapshot.Detail = "Stopping after the current batch"
		}
	}
}

func (a *Transfer) Progress(completed int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.snapshot.Items += completed
	if a.stopping {
		return ErrStopped
	}
	return nil
}

func (a *Transfer) Finish(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.snapshot.FinishedAt = time.Now()
	a.snapshot.Detail = ""
	switch {
	case errors.Is(err, ErrStopped), a.stopping && errors.Is(err, context.Canceled):
		a.snapshot.Status = StatusCancelled
	case err != nil:
		a.snapshot.Status = StatusErrored
		a.snapshot.Err = err
	default:
		a.snapshot.Status = StatusDone
	}
}
