package acapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/azure/appconfig"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
)

// Promote copies settings from the open store to another: pick a
// subscription, pick a store, choose how labels and flags travel, see a
// plan of what is new, changed, identical or locked, confirm, and write
// conditionally so a target value changed meanwhile is not overwritten.
// It is a copy; the source is never touched.

type promotePhase int

const (
	promoteIdle promotePhase = iota
	promotePickSub
	promotePickStore
	promoteOptions
	promoteRunning
)

type promoteAction int

const (
	promoteNew promoteAction = iota
	promoteUpdate
	promoteSame
	promoteLocked
	promoteInvalid
)

func (a promoteAction) String() string {
	switch a {
	case promoteNew:
		return "new"
	case promoteUpdate:
		return "change"
	case promoteSame:
		return "same"
	case promoteInvalid:
		return "unreadable"
	default:
		return "locked"
	}
}

// promoteItem is one planned write.
type promoteItem struct {
	src      appconfig.Setting
	key      string
	label    string
	value    string
	action   promoteAction
	existing appconfig.Setting
}

type promoteState struct {
	phase   promotePhase
	sources []appconfig.Setting
	// source is the store the sources were taken from; the flow is
	// cancelled if the open store stops being it. gen stamps the
	// flow's async results so a late one from a cancelled flow is
	// dropped.
	source appconfig.Store
	gen    int
	// The flow's own spinners, separate from the tab's shared loading
	// slot so neither can resolve or clear the other's: one for the
	// store list, one for planning and then writing.
	storesSpinner spin
	planSpinner   spin
	// storesErr is why the store list could not be loaded, shown in
	// the picker.
	storesErr string
	// storeCount is how many stores the picker holds before any
	// query narrows it, so "nothing matches" and "there are none" are
	// told apart.
	storeCount int
	// planOpen means the open confirmation is this flow's plan;
	// writing means the plan was confirmed and writes are running.
	planOpen bool
	writing  bool

	subs   ui.SearchableOverlay[azure.Subscription]
	stores ui.SearchableOverlay[appconfig.Store]
	// storesLoading is the subscription whose stores are being fetched
	// for the picker; results for any other are dropped.
	storesLoading string

	targetSub   azure.Subscription
	targetStore appconfig.Store
	svc         *appconfig.Service

	form     ui.FormOverlayState
	labelTo  string // "" keeps source labels; promoteNoLabel maps to none
	flagsOff bool
	plan     []promoteItem
}

// spin is a spinner notification the promote flow owns.
type spin struct {
	id int
	on bool
}

func (m *Model) startSpin(sp *spin, message string) {
	m.dropSpin(sp)
	sp.id, sp.on = m.NotifySpinner(message), true
}

// resolveSpin turns the spinner into a result line; with no spinner
// running it is a plain notification.
func (m *Model) resolveSpin(sp *spin, level appshell.NotificationLevel, message string) {
	if !sp.on {
		m.Notify(level, message)
		return
	}
	m.ResolveSpinner(sp.id, level, message)
	sp.on = false
}

func (m *Model) dropSpin(sp *spin) {
	if sp.on {
		m.DismissSpinner(sp.id)
		sp.on = false
	}
}

// promoteNoLabel is what the user types to map everything to the
// unlabelled value, since an empty field means "keep". It is the
// service's own spelling for "no label" (the Azure CLI takes it too),
// and it cannot be a real label: labels may not contain a backslash.
const promoteNoLabel = `\0`

func (p promoteState) active() bool { return p.phase != promoteIdle }

type promoteStoresMsg struct {
	gen            int
	subscriptionID string
	stores         []appconfig.Store
	err            error
}

type promoteTargetLoadedMsg struct {
	gen      int
	store    appconfig.Store
	settings []appconfig.Setting
	err      error
	// source is the source store re-read at plan time, so the plan is
	// built from what the store holds now, not from the tab's cache.
	source    []appconfig.Setting
	sourceErr error
}

type promoteDoneMsg struct {
	store    appconfig.Store
	created  int
	updated  int
	failures []string
	// aborted is why nothing was written: the source no longer matched
	// the plan when it was confirmed.
	aborted string
}

