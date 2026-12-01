package app

import (
	"context"
	"strconv"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/update"

	tea "charm.land/bubbletea/v2"
)

// updater is the release source as the app uses it: look up the newest
// tag, and replace the running binary with a given one.
type updater interface {
	Latest(ctx context.Context) (string, error)
	Apply(ctx context.Context, tag string) error
}

const (
	// Preference keys. checked_at is unix seconds of the last lookup
	// that got an answer; latest is the tag it returned.
	updateCheckedAtPrefKey = "update.checked_at"
	updateLatestPrefKey    = "update.latest"

	// updateCheckInterval spaces the lookups. A release a day late is
	// fine; a request to github.com on every start is not.
	updateCheckInterval = 24 * time.Hour

	updateCheckTimeout = 10 * time.Second

	// updateRecheckInterval is how often an open session looks at
	// whether a lookup is due. It only reads the clock; the lookups
	// themselves stay updateCheckInterval apart.
	updateRecheckInterval = time.Hour

	// updateApplyTimeout bounds the download and swap together. The
	// archive is tens of megabytes; a link too slow to fetch that in
	// this time fails with a deadline error and the update stays on offer.
	updateApplyTimeout = 5 * time.Minute
)

// updateCheckedMsg is the result of a lookup. manual marks one the user
// asked for from the palette, which reports its outcome; the background
// lookup stays quiet.
type updateCheckedMsg struct {
	tag    string
	err    error
	manual bool
}

// checkUpdatesMsg is the palette's request to look for a newer release now.
type checkUpdatesMsg struct{}

// updateRecheckMsg fires every updateRecheckInterval in an open session.
type updateRecheckMsg struct{}

// WithUpdates tells the model which version it is and where newer ones
// come from. A newer tag remembered from an earlier lookup is picked up
// right away, so the hint shows on days when no lookup runs.
func (m Model) WithUpdates(version string, u updater) Model {
	m.version = version
	m.updates = u
	if m.db != nil && m.cfg.UpdateCheckEnabled() {
		stored, _ := m.db.GetPreference(updateLatestPrefKey)
		if update.Newer(version, stored) {
			m.updateLatest = stored
		}
	}
	return m
}

// backgroundCheckEnabled reports whether the app looks for releases on
// its own: it needs a release source, a build with a release version
// (not dev or a snapshot), and the check left on in the config.
func (m Model) backgroundCheckEnabled() bool {
	return m.updates != nil && update.Valid(m.version) && m.cfg.UpdateCheckEnabled()
}

// updateCheckCmd returns the background lookup, or nil when none should
// run: the background check is not enabled, or a lookup got an answer
// within the last interval.
func (m Model) updateCheckCmd(now time.Time) tea.Cmd {
	if !m.backgroundCheckEnabled() {
		return nil
	}
	// This session's own last lookup, which is all there is to go by
	// when the cache database is off.
	if !m.updateCheckedAt.IsZero() {
		elapsed := now.Sub(m.updateCheckedAt)
		if elapsed >= 0 && elapsed < updateCheckInterval {
			return nil
		}
	}
	if m.db != nil {
		raw, _ := m.db.GetPreference(updateCheckedAtPrefKey)
		if secs, err := strconv.ParseInt(raw, 10, 64); err == nil {
			elapsed := now.Sub(time.Unix(secs, 0))
			// A negative elapsed time means the clock moved back;
			// checking again is better than waiting it out.
			if elapsed >= 0 && elapsed < updateCheckInterval {
				return nil
			}
		}
	}
	return lookupCmd(m.updates, false)
}

// lookupCmd asks the release source for the newest tag.
func lookupCmd(updates updater, manual bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
		defer cancel()
		tag, err := updates.Latest(ctx)
		return updateCheckedMsg{tag: tag, err: err, manual: manual}
	}
}

// updateRecheckCmd arms the timer that lets a session left open for
// days notice a release. It is nil when the background check is off.
func (m Model) updateRecheckCmd() tea.Cmd {
	if !m.backgroundCheckEnabled() {
		return nil
	}
	return tea.Tick(updateRecheckInterval, func(time.Time) tea.Msg {
		return updateRecheckMsg{}
	})
}

// handleUpdateRecheck runs a lookup if one is due and re-arms the timer.
func (m Model) handleUpdateRecheck() tea.Cmd {
	return tea.Batch(m.updateCheckCmd(time.Now()), m.updateRecheckCmd())
}

// checkOffered reports whether the user can ask for a lookup: there is
// a release source and a version to compare, no lookup or install is
// under way, and no update was installed in this session already.
func (m Model) checkOffered() bool {
	return m.updates != nil && update.Valid(m.version) &&
		!m.updateChecking && !m.updateRunning && m.updatedTo == ""
}

