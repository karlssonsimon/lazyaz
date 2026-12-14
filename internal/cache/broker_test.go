package cache

import (
	"context"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

func wrapNoop(p Page[string]) tea.Msg { return p }

// TestBrokerAbandonedSubscriberDoesNotWedgeStream is a regression test:
// subscribers legitimately stop draining their channel (handlers drop
// msg.Next for stale scopes; the parent drops pages for closed tabs).
// The worker must still finish the fetch and mark the stream Done —
// previously a full subscriber buffer blocked the worker forever and
// every later Subscribe joined the wedged "active" stream.
func TestBrokerAbandonedSubscriberDoesNotWedgeStream(t *testing.T) {
	b := NewBroker[string](NewMap[string](), func(s string) string { return s })

	// Subscribe but never run the returned cmd — the channel (cap 4) is
	// never drained, simulating an abandoned recv chain.
	fetchDone := make(chan struct{})
	cmd, _ := b.Subscribe("k", nil, func(ctx context.Context, send func([]string)) error {
		// Emit far more pages than the subscriber buffer holds. Sleep
		// past CoalesceInterval so each send flushes a page.
		for i := 0; i < 12; i++ {
			send([]string{"item"})
			time.Sleep(CoalesceInterval + 5*time.Millisecond)
		}
		close(fetchDone)
		return nil
	}, wrapNoop)
	_ = cmd // never invoked: subscriber is abandoned

	select {
	case <-fetchDone:
	case <-time.After(10 * time.Second):
		t.Fatal("fetch wedged: worker blocked on an abandoned subscriber")
	}

	// The stream must reach Done so future Subscribes start fresh
	// instead of joining a dead stream.
	deadline := time.Now().Add(5 * time.Second)
	for {
		b.mu.Lock()
		status := b.streams["k"].status
		b.mu.Unlock()
		if status == StreamDone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stream never reached Done: %v", status)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if got, ok := b.Get("k"); !ok || len(got) != 1 {
		t.Fatalf("store should hold the final snapshot, got %v ok=%v", got, ok)
	}
}

// TestBrokerLiveSubscriberGetsDonePage verifies drop-oldest delivery
// still hands a draining subscriber the final Done page with the full
// snapshot, even when intermediate pages were dropped.
func TestBrokerLiveSubscriberGetsDonePage(t *testing.T) {
	b := NewBroker[string](NewMap[string](), func(s string) string { return s })

	cmd, _ := b.Subscribe("k", nil, func(ctx context.Context, send func([]string)) error {
		for i := 0; i < 12; i++ {
			send([]string{string(rune('a' + i))})
			time.Sleep(CoalesceInterval + 5*time.Millisecond)
		}
		return nil
	}, wrapNoop)

	deadline := time.Now().Add(10 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("never received Done page")
		}
		msg := cmd()
		if msg == nil {
			t.Fatal("channel closed before Done page")
		}
		page := msg.(Page[string])
		if page.Done {
			if len(page.Items) != 12 {
				t.Fatalf("Done page should carry the full snapshot, got %d items", len(page.Items))
			}
			return
		}
		if page.Next == nil {
			t.Fatal("non-Done page missing Next")
		}
		cmd = page.Next
	}
}

func TestResetDiscardsBufferedAndLatePages(t *testing.T) {
	b := NewBroker(NewMap[string](), func(s string) string { return s })
	started := make(chan struct{})
	release := make(chan struct{})
	cmd, _ := b.Subscribe("key", nil, func(ctx context.Context, send func([]string)) error {
		send([]string{"old"})
		close(started)
		<-release
		send([]string{"late"})
		return ctx.Err()
	}, wrapNoop)
	<-started
	b.mu.Lock()
	old := b.streams["key"]
	b.mu.Unlock()
	b.Reset()
	b.Set("key", []string{"new"})
	close(release)
	if msg := cmd(); msg != nil {
		t.Fatalf("received old response: %v", msg)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		b.mu.Lock()
		done := old.subs == nil && old.items == nil
		b.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("finished stream kept buffered rows")
		}
		time.Sleep(time.Millisecond)
	}
	got, ok := b.Get("key")
	if !ok || len(got) != 1 || got[0] != "new" {
		t.Fatalf("stale worker replaced cache: %v", got)
	}
}
