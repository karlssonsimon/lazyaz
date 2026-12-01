package app

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/karlssonsimon/lazyaz/internal/acapp"
	"github.com/karlssonsimon/lazyaz/internal/activity"
	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/azure/appconfig"
	"github.com/karlssonsimon/lazyaz/internal/azure/blob"
	"github.com/karlssonsimon/lazyaz/internal/azure/keyvault"
	"github.com/karlssonsimon/lazyaz/internal/azure/pim"
	"github.com/karlssonsimon/lazyaz/internal/azure/servicebus"
	"github.com/karlssonsimon/lazyaz/internal/blobapp"
	"github.com/karlssonsimon/lazyaz/internal/cache"
	"github.com/karlssonsimon/lazyaz/internal/dashapp"
	"github.com/karlssonsimon/lazyaz/internal/jumplist"
	"github.com/karlssonsimon/lazyaz/internal/keymap"
	"github.com/karlssonsimon/lazyaz/internal/kvapp"
	"github.com/karlssonsimon/lazyaz/internal/sbapp"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	"charm.land/bubbles/v2/cursor"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

// toastTickInterval is how often the parent re-renders while toasts
// are visible. 100ms is well below the toast lifetimes (1.5s info /
// 5s error), so expiry feels instant without burning CPU when nothing's
// happening (the ticker self-extinguishes when no toasts are active).
const toastTickInterval = 100 * time.Millisecond

// activityTickInterval paces the fetch-spinner animation in the
// activity overlay.
const activityTickInterval = 120 * time.Millisecond

// Model is the top-level Bubble Tea model that manages tabs.
type Model struct {
	tabs      []Tab
	activeIdx int
	nextID    int

	blobSvc *blob.Service
	sbSvc   *servicebus.Service
	kvSvc   *keyvault.Service
	acSvc   *appconfig.Service

	brokers          sharedBrokers
	sharedActivities *activity.Registry
	cfg              ui.Config
	keymap           keymap.Keymap

	// db is the persistent cache handle, also used for app-level
	// preferences (last selected subscription, etc.). May be nil if
	// the user opted out of disk cache.
	db *cache.DB

	// lastPersistedSubID tracks what's currently in the preferences
	// table so we only write when the active subscription actually
	// changes. Compared after every Update.
	lastPersistedSubID string

	// jumps is the cross-tab navigation history walked by ctrl+o /
	// ctrl+i. jumpIdx points at the entry the user is currently "on";
	// -1 means no entries yet. See internal/app/jumplist.go for the
	// full semantics.
	jumps   []jumpEntry
	jumpIdx int

	// notifier is the single global notification log shared with every
	// tab. The parent owns it and renders both the toast stack and the
	// history overlay from it.
	notifier *appshell.Notifier

	// toastTickActive is true while a self-extinguishing tea.Tick is
	// running to drive toast expiry re-renders. Set when the first
	// active toast appears, cleared when no toasts are active.
	toastTickActive bool

	styles               ui.Styles
	icons                ui.Icons
	schemes              []ui.Scheme
	themeOverlay         ui.ThemeOverlayState
	helpOverlay          ui.HelpOverlayState
	notificationsOverlay ui.NotificationsOverlayState
	activityOverlay      ui.ActivityOverlayState
	activityTick         int // fetch-spinner frame, advanced by activityTickMsg while the overlay is open

	cursor           cursor.Model
	tabPicker        tabPickerState
	tenantPicker     tenantPickerState
	cmdPalette       commandPalette
	connStringPrompt ui.TextInputState

	// PIM role activation: the eligible-role list and, on top of it, the
	// activation form. See pim.go.
	pim             pimOverlay
	pimSvc          pimService
	pimTenants      func(context.Context) ([]azure.Tenant, error)
	pimForm         ui.FormOverlayState
	pimFormRole     pim.Role
	pimFormMax      time.Duration // policy maximum; 0 = unknown
	pimFormPrefill  string        // the Duration value the form was opened (or last clamped) with
	pimFormFromLast bool          // the prefill came from the role's last-used duration

	// pendingLoginMsg is the success toast queued by applyNewCredential,
	// shown once the post-login subscription fetch completes.
	pendingLoginMsg string

	// pendingTenantID is the tenant ID corresponding to the credential
	// currently in flight (set by applyNewCredential, consumed by
	// handlePostLoginSubs). Empty after the default-credential path
	// (initial login / az login completion) where no tenant is pinned.
	pendingTenantID string

	// credTenantID is the tenant the shared services' credential is
	// scoped to: set by a tenant switch, empty while they hold the
	// default credential. A credential refresh rebuilds for the same one.
	credTenantID string

	// credCache memoizes one tenant-scoped credential per tenant ID for
	// the process lifetime. Used by CredentialFor (the CredentialResolver
	// implementation injected into each tab) and by switchTenantCmd so
	// every code path goes through the same cache.
	credCache *credentialCache

	// Self-update, see update.go. version is the running release
	// ("dev" for local builds), updates the release source (nil when
	// the app was not given one), and updateLatest a newer tag that is
	// known to exist, empty when there is none.
	version      string
	updates      updater
	updateLatest string
	// updateRunning is true while a swap is in flight, updateSpinnerID
	// its notification, and updatedTo the tag installed this session
	// (the process itself keeps running the old version until restart).
	updateRunning   bool
	updateSpinnerID int
	updatedTo       string
	// updateChecking is true while a lookup the user asked for is in
	// flight, updateCheckSpinnerID its notification, and updateCheckedAt
	// when this session last got an answer from the release source.
	updateChecking       bool
	updateCheckSpinnerID int
	updateCheckedAt      time.Time

	width  int
	height int
}