// openPromote starts the flow for the given sources: marked settings,
// or the one under the cursor.
func (m Model) openPromote(sources []appconfig.Setting) (Model, tea.Cmd) {
	if !m.hasStore || len(sources) == 0 {
		return m, nil
	}
	if m.promote.writing {
		m.Notify(appshell.LevelWarn, "A promotion is still being written; wait for its result first")
		return m, nil
	}
	m.promoteGen++
	m.promote = promoteState{phase: promotePickSub, sources: sources, source: m.currentStore, gen: m.promoteGen}
	subs := make([]azure.Subscription, 0, len(m.Subscriptions))
	// Current subscription first: promoting between stores in the same
	// subscription is the common case.
	for _, s := range m.Subscriptions {
		if s.ID == m.CurrentSub.ID {
			subs = append(subs, s)
		}
	}
	for _, s := range m.Subscriptions {
		if s.ID != m.CurrentSub.ID {
			subs = append(subs, s)
		}
	}
	if len(subs) == 0 {
		subs = []azure.Subscription{m.CurrentSub}
	}
	m.promote.subs.Open(subs, func(s azure.Subscription) string { return ui.SubscriptionDisplayName(s) })
	return m, nil
}

// targetService is a client for the target subscription's tenant: the
// current service's credential when the tenant matches, else one from
// the parent's resolver.
func (m Model) targetService(sub azure.Subscription) (*appconfig.Service, error) {
	if sub.TenantID == "" || sub.TenantID == m.CurrentSub.TenantID {
		return appconfig.NewService(m.service.Credential()), nil
	}
	if m.CredResolver == nil {
		return nil, fmt.Errorf("%s is in another tenant, and promoting across tenants is not available here", ui.SubscriptionDisplayName(sub))
	}
	cred, err := m.CredResolver.CredentialFor(sub.TenantID)
	if err != nil {
		return nil, fmt.Errorf("credential for tenant %s: %w", sub.TenantID, err)
	}
	return appconfig.NewService(cred), nil
}

// handlePromoteKey drives the two pickers.
func (m Model) handlePromoteKey(key string) (Model, tea.Cmd) {
	km := m.Keymap
	var ov interface {
		Move(int)
		Cancel() bool
		HandleQueryKey(string) bool
	}
	switch m.promote.phase {
	case promotePickSub:
		ov = &m.promote.subs
	case promotePickStore:
		ov = &m.promote.stores
	default:
		return m, nil
	}
	switch {
	case km.ThemeUp.Matches(key):
		ov.Move(-1)
	case km.ThemeDown.Matches(key):
		ov.Move(1)
	case km.ThemeApply.Matches(key):
		return m.promoteSelect()
	case km.ThemeCancel.Matches(key):
		// Cancel clears a typed query first and reports false; only
		// when it actually closed the picker is the flow over.
		if ov.Cancel() {
			m.cancelPromote("Promote cancelled")
		}
	case key == "ctrl+v":
		if text := ui.ReadClipboard(); text != "" {
			switch m.promote.phase {
			case promotePickSub:
				m.promote.subs.TypeText(text)
			case promotePickStore:
				m.promote.stores.TypeText(text)
			}
		}
	default:
		ov.HandleQueryKey(key)
	}
	return m, nil
}

func (m Model) promoteSelect() (Model, tea.Cmd) {
	switch m.promote.phase {
	case promotePickSub:
		sub, ok := m.promote.subs.Selected()
		if !ok {
			return m, nil
		}
		svc, err := m.targetService(sub)
		if err != nil {
			m.Notify(appshell.LevelError, err.Error())
			return m, nil
		}
		m.promote.subs.Close()
		m.promote.targetSub = sub
		m.promote.svc = svc
		m.promote.phase = promotePickStore
		m.promote.storesLoading = sub.ID
		// Cached stores show at once; the fetch refreshes them.
		if cached, ok := m.cache.stores.Get(sub.ID); ok {
			m.openStorePicker(cached)
		} else {
			m.promote.stores.Open(nil, func(s appconfig.Store) string { return s.Name })
		}
		m.startSpin(&m.promote.storesSpinner, fmt.Sprintf("Loading stores in %s...", ui.SubscriptionDisplayName(sub)))
		return m, promoteStoresCmd(svc, sub.ID, m.promote.gen)

	case promotePickStore:
		store, ok := m.promote.stores.Selected()
		if !ok {
			return m, nil
		}
		m.promote.stores.Close()
		m.promote.targetStore = store
		m.promote.phase = promoteOptions
		m.openPromoteOptions()
		return m, nil
	}
	return m, nil
}

