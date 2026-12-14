package app

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/karlssonsimon/lazyaz/internal/acapp"
	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/azure/appconfig"
	"github.com/karlssonsimon/lazyaz/internal/azure/blob"
	"github.com/karlssonsimon/lazyaz/internal/azure/keyvault"
	"github.com/karlssonsimon/lazyaz/internal/azure/servicebus"
	"github.com/karlssonsimon/lazyaz/internal/blobapp"
	"github.com/karlssonsimon/lazyaz/internal/dashapp"
	"github.com/karlssonsimon/lazyaz/internal/keymap"

	tea "charm.land/bubbletea/v2"
	"github.com/karlssonsimon/lazyaz/internal/kvapp"
	"github.com/karlssonsimon/lazyaz/internal/sbapp"
	"github.com/karlssonsimon/lazyaz/internal/ui"
)

type testCredential struct{ id string }

func (testCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{}, nil
}

func testConfig() ui.Config {
	scheme := ui.FallbackScheme()
	return ui.Config{ThemeName: scheme.Name, Schemes: []ui.Scheme{scheme}}
}

func TestNewModelAllowsNilDB(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	if len(m.tabs) != 1 {
		t.Fatalf("len(tabs) = %d, want 1", len(m.tabs))
	}
	if m.tabs[0].Kind != TabDashboard {
		t.Fatalf("tabs[0].Kind = %v, want %v", m.tabs[0].Kind, TabDashboard)
	}
}

func TestPostLoginSubsReconcilesDashboardTabs(t *testing.T) {
	cfg := testConfig()
	m := NewModel(nil, servicebus.NewService(nil), nil, nil, cfg, nil, keymap.Default())
	dm, ok := m.tabs[0].Model.(dashapp.Model)
	if !ok {
		t.Fatalf("tabs[0].Model = %T, want dashapp.Model", m.tabs[0].Model)
	}
	dm.SetSubscription(azure.Subscription{ID: "old", Name: "Old"})
	m.tabs[0].Model = dm
	m.width = 80
	m.height = 24

	updated, _ := m.handlePostLoginSubs(postLoginSubsMsg{subs: []azure.Subscription{{ID: "old", Name: "Old"}}})
	dash, ok := updated.tabs[0].Model.(dashapp.Model)
	if !ok {
		t.Fatalf("tabs[0].Model = %T, want dashapp.Model", updated.tabs[0].Model)
	}
	if len(dash.Subscriptions) != 1 || dash.Subscriptions[0].ID != "old" {
		t.Fatalf("dash.Subscriptions = %#v, want old subscription", dash.Subscriptions)
	}
	current, ok := dash.CurrentSubscription()
	if !ok {
		t.Fatal("dash.CurrentSubscription() ok = false, want true")
	}
	if current.ID != "old" || current.Name != "Old" {
		t.Fatalf("dash.CurrentSubscription() = %#v, want old subscription", current)
	}
}

func TestApplyNewCredentialAllowsNilRootServices(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("applyNewCredential panicked with nil services: %v", r)
		}
	}()
	m.applyNewCredential(testCredential{id: "new"}, "", "logged in")
}

func TestHandleOpenAzLoginAllowsNilBlobService(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	m.tenantPicker.open()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("handleOpenAzLogin panicked with nil blob service: %v", r)
		}
	}()

	updated, cmd := m.handleOpenAzLogin()
	if cmd != nil {
		t.Fatalf("handleOpenAzLogin returned command with nil blob service")
	}
	if updated.tenantPicker.active || updated.tenantPicker.loading {
		t.Fatalf("tenant picker state = active %v loading %v, want closed", updated.tenantPicker.active, updated.tenantPicker.loading)
	}
	notifications := updated.notifier.Snapshot()
	if len(notifications) == 0 || notifications[len(notifications)-1].Level != appshell.LevelError || !strings.Contains(notifications[len(notifications)-1].Message, "Azure credential unavailable") {
		t.Fatalf("last notification = %#v, want Azure credential unavailable error", notifications)
	}
}