// lastSubscriptionPrefKey is the preferences key holding the most
// recently selected subscription ID, used as the preferred sub for
// fallback default tabs and for any configured tab that doesn't
// specify its own subscription.
const lastSubscriptionPrefKey = "last_subscription"

// NewModel creates the parent tabbed model.
// If db is non-nil, a persistent SQLite cache is used; otherwise in-memory.
func NewModel(blobSvc *blob.Service, sbSvc *servicebus.Service, kvSvc *keyvault.Service, acSvc *appconfig.Service, cfg ui.Config, db *cache.DB, km keymap.Keymap) Model {
	cur := cursor.New()
	cur.SetChar(" ")
	cur.Focus() // pre-focus; Init() returns the blink cmd
	creds := newCredentialCache(azure.NewCredentialForTenant)
	m := Model{
		blobSvc:          blobSvc,
		sbSvc:            sbSvc,
		kvSvc:            kvSvc,
		acSvc:            acSvc,
		brokers:          newSharedBrokers(db),
		sharedActivities: activity.NewRegistry(),
		cfg:              cfg,
		keymap:           km,
		cursor:           cur,
		schemes:          cfg.Schemes,
		notifier:         appshell.NewNotifier(1000),
		db:               db,
		jumpIdx:          -1,
		credCache:        creds,
		pimSvc:           pim.NewService(),
		pimTenants:       defaultPIMTenants(creds),
		themeOverlay: ui.ThemeOverlayState{
			ActiveThemeIdx: ui.ActiveSchemeIndex(cfg),
		},
	}
	m.styles = ui.NewStyles(cfg.ActiveScheme())
	m.icons = ui.NewIcons(cfg.NerdfontsEnabled())
	m.brokers.bindRegistry(m.sharedActivities)

	// Last subscription used in a previous session (best-effort read,
	// missing or empty → no preferred sub). Used for any tab whose
	// config doesn't pin a specific subscription, including the
	// fallback default tab when no tabs are configured at all.
	lastSub := ""
	if db != nil {
		lastSub, _ = db.GetPreference(lastSubscriptionPrefKey)
	}
	m.lastPersistedSubID = lastSub

	// Resolve configured startup tabs. Invalid kinds are skipped and
	// surfaced as a warning on the first opened tab. If nothing valid
	// remains, fall back to a single dashboard tab — it gives an
	// at-a-glance view of all the data the explorers also surface.
	var warnings []string
	opened := 0
	for _, tc := range cfg.Tabs {
		kind, ok := TabKindFromString(tc.Kind)
		if !ok {
			warnings = append(warnings, fmt.Sprintf("unknown tab kind %q in config", tc.Kind))
			continue
		}
		preferred := tc.Subscription
		if preferred == "" {
			preferred = lastSub
		}
		m.addTab(kind, preferred)
		opened++
	}
	if opened == 0 {
		m.addTab(TabDashboard, lastSub)
	}
	m.activeIdx = 0

	if len(warnings) > 0 && len(m.tabs) > 0 {
		m.setTabStatus(0, "Config: "+strings.Join(warnings, "; "))
	}

	return m
}

// CredentialFor implements CredentialResolver — tabs call this through
// their CredResolver field to get a credential scoped to the active
// subscription's tenant. Backed by credCache so repeat calls (across
// tabs and across SetSubscription invocations) reuse the same credential
// instance.
func (m *Model) CredentialFor(tenantID string) (azcore.TokenCredential, error) {
	return m.credCache.For(tenantID)
}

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
		bm.CredResolver = m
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
		sm.CredResolver = m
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
		kvm.CredResolver = m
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
		am.CredResolver = m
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
		dm.CredResolver = m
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
		ffCmd = sm.SetPendingNav(nav)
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
		ffCmd = km.SetPendingNav(nav)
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
		ffCmd = bm.SetPendingNav(nav)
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

// notificationCopiedMsg reports the outcome of copying a notification
// from the history overlay.
type notificationCopiedMsg struct {
	text string
	err  error
}

// yankNotification copies the message under the overlay cursor. The
// overlay lists newest first, so the cursor indexes the snapshot from
// the end.
func (m *Model) yankNotification() tea.Cmd {
	entries := m.notifier.Snapshot()
	idx := len(entries) - 1 - m.notificationsOverlay.CursorIdx
	if idx < 0 || idx >= len(entries) {
		return nil
	}
	text := entries[idx].Message
	return func() tea.Msg {
		if err := ui.WriteClipboard(text); err != nil {
			return notificationCopiedMsg{err: err}
		}
		return notificationCopiedMsg{text: text}
	}
}

// activeChildTextInput returns true when the active tab's child model
// is accepting free-form text input (e.g. list filter). The parent
// uses this to suppress single-key shortcuts so they don't fire while
// the user is typing.
func (m *Model) activeChildTextInput() bool {
	if len(m.tabs) == 0 {
		return false
	}
	if child, ok := m.tabs[m.activeIdx].Model.(textInputTab); ok {
		return child.IsTextInputActive()
	}
	return false
}