// openStorePicker fills the store list, leaving out the source store
// when the target subscription is the current one.
func (m *Model) openStorePicker(stores []appconfig.Store) {
	filtered := make([]appconfig.Store, 0, len(stores))
	for _, s := range stores {
		if s.SubscriptionID == m.currentStore.SubscriptionID && s.Name == m.currentStore.Name {
			continue
		}
		filtered = append(filtered, s)
	}
	m.promote.storeCount = len(filtered)
	m.promote.stores.Open(filtered, func(s appconfig.Store) string { return s.Name })
}

func promoteStoresCmd(svc *appconfig.Service, subscriptionID string, gen int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		var all []appconfig.Store
		err := svc.ListStores(ctx, subscriptionID, func(batch []appconfig.Store) { all = append(all, batch...) })
		return promoteStoresMsg{gen: gen, subscriptionID: subscriptionID, stores: all, err: err}
	}
}

func (m Model) handlePromoteStores(msg promoteStoresMsg) (Model, tea.Cmd) {
	if !m.promote.active() || msg.gen != m.promote.gen || m.promote.storesLoading != msg.subscriptionID {
		return m, nil
	}
	m.promote.storesLoading = ""
	if msg.err != nil {
		m.promote.storesErr = msg.err.Error()
		m.resolveSpin(&m.promote.storesSpinner, appshell.LevelError, "Failed to load stores for the target: "+msg.err.Error())
		return m, nil
	}
	m.resolveSpin(&m.promote.storesSpinner, appshell.LevelInfo, fmt.Sprintf("%d stores in %s", len(msg.stores), ui.SubscriptionDisplayName(m.promote.targetSub)))
	m.cache.stores.Set(msg.subscriptionID, msg.stores)
	if m.promote.phase != promotePickStore {
		return m, nil
	}
	// Replace the cached list with the fresh one under the user,
	// keeping their query and the store they had highlighted: Open
	// resets the cursor, and Enter must not land on a different row.
	selected, hadSelection := m.promote.stores.Selected()
	prevIdx := m.promote.stores.CursorIdx
	query, caret := m.promote.stores.Query, m.promote.stores.QueryCaret
	m.openStorePicker(msg.stores)
	if query != "" {
		m.promote.stores.TypeText(query)
		if caret >= 0 && caret <= len([]rune(query)) {
			m.promote.stores.QueryCaret = caret
		}
	}
	if hadSelection {
		found := false
		for i, st := range m.promote.stores.Visible() {
			if st.Name == selected.Name {
				m.promote.stores.CursorIdx = i
				found = true
				break
			}
		}
		// The highlighted store is gone from the fresh list. Say so:
		// the highlight is now on a different store, and an Enter
		// already on its way would otherwise pick it unannounced.
		if !found {
			if n := len(m.promote.stores.Visible()); prevIdx >= n {
				m.promote.stores.CursorIdx = max(0, n-1)
			} else {
				m.promote.stores.CursorIdx = prevIdx
			}
			m.Notify(appshell.LevelWarn, fmt.Sprintf("%s is no longer in %s; check which store is highlighted", selected.Name, ui.SubscriptionDisplayName(m.promote.targetSub)))
		}
	}
	return m, nil
}

