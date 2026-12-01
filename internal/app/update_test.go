package app

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/cache"
	"github.com/karlssonsimon/lazyaz/internal/keymap"
	"github.com/karlssonsimon/lazyaz/internal/ui"
)

// fakeUpdater stands in for the GitHub release source.
type fakeUpdater struct {
	latest    string
	latestErr error
	applyErr  error
	lookups   int
	applied   []string
}

func (f *fakeUpdater) Latest(context.Context) (string, error) {
	f.lookups++
	return f.latest, f.latestErr
}

func (f *fakeUpdater) Apply(_ context.Context, tag string) error {
	f.applied = append(f.applied, tag)
	return f.applyErr
}

func updateTestDB(t *testing.T) *cache.DB {
	t.Helper()
	db, err := cache.OpenDB(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatalf("OpenDB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// updateModel is a model on the given version with a fake release source.
func updateModel(t *testing.T, version string, cfg ui.Config, db *cache.DB) (Model, *fakeUpdater) {
	t.Helper()
	fake := &fakeUpdater{latest: "v0.36.0"}
	m := NewModel(nil, nil, nil, nil, cfg, db, keymap.Default()).WithUpdates(version, fake)
	return m, fake
}

func send(t *testing.T, m Model, msg any) Model {
	t.Helper()
	updated, _ := m.Update(msg)
	mm, ok := updated.(Model)
	if !ok {
		t.Fatalf("Update returned %T, want Model", updated)
	}
	return mm
}

func TestUpdateCheckSkipped(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	off := false
	disabled := testConfig()
	disabled.UpdateCheck = &off

	checkedAgo := func(d time.Duration) *cache.DB {
		db := updateTestDB(t)
		db.SetPreference(updateCheckedAtPrefKey, strconv.FormatInt(now.Add(-d).Unix(), 10))
		return db
	}

	cases := []struct {
		name    string
		version string
		cfg     ui.Config
		db      *cache.DB
		wantRun bool
	}{
		{"never checked", "0.35.0", testConfig(), updateTestDB(t), true},
		{"no cache database", "0.35.0", testConfig(), nil, true},
		{"checked 25 hours ago", "0.35.0", testConfig(), checkedAgo(25 * time.Hour), true},
		{"checked 23 hours ago", "0.35.0", testConfig(), checkedAgo(23 * time.Hour), false},
		{"clock moved back past the last check", "0.35.0", testConfig(), checkedAgo(-48 * time.Hour), true},
		{"dev build", "dev", testConfig(), updateTestDB(t), false},
		{"snapshot build", "0.35.1-next", testConfig(), updateTestDB(t), false},
		{"turned off in config", "0.35.0", disabled, updateTestDB(t), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := updateModel(t, tc.version, tc.cfg, tc.db)
			if got := m.updateCheckCmd(now) != nil; got != tc.wantRun {
				t.Fatalf("check scheduled = %v, want %v", got, tc.wantRun)
			}
		})
	}
}

func TestUpdateCheckSkippedWithoutSource(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	if m.updateCheckCmd(time.Now()) != nil {
		t.Fatal("check scheduled on a model that was never given a release source")
	}
	if m.updateHint() != "" {
		t.Fatalf("hint = %q, want none", m.updateHint())
	}
}

func TestUpdateCheckCmdReportsLatest(t *testing.T) {
	m, fake := updateModel(t, "0.35.0", testConfig(), nil)
	cmd := m.updateCheckCmd(time.Now())
	if cmd == nil {
		t.Fatal("no check scheduled")
	}
	msg, ok := cmd().(updateCheckedMsg)
	if !ok || msg.tag != "v0.36.0" || msg.err != nil {
		t.Fatalf("check produced %#v, want updateCheckedMsg for v0.36.0", msg)
	}
	if fake.lookups != 1 {
		t.Fatalf("lookups = %d, want 1", fake.lookups)
	}
}

func TestUpdateCheckedStoresAndHints(t *testing.T) {
	db := updateTestDB(t)
	m, _ := updateModel(t, "0.35.0", testConfig(), db)
	before := time.Now().Unix()

	m = send(t, m, updateCheckedMsg{tag: "v0.36.0"})

	if got := m.updateHint(); got != "↑ v0.36.0 available" {
		t.Fatalf("hint = %q, want %q", got, "↑ v0.36.0 available")
	}
	if got, _ := db.GetPreference(updateLatestPrefKey); got != "v0.36.0" {
		t.Fatalf("stored latest = %q, want v0.36.0", got)
	}
	raw, _ := db.GetPreference(updateCheckedAtPrefKey)
	checkedAt, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || checkedAt < before || checkedAt > time.Now().Unix() {
		t.Fatalf("stored check time = %q, want a unix time from this test", raw)
	}
	if m.notifier.Len() != 0 {
		t.Fatalf("check pushed %d notifications, want none", m.notifier.Len())
	}
}

func TestUpdateCheckedNotNewerNoHint(t *testing.T) {
	for _, tag := range []string{"v0.35.0", "v0.34.9"} {
		db := updateTestDB(t)
		m, _ := updateModel(t, "0.35.0", testConfig(), db)
		m = send(t, m, updateCheckedMsg{tag: tag})
		if got := m.updateHint(); got != "" {
			t.Fatalf("latest %s on 0.35.0: hint = %q, want none", tag, got)
		}
		// The lookup still happened, so the next one waits a day.
		if _, ok := db.GetPreference(updateCheckedAtPrefKey); !ok {
			t.Fatalf("latest %s: check time not stored", tag)
		}
	}
}

func TestUpdateCheckErrorIsSilent(t *testing.T) {
	db := updateTestDB(t)
	m, _ := updateModel(t, "0.35.0", testConfig(), db)

	m = send(t, m, updateCheckedMsg{err: errors.New("dial tcp: no route to host")})

	if got := m.updateHint(); got != "" {
		t.Fatalf("hint = %q, want none", got)
	}
	if m.notifier.Len() != 0 {
		t.Fatalf("failed check pushed %d notifications, want none", m.notifier.Len())
	}
	if _, ok := db.GetPreference(updateCheckedAtPrefKey); ok {
		t.Fatal("failed check stored a check time; the next start should retry")
	}
	if _, ok := db.GetPreference(updateLatestPrefKey); ok {
		t.Fatal("failed check stored a latest version")
	}
}

func TestStoredLatestShowsHintWithoutNetwork(t *testing.T) {
	now := time.Now()
	db := updateTestDB(t)
	db.SetPreference(updateLatestPrefKey, "v0.36.0")
	db.SetPreference(updateCheckedAtPrefKey, strconv.FormatInt(now.Add(-time.Hour).Unix(), 10))

	m, fake := updateModel(t, "0.35.0", testConfig(), db)

	if got := m.updateHint(); got != "↑ v0.36.0 available" {
		t.Fatalf("hint = %q, want %q", got, "↑ v0.36.0 available")
	}
	if m.updateCheckCmd(now) != nil {
		t.Fatal("check scheduled an hour after the last one")
	}
	if fake.lookups != 0 {
		t.Fatalf("lookups = %d, want 0", fake.lookups)
	}
}

// After the user updates and restarts, the stored tag equals the running
// version and must no longer be advertised.
func TestStoredLatestIgnoredOnceRunningIt(t *testing.T) {
	db := updateTestDB(t)
	db.SetPreference(updateLatestPrefKey, "v0.36.0")
	m, _ := updateModel(t, "0.36.0", testConfig(), db)
	if got := m.updateHint(); got != "" {
		t.Fatalf("hint = %q, want none", got)
	}
}

func TestStoredLatestIgnoredWhenCheckTurnedOff(t *testing.T) {
	db := updateTestDB(t)
	db.SetPreference(updateLatestPrefKey, "v0.36.0")
	off := false
	cfg := testConfig()
	cfg.UpdateCheck = &off
	m, _ := updateModel(t, "0.35.0", cfg, db)
	if got := m.updateHint(); got != "" {
		t.Fatalf("hint = %q, want none with update_check off", got)
	}
}

func TestTabBarHint(t *testing.T) {
	m := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	const hint = "↑ v0.36.0 available"
	bar := func(width int, hint string) string {
		return ansi.Strip(renderTabBar(m.tabs, m.activeIdx, m.styles.TabBar, m.icons, width, hint))
	}
	tabsWidth := ansi.StringWidth(bar(0, ""))
	tabsText := bar(0, "")

	wide := bar(80, hint)
	if ansi.StringWidth(wide) != 80 {
		t.Fatalf("bar width = %d, want 80", ansi.StringWidth(wide))
	}
	if !strings.HasSuffix(wide, hint+" ") {
		t.Fatalf("bar = %q, want it to end with the hint", wide)
	}
	if !strings.HasPrefix(wide, tabsText) {
		t.Fatalf("bar = %q, want the tabs %q unchanged at the start", wide, tabsText)
	}

	// Two blank cells after the tabs, the hint, one trailing blank.
	smallest := tabsWidth + 2 + ansi.StringWidth(hint) + 1
	if got := bar(smallest, hint); !strings.Contains(got, hint) || ansi.StringWidth(got) != smallest {
		t.Fatalf("bar at width %d = %q, want the hint to just fit", smallest, got)
	}
	if got, want := bar(smallest-1, hint), bar(smallest-1, ""); got != want {
		t.Fatalf("bar at width %d = %q, want the hint dropped: %q", smallest-1, got, want)
	}
	if got, want := bar(80, ""), tabsText+strings.Repeat(" ", 80-tabsWidth); got != want {
		t.Fatalf("bar without a hint = %q, want %q", got, want)
	}
}

func TestViewShowsUpdateHint(t *testing.T) {
	m, _ := updateModel(t, "0.35.0", testConfig(), nil)
	m.width = 100
	m.height = 30
	if strings.Contains(m.View().Content, "available") {
		t.Fatal("hint shown before any newer version is known")
	}
	m = send(t, m, updateCheckedMsg{tag: "v0.36.0"})
	firstLine := strings.SplitN(ansi.Strip(m.View().Content), "\n", 2)[0]
	if !strings.Contains(firstLine, "↑ v0.36.0 available") {
		t.Fatalf("tab bar = %q, want the update hint", firstLine)
	}
}

const updateCommandName = "Update lazyaz to v0.36.0"

func hasCommand(m Model, name string) bool {
	for _, c := range m.buildCommands() {
		if c.name == name {
			return true
		}
	}
	return false
}

// updatable is a model on 0.35.0 that knows v0.36.0 exists.
func updatable(t *testing.T) (Model, *fakeUpdater) {
	t.Helper()
	m, fake := updateModel(t, "0.35.0", testConfig(), nil)
	m = send(t, m, updateCheckedMsg{tag: "v0.36.0"})
	return m, fake
}

func TestPaletteOffersUpdateOnlyWhenNewer(t *testing.T) {
	m, _ := updateModel(t, "0.35.0", testConfig(), nil)
	if hasCommand(m, updateCommandName) {
		t.Fatal("update offered before any newer version is known")
	}

	m, _ = updatable(t)
	if !hasCommand(m, updateCommandName) {
		t.Fatalf("palette has no %q with a newer version known", updateCommandName)
	}

	running := send(t, m, startUpdateMsg{})
	if hasCommand(running, updateCommandName) {
		t.Fatal("update offered again while one is running")
	}

	done := send(t, running, updateAppliedMsg{tag: "v0.36.0"})
	if hasCommand(done, updateCommandName) {
		t.Fatal("update offered again after it succeeded")
	}
}

func TestPaletteUpdateCommandStartsTheUpdate(t *testing.T) {
	m, _ := updatable(t)
	for _, c := range m.buildCommands() {
		if c.name != updateCommandName {
			continue
		}
		if _, ok := c.action().msg.(startUpdateMsg); !ok {
			t.Fatalf("command action = %#v, want a startUpdateMsg", c.action())
		}
		return
	}
	t.Fatalf("palette has no %q", updateCommandName)
}

func TestUpdateSuccess(t *testing.T) {
	m, fake := updatable(t)

	updated, cmd := m.Update(startUpdateMsg{})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("starting the update scheduled nothing")
	}
	if n := lastNotification(t, m); !n.Spinner || n.Message != "Updating to v0.36.0" {
		t.Fatalf("notification = %+v, want a spinner %q", n, "Updating to v0.36.0")
	}
	if len(fake.applied) != 0 {
		t.Fatal("the binary swap ran on the UI goroutine")
	}

	msg, ok := m.updateApplyCmd()().(updateAppliedMsg)
	if !ok || msg.tag != "v0.36.0" || msg.err != nil {
		t.Fatalf("apply produced %#v, want a clean updateAppliedMsg for v0.36.0", msg)
	}
	if len(fake.applied) != 1 || fake.applied[0] != "v0.36.0" {
		t.Fatalf("applied = %v, want [v0.36.0]", fake.applied)
	}

	m = send(t, m, msg)
	n := lastNotification(t, m)
	if n.Spinner || n.Level != appshell.LevelSuccess || n.Message != "Updated to v0.36.0, restart lazyaz to use it" {
		t.Fatalf("notification = %+v, want the success message", n)
	}
	if m.notifier.Len() != 1 {
		t.Fatalf("notifications = %d, want the spinner replaced, not kept", m.notifier.Len())
	}
	if got := m.updateHint(); got != "restart to use v0.36.0" {
		t.Fatalf("hint = %q, want %q", got, "restart to use v0.36.0")
	}
}

func TestUpdateFailure(t *testing.T) {
	m, fake := updatable(t)
	fake.applyErr = errors.New("checksum mismatch for lazyaz_0.36.0_linux_amd64.tar.gz")

	m = send(t, m, startUpdateMsg{})
	msg := m.updateApplyCmd()().(updateAppliedMsg)
	if msg.err == nil {
		t.Fatal("apply error was not carried in the message")
	}
	m = send(t, m, msg)

	n := lastNotification(t, m)
	want := "Update failed: checksum mismatch for lazyaz_0.36.0_linux_amd64.tar.gz"
	if n.Spinner || n.Level != appshell.LevelError || n.Message != want {
		t.Fatalf("notification = %+v, want error %q", n, want)
	}
	if got := m.updateHint(); got != "↑ v0.36.0 available" {
		t.Fatalf("hint = %q, want the update still advertised", got)
	}
	if !hasCommand(m, updateCommandName) {
		t.Fatal("update not offered again after a failure")
	}
}

func TestStartUpdateIgnoredWhenNothingToDo(t *testing.T) {
	// No newer version known.
	m, fake := updateModel(t, "0.35.0", testConfig(), nil)
	updated, cmd := m.Update(startUpdateMsg{})
	if cmd != nil || updated.(Model).notifier.Len() != 0 {
		t.Fatal("update started with no newer version known")
	}

	// Already running: a second trigger must not start a second swap.
	m, fake = updatable(t)
	m = send(t, m, startUpdateMsg{})
	updated, cmd = m.Update(startUpdateMsg{})
	if cmd != nil || updated.(Model).notifier.Len() != 1 {
		t.Fatal("a second update started while one was running")
	}
	if len(fake.applied) != 0 {
		t.Fatalf("applied = %v, want nothing applied by the UI goroutine", fake.applied)
	}
}

// A release that was pulled after being advertised must stop being
// advertised as soon as a lookup says the running version is the latest.
func TestUpdateCheckedNotNewerClearsStaleHint(t *testing.T) {
	db := updateTestDB(t)
	db.SetPreference(updateLatestPrefKey, "v0.38.0")
	m, _ := updateModel(t, "0.37.0", testConfig(), db)
	if got := m.updateHint(); got != "↑ v0.38.0 available" {
		t.Fatalf("setup: hint = %q, want the stored tag advertised", got)
	}

	m = send(t, m, updateCheckedMsg{tag: "v0.37.0"})

	if got := m.updateHint(); got != "" {
		t.Fatalf("hint = %q, want none once the lookup says 0.37.0 is latest", got)
	}
	if hasCommand(m, "Update lazyaz to v0.38.0") {
		t.Fatal("palette still offers the withdrawn release")
	}
}

const checkCommandName = "Check for updates"

func TestPaletteOffersCheckForUpdates(t *testing.T) {
	m, _ := updateModel(t, "0.35.0", testConfig(), nil)
	if !hasCommand(m, checkCommandName) {
		t.Fatalf("palette has no %q on a release build", checkCommandName)
	}

	dev, _ := updateModel(t, "dev", testConfig(), nil)
	if hasCommand(dev, checkCommandName) {
		t.Fatal("check offered on a dev build, which has no version to compare")
	}

	noSource := NewModel(nil, nil, nil, nil, testConfig(), nil, keymap.Default())
	if hasCommand(noSource, checkCommandName) {
		t.Fatal("check offered without a release source")
	}

	for _, c := range m.buildCommands() {
		if c.name != checkCommandName {
			continue
		}
		if _, ok := c.action().msg.(checkUpdatesMsg); !ok {
			t.Fatalf("command action = %#v, want a checkUpdatesMsg", c.action())
		}
	}
}

// manualCheck triggers the palette check and feeds its result back in.
func manualCheck(t *testing.T, m Model) Model {
	t.Helper()
	updated, cmd := m.Update(checkUpdatesMsg{})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("the manual check scheduled nothing")
	}
	if n := lastNotification(t, m); !n.Spinner || n.Message != "Checking for updates" {
		t.Fatalf("notification = %+v, want a spinner %q", n, "Checking for updates")
	}
	msg, ok := m.updateManualCheckCmd()().(updateCheckedMsg)
	if !ok || !msg.manual {
		t.Fatalf("manual check produced %#v, want a manual updateCheckedMsg", msg)
	}
	return send(t, m, msg)
}