// activeChildOwnsSearchKeys reports whether the key is a buffer-search
// key and the active tab has a searchable buffer focused.
func (m *Model) activeChildOwnsSearchKeys(key string) bool {
	if len(m.tabs) == 0 {
		return false
	}
	child, ok := m.tabs[m.activeIdx].Model.(searchableTab)
	if !ok || !child.BufferSearchFocused() {
		return false
	}
	return m.keymap.SearchForward.Matches(key) ||
		m.keymap.SearchBackward.Matches(key) ||
		m.keymap.SearchNext.Matches(key) ||
		m.keymap.SearchPrev.Matches(key)
}

func (m *Model) closeTab(idx int) {
	if idx < 0 || idx >= len(m.tabs) {
		return
	}
	closedID := m.tabs[idx].ID
	// A Service Bus tab may hold messages received with lock; let them
	// go rather than leave them locked until the lock runs out.
	if sb, ok := m.tabs[idx].Model.(sbapp.Model); ok {
		sb.ReleaseLocksAsync()
	}
	m.tabs = append(m.tabs[:idx], m.tabs[idx+1:]...)
	if m.activeIdx >= len(m.tabs) {
		m.activeIdx = len(m.tabs) - 1
	}
	if m.activeIdx < 0 {
		m.activeIdx = 0
	}
	// Drop jump-list entries pointing at the now-gone tab so ctrl+o
	// doesn't end up at "random" surviving entries instead of the
	// position the user expected.
	m.cleanupJumpsForTab(closedID)
}

// HoldsLocks reports whether any Service Bus tab holds messages
// received with lock.
func (m Model) HoldsLocks() bool {
	for _, t := range m.tabs {
		if sb, ok := t.Model.(sbapp.Model); ok && sb.HoldsLocks() {
			return true
		}
	}
	return false
}

// ReleaseLocks abandons the messages every Service Bus tab holds with
// lock, blocking until done or ctx ends. Call it once the program has
// stopped, on the model Run returned.
func (m Model) ReleaseLocks(ctx context.Context) {
	for _, t := range m.tabs {
		if sb, ok := t.Model.(sbapp.Model); ok {
			sb.ReleaseLocks(ctx)
		}
	}
}

func (m *Model) closeTabByID(id int) {
	for i, t := range m.tabs {
		if t.ID == id {
			m.closeTab(i)
			return
		}
	}
}

func (m *Model) tabIndexByID(id int) int {
	for i, t := range m.tabs {
		if t.ID == id {
			return i
		}
	}
	return -1
}

func (m *Model) applySchemeToAll(scheme ui.Scheme) {
	m.styles = ui.NewStyles(scheme)
	// Keep cfg in sync so newly opened tabs pick up the current theme
	// instead of the one that was active at program start.
	m.cfg.ThemeName = scheme.Name
	for i := range m.tabs {
		if child, ok := m.tabs[i].Model.(themedTab); ok {
			m.tabs[i].Model = child.WithScheme(scheme)
		}
	}
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{cursor.Blink}
	// Start the activity registry event observer so re-renders fire
	// whenever a tracked activity changes. The subscription lives for
	// the app's lifetime; process exit closes it via GC.
	if m.sharedActivities != nil {
		events, _ := m.sharedActivities.Events()
		cmds = append(cmds, observeActivitiesCmd(events))
	}
	if c := m.updateCheckCmd(time.Now()); c != nil {
		cmds = append(cmds, c)
	}
	if c := m.updateRecheckCmd(); c != nil {
		cmds = append(cmds, c)
	}
	// Init every tab so configured startup tabs all kick off their
	// initial fetches in the background — not just the active one.
	// Each tab's commands are wrapped so their results route back to
	// the correct tab via tabMsg.
	for _, tab := range m.tabs {
		if c := tab.Model.Init(); c != nil {
			cmds = append(cmds, wrapCmd(tab.ID, c))
		}
	}
	return tea.Batch(cmds...)
}

// observeActivitiesCmd returns a tea.Cmd that blocks on the next event
// from the registry's Events channel and emits an activityEventMsg. The
// msg carries a `next` cmd that re-enters the loop, mirroring the
// broker recv pattern. The loop terminates when the channel closes.
func observeActivitiesCmd(events <-chan activity.Event) tea.Cmd {
	var loop tea.Cmd
	loop = func() tea.Msg {
		_, ok := <-events
		if !ok {
			return nil
		}
		return activityEventMsg{next: loop}
	}
	return loop
}

// cancelActivity cancels the activity with the given ID, if still present.
func (m *Model) cancelActivity(id string) {
	if m.sharedActivities == nil {
		return
	}
	for _, v := range m.sharedActivities.Snapshot() {
		if v.Activity.ID() == id {
			v.Activity.Cancel()
			return
		}
	}
}

// Update runs the inner dispatcher and then persists the active
// subscription if it changed. Wrapping at this single point catches
// every state transition (key, mouse, tab switch, child-emitted msg)
// without scattering write calls through the dispatcher body.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	updated, cmd := m.updateInner(msg)
	if mm, ok := updated.(Model); ok {
		mm.persistActiveSubIfChanged()
		return mm, cmd
	}
	return updated, cmd
}