// openPromoteOptions asks how labels and flags travel.
func (m *Model) openPromoteOptions() {
	labels := map[string]struct{}{}
	flags := 0
	for _, s := range m.promote.sources {
		labels[s.Label] = struct{}{}
		if s.IsFeatureFlag() {
			flags++
		}
	}
	sources := m.promote.sources
	// The label question only needs its full explanation when the
	// chosen settings actually carry labels. For a store without
	// labels, the common case, it is one short line.
	_, hasUnlabelled := labels[""]
	labelPlaceholder := "(none)"
	labelHelp := "leave empty unless the target store uses labels"
	if len(labels) > 1 || !hasUnlabelled {
		labelPlaceholder = "(keep each setting's label)"
		labelHelp = fmt.Sprintf("empty keeps labels · a label applies to all · %s removes labels", promoteNoLabel)
	}
	fields := []ui.FormField{
		{
			Label:       "Target label",
			Placeholder: labelPlaceholder,
			Help:        labelHelp,
			Validate: func(v string) string {
				v = strings.TrimSpace(v)
				if v != promoteNoLabel {
					if msg := appconfig.ValidateLabel(v); msg != "" {
						return msg
					}
				}
				// One target label for rows that share a key would
				// write them all to the same place; which value won
				// would be an accident of list order.
				if dups := collidingTargets(sources, v); len(dups) > 0 {
					return fmt.Sprintf("%s is marked under several labels; one target label would merge them — keep labels or promote them separately",
						ui.TrimToWidth(strings.Join(dups, ", "), 40))
				}
				return ""
			},
		},
	}
	if flags > 0 {
		fields = append(fields, ui.FormField{
			Label:    "Feature flags",
			Value:    "off",
			Cursor:   3,
			Help:     "off: new flags arrive disabled, existing unchanged · keep: copy source state",
			Validate: validateKeepOff,
		})
	}
	m.promote.form.OpenWithBreadcrumb(
		fmt.Sprintf("Promote %d to %s", len(m.promote.sources), m.promote.targetStore.Name),
		[]string{"from " + m.promote.source.Name},
		fields)
}

// collidingTargets names the keys that several sources would write to
// the same target once every label is mapped to one. With labels kept
// there are none: sources are unique by key and label.
func collidingTargets(sources []appconfig.Setting, labelTo string) []string {
	if labelTo == "" {
		return nil
	}
	seen := map[string]int{}
	var out []string
	for _, s := range sources {
		seen[s.Key]++
		if seen[s.Key] == 2 {
			out = append(out, s.DisplayKey())
		}
	}
	return out
}

// cancelPromote ends the flow from any phase: its spinner is cleared
// if still the active one, its plan dialog closed, its state reset.
func (m *Model) cancelPromote(reason string) {
	m.dropSpin(&m.promote.storesSpinner)
	m.dropSpin(&m.promote.planSpinner)
	if m.promote.planOpen {
		m.confirmModal.Close()
		m.confirmAction = nil
	}
	m.promote = promoteState{}
	if reason != "" {
		m.Notify(appshell.LevelInfo, reason)
	}
}

// promotePlanning is true while the target is being read: the flow is
// modal then, so the store cannot change and no other dialog can open
// under the plan that is about to appear.
func (m Model) promotePlanning() bool {
	return m.promote.phase == promoteRunning && !m.promote.writing
}

func validateKeepOff(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "keep", "off", "":
		return ""
	}
	return "keep or off"
}

// handlePromoteFormKey routes keys to the options form; Submit loads
// the target's settings to build the plan.
func (m Model) handlePromoteFormKey(key string) (Model, tea.Cmd) {
	res := m.promote.form.HandleKey(key)
	switch res.Action {
	case ui.FormActionCancel:
		m.cancelPromote("Promote cancelled")
		return m, nil
	case ui.FormActionSubmit:
	default:
		return m, nil
	}
	m.promote.labelTo = strings.TrimSpace(res.Values[0])
	m.promote.flagsOff = true
	if len(res.Values) > 1 && strings.EqualFold(strings.TrimSpace(res.Values[1]), "keep") {
		m.promote.flagsOff = false
	}
	m.promote.phase = promoteRunning
	m.startSpin(&m.promote.planSpinner, fmt.Sprintf("Reading %s and %s to plan the promotion...", m.promote.source.Name, m.promote.targetStore.Name))
	return m, promoteTargetCmd(m.promote.svc, m.promote.targetStore, m.service, m.promote.source, m.promote.sources, m.promote.labelTo, m.promote.gen)
}

type promotionReader interface {
	GetSetting(context.Context, appconfig.Store, string, string) (appconfig.Setting, error)
	ListSettings(context.Context, appconfig.Store, string, string, func([]appconfig.Setting)) error
}

func promotionLabel(source, override string) string {
	switch override {
	case "":
		return source
	case promoteNoLabel:
		return ""
	default:
		return override
	}
}

