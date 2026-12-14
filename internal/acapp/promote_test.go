package acapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/azure/appconfig"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Space marks, V+motion+Esc marks a range, the title counts them, and
// changing store clears them.
func TestMarksAndVisualSelection(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m.toggleCurrentMark()
	if m.marked.Len() != 1 || !strings.Contains(m.columnTitleMeta(settingsPane), "1 marked") {
		t.Fatalf("mark: len=%d meta=%q", m.marked.Len(), m.columnTitleMeta(settingsPane))
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "▌") {
		t.Fatal("marked row has no bar")
	}

	m.settingsList.Select(2)
	m.toggleVisualLineMode()
	if m.inputMode() != ModeVisualLine || m.IsTextInputActive() {
		t.Fatalf("visual mode: mode=%v textInput=%v", m.inputMode(), m.IsTextInputActive())
	}
	m.settingsList.Select(4)
	m.refreshSelectionDisplay()
	if n := len(m.visualSelectionKeys()); n != 3 {
		t.Fatalf("visual range covers %d, want 3", n)
	}
	m, _ = m.handleVisualLineKey(keyMsg("esc"), "esc")
	if m.visual.Active() || m.marked.Len() != 4 {
		t.Fatalf("after esc: visual=%v marked=%d", m.visual.Active(), m.marked.Len())
	}
	if got := len(m.markedSettings()); got != 4 {
		t.Fatalf("markedSettings = %d", got)
	}

	other := appconfig.Store{Name: "cfg-other", SubscriptionID: "sub-1", Endpoint: "https://cfg-other.azconfig.io"}
	m, _ = m.selectStore(other)
	if m.marked.Len() != 0 {
		t.Fatal("marks survived a store change")
	}
}

// The plan classifies each source against the target and applies the
// label and flag options.
func TestBuildPromotePlan(t *testing.T) {
	src := testSettings()
	target := []appconfig.Setting{
		{Key: "Db/ConnectionTimeout", Label: "prod", Value: "60", ETag: `"same"`},                                       // identical
		{Key: "Features/Checkout", Label: "prod", Value: `{"old":true}`, ContentType: "application/json", ETag: `"t1"`}, // changed
		{Key: "Db/Password", Label: "prod", Value: "x", ReadOnly: true},                                                 // locked
	}
	plan := buildPromotePlan(src, target, "", true)
	got := map[string]promoteAction{}
	for _, it := range plan {
		got[appconfig.SettingKey(appconfig.Setting{Key: it.key, Label: it.label})] = it.action
	}
	expect := map[string]promoteAction{
		"Db/ConnectionTimeout\x00":        promoteNew,
		"Db/ConnectionTimeout\x00prod":    promoteSame,
		"Features/Checkout\x00prod":       promoteUpdate,
		"Db/Password\x00prod":             promoteLocked,
		".appconfig.featureflag/beta\x00": promoteNew,
	}
	for k, want := range expect {
		if got[k] != want {
			t.Errorf("%q: %v, want %v", strings.ReplaceAll(k, "\x00", "@"), got[k], want)
		}
	}
	// The changed item carries the target's ETag for the conditional write.
	for _, it := range plan {
		if it.key == "Features/Checkout" && it.existing.ETag != `"t1"` {
			t.Errorf("update item lacks the target ETag: %+v", it.existing)
		}
	}

	// Mapping every setting to one label collapses the two timeouts
	// onto the same target key; mapping to "-" strips labels.
	mapped := buildPromotePlan(src[:2], nil, "staging", false)
	if mapped[0].label != "staging" || mapped[1].label != "staging" {
		t.Fatalf("label mapping: %q %q", mapped[0].label, mapped[1].label)
	}
	none := buildPromotePlan(src[1:2], nil, promoteNoLabel, false)
	if none[0].label != "" {
		t.Fatalf("no-label mapping: %q", none[0].label)
	}

	// Flags arrive off unless kept; the source flag here is already off,
	// so use an enabled one.
	on := appconfig.Setting{Key: appconfig.FeatureFlagKey("x"), ContentType: appconfig.FeatureFlagContentType, Value: appconfig.NewFeatureFlagValue("x", "", true)}
	offPlan := buildPromotePlan([]appconfig.Setting{on}, nil, "", true)
	ff, _ := appconfig.ParseFeatureFlag(appconfig.Setting{Key: on.Key, ContentType: on.ContentType, Value: offPlan[0].value})
	if ff.Enabled {
		t.Fatal("flagsOff did not disable the flag")
	}
	keepPlan := buildPromotePlan([]appconfig.Setting{on}, nil, "", false)
	if keepPlan[0].value != on.Value {
		t.Fatal("keep changed the flag value")
	}
}

func TestPromotePlanSummary(t *testing.T) {
	plan := buildPromotePlan(testSettings(), nil, "", true)
	s := promotePlanSummary(plan, "cfg-prod")
	for _, want := range []string{"5 new, 0 changed, 0 identical (skipped), 0 locked (skipped)", "+ Db/ConnectionTimeout\n", "+ Db/ConnectionTimeout (prod)", "+ beta flag off", "cfg-prod see the changes immediately"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary missing %q:\n%s", want, s)
		}
	}
}