func (m Model) updateInner(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Handle paste before cursor update (which can swallow PasteMsg).
	// Route to whichever overlay or child is active.
	if paste, ok := msg.(tea.PasteMsg); ok {
		text := paste.String()
		switch {
		case m.pimForm.Active:
			if f := m.pimForm.FocusedField(); f != nil {
				f.Insert(text)
			}
			return m, nil
		case m.pim.active:
			m.pim.insertText(text)
			return m, nil
		case m.cmdPalette.active:
			ti := ui.TextInput{Value: m.cmdPalette.query, Cursor: m.cmdPalette.queryCaret}
			ti.Insert(text)
			m.cmdPalette.query = ti.Value
			m.cmdPalette.queryCaret = ti.Cursor
			m.cmdPalette.refilter()
			return m, nil
		case m.tabPicker.active:
			ti := ui.TextInput{Value: m.tabPicker.query, Cursor: m.tabPicker.queryCaret}
			ti.Insert(text)
			m.tabPicker.query = ti.Value
			m.tabPicker.queryCaret = ti.Cursor
			m.tabPicker.refilter()
			return m, nil
		case m.connStringPrompt.Active:
			m.connStringPrompt.Insert(text)
			return m, nil
		case m.tenantPicker.active:
			ti := ui.TextInput{Value: m.tenantPicker.query, Cursor: m.tenantPicker.queryCaret}
			ti.Insert(text)
			m.tenantPicker.query = ti.Value
			m.tenantPicker.queryCaret = ti.Cursor
			m.tenantPicker.refilter()
			return m, nil
		case m.themeOverlay.Active:
			m.themeOverlay.PasteText(text, m.schemes)
			return m, nil
		case m.helpOverlay.Active:
			m.helpOverlay.PasteText(text)
			return m, nil
		default:
			if len(m.tabs) > 0 {
				return m, m.forwardToActive(msg)
			}
			return m, nil
		}
	}

	// Route all messages to the cursor so both initialBlinkMsg and BlinkMsg work.
	if cursorModel, cursorCmd := m.cursor.Update(msg); cursorCmd != nil {
		m.cursor = cursorModel
		// Also forward to active tab so its cursor blinks.
		var tabCmd tea.Cmd
		if len(m.tabs) > 0 {
			tabCmd = m.forwardToActive(msg)
		}
		return m, tea.Batch(cursorCmd, tabCmd)
	}

	// Handle mouse events: tab bar clicks are consumed here; everything
	// else is forwarded to the active child.
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if msg.Y == 0 {
			if idx := tabIndexAtX(m.tabs, m.activeIdx, m.styles.TabBar, m.icons, msg.X); idx >= 0 && idx != m.activeIdx {
				m.activeIdx = idx
				return m, m.resizeAndTickActive()
			}
			return m, nil
		}
		return m, m.forwardToActive(msg)

	case tea.MouseMotionMsg:
		return m, m.forwardToActive(msg)

	case tea.MouseReleaseMsg:
		return m, m.forwardToActive(msg)

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		// Forward resized dimensions to active tab (subtract tab bar height).
		return m, m.forwardToActive(tea.WindowSizeMsg{
			Width:  msg.Width,
			Height: m.childHeight(),
		})

	case tabMsg:
		// Route to the specific tab.
		idx := m.tabIndexByID(msg.tabID)
		if idx < 0 {
			return m, nil
		}
		updated, cmd := m.tabs[idx].Model.Update(msg.inner)
		m.tabs[idx].Model = updated
		// The child may have published a notification via m.Notify()
		// during this update — start the toast ticker if so and we
		// aren't already ticking.
		toastCmd := m.maybeStartToastTick()
		return m, tea.Batch(wrapCmd(msg.tabID, cmd), toastCmd)

	case closeTabMsg:
		if len(m.tabs) <= 1 {
			return m, tea.Quit
		}
		m.closeTabByID(msg.tabID)
		// Send resize to newly active tab.
		return m, m.forwardToActive(tea.WindowSizeMsg{
			Width:  m.width,
			Height: m.childHeight(),
		})

	case tabPickerMsg:
		m.tabPicker.active = false
		oldIdx := m.activeIdx
		m.addTab(msg.kind, "")
		// Record the previous tab's position so ctrl+o returns there.
		m.recordTabDeparture(oldIdx)
		// Init the new tab and send it a resize.
		tab := &m.tabs[m.activeIdx]
		initCmd := wrapCmd(tab.ID, tab.Model.Init())
		resizeCmd := m.forwardToActive(tea.WindowSizeMsg{
			Width:  m.width,
			Height: m.childHeight(),
		})
		return m, tea.Batch(initCmd, resizeCmd)

	case openAzuriteTabMsg:
		m.tabPicker.active = false
		account, err := blob.AccountFromConnectionString(blob.AzuriteConnectionString)
		if err != nil {
			// The preset is a compile-time constant — a parse failure
			// here would be a programming bug, not user input. Surface
			// it as a notification so it isn't silent.
			m.notifier.Push(appshell.LevelError, "Azurite preset failed: "+err.Error())
			return m, m.maybeStartToastTick()
		}
		return m.openStandaloneBlobTab(account, "Azurite (local)")

	case openConnStringPromptMsg:
		m.tabPicker.active = false
		m.connStringPrompt.Open(
			"Open Blob Tab",
			"DefaultEndpointsProtocol=…;AccountName=…;AccountKey=…",
			"",
			func(value string) string {
				if _, err := blob.AccountFromConnectionString(value); err != nil {
					return err.Error()
				}
				return ""
			},
		)
		return m, nil

	case jumplist.RecordJumpMsg:
		// Snapshot is owned by the active tab — record it against
		// that tab's ID. Cross-tab open paths record their own jumps
		// after creating the new tab so the destination's tabID is
		// captured correctly.
		if len(m.tabs) > 0 {
			m.recordJump(m.tabs[m.activeIdx].ID, msg.Snap)
		}
		return m, nil

	case dashapp.OpenSBNamespaceMsg:
		return m.openSBTabWithNav(msg.Subscription, sbapp.PendingNav{Namespace: msg.Namespace})

	case dashapp.OpenSBEntityMsg:
		return m.openSBTabWithNav(msg.Subscription, sbapp.PendingNav{
			Namespace:  msg.Namespace,
			EntityName: msg.EntityName,
			SubName:    msg.SubName,
			DeadLetter: msg.DeadLetter,
		})

	case dashapp.OpenBlobAccountMsg:
		return m.openBlobTabWithNav(msg.Subscription, blobapp.PendingNav{
			AccountName: msg.AccountName,
		})

	case dashapp.OpenBlobContainerMsg:
		return m.openBlobTabWithNav(msg.Subscription, blobapp.PendingNav{
			AccountName:   msg.AccountName,
			ContainerName: msg.ContainerName,
		})

	case sbapp.OpenBlobReferenceMsg:
		return m.openBlobTabWithNav(msg.Subscription, blobapp.PendingNav{
			AccountName:   msg.AccountName,
			ContainerName: msg.ContainerName,
			Prefix:        msg.Prefix,
			BlobName:      msg.BlobName,
		})

	case acapp.OpenKeyVaultReferenceMsg:
		return m.openKeyVaultTabWithNav(msg.Subscription, kvapp.PendingNav{
			VaultName: msg.VaultName,
			ItemName:  msg.SecretName,
		})

	case acapp.ExternalEditRequestMsg:
		// The tab prepared the file; the parent runs the editor with
		// the terminal suspended and routes the result back to the tab
		// that asked. Only the parent can issue the exec request: a
		// tab's commands are wrapped for routing, which would hide it.
		if len(msg.Argv) == 0 || len(m.tabs) == 0 {
			return m, nil
		}
		tabID := m.tabs[m.activeIdx].ID
		c := exec.Command(msg.Argv[0], msg.Argv[1:]...)
		return m, tea.ExecProcess(c, func(err error) tea.Msg {
			return tabMsg{tabID: tabID, inner: acapp.ExternalEditDoneMsg{Path: msg.Path, Err: err}}
		})

	case nextTabMsg:
		// Plain tab cycling (H/L) isn't a vim "jump" — it's :bnext.
		// Don't record so the jump list stays focused on real
		// drill-ins and tab opens.
		if len(m.tabs) > 1 {
			m.activeIdx = (m.activeIdx + 1) % len(m.tabs)
			return m, m.resizeAndTickActive()
		}
		return m, nil

	case prevTabMsg:
		if len(m.tabs) > 1 {
			m.activeIdx = (m.activeIdx - 1 + len(m.tabs)) % len(m.tabs)
			return m, m.resizeAndTickActive()
		}
		return m, nil

	case jumpTabMsg:
		if msg.index >= 0 && msg.index < len(m.tabs) {
			// A deliberate 1-9 jump records where the user left so
			// ctrl+o returns there. Plain tab cycling (NextTab/PrevTab)
			// stays unrecorded — that's browsing, not jumping.
			if msg.index != m.activeIdx {
				m.recordTabDeparture(m.activeIdx)
			}
			m.activeIdx = msg.index
			return m, m.resizeAndTickActive()
		}
		return m, nil

	case openThemePickerMsg:
		m.themeOverlay.Open()
		return m, nil

	case openPIMOverlayMsg:
		return m, m.openPIMOverlay()

	case pimTenantsLoadedMsg:
		return m, m.handlePIMTenantsLoaded(msg)

	case pimRolesLoadedMsg:
		m.handlePIMRolesLoaded(msg)
		return m, nil

	case pimActiveLoadedMsg:
		m.handlePIMActiveLoaded(msg)
		return m, nil

	case pimSubActiveLoadedMsg:
		m.handlePIMSubActiveLoaded(msg)
		return m, nil

	case pimPolicyLoadedMsg:
		m.handlePIMPolicyLoaded(msg)
		return m, nil

	case pimActivatedMsg:
		return m, m.handlePIMActivated(msg)

	case updateCheckedMsg:
		return m, m.handleUpdateChecked(msg)

	case checkUpdatesMsg:
		return m, m.startManualCheck()

	case updateRecheckMsg:
		return m, m.handleUpdateRecheck()

	case startUpdateMsg:
		return m, m.startUpdate()

	case updateAppliedMsg:
		return m, m.handleUpdateApplied(msg)

	case toggleHelpMsg:
		if m.helpOverlay.Active {
			m.helpOverlay.Close()
		} else {
			m.helpOverlay.Open("Azure TUI Help", m.activeHelpSections())
		}
		return m, nil

	case toggleNotificationsMsg:
		if m.notificationsOverlay.Active {
			m.notificationsOverlay.Close()
		} else {
			m.notificationsOverlay.Open()
		}
		return m, nil

	case notificationCopiedMsg:
		if msg.err != nil {
			m.notifier.Push(appshell.LevelError, "Clipboard: "+msg.err.Error())
		} else {
			m.notifier.Push(appshell.LevelSuccess, "Copied to clipboard: "+ui.TrimToWidth(msg.text, 60))
		}
		return m, nil

	case toggleActivityMsg:
		if m.activityOverlay.Active {
			m.activityOverlay.Close()
			return m, nil
		}
		m.activityOverlay.Open()
		return m, m.startActivityTick()

	case activityAutoOpenMsg:
		if !m.activityOverlay.Active {
			m.activityOverlay.OpenDetail(msg.ActivityID)
			return m, m.startActivityTick()
		}
		return m, nil

	case activityTickMsg:
		// Spinner animation for the activity overlay; self-extinguishes
		// when the overlay closes.
		if !m.activityOverlay.Active {
			return m, nil
		}
		m.activityTick++
		return m, tea.Tick(activityTickInterval, func(time.Time) tea.Msg {
			return activityTickMsg{}
		})

	case activityEventMsg:
		// Each event causes a re-render by virtue of Update returning.
		return m, msg.next

	case blobapp.ActivityAutoOpenRequestMsg:
		return m, func() tea.Msg {
			return activityAutoOpenMsg{ActivityID: msg.ActivityID}
		}

	case openAzLoginMsg:
		updated, cmd := m.handleOpenAzLogin()
		return updated, cmd

	case refreshCredentialsMsg:
		return m, m.refreshCredentials()

	case tenantsLoadedMsg:
		updated, cmd := m.handleTenantsLoaded(msg)
		toastCmd := updated.maybeStartToastTick()
		return updated, tea.Batch(cmd, toastCmd)

	case tenantCredentialMsg:
		updated, cmd := m.handleTenantCredential(msg)
		toastCmd := updated.maybeStartToastTick()
		return updated, tea.Batch(cmd, toastCmd)

	case postLoginSubsMsg:
		updated, cmd := m.handlePostLoginSubs(msg)
		toastCmd := updated.maybeStartToastTick()
		return updated, tea.Batch(cmd, toastCmd)

	case azLoginFinishedMsg:
		updated, cmd := m.handleAzLoginFinished(msg)
		toastCmd := updated.maybeStartToastTick()
		return updated, tea.Batch(cmd, toastCmd)

	case toastTickMsg:
		// Self-extinguishing tick: re-render to drop expired toasts,
		// reschedule only if any are still active.
		if !m.notifier.HasActive(time.Now()) {
			m.toastTickActive = false
			return m, nil
		}
		return m, tea.Tick(toastTickInterval, func(time.Time) tea.Msg {
			return toastTickMsg{}
		})

	case spinner.TickMsg:
		// Forward spinner ticks to active tab only.
		if len(m.tabs) == 0 {
			return m, nil
		}
		tab := &m.tabs[m.activeIdx]
		updated, cmd := tab.Model.Update(msg)
		tab.Model = updated
		return m, wrapCmd(tab.ID, cmd)

	case tea.KeyMsg:
		key := msg.String()

		// Upload conflict prompt takes precedence over every other
		// overlay — it renders topmost (see View) and is a blocking modal
		// that needs an answer before the upload can resume, so it must
		// also get the keys first. Forward to the active tab so its
		// handleKey can dispatch to resolveConflict.
		if len(m.tabs) > 0 {
			if child, ok := m.tabs[m.activeIdx].Model.(uploadConflictTab); ok && child.HasPendingUploadConflict() {
				return m, m.forwardToActive(msg)
			}
		}

		// PIM activation form, then the role list under it. They take
		// every key so typing a reason or query never reaches the tab.
		if m.pimForm.Active {
			return m, m.handlePIMFormKey(key)
		}
		if m.pim.active {
			return m, m.handlePIMListKey(key)
		}

		// Command palette overlay.
		if m.cmdPalette.active {
			return m.handleCommandPalette(key)
		}

		// Tab picker overlay.
		if m.tabPicker.active {
			if action, ok := m.tabPicker.handleKey(key, ui.ThemeKeyBindings{
				Up: m.keymap.ThemeUp, Down: m.keymap.ThemeDown,
				Apply:  m.keymap.ThemeApply,
				Cancel: m.keymap.Cancel,
				Erase:  m.keymap.BackspaceUp,
			}); ok {
				return m.Update(action())
			}
			return m, nil
		}

		// Connection-string prompt overlay (driven by the "Blob (connection
		// string)" picker entry). On submit we parse and open a standalone
		// blob tab; on cancel we just close.
		if m.connStringPrompt.Active {
			result := m.connStringPrompt.HandleKey(key)
			switch result.Action {
			case ui.TextInputActionSubmit:
				return m.openConnStringTab(result.Value)
			case ui.TextInputActionCancel:
				return m, nil
			}
			return m, nil
		}

		// Tenant picker overlay.
		if m.tenantPicker.active {
			if tenant, ok := m.tenantPicker.handleKey(key, ui.ThemeKeyBindings{
				Up: m.keymap.ThemeUp, Down: m.keymap.ThemeDown,
				Apply:  m.keymap.ThemeApply,
				Cancel: m.keymap.Cancel,
				Erase:  m.keymap.BackspaceUp,
			}); ok {
				updated, cmd := m.handleTenantSelected(tenant)
				toastCmd := updated.maybeStartToastTick()
				return updated, tea.Batch(cmd, toastCmd)
			}
			return m, nil
		}

		// Help overlay.
		if m.helpOverlay.Active {
			m.helpOverlay.HandleKey(key, ui.HelpKeyBindings{
				Up: m.keymap.ThemeUp, Down: m.keymap.ThemeDown,
				Close:  m.keymap.ToggleHelp,
				Cancel: m.keymap.Cancel,
			})
			return m, nil
		}

		// Activity overlay overlay.
		if m.activityOverlay.Active {
			rows := activityRowsFromRegistry(m.sharedActivities)
			res := m.activityOverlay.HandleKey(key, rows)
			if res.Action == ui.ActivityActionCancel && res.TargetID != "" {
				m.cancelActivity(res.TargetID)
			}
			return m, nil
		}

		// Notifications overlay.
		if m.notificationsOverlay.Active {
			yank := m.notificationsOverlay.HandleKey(key, ui.NotifKeyBindings{
				Up: m.keymap.ThemeUp, Down: m.keymap.ThemeDown,
				Close:  m.keymap.ToggleNotifications,
				Cancel: m.keymap.Cancel,
				Yank:   m.keymap.PreviewYank,
			}, m.notifier.Len())
			if yank {
				return m, m.yankNotification()
			}
			return m, nil
		}

		// Theme overlay.
		if m.themeOverlay.Active {
			if m.themeOverlay.HandleKey(key, ui.ThemeKeyBindings{
				Up: m.keymap.ThemeUp, Down: m.keymap.ThemeDown,
				Apply:  m.keymap.ThemeApply,
				Cancel: m.keymap.Cancel,
				Erase:  m.keymap.BackspaceUp,
			}, m.schemes) {
				m.applySchemeToAll(m.schemes[m.themeOverlay.ActiveThemeIdx])
				ui.SaveThemeName(m.schemes[m.themeOverlay.ActiveThemeIdx].Name)
			}
			return m, nil
		}

		// If the active child is accepting text input (list filter,
		// search bar, etc.), skip all single-key shortcuts and forward
		// the key directly so the user can type freely. Only ctrl+c
		// is still allowed to quit.
		if m.activeChildTextInput() {
			if key == "ctrl+c" {
				return m, tea.Quit
			}
			return m, m.forwardToActive(msg)
		}

		// A focused preview buffer owns / ? n N, so they reach the buffer
		// instead of opening help or the notification centre.
		if m.activeChildOwnsSearchKeys(key) {
			return m, m.forwardToActive(msg)
		}

		// Global tab keys.
		switch {
		case m.keymap.Quit.Matches(key):
			return m, tea.Quit
		case m.keymap.CommandPalette.Matches(key):
			m.cmdPalette.open(m.buildCommands())
			return m, nil
		case m.keymap.NewTab.Matches(key):
			m.tabPicker.open()
			return m, nil
		case m.keymap.CloseTab.Matches(key):
			if len(m.tabs) <= 1 {
				return m, tea.Quit
			}
			m.closeTab(m.activeIdx)
			return m, m.forwardToActive(tea.WindowSizeMsg{
				Width:  m.width,
				Height: m.childHeight(),
			})
		case m.keymap.NextTab.Matches(key):
			// Plain tab cycle — not a "jump" in the vim sense.
			if len(m.tabs) > 1 {
				m.activeIdx = (m.activeIdx + 1) % len(m.tabs)
				return m, m.resizeAndTickActive()
			}
			return m, nil
		case m.keymap.PrevTab.Matches(key):
			if len(m.tabs) > 1 {
				m.activeIdx = (m.activeIdx - 1 + len(m.tabs)) % len(m.tabs)
				return m, m.resizeAndTickActive()
			}
			return m, nil
		case m.keymap.ToggleThemePicker.Matches(key):
			m.themeOverlay.Open()
			return m, nil
		case m.keymap.PIMOverlay.Matches(key):
			return m, m.openPIMOverlay()
		case m.keymap.ToggleHelp.Matches(key):
			m.helpOverlay.Open("Azure TUI Help", m.activeHelpSections())
			return m, nil
		case m.keymap.ToggleNotifications.Matches(key):
			return m.Update(toggleNotificationsMsg{})
		case m.keymap.ToggleActivity.Matches(key):
			return m.Update(toggleActivityMsg{})
		case m.keymap.JumpBack.Matches(key):
			return m, m.jumpBack()
		case m.keymap.JumpForward.Matches(key):
			return m, m.jumpForward()
		}

		if idx, ok := m.keymap.JumpIndex(key); ok {
			if idx < len(m.tabs) {
				m.activeIdx = idx
				return m, m.resizeAndTickActive()
			}
			return m, nil
		}

		// Forward to active tab.
		return m, m.forwardToActive(msg)
	}

	// Any other message — forward to active tab.
	return m, m.forwardToActive(msg)
}

