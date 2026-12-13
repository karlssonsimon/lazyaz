package sbapp

import (
	"errors"
	"testing"

	"github.com/karlssonsimon/lazyaz/internal/activity"
)

func TestTransferCancelKeepsCompletedCount(t *testing.T) {
	r := activity.NewRegistry()
	a := startTransfer(r, "move")
	if err := a.progress(50); err != nil {
		t.Fatal(err)
	}
	r.Snapshot()[0].Activity.Cancel()
	err := a.progress(12)
	if !errors.Is(err, errStopped) {
		t.Fatal(err)
	}
	a.finish(err)
	got := r.Snapshot()[0].Snapshot
	if got.Status != activity.StatusCancelled || got.Items != 62 || got.FinishedAt.IsZero() {
		t.Fatalf("%+v", got)
	}
}

func TestTransferCancelDoesNotHideFailure(t *testing.T) {
	a := startTransfer(nil, "move")
	a.Cancel()
	err := errors.New("completion failed")
	a.finish(err)
	got := a.Snapshot()
	if got.Status != activity.StatusErrored || got.Err != err {
		t.Fatalf("%+v", got)
	}
}