// The flow: pick subscription → stores load into the picker → pick
// store → options → target read → plan confirmation → done.
func TestPromoteFlow(t *testing.T) {
	m := storeModel(t)
	m.Subscriptions = []azure.Subscription{{ID: "sub-2", Name: "it-test"}, m.CurrentSub}
	m, _ = m.handleEnter()
	m.toggleCurrentMark()
	m.settingsList.Select(4)
	m.toggleCurrentMark()

	label, ok := menuHas(m, actionPromote)
	if !ok || !strings.Contains(label, "Promote 2 marked") {
		t.Fatalf("promote entry = %q ok=%v", label, ok)
	}
	m, _ = m.openPromote(m.markedSettings())
	if m.inputMode() != ModePromotePicker || !m.IsTextInputActive() {
		t.Fatalf("picker not open: mode=%v", m.inputMode())
	}
	if first, _ := m.promote.subs.Selected(); first.ID != "sub-1" {
		t.Fatalf("current subscription should be listed first, got %s", first.ID)
	}
	// Pick the other subscription.
	m.promote.subs.Move(1)
	m, cmd := m.promoteSelect()
	if m.promote.phase != promotePickStore || cmd == nil || m.promote.storesLoading != "sub-2" {
		t.Fatalf("after picking a subscription: phase=%v cmd=%v loading=%q", m.promote.phase, cmd != nil, m.promote.storesLoading)
	}
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "STORE IN IT-TEST") {
		t.Fatalf("store picker not shown:\n%s", view)
	}

	m, _ = m.handlePromoteStores(promoteStoresMsg{gen: m.promote.gen, subscriptionID: "sub-2", stores: []appconfig.Store{
		{Name: "cfg-prod", SubscriptionID: "sub-2", ResourceGroup: "rg-prod", Endpoint: "https://cfg-prod.azconfig.io"},
	}})
	if got, _ := m.promote.stores.Selected(); got.Name != "cfg-prod" {
		t.Fatalf("stores not loaded into picker: %+v", got)
	}
	m, _ = m.promoteSelect()
	if m.promote.phase != promoteOptions || !m.promote.form.Active || m.inputMode() != ModeForm {
		t.Fatalf("options form not open: phase=%v active=%v", m.promote.phase, m.promote.form.Active)
	}
	if len(m.promote.form.Fields) != 2 {
		t.Fatalf("expected label and flags fields, got %d", len(m.promote.form.Fields))
	}
	m.promote.form.Fields[0].Value = "prod"
	m, cmd = m.handlePromoteFormKey("enter")
	if m.promote.phase != promoteRunning || cmd == nil || m.promote.labelTo != "prod" || !m.promote.flagsOff {
		t.Fatalf("after options: phase=%v cmd=%v label=%q flagsOff=%v", m.promote.phase, cmd != nil, m.promote.labelTo, m.promote.flagsOff)
	}

	m, _ = m.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: m.promote.gen, source: m.settings, store: m.promote.targetStore, settings: nil})
	if !m.confirmModal.Active || !m.confirmModal.Destructive || m.confirmAction == nil {
		t.Fatalf("plan confirmation not open: %+v", m.confirmModal)
	}
	if !strings.Contains(m.confirmModal.Message, "2 new") || !strings.Contains(m.confirmModal.Message, "(prod)") {
		t.Fatalf("plan message = %q", m.confirmModal.Message)
	}

	m, _ = m.handlePromoteDone(promoteDoneMsg{store: m.promote.targetStore, created: 2})
	if m.promote.active() || !strings.Contains(m.Status, "2 created") {
		t.Fatalf("done: active=%v status=%q", m.promote.active(), m.Status)
	}
	if m.marked.Len() != 2 {
		t.Fatal("marks should survive a promotion")
	}
}

// Cancelling at the plan resets the flow; an empty plan ends it with a
// note; a target read error ends it with the error.
func TestPromoteEndsCleanly(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m, _ = m.openPromote(m.settings[:1])
	m, _ = m.promoteSelect() // current subscription, cached stores
	m, _ = m.handlePromoteStores(promoteStoresMsg{gen: m.promote.gen, subscriptionID: "sub-1", stores: []appconfig.Store{testStore(), {Name: "cfg-b", SubscriptionID: "sub-1"}}})
	if visible := m.promote.stores.Visible(); len(visible) != 1 || visible[0].Name != "cfg-b" {
		t.Fatalf("source store should be excluded from the picker: %+v", visible)
	}
	m, _ = m.promoteSelect()
	m, _ = m.handlePromoteFormKey("enter")
	target := m.promote.targetStore

	same := m
	same, _ = same.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: m.promote.gen, source: m.settings, store: target, settings: m.settings[:1]})
	if same.promote.active() || same.confirmModal.Active || !strings.Contains(same.Status, "Nothing to promote") {
		t.Fatalf("identical target: active=%v status=%q", same.promote.active(), same.Status)
	}

	failed := m
	failed, _ = failed.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: m.promote.gen, source: m.settings, store: target, err: errors.New("boom")})
	if failed.promote.active() || !strings.Contains(failed.Status, "Could not read") {
		t.Fatalf("read error: active=%v status=%q", failed.promote.active(), failed.Status)
	}

	m, _ = m.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: m.promote.gen, source: m.settings, store: target, settings: nil})
	m, _ = m.handleKey(keyMsg("esc"))
	if m.promote.active() || m.confirmModal.Active {
		t.Fatal("esc at the plan should cancel the whole flow")
	}
}

func TestPromoteDoneReportsFailures(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m, _ = m.handlePromoteDone(promoteDoneMsg{store: appconfig.Store{Name: "cfg-prod"}, created: 1, failures: []string{"Db/Password: locked"}})
	if !strings.Contains(m.Status, "1 failed") || !strings.Contains(m.Status, "Db/Password: locked") {
		t.Fatalf("status = %q", m.Status)
	}
}

func keyMsg(k string) tea.KeyMsg { return tea.KeyPressMsg{Code: -1, Text: k} }

// reachOptions walks a promote of the given sources to the options form
// with one other store, cfg-b, as the target.
func reachOptions(t *testing.T, m Model, sources []appconfig.Setting) Model {
	t.Helper()
	m, _ = m.openPromote(sources)
	m, _ = m.promoteSelect()
	m, _ = m.handlePromoteStores(promoteStoresMsg{gen: m.promote.gen, subscriptionID: "sub-1", stores: []appconfig.Store{testStore(), {Name: "cfg-b", SubscriptionID: "sub-1"}}})
	m, _ = m.promoteSelect()
	if !m.promote.form.Active {
		t.Fatal("options form not reached")
	}
	return m
}

// Review finding: Esc clears a typed query first and only then cancels
// the flow; it never leaves an invisible, stuck picker.
func TestPromotePickerEsc(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m, _ = m.openPromote(m.settings[:1])
	m.promote.subs.TypeText("it")
	m, _ = m.handlePromoteKey("esc")
	if !m.promote.active() || m.promote.subs.Query != "" || m.inputMode() != ModePromotePicker {
		t.Fatalf("Esc with a query should only clear it: active=%v query=%q mode=%v", m.promote.active(), m.promote.subs.Query, m.inputMode())
	}
	m, _ = m.handlePromoteKey("esc")
	if m.promote.active() || m.inputMode() != ModeNormal {
		t.Fatalf("Esc with no query should cancel the flow: active=%v mode=%v", m.promote.active(), m.inputMode())
	}
}