// startActivityTick kicks off the activity overlay's spinner ticker.
func (m *Model) startActivityTick() tea.Cmd {
	return tea.Tick(activityTickInterval, func(time.Time) tea.Msg {
		return activityTickMsg{}
	})
}

// maybeStartToastTick starts the self-extinguishing toast ticker if a
// notification just appeared and we aren't already ticking. Returns nil
// if no action is needed. The ticker re-renders the view every
// toastTickInterval until no toasts are active, at which point the
// toastTickMsg handler clears the flag and stops scheduling more.
func (m *Model) maybeStartToastTick() tea.Cmd {
	if m.toastTickActive {
		return nil
	}
	if !m.notifier.HasActive(time.Now()) {
		return nil
	}
	m.toastTickActive = true
	return tea.Tick(toastTickInterval, func(time.Time) tea.Msg {
		return toastTickMsg{}
	})
}

func (m *Model) forwardToActive(msg tea.Msg) tea.Cmd {
	if len(m.tabs) == 0 {
		return nil
	}
	tab := &m.tabs[m.activeIdx]
	updated, cmd := tab.Model.Update(msg)
	tab.Model = updated
	// The child may have pushed a notification during this update (e.g.
	// a key-triggered yank) — make sure the toast ticker runs so it
	// expires on time instead of lingering until the next re-render.
	return tea.Batch(wrapCmd(tab.ID, cmd), m.maybeStartToastTick())
}