// A single promotion only needs two exact reads. For a selection, keep
// paging the stores so the request count doesn't grow per selected key.
func readPromotionSettings(ctx context.Context, svc promotionReader, store appconfig.Store, chosen []appconfig.Setting, labelTo string) ([]appconfig.Setting, error) {
	if len(chosen) == 1 {
		src := chosen[0]
		setting, err := svc.GetSetting(ctx, store, src.Key, promotionLabel(src.Label, labelTo))
		if errors.Is(err, appconfig.ErrSettingNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return []appconfig.Setting{setting}, nil
	}
	var settings []appconfig.Setting
	err := svc.ListSettings(ctx, store, "", "", func(batch []appconfig.Setting) { settings = append(settings, batch...) })
	return settings, err
}

func promoteTargetCmd(targetSvc promotionReader, target appconfig.Store, sourceSvc promotionReader, source appconfig.Store, chosen []appconfig.Setting, labelTo string, gen int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		msg := promoteTargetLoadedMsg{gen: gen, store: target}
		msg.settings, msg.err = readPromotionSettings(ctx, targetSvc, target, chosen, labelTo)
		if msg.err == nil {
			msg.source, msg.sourceErr = readPromotionSettings(ctx, sourceSvc, source, chosen, "")
		}
		return msg
	}
}

// refreshSources replaces each chosen source with what the source
// store holds now, in the same order. gone counts those that no longer
// exist there.
func refreshSources(chosen, current []appconfig.Setting) (fresh []appconfig.Setting, gone int) {
	byKey := make(map[string]appconfig.Setting, len(current))
	for _, s := range current {
		byKey[appconfig.SettingKey(s)] = s
	}
	for _, c := range chosen {
		if s, ok := byKey[appconfig.SettingKey(c)]; ok {
			fresh = append(fresh, s)
		} else {
			gone++
		}
	}
	return fresh, gone
}

// buildPromotePlan decides, for each source, what the target needs.
//
// flagsOff is about not switching anything on by copying: a flag new
// to the target arrives disabled, and a flag already there keeps the
// state the target has, on or off. It never turns a live flag off.
// Flags are compared by meaning, not bytes, since the state is set by
// re-encoding the document.
func buildPromotePlan(sources, target []appconfig.Setting, labelTo string, flagsOff bool) []promoteItem {
	existing := make(map[string]appconfig.Setting, len(target))
	for _, t := range target {
		existing[appconfig.SettingKey(t)] = t
	}
	plan := make([]promoteItem, 0, len(sources))
	for _, src := range sources {
		item := promoteItem{src: src, key: src.Key, label: promotionLabel(src.Label, labelTo), value: src.Value}
		t, exists := existing[appconfig.SettingKey(appconfig.Setting{Key: item.key, Label: item.label})]
		if exists {
			item.existing = t
		}
		isFlag := src.IsFeatureFlag()
		if isFlag && flagsOff {
			enabled := false
			if exists {
				if tf, ok := appconfig.ParseFeatureFlag(t); ok {
					enabled = tf.Enabled
				}
			}
			v, err := appconfig.ToggleFeatureFlagValue(src.Value, enabled)
			if err != nil {
				// Its state cannot be set, so it cannot be promoted
				// under "off" without risking the opposite.
				item.action = promoteInvalid
				plan = append(plan, item)
				continue
			}
			item.value = v
		}
		// Identical is tested before locked: a locked setting that
		// already holds the value is delivered, not blocked.
		switch {
		case !exists:
			item.action = promoteNew
		case t.ContentType == src.ContentType && sameValue(t.Value, item.value, isFlag) && sameTags(t.Tags, src.Tags):
			item.action = promoteSame
		case t.ReadOnly:
			item.action = promoteLocked
		default:
			item.action = promoteUpdate
		}
		plan = append(plan, item)
	}
	return plan
}