// Review finding: a target label that would merge rows sharing a key is
// refused in the form; keeping labels is fine.
func TestPromoteLabelCollisionRefused(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m = reachOptions(t, m, m.settings[:2]) // Db/ConnectionTimeout under "" and "prod"
	m.promote.form.Fields[0].Value = "staging"
	m, cmd := m.handlePromoteFormKey("enter")
	if cmd != nil || !m.promote.form.Active || !strings.Contains(m.promote.form.Fields[0].Error, "several labels") {
		t.Fatalf("collision not refused: cmd=%v active=%v err=%q", cmd != nil, m.promote.form.Active, m.promote.form.Fields[0].Error)
	}
	m.promote.form.Fields[0].Value = ""
	m, cmd = m.handlePromoteFormKey("enter")
	if cmd == nil || m.promote.phase != promoteRunning {
		t.Fatal("keeping labels should proceed")
	}
	if got := collidingTargets(testSettings()[:2], promoteNoLabel); len(got) != 1 {
		t.Fatalf("mapping to no label collides too: %v", got)
	}
}

// Review finding: marks on a deleted setting are pruned, and promote
// with marks never falls back to the cursor row.
func TestMarksPrunedOnDelete(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m.toggleCurrentMark() // row 0
	deleted := m.settings[0]
	m, _ = m.handleSettingDeleted(settingDeletedMsg{store: testStore(), setting: deleted})
	if m.marked.Len() != 0 || strings.Contains(m.columnTitleMeta(settingsPane), "marked") {
		t.Fatalf("mark on a deleted setting survived: len=%d meta=%q", m.marked.Len(), m.columnTitleMeta(settingsPane))
	}
	if label, _ := menuHas(m, actionPromote); !strings.Contains(label, "this setting") {
		t.Fatalf("promote entry should be for the cursor row once marks are gone: %q", label)
	}

	// A refresh that no longer contains a marked setting prunes it too.
	m.settingsList.Select(1)
	m.toggleCurrentMark()
	marked := m.settings[1]
	var remaining []appconfig.Setting
	for _, s := range m.settings {
		if appconfig.SettingKey(s) != appconfig.SettingKey(marked) {
			remaining = append(remaining, s)
		}
	}
	m, _ = m.handleSettingsLoaded(settingsLoadedMsg{store: testStore(), settings: remaining, done: true})
	if m.marked.Len() != 0 {
		t.Fatal("mark on a setting gone after refresh survived")
	}
}

// Review finding: "flags off" never turns off a flag that is on in the
// target, and a flag that differs only in JSON formatting is identical.
func TestPromoteFlagsOffKeepsTargetState(t *testing.T) {
	key := appconfig.FeatureFlagKey("beta")
	src := appconfig.Setting{Key: key, ContentType: appconfig.FeatureFlagContentType, Value: `{"id":"beta","enabled":true,"conditions":{"client_filters":[]}}`}
	liveOn := appconfig.Setting{Key: key, ContentType: appconfig.FeatureFlagContentType, Value: `{ "id": "beta", "enabled": true, "conditions": { "client_filters": [] } }`, ETag: `"t"`}

	plan := buildPromotePlan([]appconfig.Setting{src}, []appconfig.Setting{liveOn}, "", true)
	if plan[0].action != promoteSame {
		t.Fatalf("a flag on in both, differing only in whitespace, should be identical; got %v", plan[0].action)
	}

	// Target on with a different description: the write keeps it on.
	changed := liveOn
	changed.Value = `{"id":"beta","description":"old","enabled":true,"conditions":{"client_filters":[]}}`
	plan = buildPromotePlan([]appconfig.Setting{src}, []appconfig.Setting{changed}, "", true)
	ff, ok := appconfig.ParseFeatureFlag(appconfig.Setting{Key: key, ContentType: src.ContentType, Value: plan[0].value})
	if plan[0].action != promoteUpdate || !ok || !ff.Enabled {
		t.Fatalf("existing target flag must keep its on state: action=%v enabled=%v", plan[0].action, ff.Enabled)
	}

	// Target off stays off even though the source is on.
	off := liveOn
	off.Value = `{"id":"beta","enabled":false,"conditions":{"client_filters":[]}}`
	plan = buildPromotePlan([]appconfig.Setting{src}, []appconfig.Setting{off}, "", true)
	if plan[0].action != promoteSame {
		t.Fatalf("target off + flags off should need no write; got %v", plan[0].action)
	}

	// A flag whose JSON does not parse cannot be forced off: skipped.
	broken := appconfig.Setting{Key: key, ContentType: appconfig.FeatureFlagContentType, Value: "{broken"}
	plan = buildPromotePlan([]appconfig.Setting{broken}, nil, "", true)
	if plan[0].action != promoteInvalid || !strings.Contains(promotePlanSummary(plan, "x"), "unreadable JSON") {
		t.Fatalf("unreadable flag: action=%v", plan[0].action)
	}
}

// Review finding: the highlighted store survives the fetched list
// replacing the cached one.
func TestPromoteStorePickerKeepsSelection(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	stores := []appconfig.Store{testStore(), {Name: "cfg-a", SubscriptionID: "sub-1"}, {Name: "cfg-b", SubscriptionID: "sub-1"}, {Name: "cfg-c", SubscriptionID: "sub-1"}}
	m.cache.stores.Set("sub-1", stores)
	m, _ = m.openPromote(m.settings[:1])
	m, _ = m.promoteSelect() // picker opens from cache, fetch in flight
	m.promote.stores.Move(2)
	if got, _ := m.promote.stores.Selected(); got.Name != "cfg-c" {
		t.Fatalf("setup: highlighted %q", got.Name)
	}
	// The fresh list has a new store sorted in before the highlight.
	fresh := append([]appconfig.Store{{Name: "cfg-0", SubscriptionID: "sub-1"}}, stores...)
	m, _ = m.handlePromoteStores(promoteStoresMsg{gen: m.promote.gen, subscriptionID: "sub-1", stores: fresh})
	if got, _ := m.promote.stores.Selected(); got.Name != "cfg-c" {
		t.Fatalf("highlight jumped to %q when the fetch landed", got.Name)
	}
}

// spinning reports whether any spinner notification is still live.
func spinning(m Model) bool {
	for _, n := range m.Notifier.Snapshot() {
		if n.Spinner {
			return true
		}
	}
	return false
}

