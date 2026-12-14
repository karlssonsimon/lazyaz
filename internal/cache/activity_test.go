package cache

import (
	"testing"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/activity"
)

func TestFetchActivityBelongsToOneStream(t *testing.T) {
	b := NewBroker(NewMap[string](), func(s string) string { return s })
	key := "sub\x00container"
	old := &stream[string]{status: StreamDone, itemCount: 3, endedAt: time.Now()}
	current := &stream[string]{status: StreamActive}
	b.streams[key] = current
	a := newFetchActivity(b, "Blobs", key, old)
	if a.Kind() != activity.KindFetch || a.Title() != "Blobs · sub > container" {
		t.Fatal("wrong fetch label")
	}
	if a.ID() == newFetchActivity(b, "Blobs", key, current).ID() {
		t.Fatal("refresh reused activity ID")
	}
	a.Cancel()
	if current.status != StreamActive {
		t.Fatal("cancelled a later refresh")
	}
	got := a.Snapshot()
	if got.Status != activity.StatusDone || got.Items != 3 || got.FinishedAt != old.endedAt {
		t.Fatalf("history changed: %+v", got)
	}
}
