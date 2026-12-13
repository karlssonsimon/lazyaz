package app

import (
	tea "charm.land/bubbletea/v2"
	"github.com/karlssonsimon/lazyaz/internal/acapp"
	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/azure/appconfig"
	"github.com/karlssonsimon/lazyaz/internal/azure/blob"
	"github.com/karlssonsimon/lazyaz/internal/azure/keyvault"
	"github.com/karlssonsimon/lazyaz/internal/azure/servicebus"
	"github.com/karlssonsimon/lazyaz/internal/blobapp"
	"github.com/karlssonsimon/lazyaz/internal/dashapp"
	"github.com/karlssonsimon/lazyaz/internal/kvapp"
	"github.com/karlssonsimon/lazyaz/internal/sbapp"
)

func (m *Model) newBlobService() *blob.Service {
	if m.blobSvc == nil {
		return blob.NewService(nil)
	}
	return blob.NewService(m.blobSvc.Credential())
}

func (m *Model) newServiceBusService() *servicebus.Service {
	if m.sbSvc == nil {
		return servicebus.NewService(nil)
	}
	return servicebus.NewService(m.sbSvc.Credential())
}

func (m *Model) newKeyVaultService() *keyvault.Service {
	if m.kvSvc == nil {
		return keyvault.NewService(nil)
	}
	return keyvault.NewService(m.kvSvc.Credential())
}

func (m *Model) newAppConfigService() *appconfig.Service {
	if m.acSvc == nil {
		return appconfig.NewService(nil)
	}
	return appconfig.NewService(m.acSvc.Credential())
}

// setTabStatus pokes a status string into the given tab's appshell so
// the user sees parent-level warnings (e.g. unknown tab kinds) on the
// child's status bar — the parent has no status bar of its own.
func (m *Model) setTabStatus(idx int, status string) {
	if idx < 0 || idx >= len(m.tabs) {
		return
	}
	if child, ok := m.tabs[idx].Model.(notifyingTab); ok {
		m.tabs[idx].Model = child.WithNotification(appshell.LevelWarn, status)
	}
}