func TestNewPerTabServicesCopyCredentialWithoutSharingService(t *testing.T) {
	cred := testCredential{id: "cred"}
	m := Model{
		blobSvc: blob.NewService(cred),
		sbSvc:   servicebus.NewService(cred),
		kvSvc:   keyvault.NewService(cred),
		acSvc:   appconfig.NewService(cred),
	}

	if got := m.newBlobService(); got == nil || got == m.blobSvc || got.Credential() != cred {
		t.Fatalf("newBlobService() = %#v, want distinct service with original credential", got)
	}
	if got := m.newServiceBusService(); got == nil || got == m.sbSvc || got.Credential() != cred {
		t.Fatalf("newServiceBusService() = %#v, want distinct service with original credential", got)
	}
	if got := m.newKeyVaultService(); got == nil || got == m.kvSvc || got.Credential() != cred {
		t.Fatalf("newKeyVaultService() = %#v, want distinct service with original credential", got)
	}
	if got := m.newAppConfigService(); got == nil || got == m.acSvc || got.Credential() != cred {
		t.Fatalf("newAppConfigService() = %#v, want distinct service with original credential", got)
	}

	empty := Model{}
	if got := empty.newBlobService(); got == nil || got.Credential() != nil {
		t.Fatalf("nil parent blob service produced %#v, want service with nil credential", got)
	}
	if got := empty.newServiceBusService(); got == nil || got.Credential() != nil {
		t.Fatalf("nil parent service bus service produced %#v, want service with nil credential", got)
	}
	if got := empty.newKeyVaultService(); got == nil || got.Credential() != nil {
		t.Fatalf("nil parent key vault service produced %#v, want service with nil credential", got)
	}
	if got := empty.newAppConfigService(); got == nil || got.Credential() != nil {
		t.Fatalf("nil parent app configuration service produced %#v, want service with nil credential", got)
	}
}

// credResolverField pulls a tab's CredResolver field via reflection so
// tests can verify every tab shares the same cache. Returns nil if the field
// is missing or not set.
func credResolverField(model any) any {
	field := reflect.ValueOf(model).FieldByName("CredResolver")
	if !field.IsValid() {
		return nil
	}
	return field.Interface()
}

func TestAddTabSharesCredentialCache(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	for _, kind := range []TabKind{TabBlob, TabServiceBus, TabKeyVault, TabAppConfig} {
		m.addTab(kind, "")
	}
	for _, tab := range m.tabs {
		if got := credResolverField(tab.Model); got != m.credCache {
			t.Fatalf("%v: expected shared credential cache, got %T", tab.Kind, got)
		}
	}
}

func TestClosingBackgroundTabReleasesModelAndPreservesFocus(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	m.addTab(TabBlob, "")
	m.addTab(TabKeyVault, "")
	m.activeIdx = 1
	activeID := m.tabs[1].ID
	m.closeTab(0)
	if m.tabs[m.activeIdx].ID != activeID {
		t.Fatal("closing earlier tab moved focus")
	}
	m.closeTab(1)
	if m.tabs[:cap(m.tabs)][1].Model != nil {
		t.Fatal("backing array retained a closed tab")
	}
}

func TestPostLoginSubsAfterTenantSwitchSeedsBrokerAtTenantScope(t *testing.T) {
	m := NewModel(blob.NewService(nil), servicebus.NewService(nil), keyvault.NewService(nil), appconfig.NewService(nil), testConfig(), nil, keymap.Default())
	subs := []azure.Subscription{{ID: "s1", TenantID: "tenant-A"}}

	// Tenant-switch path: applyNewCredential is called with a tenant ID.
	updated, _ := m.applyNewCredential(testCredential{id: "tenant-A-cred"}, "tenant-A", "Switched tenant")
	updated, _ = updated.handlePostLoginSubs(postLoginSubsMsg{subs: subs})

	if got, ok := updated.brokers.subscriptions.Get("tenant-A"); !ok || len(got) != 1 || got[0].ID != "s1" {
		t.Fatalf("broker.Get(tenant-A) = %v ok=%v, want seeded subs", got, ok)
	}
	if got, ok := updated.brokers.subscriptions.Get(""); ok && len(got) > 0 {
		t.Fatalf("broker.Get(\"\") leaked tenant-A subs: %v", got)
	}
}

