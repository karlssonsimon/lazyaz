// Package appshell provides the UI scaffolding shared by the Azure
// explorers: subscription picker, theme/help
// overlays, loading spinner state, and the plumbing that ties them into
// Bubble Tea's update/view cycle.
//
// Each app composes an appshell.Model into its own Model via embedding, then
// adds its resource-specific panes, lists, and messages on top. The shell
// owns nothing resource-specific; it's the chrome around the content.
package appshell

import (
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"

	"github.com/karlssonsimon/lazyaz/internal/activity"
	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/keymap"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	"charm.land/bubbles/v2/cursor"
	"charm.land/bubbles/v2/spinner"
)

// Model holds the shell state each explorer app composes into its own Model.
// Fields are exported because Go embedding only promotes exported identifiers
// across package boundaries — this is not an invitation for outside packages
// to mutate them directly.
type Model struct {
	// Standalone connections keep their own credentials.
	CredResolver interface {
		CredentialFor(tenantID string) (azcore.TokenCredential, error)
	}

	// Spinner is the shared loading spinner. Apps render its frames via
	// ui.SpinnerFrameAt(time.Since(LoadingStartedAt)) — the spinner
	// model carries no UI itself.
	Spinner spinner.Model

	// Subscriptions + selection.
	Subscriptions   []azure.Subscription
	HasSubscription bool
	CurrentSub      azure.Subscription

	// PreferredSub is the subscription ID a parent (like the tabapp)
	// would like this app to auto-select once subscriptions are loaded.
	// Cleared after a successful match — see TryApplyPreferredSubscription.
	PreferredSub string

	// Tenant is the broker scope key used by HydrateSubscriptionsFromCache
	// and by callers that write subscription pages back into the broker.
	// The parent sets this at construction and after a tenant switch.
	Tenant string

	// Keymap + styling.
	Keymap  keymap.Keymap
	Styles  ui.Styles
	Schemes []ui.Scheme

	// Overlays — all managed by appshell.HandleOverlayKeys / RenderOverlays.
	ThemeOverlay ui.ThemeOverlayState
	HelpOverlay  ui.HelpOverlayState
	SubOverlay   ui.SubscriptionOverlayState

	// EmbeddedMode suppresses theme/help overlay handling and quit
	// interception so a parent tabapp can own those concerns.
	EmbeddedMode bool

	// Loading state. Set via SetLoading / ClearLoading.
	Loading          bool
	LoadingPane      int
	LoadingStartedAt time.Time

	// LoadingSpinnerID is the notification ID of the active loading
	// spinner, set by StartLoading and resolved/dismissed by the apps.
	LoadingSpinnerID int

	// Status line + most recent error string.
	Status  string
	LastErr string

	// Notifier is the shared notification log. The parent tabapp
	// installs a single notifier into every tab so notifications are
	// global. Standalone single-app binaries get a per-process notifier
	// from appshell.New so calls never hit nil.
	Notifier *Notifier

	// Activities is the shared registry of in-flight activities (fetches,
	// uploads). Installed by the parent tabapp at construction time so
	// the activity overlay can render cross-tab state. Standalone single-app
	// binaries get a per-process registry from appshell.New.
	Activities *activity.Registry

	// Cursor is the shared blinking cursor used by all text inputs.
	Cursor cursor.Model

	// Terminal size.
	Width  int
	Height int
}

// New builds a Model with the shared defaults all three apps use.
// Apps still need to build their own list.Model instances and wire up the
// rest of their resource-specific state.
func New(cfg ui.Config, km keymap.Keymap) Model {
	spin := spinner.New()
	spin.Spinner = spinner.Dot

	cur := cursor.New()
	cur.SetChar(" ")
	cur.Focus() // pre-focus; Init() returns the blink cmd

	m := Model{
		Spinner:     spin,
		Cursor:      cur,
		Keymap:      km,
		Schemes:     cfg.Schemes,
		LoadingPane: -1,
		Notifier:    NewNotifier(1000),
		Activities:  activity.NewRegistry(),
		ThemeOverlay: ui.ThemeOverlayState{
			ActiveThemeIdx: ui.ActiveSchemeIndex(cfg),
		},
	}
	m.SetScheme(cfg.ActiveScheme())
	return m
}

// SetScheme updates Styles from the given scheme and repaints the spinner.
// It does NOT touch any resource-specific lists — each app must reapply
// its own list delegates via ui.Styles.ApplyToLists.
func (m *Model) SetScheme(scheme ui.Scheme) {
	m.Styles = ui.NewStyles(scheme)
	m.Spinner.Style = m.Styles.Spinner
}
