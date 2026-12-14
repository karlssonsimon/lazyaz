package servicebus

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
)

type renewingSession struct {
	fakeSession
	until time.Time
	calls int
}

func (s *renewingSession) LockedUntil() time.Time { return s.until }
func (s *renewingSession) RenewSessionLock(context.Context, *azservicebus.RenewSessionLockOptions) error {
	s.calls++
	s.until = time.Now().Add(time.Minute)
	return nil
}

type renewingReceiver struct{ fakeSession }

func (s *renewingReceiver) RenewMessageLock(_ context.Context, msg *azservicebus.ReceivedMessage, _ *azservicebus.RenewMessageLockOptions) error {
	expiry := time.Now().Add(time.Minute)
	msg.LockedUntil = &expiry
	return nil
}

func TestLockRenewalFollowsLifetimeAndStopsOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := lockedForTest(3)
		expiry := time.Now().Add(time.Minute)
		session := &renewingSession{until: expiry}
		plain := &renewingReceiver{}
		r.receivers = []settler{session, plain}
		r.messages[0].settler = session
		r.messages[1].settler = session
		r.messages[2].settler = plain
		r.messages[2].raw.LockedUntil = &expiry
		result := make(chan error, 1)
		go func() { result <- r.RenewLocks(t.Context()) }()
		time.Sleep(31 * time.Second)
		synctest.Wait()
		if session.calls != 1 || !r.messages[2].raw.LockedUntil.After(expiry) {
			t.Fatal("expected one session renewal and a fresh message expiry")
		}
		r.Close(t.Context())
		synctest.Wait()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("renewal returned %v", err)
			}
		default:
			t.Fatal("closing did not stop renewal")
		}
	})
}

func TestExpiredMessageCannotBeResent(t *testing.T) {
	r := lockedForTest(1)
	expiry := time.Now().Add(-time.Minute)
	r.messages[0].raw.LockedUntil = &expiry
	var svc Service
	_, err := svc.RequeueLockedByID(t.Context(), Namespace{}, "target", r, map[string]struct{}{"a": {}})
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired lock: %v", err)
	}
}
