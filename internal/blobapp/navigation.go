package blobapp

import (
	"fmt"

	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/azure/blob"
	"github.com/karlssonsimon/lazyaz/internal/cache"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
)

// recordUsage is a thin wrapper around the persistent cache's usage
// table — no-op if the parent didn't provide a DB. Resource keys are
// "<sub>/..." so they sort cleanly per subscription.
func (m Model) recordUsage(resourceType, resourceKey, display string) {
	if m.usage == nil || !m.HasSubscription {
		return
	}
	m.usage.RecordUsage(resourceType, resourceKey, m.CurrentSub.ID, display)
}

func (m Model) selectSubscription(sub azure.Subscription) (Model, tea.Cmd) {
	// Re-selecting the same subscription: no-op.
	if m.HasSubscription && m.CurrentSub.ID == sub.ID {
		return m, nil
	}
	depart := m.CurrentNav()

	// Snapshot the current accounts list under the outgoing sub.
	if m.HasSubscription {
		m.accountsHistory[m.CurrentSub.ID] = ui.SnapshotListState(&m.accountsList, accountItemKey)
	}

	if !m.UseSubscription(sub, m.SetCredential) {
		return m, nil
	}
	// Cancel any in-flight upload before tearing down per-subscription
	// state. Otherwise the upload keeps writing blobs against the
	// outgoing tenant's credential and the activity registry surfaces
	// a stale entry whose context the user has already left.
	m.cancelUpload()

	m.hasAccount = false
	m.hasContainer = false
	m.currentAccount = blob.Account{}
	m.containerName = ""
	m.prefix = ""
	m.blobNextMarker = ""
	m.clearBlobSelectionState()
	m.resetBlobLoadState()
	m.resetPreviewState()
	m.transitionTo(accountsPane, false)

	if cached, ok := m.cache.accounts.Get(sub.ID); ok {
		m.accounts = cached
		m.accountsList.SetItems(accountsToItems(cached))
		m.accountsList.Title = fmt.Sprintf("Storage Accounts (%d)", len(cached))
	} else {
		m.accounts = nil
		m.accountsList.SetItems(nil)
		m.accountsList.Title = "Storage Accounts"
	}
	ui.RestoreListState(&m.accountsList, m.accountsHistory[sub.ID], accountItemKey)

	m.containers = nil
	m.blobs = nil
	m.containersList.ResetFilter()
	m.blobsList.ResetFilter()
	m.containersList.SetItems(nil)
	m.blobsList.SetItems(nil)
	m.containersList.Title = "Containers"
	m.blobsList.Title = "Blobs"

	m.StartLoading(accountsPane, fmt.Sprintf("Loading storage accounts in %s", ui.SubscriptionDisplayName(sub)))
	return m, recordDeparture(m, depart, tea.Batch(m.Spinner.Tick, fetchAccountsCmd(m.service, m.cache.accounts, sub.ID, m.accounts)))
}

// navigateLeft moves pane focus one column left. Pure focus moves are
// local motion, not jumps — they are deliberately not recorded (vim:
// hjkl never touches the jump list). prefixUp IS a scope change and
// records its own departure.
func (m Model) navigateLeft() (Model, tea.Cmd) {
	switch m.focus {
	case previewPane:
		m.transitionTo(blobsPane, false)
		return m, nil
	case blobsPane:
		if m.hasContainer && !m.blobLoadAll && m.prefix != "" {
			return m.prefixUp()
		}
		m.transitionTo(containersPane, false)
		return m, nil
	case containersPane:
		m.transitionTo(accountsPane, false)
		return m, nil
	case accountsPane:
		return m, nil
	default:
		return m, nil
	}
}