// sameTags compares tag sets, treating nil and empty alike.
func sameTags(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// sameValue compares two values: byte for byte, or as JSON documents
// when asJSON is set and both parse.
func sameValue(a, b string, asJSON bool) bool {
	if a == b {
		return true
	}
	if !asJSON {
		return false
	}
	var da, db any
	if json.Unmarshal([]byte(a), &da) != nil || json.Unmarshal([]byte(b), &db) != nil {
		return false
	}
	return reflect.DeepEqual(da, db)
}

func (m Model) handlePromoteTargetLoaded(msg promoteTargetLoadedMsg) (Model, tea.Cmd) {
	if !m.promotePlanning() || m.promote.planOpen || msg.gen != m.promote.gen {
		return m, nil
	}
	fail := func(level appshell.NotificationLevel, text string) (Model, tea.Cmd) {
		m.resolveSpin(&m.promote.planSpinner, level, text)
		// The store list may still be refreshing behind a cached
		// picker; its result will be dropped, so its spinner goes now.
		m.dropSpin(&m.promote.storesSpinner)
		m.promote = promoteState{}
		return m, nil
	}
	// The sources were captured from one store; a plan must not be
	// offered under another's name.
	if !m.hasStore || m.currentStore.Name != m.promote.source.Name || m.currentStore.SubscriptionID != m.promote.source.SubscriptionID {
		return fail(appshell.LevelInfo, "Promote cancelled: the source store changed")
	}
	if msg.err != nil {
		return fail(appshell.LevelError, fmt.Sprintf("Could not read %s: %s", msg.store.Name, msg.err.Error()))
	}
	if msg.sourceErr != nil {
		return fail(appshell.LevelError, fmt.Sprintf("Could not re-read %s to plan from current values: %s", m.promote.source.Name, msg.sourceErr.Error()))
	}
	// Plan from what the source holds now. The tab's list may be a
	// cached copy that a refresh has not replaced yet.
	fresh, gone := refreshSources(m.promote.sources, msg.source)
	if len(fresh) == 0 {
		return fail(appshell.LevelWarn, fmt.Sprintf("Nothing to promote: the chosen settings no longer exist in %s", m.promote.source.Name))
	}
	m.promote.sources = fresh
	m.promote.plan = buildPromotePlan(fresh, msg.settings, m.promote.labelTo, m.promote.flagsOff)
	writes := 0
	for _, it := range m.promote.plan {
		if it.action == promoteNew || it.action == promoteUpdate {
			writes++
		}
	}
	if writes == 0 {
		invalid := 0
		for _, it := range m.promote.plan {
			if it.action == promoteInvalid {
				invalid++
			}
		}
		if invalid > 0 {
			return fail(appshell.LevelWarn, fmt.Sprintf("Nothing promoted: %d feature flag(s) have JSON that cannot be read, so their state cannot be set; fix them or promote with flags set to keep", invalid))
		}
		return fail(appshell.LevelInfo, fmt.Sprintf("Nothing to promote: %s already has every value (or it is locked)", msg.store.Name))
	}
	m.resolveSpin(&m.promote.planSpinner, appshell.LevelInfo, fmt.Sprintf("%d write(s) planned for %s", writes, msg.store.Name))

	summary := promotePlanSummary(m.promote.plan, m.promote.targetStore.Name)
	if gone > 0 {
		summary += fmt.Sprintf("\n\n%d chosen setting(s) no longer exist in %s and are left out.", gone, m.promote.source.Name)
	}
	m.confirmModal.OpenWithBreadcrumb(
		fmt.Sprintf("Promote to %s", msg.store.Name),
		[]string{"from " + m.promote.source.Name},
		summary,
		"promote", "cancel", true)
	m.promote.planOpen = true
	plan, svc, store := m.promote.plan, m.promote.svc, m.promote.targetStore
	sourceSvc, source := m.service, m.promote.source
	m.confirmAction = func() tea.Cmd {
		return promoteRunCmd(svc, store, plan, sourceSvc, source)
	}
	return m, nil
}

// promotePlanSummary lists the plan: + new, ~ change, = same (skipped),
// ! locked (skipped), capped for the dialog.
func promotePlanSummary(plan []promoteItem, target string) string {
	counts := map[promoteAction]int{}
	for _, it := range plan {
		counts[it.action]++
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Applications reading %s see the changes immediately.\n\n%d new, %d changed, %d identical (skipped), %d locked (skipped)",
		target, counts[promoteNew], counts[promoteUpdate], counts[promoteSame], counts[promoteLocked])
	if n := counts[promoteInvalid]; n > 0 {
		fmt.Fprintf(&b, ", %d flag(s) with unreadable JSON (skipped)", n)
	}
	// What will be written comes first: the dialog exists to approve
	// those lines, and the cap must never spend itself on skipped ones.
	order := map[promoteAction]int{promoteNew: 0, promoteUpdate: 1, promoteLocked: 2, promoteInvalid: 3, promoteSame: 4}
	listed := make([]promoteItem, len(plan))
	copy(listed, plan)
	sort.SliceStable(listed, func(i, j int) bool { return order[listed[i].action] < order[listed[j].action] })
	shown := 0
	for _, it := range listed {
		if shown == maxDiffLines {
			fmt.Fprintf(&b, "\n… and %d more", len(plan)-maxDiffLines)
			break
		}
		sign := map[promoteAction]string{promoteNew: "+", promoteUpdate: "~", promoteSame: "=", promoteLocked: "!", promoteInvalid: "?"}[it.action]
		name := it.src.DisplayKey()
		if it.label != "" {
			name += " (" + it.label + ")"
		}
		if it.src.IsFeatureFlag() {
			if ff, ok := appconfig.ParseFeatureFlag(appconfig.Setting{Key: it.key, ContentType: it.src.ContentType, Value: it.value}); ok {
				name += " flag " + onOff(ff.Enabled)
			}
		}
		fmt.Fprintf(&b, "\n%s %s", sign, ui.TrimToWidth(name, 64))
		shown++
	}
	return b.String()
}

// staleSources names the planned writes whose source no longer matches
// what the plan was built from: changed (by ETag, or by content when
// an ETag is missing) or deleted.
func staleSources(plan []promoteItem, current []appconfig.Setting) []string {
	byKey := make(map[string]appconfig.Setting, len(current))
	for _, c := range current {
		byKey[appconfig.SettingKey(c)] = c
	}
	var stale []string
	for _, it := range plan {
		if it.action != promoteNew && it.action != promoteUpdate {
			continue
		}
		name := it.src.DisplayKey()
		if it.src.Label != "" {
			name += " (" + it.src.Label + ")"
		}
		cur, ok := byKey[appconfig.SettingKey(it.src)]
		switch {
		case !ok:
			stale = append(stale, name)
		case cur.ETag != "" && it.src.ETag != "":
			if cur.ETag != it.src.ETag {
				stale = append(stale, name)
			}
		case cur.Value != it.src.Value || cur.ContentType != it.src.ContentType || !sameTags(cur.Tags, it.src.Tags):
			stale = append(stale, name)
		}
	}
	return stale
}

// promoteRunCmd performs the writes one by one, continuing past
// failures so one bad key does not stop the rest.
func promoteRunCmd(svc *appconfig.Service, store appconfig.Store, plan []promoteItem, sourceSvc promotionReader, source appconfig.Store) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		done := promoteDoneMsg{store: store}
		// The plan dialog can sit open for any length of time. Before
		// writing, make sure the source still holds what the plan was
		// built from; if not, write nothing and say why.
		var sources []appconfig.Setting
		for _, item := range plan {
			if item.action == promoteNew || item.action == promoteUpdate {
				sources = append(sources, item.src)
			}
		}
		if len(sources) == 0 {
			return done
		}
		current, err := readPromotionSettings(ctx, sourceSvc, source, sources, "")
		if err != nil {
			done.aborted = fmt.Sprintf("could not re-check %s before writing, so nothing was written: %s", source.Name, err.Error())
			return done
		}
		if stale := staleSources(plan, current); len(stale) > 0 {
			done.aborted = fmt.Sprintf("%s changed in %s after the plan was made; nothing was written — run promote again", ui.TrimToWidth(strings.Join(stale, ", "), 80), source.Name)
			return done
		}
		for _, it := range plan {
			var err error
			switch it.action {
			case promoteNew:
				_, err = svc.AddSetting(ctx, store, it.key, it.label, it.value, it.src.ContentType, it.src.Tags)
				if err == nil {
					done.created++
				}
			case promoteUpdate:
				target := appconfig.Setting{Key: it.key, Label: it.label, ContentType: it.src.ContentType, ETag: it.existing.ETag, Tags: it.src.Tags}
				_, err = svc.SetValue(ctx, store, target, it.value)
				if err == nil {
					done.updated++
				}
			default:
				continue
			}
			if err != nil {
				reason := err.Error()
				switch {
				case appconfig.IsConflict(err):
					reason = "changed in the target meanwhile"
				case appconfig.IsLocked(err):
					reason = "locked"
				}
				name := it.src.DisplayKey()
				if it.label != "" {
					name += " (" + it.label + ")"
				}
				done.failures = append(done.failures, fmt.Sprintf("%s: %s", name, reason))
			}
		}
		return done
	}
}

