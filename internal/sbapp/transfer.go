package sbapp

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/activity"
)

var transferID atomic.Uint64
var errStopped = errors.New("transfer stopped")

type transferActivity struct {
	id, title string
	mu        sync.Mutex
	stopping  bool
	snapshot  activity.Snapshot
}

func startTransfer(reg *activity.Registry, title string) *transferActivity {
	a := &transferActivity{
		id:       fmt.Sprintf("bus-%d", transferID.Add(1)),
		title:    title,
		snapshot: activity.Snapshot{StartedAt: time.Now(), Status: activity.StatusRunning, Detail: "Cancel stops after the current batch"},
	}
	if reg != nil {
		reg.Register(a)
	}
	return a
}

func (a *transferActivity) ID() string          { return a.id }
func (a *transferActivity) Title() string       { return a.title }
func (a *transferActivity) Kind() activity.Kind { return activity.KindServiceBus }
func (a *transferActivity) Snapshot() activity.Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snapshot
}

func (a *transferActivity) Cancel() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.snapshot.Status.Terminal() {
		a.stopping = true
		a.snapshot.Detail = "Stopping after the current batch"
	}
}

func (a *transferActivity) progress(completed int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.snapshot.Items += completed
	if a.stopping {
		return errStopped
	}
	return nil
}

func (a *transferActivity) finish(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.snapshot.FinishedAt = time.Now()
	a.snapshot.Detail = ""
	switch {
	case errors.Is(err, errStopped):
		a.snapshot.Status = activity.StatusCancelled
	case err != nil:
		a.snapshot.Status = activity.StatusErrored
		a.snapshot.Err = err
	default:
		a.snapshot.Status = activity.StatusDone
	}
}