// Review finding: the stores spinner is cleared whichever way the store
// phase is left, and a late result from a cancelled flow is ignored.
// The flow's spinners are its own: they never touch the tab's loading
// slot, so neither can resolve the other's.
func TestPromoteSpinnerClearedOnEveryExit(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m.ClearLoading()
	m.DismissSpinner(m.LoadingSpinnerID)
	m.cache.stores.Set("sub-1", []appconfig.Store{testStore(), {Name: "cfg-b", SubscriptionID: "sub-1"}})

	// Leave by cancelling the picker before the fetch returns.
	a, _ := m.openPromote(m.settings[:1])
	a, _ = a.promoteSelect()
	if !spinning(a) || a.Loading {
		t.Fatalf("setup: the stores load should show its own spinner and leave the loading slot alone: spinning=%v loading=%v", spinning(a), a.Loading)
	}
	gen := a.promote.gen
	a, _ = a.handlePromoteKey("esc")
	if spinning(a) || a.promote.active() {
		t.Fatalf("cancel left spinning=%v active=%v", spinning(a), a.promote.active())
	}
	a, _ = a.handlePromoteStores(promoteStoresMsg{gen: gen, subscriptionID: "sub-1"})
	if a.promote.active() {
		t.Fatal("late stores result revived a cancelled flow")
	}

	// Leave by picking a cached store, then let the fetch land while
	// the options form is open.
	b, _ := m.openPromote(m.settings[:1])
	b, _ = b.promoteSelect()
	b, _ = b.promoteSelect() // choose cfg-b from cache
	if !b.promote.form.Active || !spinning(b) {
		t.Fatalf("setup: form=%v spinning=%v", b.promote.form.Active, spinning(b))
	}
	b, _ = b.handlePromoteStores(promoteStoresMsg{gen: b.promote.gen, subscriptionID: "sub-1", stores: []appconfig.Store{testStore(), {Name: "cfg-b", SubscriptionID: "sub-1"}}})
	if spinning(b) || !b.promote.form.Active {
		t.Fatalf("fetch landing under the form: spinning=%v form=%v", spinning(b), b.promote.form.Active)
	}
	b, _ = b.handlePromoteFormKey("esc")
	if spinning(b) || b.promote.active() {
		t.Fatal("cancelling the options form left state behind")
	}
}

// Review finding: while the target is read the flow is modal, so the
// source store cannot change under the plan; Esc cancels and clears the
// spinner; a late target result is dropped.
func TestPromotePlanningIsModal(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m = reachOptions(t, m, m.settings[:1])
	m, _ = m.handlePromoteFormKey("enter")
	if m.inputMode() != ModePromoteBusy || !m.IsTextInputActive() {
		t.Fatalf("planning should be modal: mode=%v", m.inputMode())
	}
	gen, target := m.promote.gen, m.promote.targetStore

	// Navigation keys are swallowed: still on the settings pane.
	m, _ = m.handleKey(keyMsg("h"))
	if m.focus != settingsPane || !m.promote.active() {
		t.Fatalf("a key got through while planning: focus=%d", m.focus)
	}
	m, _ = m.handleKey(keyMsg("esc"))
	if m.promote.active() || m.promote.planSpinner.on {
		t.Fatalf("Esc while planning: active=%v spinner=%v", m.promote.active(), m.promote.planSpinner.on)
	}
	m, _ = m.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: gen, store: target})
	if m.confirmModal.Active {
		t.Fatal("a late target result opened a plan for a cancelled flow")
	}

	// Defence in depth: if the store changes by another route, the
	// unconfirmed flow is cancelled.
	n := storeModel(t)
	n, _ = n.handleEnter()
	n = reachOptions(t, n, n.settings[:1])
	n.cancelPromoteOnScopeChange()
	if n.promote.active() || n.promote.form.Active {
		t.Fatal("scope change did not cancel the flow")
	}
}

// Review finding: only the plan's own dialog cancels or advances the
// flow. Cancelling another confirmation while writes run leaves the
// promotion alone, and a second promote cannot start over it.
func TestPromoteWritingIsNotCancelledByOtherDialogs(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m = reachOptions(t, m, m.settings[:1])
	m, _ = m.handlePromoteFormKey("enter")
	m, _ = m.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: m.promote.gen, source: m.settings, store: m.promote.targetStore})
	if !m.promote.planOpen {
		t.Fatal("setup: plan not open")
	}
	m, cmd := m.handleKey(keyMsg("y"))
	if cmd == nil || !m.promote.writing || m.promote.planOpen || m.inputMode() != ModeNormal {
		t.Fatalf("after confirming: writing=%v planOpen=%v mode=%v", m.promote.writing, m.promote.planOpen, m.inputMode())
	}

	// Another dialog, cancelled, must not touch the running promotion.
	m.settingsList.Select(1)
	m, _ = m.openDeleteConfirm()
	m, _ = m.handleKey(keyMsg("esc"))
	if !m.promote.writing || strings.Contains(m.Status, "Promote cancelled") {
		t.Fatalf("cancelling a delete affected the promotion: writing=%v status=%q", m.promote.writing, m.Status)
	}
	// Nor may a second promote start over it.
	m, _ = m.openPromote(m.settings[:1])
	if m.promote.phase != promoteRunning || !strings.Contains(m.Status, "still being written") {
		t.Fatalf("second promote started over a running one: phase=%v status=%q", m.promote.phase, m.Status)
	}
	// Changing store while writing does not cancel either; the result
	// still reports.
	m.cancelPromoteOnScopeChange()
	if !m.promote.writing {
		t.Fatal("scope change cancelled confirmed writes")
	}
	m, _ = m.handlePromoteDone(promoteDoneMsg{store: appconfig.Store{Name: "cfg-b"}, created: 1})
	if m.promote.active() || !strings.Contains(m.Status, "1 created") {
		t.Fatalf("done: active=%v status=%q", m.promote.active(), m.Status)
	}
}