func TestManualCheckUpToDate(t *testing.T) {
	db := updateTestDB(t)
	m, fake := updateModel(t, "0.36.0", testConfig(), db)

	m = manualCheck(t, m)

	n := lastNotification(t, m)
	if n.Spinner || n.Level != appshell.LevelSuccess || n.Message != "lazyaz 0.36.0 is up to date" {
		t.Fatalf("notification = %+v, want %q", n, "lazyaz 0.36.0 is up to date")
	}
	if m.notifier.Len() != 1 {
		t.Fatalf("notifications = %d, want the spinner replaced", m.notifier.Len())
	}
	if fake.lookups != 1 {
		t.Fatalf("lookups = %d, want 1", fake.lookups)
	}
	if got := m.updateHint(); got != "" {
		t.Fatalf("hint = %q, want none", got)
	}
	if _, ok := db.GetPreference(updateCheckedAtPrefKey); !ok {
		t.Fatal("manual check did not record the check time")
	}
}

func TestManualCheckFindsNewer(t *testing.T) {
	m, _ := updateModel(t, "0.35.0", testConfig(), nil)

	m = manualCheck(t, m)

	n := lastNotification(t, m)
	want := "v0.36.0 available: run Update lazyaz from the command palette"
	if n.Spinner || n.Level != appshell.LevelInfo || n.Message != want {
		t.Fatalf("notification = %+v, want %q", n, want)
	}
	if got := m.updateHint(); got != "↑ v0.36.0 available" {
		t.Fatalf("hint = %q, want the update advertised", got)
	}
	if !hasCommand(m, updateCommandName) {
		t.Fatal("update not offered after the manual check found one")
	}
}