func (m *Model) addTab(kind TabKind, preferredSub string) {
	id := m.nextID
	m.nextID++

	// Inherit the active tab's subscription so new tabs opened from the
	// picker start in context. An explicitly configured preferredSub
	// (e.g. from the startup tabs config or a dashboard drill-in) wins
	// over inheritance — otherwise a second config tab would just adopt
	// the first tab's sub and the per-tab Subscription setting would be
	// ignored.
	sub, hasSub := m.activeSubscription()

	// applyInitialSub wires up the tab's starting subscription. If a
	// preferredSub is set and matches a known subscription, apply it
	// immediately; otherwise stash it on the model so
	// handleSubscriptionsLoaded can apply it once a fetch completes.
	// Without an explicit preferred sub, fall back to inheriting from
	// the active tab.
	//
	// Note: SetSubscription must be called on the *outer* app model
	// pointer (e.g. *blobapp.Model), not the embedded *appshell.Model.
	// Each app overrides SetSubscription to also seed the per-resource
	// fetch session — passing the embedded pointer would dispatch to
	// the appshell base method and the override would never run, which
	// silently drops the data on the next fetch.
	applyInitialSub := func(s interface {
		SetSubscription(azure.Subscription)
		SetPreferredSubscription(string)
		TryApplyPreferredSubscription() (azure.Subscription, bool)
	}) {
		if preferredSub != "" {
			s.SetPreferredSubscription(preferredSub)
			if matched, ok := s.TryApplyPreferredSubscription(); ok {
				s.SetSubscription(matched)
			}
			return
		}
		if hasSub {
			s.SetSubscription(sub)
		}
	}

	var child tea.Model
	switch kind {
	// CredResolver must be set before applyInitialSub: that calls
	// SetSubscription, which fetches the tenant-scoped credential through
	// the resolver. Without this, the initial sub would silently skip the
	// credential swap and fall back to the service's default.
	case TabBlob:
		bm := blobapp.NewModelWithCache(m.newBlobService(), m.cfg, blobapp.BlobStores{
			Subscriptions: m.brokers.subscriptions,
			Accounts:      m.brokers.blobAccounts,
			Containers:    m.brokers.blobContainers,
			Blobs:         m.brokers.blobs,
			Usage:         m.db,
		}, m.keymap)
		bm.EmbeddedMode = true
		bm.Notifier = m.notifier
		bm.Activities = m.sharedActivities
		bm.CredResolver = m.credCache
		applyInitialSub(&bm)
		child = bm
	case TabServiceBus:
		sm := sbapp.NewModelWithCache(m.newServiceBusService(), m.cfg, sbapp.SBStores{
			Subscriptions: m.brokers.subscriptions,
			Namespaces:    m.brokers.sbNamespaces,
			Entities:      m.brokers.sbEntities,
			TopicSubs:     m.brokers.sbTopicSubs,
			Usage:         m.db,
		}, m.keymap)
		sm.EmbeddedMode = true
		sm.Notifier = m.notifier
		sm.Activities = m.sharedActivities
		sm.CredResolver = m.credCache
		applyInitialSub(&sm)
		child = sm
	case TabKeyVault:
		kvm := kvapp.NewModelWithCache(m.newKeyVaultService(), m.cfg, kvapp.KVStores{
			Subscriptions: m.brokers.subscriptions,
			Vaults:        m.brokers.kvVaults,
			Secrets:       m.brokers.kvSecrets,
			Versions:      m.brokers.kvVersions,
			Certs:         m.brokers.kvCerts,
			CertVersions:  m.brokers.kvCertVersions,
			Keys:          m.brokers.kvKeys,
			KeyVersions:   m.brokers.kvKeyVersions,
		}, m.keymap)
		kvm.EmbeddedMode = true
		kvm.Notifier = m.notifier
		kvm.Activities = m.sharedActivities
		kvm.CredResolver = m.credCache
		applyInitialSub(&kvm)
		child = kvm
	case TabAppConfig:
		am := acapp.NewModelWithCache(m.newAppConfigService(), m.cfg, acapp.ACStores{
			Subscriptions: m.brokers.subscriptions,
			Stores:        m.brokers.acStores,
			Settings:      m.brokers.acSettings,
		}, m.keymap)
		am.EmbeddedMode = true
		am.Notifier = m.notifier
		am.Activities = m.sharedActivities
		am.CredResolver = m.credCache
		applyInitialSub(&am)
		child = am
	case TabDashboard:
		dm := dashapp.NewModelWithCache(m.newServiceBusService(), m.cfg, dashapp.DashStores{
			Subscriptions: m.brokers.subscriptions,
			Namespaces:    m.brokers.sbNamespaces,
			Entities:      m.brokers.sbEntities,
			TopicSubs:     m.brokers.sbTopicSubs,
			DB:            m.db,
		}, m.keymap)
		dm.EmbeddedMode = true
		dm.Notifier = m.notifier
		dm.Activities = m.sharedActivities
		dm.CredResolver = m.credCache
		applyInitialSub(&dm)
		child = dm
	}

	m.tabs = append(m.tabs, Tab{ID: id, Kind: kind, Model: child})
	m.activeIdx = len(m.tabs) - 1
}