// startManualCheck begins a lookup the user asked for, behind a spinner
// notification. Unlike the background check it ignores the daily
// throttle and the update_check setting, and it reports its outcome.
func (m *Model) startManualCheck() tea.Cmd {
	if !m.checkOffered() {
		return nil
	}
	m.updateChecking = true
	m.updateCheckSpinnerID = m.notifier.PushSpinner("Checking for updates")
	return tea.Batch(m.updateManualCheckCmd(), m.maybeStartToastTick())
}

// updateManualCheckCmd is the lookup behind startManualCheck.
func (m Model) updateManualCheckCmd() tea.Cmd {
	return lookupCmd(m.updates, true)
}

// handleUpdateChecked records a lookup's answer. A failed background
// lookup is dropped without a trace: being offline is not worth a
// notification, and leaving the check time unset makes the next start
// try again. A manual one always tells the user how it went.
func (m *Model) handleUpdateChecked(msg updateCheckedMsg) tea.Cmd {
	if msg.manual {
		m.updateChecking = false
	}
	if msg.err != nil {
		if !msg.manual {
			return nil
		}
		m.notifier.ResolveSpinner(m.updateCheckSpinnerID, appshell.LevelError, "Update check failed: "+msg.err.Error())
		return m.maybeStartToastTick()
	}
	m.updateCheckedAt = time.Now()
	if m.db != nil {
		m.db.SetPreference(updateCheckedAtPrefKey, strconv.FormatInt(m.updateCheckedAt.Unix(), 10))
		m.db.SetPreference(updateLatestPrefKey, msg.tag)
	}
	if update.Newer(m.version, msg.tag) {
		m.updateLatest = msg.tag
	} else if !m.updateRunning {
		// The answer replaces what an earlier lookup remembered: a
		// release that was withdrawn since must stop being offered.
		m.updateLatest = ""
	}
	if !msg.manual {
		return nil
	}
	if m.updateLatest == "" {
		m.notifier.ResolveSpinner(m.updateCheckSpinnerID, appshell.LevelSuccess, "lazyaz "+m.version+" is up to date")
	} else {
		m.notifier.ResolveSpinner(m.updateCheckSpinnerID, appshell.LevelInfo, m.updateLatest+" available: run Update lazyaz from the command palette")
	}
	return m.maybeStartToastTick()
}

// updateHint is the text shown at the right end of the tab bar, empty
// when there is nothing to say.
func (m Model) updateHint() string {
	if m.updatedTo != "" {
		return "restart to use " + m.updatedTo
	}
	if m.updateLatest == "" {
		return ""
	}
	return "↑ " + m.updateLatest + " available"
}

// startUpdateMsg is the palette's request to install updateLatest.
type startUpdateMsg struct{}

// updateAppliedMsg is the result of replacing the binary with tag.
type updateAppliedMsg struct {
	tag string
	err error
}

// updateOffered reports whether there is an update the user can start:
// a newer version is known, none is being installed, and none has been
// installed in this session already.
func (m Model) updateOffered() bool {
	return m.updates != nil && m.updateLatest != "" && !m.updateRunning && m.updatedTo == ""
}

// startUpdate begins installing updateLatest in the background behind a
// spinner notification. It does nothing when no update is on offer, so
// a repeated trigger cannot run two swaps at once.
func (m *Model) startUpdate() tea.Cmd {
	if !m.updateOffered() {
		return nil
	}
	m.updateRunning = true
	m.updateSpinnerID = m.notifier.PushSpinner("Updating to " + m.updateLatest)
	return tea.Batch(m.updateApplyCmd(), m.maybeStartToastTick())
}

// updateApplyCmd downloads, verifies and swaps in updateLatest.
func (m Model) updateApplyCmd() tea.Cmd {
	updates := m.updates
	tag := m.updateLatest
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), updateApplyTimeout)
		defer cancel()
		return updateAppliedMsg{tag: tag, err: updates.Apply(ctx, tag)}
	}
}

// handleUpdateApplied turns the spinner into the outcome. The running
// process is still the old version after a successful swap, so the user
// is told to restart; on failure the update stays on offer.
func (m *Model) handleUpdateApplied(msg updateAppliedMsg) tea.Cmd {
	m.updateRunning = false
	if msg.err != nil {
		m.notifier.ResolveSpinner(m.updateSpinnerID, appshell.LevelError, "Update failed: "+msg.err.Error())
		return m.maybeStartToastTick()
	}
	m.updatedTo = msg.tag
	m.notifier.ResolveSpinner(m.updateSpinnerID, appshell.LevelSuccess, "Updated to "+msg.tag+", restart lazyaz to use it")
	return m.maybeStartToastTick()
}
