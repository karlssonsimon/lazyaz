package appshell

import (
	"context"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/cache"
)

type tenantCredential string

func (tenantCredential) CredentialFor(id string) (azcore.TokenCredential, error) {
	return tenantCredential(id), nil
}
func (tenantCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	panic("unexpected token request")
}

func TestUseSubscriptionSwitchesServiceAndCacheTogether(t *testing.T) {
	m := Model{CredResolver: tenantCredential("old"), Tenant: "old", HasSubscription: true}
	m.SubOverlay.Open()
	sub := azure.Subscription{ID: "new-sub", TenantID: "new"}
	var got azcore.TokenCredential
	if !m.UseSubscription(sub, func(c azcore.TokenCredential) { got = c }) {
		t.Fatal("failed to switch")
	}
	if m.CurrentSub != sub || m.Tenant != "new" || got != tenantCredential("new") || m.SubOverlay.Active {
		t.Fatal("tenant scope inconsistent")
	}
}

type subscriptionFixture struct{}

func (subscriptionFixture) ListSubscriptions(_ context.Context, send func([]azure.Subscription)) error {
	send([]azure.Subscription{{TenantID: "old", ID: "one"}})
	return nil
}

func TestSubscriptionFetchCompletesAfterTenantSwitch(t *testing.T) {
	broker := cache.NewBroker[azure.Subscription](cache.NewMap[azure.Subscription](), func(s azure.Subscription) string { return s.ID })
	m := Model{Tenant: "old"}
	cmd := m.FetchSubscriptionsCmd(subscriptionFixture{}, broker)
	m.SetSubscription(azure.Subscription{TenantID: "new", ID: "two"})
	m.SetLoading(2)
	m.LoadingSpinnerID = 42
	for cmd != nil {
		msg := cmd().(SubscriptionsLoadedMsg)
		_, _, next := m.HandleSubscriptionsLoaded(msg)
		if next != nil || !m.Loading || m.LoadingPane != 2 || len(m.Subscriptions) != 0 {
			t.Fatal("late subscription page changed current scope")
		}
		cmd = msg.Next
	}
	if _, ok := broker.Get("new"); ok {
		t.Fatal("old subscriptions cached against new tenant")
	}
	if got, ok := broker.Get("old"); !ok || len(got) != 1 {
		t.Fatal("original fetch was lost")
	}
}