func (m Model) childHeight() int {
	h := m.height - tabBarHeight // tab bar = accent line + label line
	if h < 1 {
		h = 1
	}
	return h
}

func (m *Model) resizeAndTickActive() tea.Cmd {
	resizeCmd := m.forwardToActive(tea.WindowSizeMsg{
		Width:  m.width,
		Height: m.childHeight(),
	})
	// Send a spinner tick so the active tab picks up spinner animation.
	tickCmd := m.forwardToActive(spinner.TickMsg{})
	return tea.Batch(resizeCmd, tickCmd)
}

// buildCommands lists the palette's commands. Each hint is the key the
// command is bound to in the active keymap, so it stays right under the
// standard keymap and after a rebind.
func (m *Model) buildCommands() []command {
	const (
		secTabs = "Tabs"
		secOpen = "Open Tabs"
		secApp  = "Application"
	)
	km := m.keymap
	newTab := km.NewTab.Short()
	cmds := []command{
		{name: "New Tab: Blob Storage", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabBlob}}
		}},
		{name: "New Tab: Service Bus", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabServiceBus}}
		}},
		{name: "New Tab: Key Vault", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabKeyVault}}
		}},
		{name: "New Tab: App Configuration", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabAppConfig}}
		}},
		{name: "New Tab: Dashboard", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: tabPickerMsg{kind: TabDashboard}}
		}},
		{name: "New Tab: Azurite (local emulator)", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: openAzuriteTabMsg{}}
		}},
		{name: "New Tab: Blob (connection string)", hint: newTab, section: secTabs, action: func() commandAction {
			return commandAction{msg: openConnStringPromptMsg{}}
		}},
		{name: "Close Tab", hint: km.CloseTab.Short(), section: secTabs, action: func() commandAction {
			if len(m.tabs) <= 1 {
				return commandAction{quit: true}
			}
			return commandAction{msg: closeTabMsg{tabID: m.tabs[m.activeIdx].ID}}
		}},
		{name: "Next Tab", hint: km.NextTab.Short(), section: secTabs, action: func() commandAction {
			return commandAction{msg: nextTabMsg{}}
		}},
		{name: "Previous Tab", hint: km.PrevTab.Short(), section: secTabs, action: func() commandAction {
			return commandAction{msg: prevTabMsg{}}
		}},
	}

	// Jump to specific open tabs.
	for i, t := range m.tabs {
		idx := i // capture
		tab := t
		label := fmt.Sprintf("Go to Tab %d: %s", idx+1, tab.Kind.String())
		hint := km.JumpBinding(idx).Short()
		cmds = append(cmds, command{name: label, hint: hint, section: secOpen, action: func() commandAction {
			return commandAction{msg: jumpTabMsg{index: idx}}
		}})
	}

	if m.updateOffered() {
		cmds = append(cmds, command{name: "Update lazyaz to " + m.updateLatest, section: secApp, action: func() commandAction {
			return commandAction{msg: startUpdateMsg{}}
		}})
	}
	if m.checkOffered() {
		cmds = append(cmds, command{name: "Check for updates", section: secApp, action: func() commandAction {
			return commandAction{msg: checkUpdatesMsg{}}
		}})
	}

	cmds = append(cmds,
		command{name: "Azure Login / Switch Tenant", section: secApp, action: func() commandAction {
			return commandAction{msg: openAzLoginMsg{}}
		}},
		command{name: "Refresh Azure Credentials", section: secApp, action: func() commandAction {
			return commandAction{msg: refreshCredentialsMsg{}}
		}},
		command{name: "Theme Picker", hint: km.ToggleThemePicker.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: openThemePickerMsg{}}
		}},
		command{name: "PIM: Activate role", hint: km.PIMOverlay.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: openPIMOverlayMsg{}}
		}},
		command{name: "Notifications History", hint: km.ToggleNotifications.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: toggleNotificationsMsg{}}
		}},
		command{name: "Activity", hint: km.ToggleActivity.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: toggleActivityMsg{}}
		}},
		command{name: "Help", hint: km.ToggleHelp.Short(), section: secApp, action: func() commandAction {
			return commandAction{msg: toggleHelpMsg{}}
		}},
		command{name: "Quit", hint: km.Quit.Short(), section: secApp, action: func() commandAction {
			return commandAction{quit: true}
		}},
	)

	return cmds
}

func (m Model) handleCommandPalette(key string) (tea.Model, tea.Cmd) {
	cmd, executed, _ := m.cmdPalette.handleKey(key, m.keymap)
	if executed {
		action := cmd.action()
		if action.quit {
			return m, tea.Quit
		}
		if action.msg != nil {
			// Re-inject the message through Update.
			return m.Update(action.msg)
		}
		if action.cmd != nil {
			return m, action.cmd
		}
	}
	return m, nil
}