// Review finding: a click in visual mode redraws the range, and
// half-page moves keep the value pane on the cursor.
func TestVisualModeClickAndHalfPage(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m.settingsList.Select(0)
	m, _ = m.handleEnter() // open the value pane
	m, _ = m.navigateLeft()
	m.toggleVisualLineMode()

	// Click the fourth row (index 3).
	itemH := m.Styles.Delegate.Height() + m.Styles.Delegate.Spacing()
	var paneX int
	for _, vp := range m.visiblePanes() {
		if vp.Index == settingsPane {
			paneX = vp.X + 2
		}
	}
	y := ui.MillerColumnContentYStart(m.paneAreaY()) + 3*itemH
	next, _ := m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: paneX, Y: y})
	m = next.(Model)
	clicked := m.settingsList.Index()
	if clicked < 2 {
		t.Fatalf("click should have moved the cursor well down the list, got row %d", clicked)
	}
	// What is drawn must match what Esc would commit: a bar on every
	// row from the anchor to the clicked one.
	if bars := strings.Count(ansi.Strip(m.View().Content), "▌"); bars != clicked+1 {
		t.Fatalf("visual range not redrawn after the click: %d bars drawn, want %d", bars, clicked+1)
	}

	// Half-page down moves the cursor; the value pane follows.
	m.settingsList.Select(0)
	m.syncValueToSelection()
	m, _ = m.handleVisualLineKey(keyMsg("ctrl+d"), "ctrl+d")
	if got := appconfig.SettingKey(m.currentSetting); got != settingItemKey(m.settingsList.SelectedItem()) {
		t.Fatalf("value pane shows %q, cursor is on %q", got, settingItemKey(m.settingsList.SelectedItem()))
	}
}

// Second review: the plan is built from a re-read of the source, so a
// stale cached value is never what gets written; settings gone from the
// source are left out and said so.
func TestPromotePlansFromFreshSource(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m = reachOptions(t, m, m.settings[:2])
	m, _ = m.handlePromoteFormKey("enter")

	fresh := []appconfig.Setting{{Key: "Db/ConnectionTimeout", Label: "", Value: "45", ContentType: "text/plain"}} // row 0 changed, row 1 gone
	m, _ = m.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: m.promote.gen, store: m.promote.targetStore, source: fresh})
	if !m.confirmModal.Active || len(m.promote.plan) != 1 || m.promote.plan[0].value != "45" {
		t.Fatalf("plan should use the fresh value 45: active=%v plan=%+v", m.confirmModal.Active, m.promote.plan)
	}
	if !strings.Contains(m.confirmModal.Message, "1 chosen setting(s) no longer exist") {
		t.Fatalf("missing source not reported: %q", m.confirmModal.Message)
	}

	// A source read failure ends the flow with the reason.
	n := storeModel(t)
	n, _ = n.handleEnter()
	n = reachOptions(t, n, n.settings[:1])
	n, _ = n.handlePromoteFormKey("enter")
	n, _ = n.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: n.promote.gen, store: n.promote.targetStore, sourceErr: errors.New("boom")})
	if n.promote.active() || !strings.Contains(n.Status, "Could not re-read") {
		t.Fatalf("source read error: active=%v status=%q", n.promote.active(), n.Status)
	}
}

// Second review: tags are part of what is compared and what is
// written, and a locked target that already matches is identical.
func TestPromotePlanTagsAndLockedIdentical(t *testing.T) {
	src := appconfig.Setting{Key: "k", Value: "v", Tags: map[string]string{"owner": "a"}}
	sameButUntagged := appconfig.Setting{Key: "k", Value: "v", ETag: `"t"`}
	plan := buildPromotePlan([]appconfig.Setting{src}, []appconfig.Setting{sameButUntagged}, "", false)
	if plan[0].action != promoteUpdate {
		t.Fatalf("a tag-only difference should be a change, got %v", plan[0].action)
	}
	if plan[0].src.Tags["owner"] != "a" {
		t.Fatal("plan item lost the source tags it must write")
	}

	lockedSame := appconfig.Setting{Key: "k", Value: "v", Tags: map[string]string{"owner": "a"}, ReadOnly: true}
	plan = buildPromotePlan([]appconfig.Setting{src}, []appconfig.Setting{lockedSame}, "", false)
	if plan[0].action != promoteSame {
		t.Fatalf("locked but already equal should be identical, got %v", plan[0].action)
	}
	lockedDifferent := lockedSame
	lockedDifferent.Value = "other"
	plan = buildPromotePlan([]appconfig.Setting{src}, []appconfig.Setting{lockedDifferent}, "", false)
	if plan[0].action != promoteLocked {
		t.Fatalf("locked and different should be locked, got %v", plan[0].action)
	}
	if !sameTags(nil, map[string]string{}) || sameTags(map[string]string{"a": "1"}, map[string]string{"a": "2"}) {
		t.Fatal("sameTags")
	}
}

// Second review: a promotion finishing resolves its own spinner and
// leaves an unrelated load that started meanwhile alone.
func TestPromoteDoneLeavesOtherLoadsAlone(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m = reachOptions(t, m, m.settings[:1])
	m, _ = m.handlePromoteFormKey("enter")
	m, _ = m.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: m.promote.gen, source: m.settings, store: m.promote.targetStore})
	m, _ = m.handleKey(keyMsg("y"))
	if !m.promote.planSpinner.on {
		t.Fatal("setup: writes should show the flow's spinner")
	}
	// The user refreshes while the writes run.
	m, _ = m.refresh()
	otherLoad := m.LoadingSpinnerID
	if !m.Loading {
		t.Fatal("setup: refresh should be loading")
	}
	m, _ = m.handlePromoteDone(promoteDoneMsg{store: appconfig.Store{Name: "cfg-b"}, created: 1})
	if !m.Loading || m.LoadingSpinnerID != otherLoad {
		t.Fatalf("promote finishing disturbed another load: loading=%v", m.Loading)
	}
	stillSpinning := false
	for _, n := range m.Notifier.Snapshot() {
		if n.Spinner && n.SpinnerID == otherLoad {
			stillSpinning = true
		}
	}
	if !stillSpinning {
		t.Fatal("the other load's spinner was resolved by the promotion's result")
	}
}

