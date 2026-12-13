package activity

import (
	"context"
	"errors"
	"testing"
)

func TestTransferCancelKeepsCompletedCount(t *testing.T) {
	r := NewRegistry()
	a := StartTransfer(r, KindServiceBus, "move", nil)
	if err := a.Progress(50); err != nil {
		t.Fatal(err)
	}
	r.Snapshot()[0].Activity.Cancel()
	err := a.Progress(12)
	if !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	a.Finish(err)
	got := r.Snapshot()[0].Snapshot
	if got.Status != StatusCancelled || got.Items != 62 || got.FinishedAt.IsZero() {
		t.Fatalf("%+v", got)
	}
}

func TestTransferCancelDoesNotHideFailure(t *testing.T) {
	a := StartTransfer(nil, KindServiceBus, "move", nil)
	a.Cancel()
	err := errors.New("completion failed")
	a.Finish(err)
	got := a.Snapshot()
	if got.Status != StatusErrored || got.Err != err {
		t.Fatalf("%+v", got)
	}
}

func TestDownloadCancelInterruptsCurrentFile(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := StartTransfer(nil, KindDownload, "download", cancel)
	a.Progress(2)
	a.Cancel()
	if ctx.Err() != context.Canceled {
		t.Fatal("download still running")
	}
	a.Finish(ctx.Err())
	got := a.Snapshot()
	if got.Items != 2 || got.Status != StatusCancelled {
		t.Fatalf("%+v", got)
	}
}
