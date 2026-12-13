package blobapp

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/activity"
	"github.com/karlssonsimon/lazyaz/internal/azure/blob"
	"github.com/karlssonsimon/lazyaz/internal/cache"

	tea "charm.land/bubbletea/v2"
)

func fetchAccountsCmd(svc *blob.Service, broker *cache.Broker[blob.Account], subscriptionID string, seed []blob.Account) tea.Cmd {
	cmd, _ := broker.Subscribe(subscriptionID, seed, func(ctx context.Context, send func([]blob.Account)) error {
		return svc.DiscoverAccountsForSubscription(ctx, subscriptionID, send)
	}, func(p cache.Page[blob.Account]) tea.Msg {
		return accountsLoadedMsg{subscriptionID: subscriptionID, accounts: p.Items, done: p.Done, err: p.Err, next: p.Next}
	})
	return cmd
}

func fetchContainersCmd(svc *blob.Service, broker *cache.Broker[blob.ContainerInfo], account blob.Account, seed []blob.ContainerInfo) tea.Cmd {
	cmd, _ := broker.Subscribe(cache.Key(account.SubscriptionID, account.Name), seed, func(ctx context.Context, send func([]blob.ContainerInfo)) error {
		return svc.ListContainers(ctx, account, send)
	}, func(p cache.Page[blob.ContainerInfo]) tea.Msg {
		return containersLoadedMsg{account: account, containers: p.Items, done: p.Done, err: p.Err, next: p.Next}
	})
	return cmd
}

func fetchHierarchyBlobsCmd(svc *blob.Service, broker *cache.Broker[blob.BlobEntry], account blob.Account, containerName, prefix string, limit int, seed []blob.BlobEntry) tea.Cmd {
	key := blobsCacheKey(account.SubscriptionID, account.Name, containerName, prefix, false)
	// The continuation marker is only known once the fetch completes;
	// the atomic hands it from the worker goroutine to the done page's
	// message (wrapMsg runs on the receive side).
	var nextMarker atomic.Value
	nextMarker.Store("")
	cmd, _ := broker.Subscribe(key, seed, func(ctx context.Context, send func([]blob.BlobEntry)) error {
		marker, err := svc.ListBlobsLimited(ctx, account, containerName, prefix, "", limit, send)
		nextMarker.Store(marker)
		return err
	}, func(p cache.Page[blob.BlobEntry]) tea.Msg {
		return blobsLoadedMsg{account: account, container: containerName, prefix: prefix, loadAll: false, query: "", blobs: p.Items, done: p.Done, err: p.Err, next: p.Next, nextMarker: nextMarker.Load().(string)}
	})
	return cmd
}

// loadMoreBlobsCmd fetches the next chunk of hierarchy entries from a
// continuation marker. Runs outside the cache broker on purpose — see
// moreBlobsLoadedMsg. The handler reconciles the store afterwards.
func loadMoreBlobsCmd(svc *blob.Service, account blob.Account, containerName, prefix, marker string, limit int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()

		var newBlobs []blob.BlobEntry
		next, err := svc.ListBlobsLimited(ctx, account, containerName, prefix, marker, limit, func(batch []blob.BlobEntry) {
			newBlobs = append(newBlobs, batch...)
		})
		return moreBlobsLoadedMsg{account: account, container: containerName, prefix: prefix, newBlobs: newBlobs, nextMarker: next, err: err}
	}
}

func fetchAllBlobsCmd(svc *blob.Service, broker *cache.Broker[blob.BlobEntry], account blob.Account, containerName, prefix string, seed []blob.BlobEntry) tea.Cmd {
	key := blobsCacheKey(account.SubscriptionID, account.Name, containerName, prefix, true)
	cmd, _ := broker.Subscribe(key, seed, func(ctx context.Context, send func([]blob.BlobEntry)) error {
		return svc.ListAllBlobs(ctx, account, containerName, prefix, send)
	}, func(p cache.Page[blob.BlobEntry]) tea.Msg {
		return blobsLoadedMsg{account: account, container: containerName, prefix: prefix, loadAll: true, query: "", blobs: p.Items, done: p.Done, err: p.Err, next: p.Next}
	})
	return cmd
}

func fetchAllBlobsWithPrefixCmd(svc *blob.Service, account blob.Account, containerName, currentPrefix, query string) tea.Cmd {
	effectivePrefix := blobSearchPrefix(currentPrefix, query)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()

		var all []blob.BlobEntry
		err := svc.SearchBlobsByPrefix(ctx, account, containerName, effectivePrefix, 0, func(batch []blob.BlobEntry) {
			all = append(all, batch...)
		})
		return blobsLoadedMsg{
			account:   account,
			container: containerName,
			prefix:    currentPrefix,
			loadAll:   true,
			blobs:     all,
			done:      true,
			err:       err,
		}
	}
}