func TestPostLoginSubsAfterAzLoginSeedsBrokerAtEmptyScope(t *testing.T) {
	m := NewModel(blob.NewService(nil), servicebus.NewService(nil), keyvault.NewService(nil), appconfig.NewService(nil), testConfig(), nil, keymap.Default())
	subs := []azure.Subscription{{ID: "s1", TenantID: "tenant-A"}}

	// az login path: tenantID is empty (default credential isn't pinned).
	updated, _ := m.applyNewCredential(testCredential{id: "default"}, "", "Logged in")
	updated, _ = updated.handlePostLoginSubs(postLoginSubsMsg{subs: subs})

	if got, ok := updated.brokers.subscriptions.Get(""); !ok || len(got) != 1 {
		t.Fatalf("broker.Get(\"\") = %v ok=%v, want seeded subs", got, ok)
	}
}

func TestAddTabUsesPrivateServices(t *testing.T) {
	cred := testCredential{id: "cred"}
	m := NewModel(blob.NewService(cred), servicebus.NewService(cred), keyvault.NewService(cred), appconfig.NewService(cred), testConfig(), nil, keymap.Default())

	m.addTab(TabBlob, "")
	if child, ok := m.tabs[m.activeIdx].Model.(blobapp.Model); !ok || servicePointer(child) == 0 || servicePointer(child) == reflect.ValueOf(m.blobSvc).Pointer() {
		t.Fatalf("blob tab service pointer = %#x, want private service", servicePointer(child))
	}

	m.addTab(TabServiceBus, "")
	if child, ok := m.tabs[m.activeIdx].Model.(sbapp.Model); !ok || servicePointer(child) == 0 || servicePointer(child) == reflect.ValueOf(m.sbSvc).Pointer() {
		t.Fatalf("service bus tab service pointer = %#x, want private service", servicePointer(child))
	}

	m.addTab(TabKeyVault, "")
	if child, ok := m.tabs[m.activeIdx].Model.(kvapp.Model); !ok || servicePointer(child) == 0 || servicePointer(child) == reflect.ValueOf(m.kvSvc).Pointer() {
		t.Fatalf("key vault tab service pointer = %#x, want private service", servicePointer(child))
	}

	m.addTab(TabDashboard, "")
	if child, ok := m.tabs[m.activeIdx].Model.(dashapp.Model); !ok || servicePointer(child) == 0 || servicePointer(child) == reflect.ValueOf(m.sbSvc).Pointer() {
		t.Fatalf("dashboard tab service pointer = %#x, want private service", servicePointer(child))
	}
}

func servicePointer(model any) uintptr {
	return reflect.ValueOf(model).FieldByName("service").Pointer()
}

func serviceCredential(model any) azcore.TokenCredential {
	value := reflect.New(reflect.ValueOf(model).Type())
	value.Elem().Set(reflect.ValueOf(model))
	field := value.Elem().FieldByName("service")
	service := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface()
	switch svc := service.(type) {
	case *blob.Service:
		return svc.Credential()
	case *servicebus.Service:
		return svc.Credential()
	case *keyvault.Service:
		return svc.Credential()
	case *appconfig.Service:
		return svc.Credential()
	default:
		return nil
	}
}

// TestConfigTabsDoNotInheritEarlierTabSubscription pins the rule that
// each config-driven tab applies its own configured subscription rather
// than inheriting the one the previously-added tab just received. With
// the subscriptions broker warm, the old behavior had every tab after
// the first show whatever the first tab landed on.
func TestConfigTabsDoNotInheritEarlierTabSubscription(t *testing.T) {
	cred := testCredential{id: "cred"}
	m := NewModel(blob.NewService(cred), servicebus.NewService(cred), keyvault.NewService(cred), appconfig.NewService(cred), testConfig(), nil, keymap.Default())

	subs := []azure.Subscription{
		{ID: "sub-A", Name: "A"},
		{ID: "sub-B", Name: "B"},
	}
	// Fresh tabs hydrate at Tenant="" — seed the broker there so
	// TryApplyPreferredSubscription has data to match against during
	// addTab construction.
	m.brokers.subscriptions.Set("", subs)

	m.tabs = nil
	m.activeIdx = 0
	m.addTab(TabBlob, "sub-A")
	m.addTab(TabServiceBus, "sub-B")

	first, ok := m.tabs[0].Model.(subscriptionTab)
	if !ok {
		t.Fatalf("tabs[0].Model = %T, want subscriptionTab", m.tabs[0].Model)
	}
	got1, has := first.CurrentSubscription()
	if !has || got1.ID != "sub-A" {
		t.Fatalf("tabs[0] sub = %v has=%v, want sub-A", got1, has)
	}

	second, ok := m.tabs[1].Model.(subscriptionTab)
	if !ok {
		t.Fatalf("tabs[1].Model = %T, want subscriptionTab", m.tabs[1].Model)
	}
	got2, has := second.CurrentSubscription()
	if !has || got2.ID != "sub-B" {
		t.Fatalf("tabs[1] sub = %v has=%v, want sub-B (inherited from tabs[0]?)", got2, has)
	}
}