// openStandaloneBlobTab creates a Blob tab bound to a single Account
// (typically parsed from a connection string), bypassing the AAD
// subscription→account discovery flow. The tab carries `label` as its
// tabbar name so users can tell connection-string tabs apart from
// regular Azure-discovered Blob tabs at a glance.
func (m Model) openStandaloneBlobTab(account blob.Account, label string) (tea.Model, tea.Cmd) {
	id := m.nextID
	m.nextID++

	// Standalone tabs use a brand-new blob.Service with no AAD credential —
	// the shared service holds whatever AAD identity the rest of the app is
	// using, which has nothing to do with this connection string.
	svc := blob.NewService(nil)
	bm := blobapp.NewStandaloneModel(svc, m.cfg, m.keymap, account, label, blobapp.BlobStores{
		Subscriptions: m.brokers.subscriptions,
		Accounts:      m.brokers.blobAccounts,
		Containers:    m.brokers.blobContainers,
		Blobs:         m.brokers.blobs,
		Usage:         m.db,
	})
	bm.EmbeddedMode = true
	bm.Notifier = m.notifier
	bm.Activities = m.sharedActivities
	// CredResolver intentionally left nil — standalone tabs don't switch
	// subscriptions, so the resolver would never be consulted.

	oldIdx := m.activeIdx
	m.tabs = append(m.tabs, Tab{ID: id, Kind: TabBlob, Label: label, Model: bm})
	m.activeIdx = len(m.tabs) - 1
	m.recordTabDeparture(oldIdx)

	tab := &m.tabs[m.activeIdx]
	initCmd := wrapCmd(tab.ID, tab.Model.Init())
	resizeCmd := m.forwardToActive(tea.WindowSizeMsg{
		Width:  m.width,
		Height: m.childHeight(),
	})
	return m, tea.Batch(initCmd, resizeCmd)
}

// openConnStringTab parses a user-supplied connection string and opens
// a standalone blob tab. Validation also runs on Submit in the prompt's
// validator — by the time we get here, parsing should succeed.
func (m Model) openConnStringTab(connStr string) (tea.Model, tea.Cmd) {
	account, err := blob.AccountFromConnectionString(connStr)
	if err != nil {
		// Defensive: validator should have caught this. Surface as a
		// notification rather than silently dropping the user's input.
		m.notifier.Push(appshell.LevelError, "Connection string: "+err.Error())
		return m, m.maybeStartToastTick()
	}
	label := account.Name
	if label == "" {
		label = "Blob (connection)"
	}
	return m.openStandaloneBlobTab(account, label)
}

// openSBTabWithNav creates a new Service Bus tab pre-positioned to a
// pending navigation target (namespace, entity, DLQ pane). The dashboard
// emits this when a widget action wants to drill into a specific entity.
// The new tab inherits the requested subscription and runs the same
// init flow as a tab opened via the picker.
//
// SetPendingNav fast-forwards through cached layers, so when the
// dashboard has already warmed the brokers the user lands on the
// destination immediately rather than watching three sequential fetches.
func (m *Model) openSBTabWithNav(sub azure.Subscription, nav sbapp.PendingNav) (tea.Model, tea.Cmd) {
	oldIdx := m.activeIdx
	m.addTab(TabServiceBus, sub.ID)
	// Record the FROM tab so ctrl+o brings the user back from the
	// SB tab they just got dropped into.
	if oldIdx >= 0 && oldIdx < len(m.tabs) {
		if snap := m.tabSnapshotForJump(oldIdx); snap != nil {
			m.recordJump(m.tabs[oldIdx].ID, snap)
		}
	}
	tab := &m.tabs[m.activeIdx]
	var ffCmd tea.Cmd
	if sm, ok := tab.Model.(sbapp.Model); ok {
		// SetSubscription explicitly so the tab is wired to the
		// requested sub even if it isn't in the cached subscriptions
		// list yet (preferredSub-based deferred apply wouldn't fire).
		sm.SetSubscription(sub)
		if sm.HasSubscription && sm.CurrentSub.ID == sub.ID {
			ffCmd = sm.SetPendingNav(nav)
		}
		tab.Model = sm
	}
	initCmd := wrapCmd(tab.ID, tab.Model.Init())
	resizeCmd := m.forwardToActive(tea.WindowSizeMsg{
		Width:  m.width,
		Height: m.childHeight(),
	})
	return m, tea.Batch(initCmd, wrapCmd(tab.ID, ffCmd), resizeCmd)
}