// fetchSearchBlobsCmd streams prefix-search results directly without
// caching. Prefix searches are ephemeral queries — caching them would
// pollute the store with one-off data that goes stale immediately.
func fetchSearchBlobsCmd(svc *blob.Service, account blob.Account, containerName, currentPrefix, query string, limit int) tea.Cmd {
	effectivePrefix := blobSearchPrefix(currentPrefix, query)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()

		var all []blob.BlobEntry
		err := svc.SearchBlobsByPrefix(ctx, account, containerName, effectivePrefix, limit, func(batch []blob.BlobEntry) {
			all = append(all, batch...)
		})
		return blobsLoadedMsg{
			account:   account,
			container: containerName,
			prefix:    currentPrefix,
			query:     strings.TrimSpace(query),
			blobs:     all,
			done:      true,
			err:       err,
		}
	}
}

func downloadBlobToClipboardCmd(svc *blob.Service, account blob.Account, containerName, blobName string, size int64) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		data, err := svc.ReadBlobRange(ctx, account, containerName, blobName, 0, size)
		if err != nil {
			return blobContentClipboardMsg{blobName: blobName, err: err}
		}
		return blobContentClipboardMsg{blobName: blobName, content: string(data)}
	}
}

func downloadBlobsCmd(reg *activity.Registry, spinnerID int, svc *blob.Service, account blob.Account, containerName string, blobNames []string, destinationRoot string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()

		a := activity.StartTransfer(reg, activity.KindDownload, fmt.Sprintf("Download %d to %s", len(blobNames), destinationRoot), cancel)
		results, err := svc.DownloadBlobs(ctx, account, containerName, blobNames, destinationRoot, func() { a.Progress(1) })
		msg := blobsDownloadedMsg{
			spinnerID:       spinnerID,
			destinationRoot: destinationRoot,
			total:           len(blobNames),
			err:             err,
		}
		for _, result := range results {
			if result.Err != nil {
				msg.failed++
				if len(msg.failures) < 3 {
					msg.failures = append(msg.failures, fmt.Sprintf("%s: %v", result.BlobName, result.Err))
				}
				continue
			}
			msg.downloaded++
		}

		if err == nil && msg.failed > 0 {
			err = fmt.Errorf("%d failed: %s", msg.failed, msg.failures[0])
		}
		a.Finish(err)
		if msg.failed > 3 {
			msg.failures = append(msg.failures, fmt.Sprintf("... and %d more", msg.failed-3))
		}

		return msg
	}
}

// uploadStartedMsg marks the transition from "preparing" to "uploading"
// inside a batch upload. Emitted once after enumeration and the
// pre-flight existence check.
type uploadStartedMsg struct {
	totalBytes int64
	fileCount  int
	next       tea.Cmd // receive-next cmd
}

// uploadProgressMsg fires periodically during upload, per block
// uploaded. bytesDelta is the bytes since the previous progress event.
type uploadProgressMsg struct {
	currentFile string
	bytesDelta  int64
	next        tea.Cmd
}

// uploadConflictMsg fires when an existing blob is hit and a decision
// is needed. The worker blocks on reply until the model sends an answer.
type uploadConflictMsg struct {
	blobName string
	reply    chan<- conflictAnswer
	next     tea.Cmd
}

// uploadDoneMsg is the final message of a batch.
type uploadDoneMsg struct {
	uploaded      int
	skipped       int
	failed        []uploadError
	cancelled     bool
	uploadedBytes int64
	destPrefix    string
}

type conflictAnswer int

const (
	conflictSkip conflictAnswer = iota
	conflictOverwrite
	conflictSkipAll
	conflictOverwriteAll
	conflictCancel
)

type uploadError struct {
	blobName string
	err      error
}

// ActivityAutoOpenRequestMsg bubbles up from a blobapp tab to the
// parent app to request opening the activity overlay into an activity's
// detail view. Parent ignores it if the overlay is already open.
type ActivityAutoOpenRequestMsg struct {
	ActivityID string
}

func requestActivityAutoOpen(id string) tea.Cmd {
	if id == "" {
		return nil
	}
	return func() tea.Msg {
		return ActivityAutoOpenRequestMsg{ActivityID: id}
	}
}