func (m Model) handlePromoteDone(msg promoteDoneMsg) (Model, tea.Cmd) {
	target := msg.store
	if msg.aborted != "" {
		m.resolveSpin(&m.promote.planSpinner, appshell.LevelWarn, "Promote stopped: "+msg.aborted)
		m.dropSpin(&m.promote.storesSpinner)
		m.promote = promoteState{}
		return m, nil
	}
	summary := fmt.Sprintf("Promoted to %s: %d created, %d changed", target.Name, msg.created, msg.updated)
	// The flow's own spinner: the user may have started other loads
	// while the writes ran, and those are not this result's to resolve.
	if len(msg.failures) > 0 {
		sort.Strings(msg.failures)
		m.resolveSpin(&m.promote.planSpinner, appshell.LevelWarn, fmt.Sprintf("%s, %d failed — %s", summary, len(msg.failures), strings.Join(msg.failures, "; ")))
	} else {
		m.resolveSpin(&m.promote.planSpinner, appshell.LevelSuccess, summary)
	}
	m.dropSpin(&m.promote.storesSpinner)
	m.promote = promoteState{}
	// Promoting within the open store (label to label) changes what is
	// on screen; refresh it.
	if m.hasStore && target.Name == m.currentStore.Name && target.SubscriptionID == m.currentStore.SubscriptionID {
		m.StartLoading(settingsPane, fmt.Sprintf("Refreshing settings in %s", m.currentStore.Name))
		return m, tea.Batch(m.Spinner.Tick, fetchSettingsCmd(m.service, m.cache.settings, m.currentStore, m.settings))
	}
	return m, nil
}