func TestPostLoginSubsReappliesMatchedSubscription(t *testing.T) {
	oldSub := azure.Subscription{ID: "sub", Name: "Old", TenantID: "old-tenant"}
	matched := azure.Subscription{ID: "sub", Name: "New", TenantID: "new-tenant"}
	m := NewModel(blob.NewService(nil), servicebus.NewService(nil), keyvault.NewService(nil), appconfig.NewService(nil), testConfig(), nil, keymap.Default())
	m.tabs = nil
	m.activeIdx = 0
	m.addTab(TabBlob, "")
	m.addTab(TabServiceBus, "")
	m.addTab(TabKeyVault, "")
	m.addTab(TabDashboard, "")

	for i := range m.tabs {
		switch child := m.tabs[i].Model.(type) {
		case blobapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		case sbapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		case kvapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		case dashapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		}
	}

	updated, _ := m.handlePostLoginSubs(postLoginSubsMsg{subs: []azure.Subscription{matched}})

	for _, tab := range updated.tabs {
		var current azure.Subscription
		var ok bool
		switch child := tab.Model.(type) {
		case blobapp.Model:
			current, ok = child.CurrentSubscription()
		case sbapp.Model:
			current, ok = child.CurrentSubscription()
		case kvapp.Model:
			current, ok = child.CurrentSubscription()
		case dashapp.Model:
			current, ok = child.CurrentSubscription()
		default:
			t.Fatalf("unexpected tab model %T", tab.Model)
		}
		if !ok || current != matched {
			t.Fatalf("%v current subscription = %#v, %v; want %#v, true", tab.Kind, current, ok, matched)
		}
	}
}

func TestPostLoginSubsUpdatesPrivateServiceCredentialForMatchedSubscription(t *testing.T) {
	oldCred := testCredential{id: "old"}
	newCred := testCredential{id: "new"}
	oldSub := azure.Subscription{ID: "sub", Name: "Old", TenantID: "old-tenant"}
	matched := azure.Subscription{ID: "sub", Name: "New"}
	m := NewModel(blob.NewService(oldCred), servicebus.NewService(oldCred), keyvault.NewService(oldCred), appconfig.NewService(oldCred), testConfig(), nil, keymap.Default())
	m.tabs = nil
	m.activeIdx = 0
	m.addTab(TabBlob, "")
	m.addTab(TabServiceBus, "")
	m.addTab(TabKeyVault, "")
	m.addTab(TabDashboard, "")

	for i := range m.tabs {
		switch child := m.tabs[i].Model.(type) {
		case blobapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		case sbapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		case kvapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		case dashapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		}
	}

	updated, _ := m.applyNewCredential(newCred, "", "logged in")
	updated, _ = updated.handlePostLoginSubs(postLoginSubsMsg{subs: []azure.Subscription{matched}})

	for _, tab := range updated.tabs {
		if got := serviceCredential(tab.Model); got != newCred {
			t.Fatalf("%v service credential = %#v, want new credential", tab.Kind, got)
		}
	}
}