func TestManualCheckFailureIsReported(t *testing.T) {
	db := updateTestDB(t)
	m, fake := updateModel(t, "0.35.0", testConfig(), db)
	fake.latestErr = errors.New("no route to host")

	m = manualCheck(t, m)

	n := lastNotification(t, m)
	if n.Spinner || n.Level != appshell.LevelError || n.Message != "Update check failed: no route to host" {
		t.Fatalf("notification = %+v, want the lookup error", n)
	}
	if _, ok := db.GetPreference(updateCheckedAtPrefKey); ok {
		t.Fatal("failed manual check recorded a check time")
	}
	if !hasCommand(m, checkCommandName) {
		t.Fatal("check not offered again after a failure")
	}
}

// The user asking outranks both the daily throttle and update_check: false.
func TestManualCheckIgnoresThrottleAndConfig(t *testing.T) {
	db := updateTestDB(t)
	db.SetPreference(updateCheckedAtPrefKey, strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10))
	off := false
	cfg := testConfig()
	cfg.UpdateCheck = &off
	m, fake := updateModel(t, "0.35.0", cfg, db)
	if m.updateCheckCmd(time.Now()) != nil {
		t.Fatal("setup: the background check should be suppressed")
	}

	m = manualCheck(t, m)

	if fake.lookups != 1 {
		t.Fatalf("lookups = %d, want 1", fake.lookups)
	}
	if got := m.updateHint(); got != "↑ v0.36.0 available" {
		t.Fatalf("hint = %q, want the result shown", got)
	}
}