// openKeyVaultTabWithNav opens a Key Vault tab on sub and drives it to
// nav, recording the departure so ctrl+o returns. Used for App
// Configuration's Key Vault references.
func (m *Model) openKeyVaultTabWithNav(sub azure.Subscription, nav kvapp.PendingNav) (tea.Model, tea.Cmd) {
	oldIdx := m.activeIdx
	m.addTab(TabKeyVault, sub.ID)
	if oldIdx >= 0 && oldIdx < len(m.tabs) {
		if snap := m.tabSnapshotForJump(oldIdx); snap != nil {
			m.recordJump(m.tabs[oldIdx].ID, snap)
		}
	}
	tab := &m.tabs[m.activeIdx]
	var ffCmd tea.Cmd
	if km, ok := tab.Model.(kvapp.Model); ok {
		km.SetSubscription(sub)
		if km.HasSubscription && km.CurrentSub.ID == sub.ID {
			ffCmd = km.SetPendingNav(nav)
		}
		tab.Model = km
	}
	initCmd := wrapCmd(tab.ID, tab.Model.Init())
	resizeCmd := m.forwardToActive(tea.WindowSizeMsg{
		Width:  m.width,
		Height: m.childHeight(),
	})
	return m, tea.Batch(initCmd, wrapCmd(tab.ID, ffCmd), resizeCmd)
}

// persistActiveSubIfChanged writes the active tab's subscription ID to
// the preferences table when it differs from what's currently there.
// Called after every Update via the Update wrapper. Cheap (one string
// compare in the common case where nothing changed); idempotent. The
// receiver is value but updates lastPersistedSubID via a pointer because
// the wrapper hands us a freshly returned Model copy.
func (m *Model) persistActiveSubIfChanged() {
	if m.db == nil {
		return
	}
	sub, ok := m.activeSubscription()
	if !ok || sub.ID == "" {
		return
	}
	if sub.ID == m.lastPersistedSubID {
		return
	}
	m.db.SetPreference(lastSubscriptionPrefKey, sub.ID)
	m.lastPersistedSubID = sub.ID
}

// openBlobTabWithNav mirrors openSBTabWithNav for Blob storage. Creates
// a blob tab on the requested subscription and stashes a pending
// navigation target. The fast-forward path in SetPendingNav lands the
// user directly on the destination when the cache is warm.
func (m *Model) openBlobTabWithNav(sub azure.Subscription, nav blobapp.PendingNav) (tea.Model, tea.Cmd) {
	oldIdx := m.activeIdx
	m.addTab(TabBlob, sub.ID)
	if oldIdx >= 0 && oldIdx < len(m.tabs) {
		if snap := m.tabSnapshotForJump(oldIdx); snap != nil {
			m.recordJump(m.tabs[oldIdx].ID, snap)
		}
	}
	tab := &m.tabs[m.activeIdx]
	var ffCmd tea.Cmd
	if bm, ok := tab.Model.(blobapp.Model); ok {
		bm.SetSubscription(sub)
		if bm.HasSubscription && bm.CurrentSub.ID == sub.ID {
			ffCmd = bm.SetPendingNav(nav)
		}
		tab.Model = bm
	}
	initCmd := wrapCmd(tab.ID, tab.Model.Init())
	resizeCmd := m.forwardToActive(tea.WindowSizeMsg{
		Width:  m.width,
		Height: m.childHeight(),
	})
	return m, tea.Batch(initCmd, wrapCmd(tab.ID, ffCmd), resizeCmd)
}

// activeSubscription returns the current subscription from the active tab.
func (m *Model) activeSubscription() (azure.Subscription, bool) {
	if len(m.tabs) == 0 {
		return azure.Subscription{}, false
	}
	if child, ok := m.tabs[m.activeIdx].Model.(subscriptionTab); ok {
		return child.CurrentSubscription()
	}
	return azure.Subscription{}, false
}