func TestPostLoginSubsUpdatesPrivateServiceCredentialWhenSubscriptionGone(t *testing.T) {
	oldCred := testCredential{id: "old"}
	newCred := testCredential{id: "new"}
	oldSub := azure.Subscription{ID: "old-sub", Name: "Old"}
	newSub := azure.Subscription{ID: "new-sub", Name: "New"}
	m := NewModel(blob.NewService(oldCred), servicebus.NewService(oldCred), keyvault.NewService(oldCred), appconfig.NewService(oldCred), testConfig(), nil, keymap.Default())
	m.tabs = nil
	m.activeIdx = 0
	m.addTab(TabBlob, "")
	m.addTab(TabServiceBus, "")
	m.addTab(TabKeyVault, "")
	m.addTab(TabDashboard, "")

	for i := range m.tabs {
		switch child := m.tabs[i].Model.(type) {
		case blobapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		case sbapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		case kvapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		case dashapp.Model:
			child.SetSubscription(oldSub)
			m.tabs[i].Model = child
		}
	}

	updated, _ := m.applyNewCredential(newCred, "", "logged in")
	updated, _ = updated.handlePostLoginSubs(postLoginSubsMsg{subs: []azure.Subscription{newSub}})

	for _, tab := range updated.tabs {
		if got := serviceCredential(tab.Model); got != newCred {
			t.Fatalf("%v service credential = %#v, want new credential", tab.Kind, got)
		}
		switch child := tab.Model.(type) {
		case blobapp.Model:
			if child.HasSubscription || !child.SubOverlay.Active || len(child.Subscriptions) != 1 || child.Subscriptions[0] != newSub {
				t.Fatalf("blob gone state = has:%v overlay:%v subs:%#v", child.HasSubscription, child.SubOverlay.Active, child.Subscriptions)
			}
		case sbapp.Model:
			if child.HasSubscription || !child.SubOverlay.Active || len(child.Subscriptions) != 1 || child.Subscriptions[0] != newSub {
				t.Fatalf("service bus gone state = has:%v overlay:%v subs:%#v", child.HasSubscription, child.SubOverlay.Active, child.Subscriptions)
			}
		case kvapp.Model:
			if child.HasSubscription || !child.SubOverlay.Active || len(child.Subscriptions) != 1 || child.Subscriptions[0] != newSub {
				t.Fatalf("key vault gone state = has:%v overlay:%v subs:%#v", child.HasSubscription, child.SubOverlay.Active, child.Subscriptions)
			}
		case dashapp.Model:
			if child.HasSubscription || !child.SubOverlay.Active || len(child.Subscriptions) != 1 || child.Subscriptions[0] != newSub {
				t.Fatalf("dashboard gone state = has:%v overlay:%v subs:%#v", child.HasSubscription, child.SubOverlay.Active, child.Subscriptions)
			}
		default:
			t.Fatalf("unexpected tab model %T", tab.Model)
		}
	}
}

// searchKeyStub stands in for a tab whose buffer may or may not be
// focused, so the routing decision can be tested without a real tab.
type searchKeyStub struct {
	focused bool
}

func (s searchKeyStub) Init() tea.Cmd                       { return nil }
func (s searchKeyStub) Update(tea.Msg) (tea.Model, tea.Cmd) { return s, nil }
func (s searchKeyStub) View() tea.View                      { return tea.NewView("") }

func (s searchKeyStub) BufferSearchFocused() bool { return s.focused }

// ? and N open help and notifications everywhere except a focused
// preview buffer, where they are the vim search keys.
func TestActiveChildOwnsSearchKeys(t *testing.T) {
	km := keymap.Default()

	tests := []struct {
		name    string
		focused bool
		key     string
		want    bool
	}{
		{"forward search reaches a focused buffer", true, "/", true},
		{"backward search reaches a focused buffer", true, "?", true},
		{"next reaches a focused buffer", true, "n", true},
		{"previous reaches a focused buffer", true, "N", true},
		{"help key is not claimed when unfocused", false, "?", false},
		{"notifications key is not claimed when unfocused", false, "N", false},
		{"unrelated key is never claimed", true, "x", false},
		{"quit is never claimed", true, "q", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Model{keymap: km}
			m.tabs = []Tab{{Model: searchKeyStub{focused: tt.focused}}}
			m.activeIdx = 0

			if got := m.activeChildOwnsSearchKeys(tt.key); got != tt.want {
				t.Errorf("activeChildOwnsSearchKeys(%q) = %v, want %v", tt.key, got, tt.want)
			}
		})
	}
}