// prefixUp navigates up one prefix level within the blobsPane.
// Precondition: m.focus == blobsPane && m.hasContainer && !m.blobLoadAll && m.prefix != ""
func (m Model) prefixUp() (Model, tea.Cmd) {
	depart := m.CurrentNav()
	// Snapshot current prefix's blobs list before going up.
	oldKey := blobsCacheKey(m.CurrentSub.ID, m.currentAccount.Name, m.containerName, m.prefix, false)
	m.blobsHistory[oldKey] = ui.SnapshotListState(&m.blobsList, blobItemKey)

	m.transitionTo(blobsPane, true) // exitPane clears filter + visual mode
	m.prefix = parentPrefix(m.prefix)
	m.blobNextMarker = ""

	blobsScope := blobsCacheKey(m.CurrentSub.ID, m.currentAccount.Name, m.containerName, m.prefix, false)
	if cached, ok := m.cache.blobs.Get(blobsScope); ok {
		m.blobs = cached
		m.blobsList.Title = fmt.Sprintf("Blobs (%d)", len(cached))
		m.refreshItems()
	} else {
		// No cache for the parent prefix — clear, or the pane keeps
		// showing the folder we just left until the fetch lands.
		m.blobs = nil
		m.blobsList.SetItems(nil)
		m.blobsList.Title = "Blobs"
	}
	ui.RestoreListState(&m.blobsList, m.blobsHistory[blobsScope], blobItemKey)

	// Update parent blobs list for the new parent prefix.
	m.rebuildParentBlobsList()

	m.StartLoading(blobsPane, fmt.Sprintf("Loading up to %d entries under %q", defaultHierarchyBlobLoadLimit, displayPrefix(m.prefix)))
	return m, recordDeparture(m, depart, tea.Batch(m.Spinner.Tick, fetchHierarchyBlobsCmd(m.service, m.cache.blobs, m.currentAccount, m.containerName, m.prefix, defaultHierarchyBlobLoadLimit, m.blobs)))
}

func (m Model) handleEnter() (Model, tea.Cmd) {
	if m.focus == accountsPane {
		item, ok := m.accountsList.SelectedItem().(accountItem)
		if !ok {
			return m, nil
		}
		return m.selectAccount(item.account)
	}

	if m.focus == containersPane {
		item, ok := m.containersList.SelectedItem().(containerItem)
		if !ok {
			return m, nil
		}
		return m.selectContainer(item.container)
	}

	if m.focus == blobsPane {
		item, ok := m.blobsList.SelectedItem().(blobItem)
		if !ok {
			return m, nil
		}

		if item.blob.IsPrefix {
			if m.blobLoadAll {
				m.Notify(appshell.LevelInfo, "Directory navigation is unavailable when all blobs are loaded")
				return m, nil
			}
			depart := m.CurrentNav()
			// Snapshot the current prefix's blobs list before descending.
			oldKey := blobsCacheKey(m.CurrentSub.ID, m.currentAccount.Name, m.containerName, m.prefix, m.blobLoadAll)
			m.blobsHistory[oldKey] = ui.SnapshotListState(&m.blobsList, blobItemKey)

			// Populate parent blobs list with current folder's contents
			// so the left column shows where we came from.
			m.updateParentBlobsList()

			m.transitionTo(blobsPane, true) // exitPane clears filter + visual mode
			m.prefix = item.blob.Name
			m.blobNextMarker = ""

			blobsScope := blobsCacheKey(m.CurrentSub.ID, m.currentAccount.Name, m.containerName, m.prefix, false)
			if cached, ok := m.cache.blobs.Get(blobsScope); ok {
				m.blobs = cached
				m.blobsList.Title = fmt.Sprintf("Blobs (%d)", len(cached))
				m.refreshItems()
			} else {
				// First visit to this folder — clear, or the pane keeps
				// showing the parent listing until the fetch lands.
				m.blobs = nil
				m.blobsList.SetItems(nil)
				m.blobsList.Title = "Blobs"
			}
			ui.RestoreListState(&m.blobsList, m.blobsHistory[blobsScope], blobItemKey)

			m.StartLoading(blobsPane, fmt.Sprintf("Loading up to %d entries under %q", defaultHierarchyBlobLoadLimit, displayPrefix(m.prefix)))
			return m, recordDeparture(m, depart, tea.Batch(m.Spinner.Tick, fetchHierarchyBlobsCmd(m.service, m.cache.blobs, m.currentAccount, m.containerName, m.prefix, defaultHierarchyBlobLoadLimit, m.blobs)))
		}

		return m.openPreview(item.blob)
	}

	return m, nil
}