// Second review: a failed store fetch is shown in the picker instead of
// "no other stores".
func TestPromotePickerShowsStoreFetchError(t *testing.T) {
	m := storeModel(t)
	m.Subscriptions = []azure.Subscription{{ID: "sub-2", Name: "it-test"}, m.CurrentSub}
	m, _ = m.handleEnter()
	m, _ = m.openPromote(m.settings[:1])
	m.promote.subs.Move(1)
	m, _ = m.promoteSelect()
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "loading stores") {
		t.Fatal("picker should say it is loading")
	}
	m, _ = m.handlePromoteStores(promoteStoresMsg{gen: m.promote.gen, subscriptionID: "sub-2", err: errors.New("403 forbidden")})
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "could not load stores") || strings.Contains(view, "no other stores") {
		t.Fatalf("fetch error not shown in the picker:\n%s", view)
	}
}

// Second review: filtering is refused while a visual range is open, so
// the highlighted range and what Esc commits cannot drift apart.
func TestVisualModeBlocksFilter(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m.toggleVisualLineMode()
	m, _ = m.handleVisualLineKey(keyMsg("/"), "/")
	if m.settingsList.SettingFilter() || !m.visual.Active() || !strings.Contains(m.Status, "Finish the selection") {
		t.Fatalf("filter started in visual mode: filtering=%v visual=%v status=%q", m.settingsList.SettingFilter(), m.visual.Active(), m.Status)
	}
}

// Third review: the store-list spinner is dropped when the flow ends
// while the list is still refreshing behind a cached picker.
func TestPromoteEndDropsStoresSpinner(t *testing.T) {
	base := storeModel(t)
	base, _ = base.handleEnter()
	base.ClearLoading()
	base.DismissSpinner(base.LoadingSpinnerID)
	base.cache.stores.Set("sub-1", []appconfig.Store{testStore(), {Name: "cfg-b", SubscriptionID: "sub-1"}})

	start := func() Model {
		m, _ := base.openPromote(base.settings[:1])
		m, _ = m.promoteSelect() // cached picker; the store fetch stays in flight
		m, _ = m.promoteSelect()
		m, _ = m.handlePromoteFormKey("enter")
		if !m.promote.storesSpinner.on {
			t.Fatal("setup: the stores spinner should still be running")
		}
		return m
	}

	// Ends with nothing to promote.
	a := start()
	a, _ = a.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: a.promote.gen, source: a.settings, store: a.promote.targetStore, settings: a.settings[:1]})
	if a.promote.active() || spinning(a) {
		t.Fatalf("nothing-to-promote left a spinner: active=%v spinning=%v", a.promote.active(), spinning(a))
	}

	// Ends with the writes done.
	b := start()
	b, _ = b.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: b.promote.gen, source: b.settings, store: b.promote.targetStore})
	b, _ = b.handleKey(keyMsg("y"))
	b, _ = b.handlePromoteDone(promoteDoneMsg{store: appconfig.Store{Name: "cfg-b"}, created: 1})
	if spinning(b) {
		t.Fatal("a finished promotion left the stores spinner running")
	}
}

// Third review: "-" is an ordinary label; only the service's own
// spelling for no label maps to the unlabelled value.
func TestPromoteDashIsARealLabel(t *testing.T) {
	src := []appconfig.Setting{{Key: "k", Label: "test", Value: "v"}}
	if got := buildPromotePlan(src, nil, "-", false)[0].label; got != "-" {
		t.Fatalf(`target label "-" became %q`, got)
	}
	if got := buildPromotePlan(src, nil, promoteNoLabel, false)[0].label; got != "" {
		t.Fatalf("the no-label spelling became %q", got)
	}
	if appconfig.ValidateLabel(promoteNoLabel) == "" {
		t.Fatal("the no-label spelling must not be a legal label, or it could collide with a real one")
	}
	// The options form accepts both.
	m := storeModel(t)
	m, _ = m.handleEnter()
	m = reachOptions(t, m, m.settings[1:2])
	for _, v := range []string{"-", promoteNoLabel} {
		if msg := m.promote.form.Fields[0].Validate(v); msg != "" {
			t.Errorf("target label %q rejected: %s", v, msg)
		}
	}
}

// Third review: o keeps the value pane on the cursor, and leaving the
// pane turns the open range into marks instead of dropping it.
func TestVisualSwapSyncsAndExitCommits(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m.settingsList.Select(1)
	m, _ = m.handleEnter()
	m, _ = m.navigateLeft()
	m.toggleVisualLineMode() // anchor on row 1
	m.settingsList.Select(3)
	m.refreshSelectionDisplay()
	m.syncValueToSelection()

	m, _ = m.handleVisualLineKey(keyMsg("o"), "o")
	if m.settingsList.Index() != 1 {
		t.Fatalf("o should move the cursor to the anchor, got row %d", m.settingsList.Index())
	}
	if got := appconfig.SettingKey(m.currentSetting); got != settingItemKey(m.settingsList.SelectedItem()) {
		t.Fatalf("value pane shows %q after o, cursor is on %q", got, settingItemKey(m.settingsList.SelectedItem()))
	}

	m.nextFocus() // leave the settings pane with the range open
	if m.visual.Active() || m.marked.Len() != 3 {
		t.Fatalf("leaving the pane should commit the range: visual=%v marked=%d", m.visual.Active(), m.marked.Len())
	}
}

// Third review: the query caret survives the store list being replaced.
func TestPromoteStorePickerKeepsCaret(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	stores := []appconfig.Store{testStore(), {Name: "cfg-prod-eu", SubscriptionID: "sub-1"}}
	m.cache.stores.Set("sub-1", stores)
	m, _ = m.openPromote(m.settings[:1])
	m, _ = m.promoteSelect()
	m.promote.stores.TypeText("prod")
	m.promote.stores.QueryCaret = 2
	m, _ = m.handlePromoteStores(promoteStoresMsg{gen: m.promote.gen, subscriptionID: "sub-1", stores: stores})
	if m.promote.stores.Query != "prod" || m.promote.stores.QueryCaret != 2 {
		t.Fatalf("query=%q caret=%d, want prod / 2", m.promote.stores.Query, m.promote.stores.QueryCaret)
	}
}

// Third review: promote refuses rather than quietly promoting fewer
// settings than are marked.
func TestPromoteRefusesWhenMarksMissing(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m.toggleCurrentMark()
	m.marked.Add("Gone/Key\x00")
	m, _ = m.executeAction(action{id: actionPromote})
	if m.promote.active() || !strings.Contains(m.Status, "not in the list") {
		t.Fatalf("promote started with missing marks: active=%v status=%q", m.promote.active(), m.Status)
	}
}