// A tab that does not implement searchableTab never claims the keys.
func TestActiveChildOwnsSearchKeysIgnoresPlainTabs(t *testing.T) {
	m := &Model{keymap: keymap.Default()}
	m.tabs = []Tab{{Model: nil}}
	m.activeIdx = 0

	if m.activeChildOwnsSearchKeys("?") {
		t.Error("a tab without a searchable buffer claimed the search keys")
	}
}

// A refresh rebuilds every credential: the shared services get a new one
// for the tenant they were scoped to, and each tab's private service gets
// a new one for its own subscription's tenant, without the tab moving.
func TestRefreshCredentialsRebuildsSharedAndTabCredentials(t *testing.T) {
	oldCred := testCredential{id: "old"}
	m := NewModel(blob.NewService(oldCred), servicebus.NewService(oldCred), keyvault.NewService(oldCred), appconfig.NewService(oldCred), testConfig(), nil, keymap.Default())
	built := map[string]int{}
	m.credCache = newCredentialCache(func(id string) (azcore.TokenCredential, error) {
		built[id]++
		return testCredential{id: fmt.Sprintf("%s#%d", id, built[id])}, nil
	})
	m.credTenantID = "home"

	sub := azure.Subscription{ID: "sub", Name: "Sub", TenantID: "other"}
	m.tabs = nil
	m.activeIdx = 0
	m.addTab(TabServiceBus, "")
	m.addTab(TabBlob, "")
	child := m.tabs[0].Model.(sbapp.Model)
	child.SetSubscription(sub)
	m.tabs[0].Model = child
	if got := serviceCredential(m.tabs[0].Model); got != (testCredential{id: "other#1"}) {
		t.Fatalf("setup: tab credential = %#v, want the first one built for its tenant", got)
	}

	m.refreshCredentials()

	if got := m.sbSvc.Credential(); got != (testCredential{id: "home#1"}) {
		t.Errorf("shared credential = %#v, want a new one for the tenant it was scoped to", got)
	}
	if got := serviceCredential(m.tabs[0].Model); got != (testCredential{id: "other#2"}) {
		t.Errorf("tab with a subscription: credential = %#v, want a rebuilt one for its tenant", got)
	}
	if got := serviceCredential(m.tabs[1].Model); got != (testCredential{id: "home#1"}) {
		t.Errorf("tab without a subscription: credential = %#v, want the shared one", got)
	}
	if got, ok := m.tabs[0].Model.(sbapp.Model).CurrentSubscription(); !ok || got.ID != sub.ID {
		t.Errorf("tab subscription = %#v, %v; want it left on %q", got, ok, sub.ID)
	}
}

func TestRefreshCredentialsReportsFailure(t *testing.T) {
	oldCred := testCredential{id: "old"}
	m := NewModel(nil, servicebus.NewService(oldCred), nil, nil, testConfig(), nil, keymap.Default())
	m.credCache = newCredentialCache(func(string) (azcore.TokenCredential, error) {
		return nil, errors.New("no az session")
	})

	m.refreshCredentials()

	if got := m.sbSvc.Credential(); got != oldCred {
		t.Errorf("shared credential = %#v, want it left alone when the rebuild fails", got)
	}
}

// A tenant switch records the tenant so a later refresh rebuilds for it.
func TestApplyNewCredentialRecordsTenant(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())

	updated, _ := m.applyNewCredential(testCredential{id: "a"}, "tenant-A", "Switched tenant")
	if updated.credTenantID != "tenant-A" {
		t.Errorf("credTenantID = %q after a tenant switch, want tenant-A", updated.credTenantID)
	}
	updated, _ = updated.applyNewCredential(testCredential{id: "b"}, "", "Logged in")
	if updated.credTenantID != "" {
		t.Errorf("credTenantID = %q after a login, want it cleared", updated.credTenantID)
	}
}

