package servicebus

import (
	"context"
	"fmt"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
)

type sessionRenewer interface {
	LockedUntil() time.Time
	RenewSessionLock(context.Context, *azservicebus.RenewSessionLockOptions) error
}

type messageRenewer interface {
	RenewMessageLock(context.Context, *azservicebus.ReceivedMessage, *azservicebus.RenewMessageLockOptions) error
}

func (m LockedMessage) expiresAt() time.Time {
	if session, ok := m.settler.(sessionRenewer); ok {
		return session.LockedUntil()
	}
	if m.raw != nil && m.raw.LockedUntil != nil {
		return *m.raw.LockedUntil
	}
	return time.Time{}
}

// RenewLocks waits until halfway to the earliest expiry. Close cancels
// the wait. The SDK updates the expiry in place, so renewal shares the
// settlement mutex and only runs on the background command.
func (r *ReceivedMessages) RenewLocks(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.mu.Lock()
	r.stopRenewal = cancel
	r.mu.Unlock()
	for {
		r.mu.Lock()
		var expiry time.Time
		for _, msg := range r.messages {
			if msg.raw == nil {
				continue
			}
			until := msg.expiresAt()
			if !until.IsZero() && (expiry.IsZero() || until.Before(expiry)) {
				expiry = until
			}
		}
		r.mu.Unlock()
		if expiry.IsZero() {
			return nil
		}
		remaining := time.Until(expiry)
		if remaining <= 0 {
			return fmt.Errorf("a message or session lock expired")
		}
		timer := time.NewTimer(remaining / 2)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		r.mu.Lock()
		err := r.renewLocked(ctx)
		r.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

func (r *ReceivedMessages) renewLocked(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// A single session lock covers every message received on its link.
	seen := make(map[sessionRenewer]bool)
	var renew []func() error
	for _, msg := range r.messages {
		if msg.raw == nil {
			continue
		}
		if session, ok := msg.settler.(sessionRenewer); ok {
			if !seen[session] {
				seen[session] = true
				renew = append(renew, func() error { return session.RenewSessionLock(ctx, nil) })
			}
		} else if receiver, ok := msg.settler.(messageRenewer); ok {
			renew = append(renew, func() error { return receiver.RenewMessageLock(ctx, msg.raw, nil) })
		}
	}
	for _, err := range settleEach(len(renew), func(i int) error { return renew[i]() }) {
		if err != nil {
			return err
		}
	}
	return nil
}