// updateParentBlobsList copies the current blobs list contents into the
// parent blobs list. Called before descending into a subfolder so the
// left column shows the folder we came from.
func (m *Model) updateParentBlobsList() {
	parentPrefix := m.prefix
	// containersPane is the parent slot when in folder mode — it has
	// a right rule against the focused blobsPane.
	pw := ui.MillerColumnContentWidth(ui.MillerColumnFrame{
		Width:     m.paneWidths[containersPane],
		RightRule: true,
	})
	items := blobsToItems(m.blobs, parentPrefix, pw)
	m.parentBlobsList.SetItems(items)
	// Position cursor on the folder we're about to enter.
	if sel, ok := m.blobsList.SelectedItem().(blobItem); ok {
		for i, it := range m.parentBlobsList.VisibleItems() {
			if bi, ok := it.(blobItem); ok && bi.blob.Name == sel.blob.Name {
				m.parentBlobsList.Select(i)
				break
			}
		}
	}
}

// rebuildParentBlobsList rebuilds the parent blobs list from cache for
// the parent of the current prefix. Called after going up a folder.
func (m *Model) rebuildParentBlobsList() {
	if m.prefix == "" {
		// At container root — parent is containers, not blobs.
		m.parentBlobsList.SetItems(nil)
		return
	}
	pp := parentPrefix(m.prefix)
	scope := blobsCacheKey(m.CurrentSub.ID, m.currentAccount.Name, m.containerName, pp, false)
	cached, ok := m.cache.blobs.Get(scope)
	if !ok {
		// Parent level not cached — clear rather than keep showing
		// whatever level the column held before.
		m.parentBlobsList.SetItems(nil)
		return
	}
	pw := ui.MillerColumnContentWidth(ui.MillerColumnFrame{
		Width:     m.paneWidths[containersPane],
		RightRule: true,
	})
	items := blobsToItems(cached, pp, pw)
	m.parentBlobsList.SetItems(items)
	// Position cursor on the current prefix folder.
	for i, it := range m.parentBlobsList.VisibleItems() {
		if bi, ok := it.(blobItem); ok && bi.blob.Name == m.prefix {
			m.parentBlobsList.Select(i)
			break
		}
	}
}

func paneName(pane int) string {
	switch pane {
	case accountsPane:
		return "storage accounts"
	case containersPane:
		return "containers"
	case blobsPane:
		return "blobs"
	case previewPane:
		return "preview"
	default:
		return "items"
	}
}

func sameAccount(a, b blob.Account) bool {
	return a.Name == b.Name && a.SubscriptionID == b.SubscriptionID
}

// selectAccount binds the explorer to a storage account, hydrates
// containers from cache if available, and kicks off a fetch to refresh.
// Extracted from handleEnter so programmatic navigation (the dashboard
// usage widget's "open in Blob tab" action) can drive the same flow.
func (m Model) selectAccount(account blob.Account) (Model, tea.Cmd) {
	m.recordUsage("blob_account",
		m.CurrentSub.ID+"/"+account.Name,
		account.Name)

	// Re-selecting the bound account is a pure focus move, not a jump.
	if m.hasAccount && sameAccount(m.currentAccount, account) {
		m.transitionTo(containersPane, false)
		return m, nil
	}
	depart := m.CurrentNav()

	if m.hasAccount {
		oldKey := cache.Key(m.CurrentSub.ID, m.currentAccount.Name)
		m.containersHistory[oldKey] = ui.SnapshotListState(&m.containersList, containerItemKey)
	}

	m.currentAccount = account
	m.hasAccount = true
	m.hasContainer = false
	m.containerName = ""
	m.prefix = ""
	m.blobNextMarker = ""
	m.clearBlobSelectionState()
	m.resetBlobLoadState()
	m.resetPreviewState()
	m.transitionTo(containersPane, false)
	// Move the accounts list cursor onto the newly-selected account so
	// that when the user navigates back (h) or jumps here via ctrl+o,
	// the left Miller column highlights the right row.
	ui.SelectByKey(&m.accountsList, account.Name, accountItemKey)

	containersScope := cache.Key(m.CurrentSub.ID, account.Name)
	if cached, ok := m.cache.containers.Get(containersScope); ok {
		m.containers = cached
		m.containersList.SetItems(containersToItems(cached))
		m.containersList.Title = fmt.Sprintf("Containers (%d)", len(cached))
	} else {
		m.containers = nil
		m.containersList.SetItems(nil)
		m.containersList.Title = "Containers"
	}
	ui.RestoreListState(&m.containersList, m.containersHistory[containersScope], containerItemKey)

	m.blobs = nil
	m.blobsList.ResetFilter()
	m.blobsList.SetItems(nil)
	m.blobsList.Title = "Blobs"

	m.StartLoading(containersPane, fmt.Sprintf("Loading containers in %s", account.Name))
	return m, recordDeparture(m, depart, tea.Batch(m.Spinner.Tick, fetchContainersCmd(m.service, m.cache.containers, account, m.containers)))
}