// Fourth review: the plan dialog lists what will be written before
// anything skipped, so the cap never hides a write.
func TestPromotePlanSummaryListsWritesFirst(t *testing.T) {
	var src, target []appconfig.Setting
	for i := 0; i < 20; i++ {
		s := appconfig.Setting{Key: fmt.Sprintf("Same/%02d", i), Value: "v"}
		src, target = append(src, s), append(target, s)
	}
	src = append(src, appconfig.Setting{Key: "Changed/One", Value: "new"}, appconfig.Setting{Key: "Brand/New", Value: "x"})
	target = append(target, appconfig.Setting{Key: "Changed/One", Value: "old"})

	s := promotePlanSummary(buildPromotePlan(src, target, "", false), "cfg-prod")
	for _, want := range []string{"+ Brand/New", "~ Changed/One", "1 new, 1 changed, 20 identical"} {
		if !strings.Contains(s, want) {
			t.Fatalf("summary hides a write (%q):\n%s", want, s)
		}
	}
	if strings.Index(s, "~ Changed/One") > strings.Index(s, "= Same/00") {
		t.Fatalf("a skipped line is listed before a write:\n%s", s)
	}
}

// Fourth review: Tab, Enter and the action menu key work from visual
// mode, committing the range first.
func TestVisualModeKeysCommitAndAct(t *testing.T) {
	start := func() Model {
		m := storeModel(t)
		m, _ = m.handleEnter()
		m.settingsList.Select(1)
		m.toggleVisualLineMode()
		m.settingsList.Select(2)
		m.refreshSelectionDisplay()
		return m
	}

	a, _ := start().handleVisualLineKey(keyMsg("a"), "a")
	if a.visual.Active() || a.marked.Len() != 2 || !a.actionMenu.Active {
		t.Fatalf("action menu from visual mode: visual=%v marked=%d menu=%v", a.visual.Active(), a.marked.Len(), a.actionMenu.Active)
	}
	if label, ok := menuHas(a, actionPromote); !ok || !strings.Contains(label, "Promote 2 marked") {
		t.Fatalf("the range should be what promote offers: %q", label)
	}

	b, _ := start().handleVisualLineKey(keyMsg("enter"), "enter")
	if b.visual.Active() || b.marked.Len() != 2 || b.focus != valuePane {
		t.Fatalf("Enter from visual mode: visual=%v marked=%d focus=%d", b.visual.Active(), b.marked.Len(), b.focus)
	}

	c, _ := start().handleVisualLineKey(keyMsg("h"), "h")
	if c.visual.Active() || c.marked.Len() != 2 || c.focus != storesPane {
		t.Fatalf("h from visual mode: visual=%v marked=%d focus=%d", c.visual.Active(), c.marked.Len(), c.focus)
	}
}

// Fourth review: ctrl+c quits while the plan is being read, and a
// target in another tenant without a resolver is refused up front.
func TestPromoteBusyQuitAndCrossTenant(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m = reachOptions(t, m, m.settings[:1])
	m, _ = m.handlePromoteFormKey("enter")
	_, cmd := m.handleKey(keyMsg("ctrl+c"))
	if cmd == nil {
		t.Fatal("ctrl+c while planning should quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("ctrl+c while planning produced %T, want quit", cmd())
	}

	n := storeModel(t)
	n.CurrentSub.TenantID = "tenant-a"
	if _, err := n.targetService(azure.Subscription{ID: "s2", Name: "other", TenantID: "tenant-b"}); err == nil || !strings.Contains(err.Error(), "another tenant") {
		t.Fatalf("cross-tenant without a resolver: err=%v", err)
	}
	if _, err := n.targetService(azure.Subscription{ID: "s3", TenantID: "tenant-a"}); err != nil {
		t.Fatalf("same tenant should work: %v", err)
	}
}

// Fifth review: a source that changed or vanished after the plan was
// made stops the promotion before anything is written.
func TestStaleSourcesStopPromote(t *testing.T) {
	a := appconfig.Setting{Key: "A", Value: "1", ETag: `"a1"`}
	b := appconfig.Setting{Key: "B", Label: "prod", Value: "2", ETag: `"b1"`}
	c := appconfig.Setting{Key: "C", Value: "3", ETag: `"c1"`}
	plan := []promoteItem{
		{src: a, action: promoteNew},
		{src: b, action: promoteUpdate},
		{src: c, action: promoteSame}, // skipped rows are not checked
	}
	if got := staleSources(plan, []appconfig.Setting{a, b}); len(got) != 0 {
		t.Fatalf("unchanged source reported stale: %v", got)
	}
	changed := b
	changed.ETag, changed.Value = `"b2"`, "22"
	got := staleSources(plan, []appconfig.Setting{changed})
	if len(got) != 2 || got[0] != "A" || got[1] != "B (prod)" {
		t.Fatalf("stale = %v, want A (deleted) and B (prod) (changed)", got)
	}
	// Without ETags the content decides.
	noTag := []promoteItem{{src: appconfig.Setting{Key: "A", Value: "1"}, action: promoteNew}}
	if len(staleSources(noTag, []appconfig.Setting{{Key: "A", Value: "1"}})) != 0 || len(staleSources(noTag, []appconfig.Setting{{Key: "A", Value: "9"}})) != 1 {
		t.Fatal("content comparison without ETags")
	}

	m := storeModel(t)
	m, _ = m.handleEnter()
	m, _ = m.handlePromoteDone(promoteDoneMsg{store: appconfig.Store{Name: "cfg-prod"}, aborted: "A changed in cfg-test after the plan was made; nothing was written — run promote again"})
	if m.promote.active() || !strings.Contains(m.Status, "Promote stopped") || !strings.Contains(m.Status, "nothing was written") {
		t.Fatalf("aborted promote: active=%v status=%q", m.promote.active(), m.Status)
	}
}

// Fifth review: when the highlighted store is gone from the fresh
// list, the user is told instead of silently landing on another one.
func TestPromoteStorePickerAnnouncesVanishedSelection(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	cached := []appconfig.Store{testStore(), {Name: "dev", SubscriptionID: "sub-1"}, {Name: "prod-old", SubscriptionID: "sub-1"}, {Name: "staging", SubscriptionID: "sub-1"}}
	m.cache.stores.Set("sub-1", cached)
	m, _ = m.openPromote(m.settings[:1])
	m, _ = m.promoteSelect()
	m.promote.stores.Move(1) // prod-old
	fresh := []appconfig.Store{testStore(), {Name: "dev", SubscriptionID: "sub-1"}, {Name: "staging", SubscriptionID: "sub-1"}}
	m, _ = m.handlePromoteStores(promoteStoresMsg{gen: m.promote.gen, subscriptionID: "sub-1", stores: fresh})
	if !strings.Contains(m.Status, "prod-old is no longer") {
		t.Fatalf("vanished selection not announced: %q", m.Status)
	}
	if got, _ := m.promote.stores.Selected(); got.Name != "staging" {
		t.Fatalf("cursor should stay at its position, on %q; got %q", "staging", got.Name)
	}
}

// Fifth review: a query that matches nothing says so, rather than
// claiming there are no stores or repeating an old fetch error.
func TestPromoteStorePickerNoMatchNote(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	m.cache.stores.Set("sub-1", []appconfig.Store{testStore(), {Name: "cfg-a", SubscriptionID: "sub-1"}, {Name: "cfg-b", SubscriptionID: "sub-1"}})
	m, _ = m.openPromote(m.settings[:1])
	m, _ = m.promoteSelect()
	m, _ = m.handlePromoteStores(promoteStoresMsg{gen: m.promote.gen, subscriptionID: "sub-1", err: errors.New("timeout")})
	m.promote.stores.TypeText("zzz")
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, `no store matches "zzz" (2 available)`) || strings.Contains(view, "could not load stores") || strings.Contains(view, "no other stores") {
		t.Fatalf("wrong empty-state note:\n%s", view)
	}
}