func TestManualCheckNotStartedTwice(t *testing.T) {
	m, _ := updateModel(t, "0.35.0", testConfig(), nil)
	m = send(t, m, checkUpdatesMsg{})
	if hasCommand(m, checkCommandName) {
		t.Fatal("check offered again while one is running")
	}
	updated, cmd := m.Update(checkUpdatesMsg{})
	if cmd != nil || updated.(Model).notifier.Len() != 1 {
		t.Fatal("a second manual check started while one was running")
	}
}

// A background result that lands while a manual check is in flight must
// not swallow the manual check's spinner or answer.
func TestBackgroundResultDuringManualCheckStaysSilent(t *testing.T) {
	m, _ := updateModel(t, "0.36.0", testConfig(), nil)
	m = send(t, m, checkUpdatesMsg{})
	m = send(t, m, updateCheckedMsg{tag: "v0.36.0"})
	if n := lastNotification(t, m); !n.Spinner {
		t.Fatalf("notification = %+v, want the manual check's spinner still showing", n)
	}
}

// A session left open re-checks once the interval has passed, and not before.
func TestOpenSessionRechecksWhenDue(t *testing.T) {
	m, _ := updateModel(t, "0.35.0", testConfig(), nil)
	m = send(t, m, updateCheckedMsg{tag: "v0.35.0"})

	if m.updateCheckCmd(time.Now().Add(time.Hour)) != nil {
		t.Fatal("re-check scheduled an hour after the last lookup")
	}
	if m.updateCheckCmd(time.Now().Add(25*time.Hour)) == nil {
		t.Fatal("no re-check 25 hours after the last lookup")
	}
}

func TestRecheckTimerOnlyRunsWhenTheCheckDoes(t *testing.T) {
	m, _ := updateModel(t, "0.35.0", testConfig(), nil)
	if m.updateRecheckCmd() == nil {
		t.Fatal("no re-check timer on a release build")
	}
	if _, cmd := m.Update(updateRecheckMsg{}); cmd == nil {
		t.Fatal("the re-check timer was not re-armed")
	}

	dev, _ := updateModel(t, "dev", testConfig(), nil)
	if dev.updateRecheckCmd() != nil {
		t.Fatal("re-check timer armed on a dev build")
	}
	off := false
	cfg := testConfig()
	cfg.UpdateCheck = &off
	disabled, _ := updateModel(t, "0.35.0", cfg, nil)
	if disabled.updateRecheckCmd() != nil {
		t.Fatal("re-check timer armed with update_check off")
	}
}