// selectContainer binds the explorer to a container under the active
// account, hydrates blobs from cache, and kicks off a fetch.
func (m Model) selectContainer(container blob.ContainerInfo) (Model, tea.Cmd) {
	m.recordUsage("blob_container",
		m.CurrentSub.ID+"/"+m.currentAccount.Name+"/"+container.Name,
		m.currentAccount.Name+" / "+container.Name)

	// Re-selecting the bound container is a pure focus move, not a jump.
	if m.hasContainer && m.containerName == container.Name {
		m.transitionTo(blobsPane, false)
		return m, nil
	}
	depart := m.CurrentNav()

	if m.hasContainer {
		oldKey := blobsCacheKey(m.CurrentSub.ID, m.currentAccount.Name, m.containerName, m.prefix, m.blobLoadAll)
		m.blobsHistory[oldKey] = ui.SnapshotListState(&m.blobsList, blobItemKey)
	}

	m.containerName = container.Name
	m.hasContainer = true
	m.prefix = ""
	m.blobNextMarker = ""
	m.clearBlobSelectionState()
	m.resetBlobLoadState()
	m.resetPreviewState()
	m.transitionTo(blobsPane, false)
	// Move the containers list cursor to the newly-selected container
	// so the left Miller column (shown while focus is on blobsPane)
	// highlights the row we're actually viewing.
	ui.SelectByKey(&m.containersList, container.Name, containerItemKey)

	blobsScope := blobsCacheKey(m.CurrentSub.ID, m.currentAccount.Name, container.Name, "", false)
	if cached, ok := m.cache.blobs.Get(blobsScope); ok {
		m.blobs = cached
		m.blobsList.Title = fmt.Sprintf("Blobs (%d)", len(cached))
		m.refreshItems()
	} else {
		m.blobs = nil
		m.blobsList.SetItems(nil)
		m.blobsList.Title = "Blobs"
	}
	ui.RestoreListState(&m.blobsList, m.blobsHistory[blobsScope], blobItemKey)

	m.StartLoading(blobsPane, fmt.Sprintf("Loading up to %d entries in %s/%s", defaultHierarchyBlobLoadLimit, m.currentAccount.Name, m.containerName))
	return m, recordDeparture(m, depart, tea.Batch(m.Spinner.Tick, fetchHierarchyBlobsCmd(m.service, m.cache.blobs, m.currentAccount, m.containerName, m.prefix, defaultHierarchyBlobLoadLimit, m.blobs)))
}

func (m Model) CloseTab() {
	m.stopPreviewReads()
	m.cancelUpload()
}

func (m *Model) cancelUpload() {
	if m.uploadCancelFn != nil {
		m.uploadCancelFn()
		m.uploadCancelFn = nil
	}
	if m.uploadActivityUnreg != nil {
		m.uploadActivityUnreg()
		m.uploadActivityUnreg = nil
	}
	m.uploadProgress = nil
	m.uploadConflict = nil

}