// Fifth review: when the only thing chosen is a flag that cannot be
// read, the message says that, not that the target already has it.
func TestPromoteNothingWrittenNamesUnreadableFlags(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()
	broken := appconfig.Setting{Key: appconfig.FeatureFlagKey("x"), ContentType: appconfig.FeatureFlagContentType, Value: "{broken"}
	m = reachOptions(t, m, []appconfig.Setting{broken})
	m, _ = m.handlePromoteFormKey("enter")
	m, _ = m.handlePromoteTargetLoaded(promoteTargetLoadedMsg{gen: m.promote.gen, store: m.promote.targetStore, source: []appconfig.Setting{broken}})
	if m.promote.active() || !strings.Contains(m.Status, "cannot be read") || strings.Contains(m.Status, "already has every value") {
		t.Fatalf("status = %q", m.Status)
	}
}

// The options form explains label mapping only when the chosen
// settings carry labels; otherwise it is one short line. Help text
// must fit the form without wrapping.
func TestPromoteOptionsWording(t *testing.T) {
	m := storeModel(t)
	m, _ = m.handleEnter()

	plain := reachOptions(t, m, m.settings[:1]) // unlabelled only
	f := plain.promote.form.Fields[0]
	if f.Placeholder != "(none)" || strings.Contains(f.Help, promoteNoLabel) {
		t.Fatalf("unlabelled sources should get the short wording: placeholder=%q help=%q", f.Placeholder, f.Help)
	}

	labelled := reachOptions(t, m, m.settings[1:3]) // both under "prod"
	f = labelled.promote.form.Fields[0]
	if !strings.Contains(f.Help, promoteNoLabel) || !strings.Contains(f.Placeholder, "keep") {
		t.Fatalf("labelled sources need the mapping explained: placeholder=%q help=%q", f.Placeholder, f.Help)
	}

	withFlag := reachOptions(t, m, m.settings[4:5])
	for _, field := range append(plain.promote.form.Fields, append(labelled.promote.form.Fields, withFlag.promote.form.Fields...)...) {
		if n := len([]rune(field.Help)); n > 76 {
			t.Errorf("help for %q is %d characters and will wrap: %q", field.Label, n, field.Help)
		}
	}
	if got := plain.promote.form.Breadcrumb; len(got) != 1 || got[0] != "from cfg-htg-prod" {
		t.Fatalf("breadcrumb = %v", got)
	}
}

type promotionLookup struct {
	key, label string
	err        error
}

func (r *promotionLookup) GetSetting(_ context.Context, _ appconfig.Store, key, label string) (appconfig.Setting, error) {
	r.key, r.label = key, label
	return appconfig.Setting{Key: key, Label: label, Value: "fresh"}, r.err
}

func (r *promotionLookup) ListSettings(context.Context, appconfig.Store, string, string, func([]appconfig.Setting)) error {
	return errors.New("unexpected full scan")
}

func TestSinglePromotionReadsExactLabels(t *testing.T) {
	for override, want := range map[string]string{"": "dev", promoteNoLabel: "", "prod": "prod"} {
		src, dst := &promotionLookup{}, &promotionLookup{err: appconfig.ErrSettingNotFound}
		chosen := []appconfig.Setting{{Key: "orders/url", Label: "dev", Value: "cached"}}
		cmd := promoteTargetCmd(dst, appconfig.Store{}, src, appconfig.Store{}, chosen, override, 1)
		msg := cmd().(promoteTargetLoadedMsg)
		if msg.err != nil || msg.sourceErr != nil || len(msg.settings) != 0 || len(msg.source) != 1 || msg.source[0].Value != "fresh" || src.label != "dev" || dst.label != want || src.key != "orders/url" || dst.key != src.key {
			t.Fatalf("override %q: %+v, %+v, %+v", override, msg, src, dst)
		}
		dst.err = errors.New("access denied")
		if got := cmd().(promoteTargetLoadedMsg); !errors.Is(got.err, dst.err) {
			t.Fatalf("lookup failure treated as missing: %+v", got)
		}
	}
}

func TestPromotionRechecksOnlyWritableSourceBeforeCommit(t *testing.T) {
	reader := &promotionLookup{}
	plan := []promoteItem{{action: promoteNew, src: appconfig.Setting{Key: "orders", Label: "dev", Value: "old"}, label: "prod"}}
	msg := promoteRunCmd(nil, appconfig.Store{}, plan, reader, appconfig.Store{Name: "source"})().(promoteDoneMsg)
	if !strings.Contains(msg.aborted, "changed") || reader.key != "orders" || reader.label != "dev" {
		t.Fatalf("expected stale source abort, got %+v after %+v", msg, reader)
	}
}