// renderPromotePicker paints whichever picker is open.
func (m Model) renderPromotePicker(base string) string {
	var title string
	var items []ui.OverlayItem
	var cursor int
	var query string
	var caret int
	switch m.promote.phase {
	case promotePickSub:
		title = "Promote to… subscription"
		for _, s := range m.promote.subs.Visible() {
			items = append(items, ui.OverlayItem{Label: ui.SubscriptionDisplayName(s), IsActive: s.ID == m.CurrentSub.ID})
		}
		cursor, query, caret = m.promote.subs.CursorIdx, m.promote.subs.Query, m.promote.subs.QueryCaret
	case promotePickStore:
		title = "Promote to… store in " + ui.SubscriptionDisplayName(m.promote.targetSub)
		for _, s := range m.promote.stores.Visible() {
			items = append(items, ui.OverlayItem{Label: s.Name, Hint: s.ResourceGroup})
		}
		if len(items) == 0 {
			// Stores that are loaded but filtered out are a different
			// situation from there being none, or none loaded.
			label := "no other stores in this subscription"
			switch {
			case m.promote.storeCount > 0:
				label = fmt.Sprintf("no store matches %q (%d available)", m.promote.stores.Query, m.promote.storeCount)
			case m.promote.storesErr != "":
				label = "could not load stores: " + ui.TrimToWidth(m.promote.storesErr, 60)
			case m.promote.storesLoading != "":
				label = "loading stores…"
			}
			items = append(items, ui.OverlayItem{Label: label, IsNote: true})
		}
		cursor, query, caret = m.promote.stores.CursorIdx, m.promote.stores.Query, m.promote.stores.QueryCaret
	default:
		return base
	}
	cfg := ui.OverlayListConfig{
		Title:       title,
		Query:       query,
		QueryCursor: caret,
		Cursor:      m.Cursor,
		CloseHint:   m.Keymap.Cancel.Short(),
		Bindings: &ui.OverlayBindings{
			MoveUp:   m.Keymap.ThemeUp,
			MoveDown: m.Keymap.ThemeDown,
			Apply:    m.Keymap.ThemeApply,
			Cancel:   m.Keymap.ThemeCancel,
			Erase:    m.Keymap.BackspaceUp,
		},
		MaxVisible: 12,
		Center:     true,
	}
	return ui.RenderOverlayList(cfg, items, cursor, m.Styles, m.Width, m.Height, base)
}