// Palette hints come from the active keymap, so a rebind (or the standard
// keymap) shows the key that really runs the command.
func TestPaletteHintsFollowKeymap(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	m.keymap.NewTab = keymap.New("ctrl+n")
	m.keymap.NextTab = keymap.New("ctrl+pgdown")
	m.keymap.ToggleThemePicker = keymap.New("ctrl+t")
	m.keymap.Jump1 = keymap.New("ctrl+1")
	m.tabs = nil
	m.activeIdx = 0
	for i := 0; i < 10; i++ {
		m.addTab(TabBlob, "")
	}

	want := map[string]string{
		"New Tab: Service Bus":              "ctrl+n",
		"Next Tab":                          "ctrl+pgdown",
		"Theme Picker":                      "ctrl+t",
		"Go to Tab 1: " + TabBlob.String():  "ctrl+1",
		"Go to Tab 2: " + TabBlob.String():  "alt+2",
		"Go to Tab 10: " + TabBlob.String(): "", // no key jumps past the ninth tab
		"Quit":                              "ctrl+c",
	}
	seen := 0
	for _, c := range m.buildCommands() {
		hint, ok := want[c.name]
		if !ok {
			continue
		}
		seen++
		if c.hint != hint {
			t.Errorf("%q hint = %q, want %q", c.name, c.hint, hint)
		}
	}
	if seen != len(want) {
		t.Errorf("found %d of %d expected commands", seen, len(want))
	}
}

func TestPickerRejectsUnavailableTenantAcrossExplorers(t *testing.T) {
	sub := azure.Subscription{ID: "new-sub", Name: "New", TenantID: "new-tenant"}
	for _, kind := range []TabKind{TabBlob, TabServiceBus, TabKeyVault, TabAppConfig, TabDashboard} {
		t.Run(kind.String(), func(t *testing.T) {
			m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
			var requested string
			m.credCache = newCredentialCache(func(tenant string) (azcore.TokenCredential, error) {
				requested = tenant
				return nil, errors.New("credential unavailable")
			})
			m.addTab(kind, "")
			child := m.tabs[m.activeIdx].Model.(subscriptionTab).WithSubscriptions([]azure.Subscription{sub})
			updated, _ := child.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			if requested != sub.TenantID {
				t.Fatalf("resolved %q, want %q", requested, sub.TenantID)
			}
			if got, ok := updated.(subscriptionTab).CurrentSubscription(); ok {
				t.Fatalf("selected %#v after credential failure", got)
			}
		})
	}
}

type lateResult struct{ discarded *bool }

func (r lateResult) Discard() { *r.discarded = true }

func TestClosedTabDiscardsLateResourcesAndEditorRequest(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	m.addTab(TabAppConfig, "")
	id := m.tabs[len(m.tabs)-1].ID
	req := wrapMsg(id, acapp.ExternalEditRequestMsg{Argv: []string{"editor"}})
	if wrapped, ok := req.(tabMsg); !ok || wrapped.tabID != id {
		t.Fatal("editor lost originating tab")
	}
	m.addTab(TabBlob, "")
	m.closeTabByID(id)
	if _, cmd := m.Update(req); cmd != nil {
		t.Fatal("closed tab started editor")
	}
	discarded := false
	m.Update(wrapMsg(id, lateResult{&discarded}))
	if !discarded {
		t.Fatal("late result leaked resources")
	}
}

func TestConfigWarningsBecomeStartupNotifications(t *testing.T) {
	cfg := testConfig()
	cfg.Warnings = []string{"config.json line 3: unexpected comma"}
	m := NewModel(nil, nil, nil, nil, cfg, nil, keymap.Default())
	entries := m.notifier.Snapshot()
	if len(entries) != 1 || entries[0].Level != appshell.LevelWarn || entries[0].Message != cfg.Warnings[0] {
		t.Fatalf("notifications: %+v", entries)
	}
	if !m.toastTickActive {
		t.Fatal("startup toast would never expire without a tick")
	}
	quiet := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	if quiet.notifier.Len() != 0 || quiet.toastTickActive {
		t.Fatal("clean config raised a notification")
	}
}

func TestUnknownStartupTabIsReported(t *testing.T) {
	cfg := testConfig()
	cfg.Tabs = []ui.TabConfig{{Kind: "blobb"}, {Kind: "keyvault"}}
	m := NewModel(nil, nil, nil, nil, cfg, nil, keymap.Default())
	entries := m.notifier.Snapshot()
	if len(entries) != 1 || entries[0].Level != appshell.LevelWarn || !strings.Contains(entries[0].Message, `"blobb"`) {
		t.Fatalf("notifications: %+v", entries)
	}
	if len(m.tabs) != 1 || m.tabs[0].Kind != TabKeyVault {
		t.Fatalf("tabs: %+v", m.tabs)
	}
}
