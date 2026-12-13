package appshell

import (
	"context"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/karlssonsimon/lazyaz/internal/azure"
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
