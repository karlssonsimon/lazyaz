package blobapp

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/activity"
	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure/blob"
	"github.com/karlssonsimon/lazyaz/internal/safego"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
)

// fileToUpload is one entry in the expanded upload batch: the local
// file path, the target blob name, and the file size.
type fileToUpload struct {
	localPath string
	blobName  string
	size      int64
}

// normalizeDestPrefix strips trailing slashes and converts backslashes
// to forward slashes. Empty string means "upload to container root".
func normalizeDestPrefix(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimRight(p, "/")
	return p
}

// buildBlobName joins destPrefix with relPath (which may itself contain
// subpath components). The result always uses forward-slash separators.
func buildBlobName(destPrefix, relPath string) string {
	relPath = strings.ReplaceAll(relPath, "\\", "/")
	relPath = strings.TrimPrefix(relPath, "/")
	pref := normalizeDestPrefix(destPrefix)
	if pref == "" {
		return relPath
	}
	return pref + "/" + relPath
}

// uploadPlan is the deterministic plan of files to upload for a given
// selection. Built up front so we can compute total bytes and run the
// pre-flight existence check.
type uploadPlan struct {
	files      []fileToUpload
	totalBytes int64
}

// Sort returns the plan with files sorted by blob name (stable). Keeps
// progress output deterministic.
func (p uploadPlan) Sort() uploadPlan {
	sort.SliceStable(p.files, func(i, j int) bool {
		return p.files[i].blobName < p.files[j].blobName
	})
	return p
}

// blobNames returns the blob names in plan order. Used for the
// pre-flight existence check.
func (p uploadPlan) blobNames() []string {
	out := make([]string, len(p.files))
	for i, f := range p.files {
		out[i] = f.blobName
	}
	return out
}

// uploadWalker abstracts os.Stat + filepath.WalkDir so tests can feed
// synthetic trees.
type uploadWalker interface {
	Stat(path string) (isDir bool, size int64, err error)
	Walk(root string, fn func(path string, isDir bool, size int64, err error) error) error
}

// planUpload builds an uploadPlan from the selected paths and
// destination prefix. Directories are walked recursively; top-level
// files are placed as `<destPrefix>/<basename>`; files inside walked
// folders become `<destPrefix>/<rel-path-from-selected-root>`.
// Symlinks are NOT followed (security + cycle avoidance). Empty
// directories contribute no files (blob storage has no directory concept).
func planUpload(walker uploadWalker, selected []string, destPrefix string) (uploadPlan, error) {
	var plan uploadPlan
	for _, root := range selected {
		isDir, size, err := walker.Stat(root)
		if err != nil {
			return plan, err
		}
		if !isDir {
			plan.files = append(plan.files, fileToUpload{
				localPath: root,
				blobName:  buildBlobName(destPrefix, filepath.Base(root)),
				size:      size,
			})
			plan.totalBytes += size
			continue
		}
		// Directory: walk it. Blob names rooted at the directory's basename
		// so the uploaded tree mirrors the local structure.
		rootBase := filepath.Base(root)
		if err := walker.Walk(root, func(path string, isDir bool, size int64, err error) error {
			if err != nil {
				return err
			}
			if isDir {
				return nil
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			plan.files = append(plan.files, fileToUpload{
				localPath: path,
				blobName:  buildBlobName(destPrefix, filepath.Join(rootBase, rel)),
				size:      size,
			})
			plan.totalBytes += size
			return nil
		}); err != nil {
			return plan, err
		}
	}
	return plan.Sort(), nil
}

// uploader is the subset of the service the upload worker needs. Lets
// tests inject a fake without touching the Azure SDK.
type uploader interface {
	ExistingBlobs(ctx context.Context, blobNames []string) (map[string]string, error)
	UploadBlob(ctx context.Context, blobName, localPath, etag string, progress func(int64)) error
}

// runUpload starts the worker goroutine. Messages are pushed into the
// given msgs channel; runUpload itself returns immediately.
//
// The worker sequence:
//  1. Call ExistingBlobs for the pre-flight conflict check.
//  2. Push uploadStartedMsg.
//  3. For each file: prompt on conflict, upload (respecting policy), push progress.
//  4. Push uploadDoneMsg.
//  5. Close the channel.
//
// Each message includes a `next` tea.Cmd so the model's handler can
// chain the receive loop (same pattern as cache.Broker.recv).
func runUpload(ctx context.Context, up uploader, plan uploadPlan, destPrefix string, cancel context.CancelFunc, msgs chan<- tea.Msg) {
	safego.Go(func() {
		defer close(msgs)
		if cancel != nil {
			defer cancel()
		}

		// A failed pre-flight check must abort the batch: a nil conflict
		// map reads as "no conflicts", which would silently overwrite
		// every existing blob without prompting.
		conflicts, err := up.ExistingBlobs(ctx, plan.blobNames())
		if ctx.Err() != nil {
			msgs <- uploadDoneMsg{cancelled: true, destPrefix: destPrefix}
			return
		}
		if err != nil {
			msgs <- uploadStartedMsg{totalBytes: plan.totalBytes, fileCount: len(plan.files)}
			msgs <- uploadDoneMsg{
				failed:     []uploadError{{blobName: "(conflict pre-flight check)", err: err}},
				destPrefix: destPrefix,
			}
			return
		}
		msgs <- uploadStartedMsg{
			totalBytes: plan.totalBytes,
			fileCount:  len(plan.files),
		}

		var result uploadDoneMsg
		result.destPrefix = destPrefix

		policy := conflictSkip // default; overridden once user picks an "all" answer
		explicitPolicy := false

		for _, f := range plan.files {
			if ctx.Err() != nil {
				result.cancelled = true
				break
			}

			if _, isConflict := conflicts[f.blobName]; isConflict {
				decision := policy
				if !explicitPolicy || (policy != conflictOverwriteAll && policy != conflictSkipAll) {
					reply := make(chan conflictAnswer, 1)
					select {
					case msgs <- uploadConflictMsg{blobName: f.blobName, reply: reply}:
					case <-ctx.Done():
						result.cancelled = true
					}
					if result.cancelled {
						break
					}
					select {
					case ans, ok := <-reply:
						if !ok {
							result.cancelled = true
						} else {
							decision = ans
							switch ans {
							case conflictOverwriteAll, conflictSkipAll:
								policy = ans
								explicitPolicy = true
							}
						}
					case <-ctx.Done():
						result.cancelled = true
					}
					if result.cancelled {
						break
					}
				}

				switch decision {
				case conflictCancel:
					result.cancelled = true
					if cancel != nil {
						cancel()
					}
				case conflictSkip, conflictSkipAll:
					result.skipped++
					continue
				case conflictOverwrite, conflictOverwriteAll:
					// fall through to upload
				}
				if result.cancelled {
					break
				}
			}

			var lastCum int64
			err := up.UploadBlob(ctx, f.blobName, f.localPath, conflicts[f.blobName], func(cum int64) {
				delta := cum - lastCum
				lastCum = cum
				select {
				case msgs <- uploadProgressMsg{
					currentFile: f.blobName,
					bytesDelta:  delta,
				}:
				default:
				}
			})
			if err != nil {
				if ctx.Err() != nil {
					result.cancelled = true
					break
				}
				result.failed = append(result.failed, uploadError{blobName: f.blobName, err: err})
				continue
			}
			result.uploaded++
			result.uploadedBytes += f.size
		}

		msgs <- result
	})
}

// serviceUploader adapts *blob.Service to the uploader interface used
// by runUpload. Capturing account/container here keeps the per-file
// call sites minimal.
type serviceUploader struct {
	svc           *blob.Service
	account       blob.Account
	containerName string
}

func (s serviceUploader) ExistingBlobs(ctx context.Context, blobNames []string) (map[string]string, error) {
	return s.svc.ExistingBlobs(ctx, s.account, s.containerName, blobNames)
}

func (s serviceUploader) UploadBlob(ctx context.Context, blobName, localPath, etag string, progress func(int64)) error {
	return s.svc.UploadBlob(ctx, s.account, s.containerName, blobName, localPath, etag, progress)
}

// uploadProgress captures the live state of an in-flight upload. Lives
// on the Model while the upload runs and drives the progress panel.
type uploadProgress struct {
	mu                sync.Mutex // Activity polls on a separate goroutine.
	totalBytes        int64
	uploadedBytes     int64
	currentFile       string
	total             int
	cancelled         bool
	done              bool
	waitingInput      bool      // true while a conflict prompt is shown
	waitingInputSince time.Time // stamped when waitingInput flips to true; zero otherwise
	errors            []uploadError
	skipped           int

	// Throughput tracking. lastSampleAt / lastSampleBytes anchor the
	// instantaneous rate computation; bytesPerSec is an EMA so the
	// displayed speed doesn't flicker per-chunk.
	startedAt       time.Time
	lastSampleAt    time.Time
	lastSampleBytes int64
	bytesPerSec     float64
	finishedAt      time.Time // zero while in-flight; set by finishUpload
}

// pendingConflict captures the conflict prompt state: which blob name
// triggered the prompt and the reply channel the worker is blocked on.
type pendingConflict struct {
	blobName string
	reply    chan<- conflictAnswer
}

// updateUploadThroughput samples the byte counter at least 250ms after the
// previous sample and blends the instantaneous rate into an EMA so the
// displayed speed stays stable. Call after uploadedBytes has been advanced.
func (m *Model) updateUploadThroughput() {
	up := m.uploadProgress
	if up == nil {
		return
	}
	now := time.Now()
	delta := now.Sub(up.lastSampleAt)
	if delta < 250*time.Millisecond {
		return
	}
	bytesDelta := up.uploadedBytes - up.lastSampleBytes
	if bytesDelta < 0 {
		bytesDelta = 0
	}
	inst := float64(bytesDelta) / delta.Seconds()
	const alpha = 0.3
	if up.bytesPerSec == 0 {
		up.bytesPerSec = inst
	} else {
		up.bytesPerSec = alpha*inst + (1-alpha)*up.bytesPerSec
	}
	up.lastSampleAt = now
	up.lastSampleBytes = up.uploadedBytes
}

// promptForUploadDest opens the destination text input prefilled with
// the user's current prefix. This is the first step of the upload flow;
// once they submit, uploadDestEnteredMsg lands and openUploadBrowser
// runs. Letting the user edit the destination is what makes uploading
// to a brand-new virtual folder possible — flat-namespace accounts
// can't navigate into a folder that doesn't exist yet, so the upload
// path is the only way to create one.
func (m Model) promptForUploadDest() (Model, tea.Cmd) {
	m.textInput.OpenWithBreadcrumb(
		"Upload destination",
		[]string{m.containerName},
		"folder/path (blank for root)",
		m.prefix,
		validateUploadDest,
	)
	m.textInputAction = func(v string) tea.Cmd {
		return func() tea.Msg { return uploadDestEnteredMsg{dest: v} }
	}
	return m, nil
}

// validateUploadDest is permissive — Azure blob names accept almost
// anything. The only client-side rule worth enforcing here is that we
// strip leading slashes (which would create a blob named "/foo/bar"
// rather than "foo/bar"). Empty value is fine: it means "container root".
func validateUploadDest(value string) string {
	// Reject backslashes — Windows-style paths confuse new users who
	// expect them to behave like forward slashes. We auto-translate
	// during planning, but it's cleaner to surface the convention here.
	if strings.ContainsAny(value, "\\") {
		return "use forward slashes only"
	}
	return ""
}

// lastUploadDir is the folder the upload browser was showing when it
// last closed. Package-level so every blob tab shares it; it lives only
// as long as the process. Only touched from Update.
var lastUploadDir string

// openUploadBrowser mounts the file browser in the folder it was last
// closed in, or the working directory the first time. Called once the
// destination has been confirmed; the destination is already stashed on
// m.uploadDest by the caller.
func (m Model) openUploadBrowser() (Model, tea.Cmd) {
	m.uploadBrowser.Open(ui.StartDir(lastUploadDir), ui.OSDirReader{}, m.Keymap)
	m.uploadBrowserActive = true
	return m, nil
}

// uploadDestEnteredMsg is emitted after the destination text input is
// submitted. The Update handler stashes the dest on m.uploadDest and
// opens the file browser as the next step.
type uploadDestEnteredMsg struct{ dest string }

// startUpload kicks off the upload worker for selected paths with the
// given destination prefix. Builds the plan, creates the cancellable
// context, and returns the receive-next cmd.
func (m Model) startUpload(selected []string, destPrefix string) (Model, tea.Cmd) {
	if m.uploadCancelFn != nil {
		m.Notify(appshell.LevelWarn, "An upload is already running")
		return m, nil
	}
	if len(selected) == 0 {
		m.Notify(appshell.LevelInfo, "No files selected.")
		return m, nil
	}

	plan, err := planUpload(osUploadWalker{}, selected, destPrefix)
	if err != nil {
		m.Notify(appshell.LevelError, fmt.Sprintf("Failed to enumerate upload: %v", err))
		return m, nil
	}
	if len(plan.files) == 0 {
		m.Notify(appshell.LevelInfo, "No files to upload.")
		return m, nil
	}

	if m.uploadActivityUnreg != nil {
		m.uploadActivityUnreg()
		m.uploadActivityUnreg = nil
	}

	ctx, cancelFn := context.WithCancel(context.Background())
	m.uploadCancelFn = cancelFn

	now := time.Now()
	m.uploadProgress = &uploadProgress{
		totalBytes:   plan.totalBytes,
		total:        len(plan.files),
		startedAt:    now,
		lastSampleAt: now,
	}

	activityID := ""
	if m.Activities != nil {
		act := &uploadActivity{
			progress: m.uploadProgress,
			id:       fmt.Sprintf("upload:%s:%d", destPrefix, now.UnixNano()),
			title:    fmt.Sprintf("%d files → %s", len(plan.files), formatUploadDest(destPrefix)),
			cancelFn: cancelFn,
		}
		m.uploadActivityUnreg = m.Activities.Register(act)
		activityID = act.id
	}

	up := serviceUploader{svc: m.service, account: m.currentAccount, containerName: m.containerName}
	msgs := make(chan tea.Msg, 16)
	runUpload(ctx, up, plan, destPrefix, cancelFn, msgs)
	return m, tea.Batch(
		newUploadCmd(msgs, m.uploadProgress),
		requestActivityAutoOpen(activityID),
	)
}

// osUploadWalker is the production uploadWalker backed by os.Stat and
// filepath.WalkDir. Symlinks are not followed.
type osUploadWalker struct{}

func (osUploadWalker) Stat(path string) (bool, int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, 0, err
	}
	return info.IsDir(), info.Size(), nil
}

func (osUploadWalker) Walk(root string, fn func(string, bool, int64, error) error) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fn(path, false, 0, err)
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return fn(path, true, 0, nil)
		}
		info, err := d.Info()
		if err != nil {
			return fn(path, false, 0, err)
		}
		return fn(path, false, info.Size(), nil)
	})
}

// finishUpload folds the terminal uploadDoneMsg into the progress panel,
// emits a summary notification, and reloads the blob list so what was
// uploaded shows up.
func (m Model) finishUpload(msg uploadDoneMsg) (Model, tea.Cmd) {
	// The upload is over — drop any conflict prompt still waiting for an
	// answer (e.g. the upload was cancelled from the activity overlay).
	// Leaving it set keeps the modal rendered and swallowing keys for an
	// upload that no longer exists.
	m.uploadConflict = nil
	m.uploadCancelFn = nil
	if m.uploadProgress != nil {
		m.uploadProgress.mu.Lock()
		m.uploadProgress.done = true
		m.uploadProgress.cancelled = msg.cancelled
		m.uploadProgress.errors = msg.failed
		m.uploadProgress.skipped = msg.skipped
		m.uploadProgress.finishedAt = time.Now()
		m.uploadProgress.mu.Unlock()
	}

	totalForMsg := 0
	if m.uploadProgress != nil {
		totalForMsg = m.uploadProgress.total
	}

	var (
		level appshell.NotificationLevel
		text  string
	)
	switch {
	case msg.cancelled:
		level = appshell.LevelInfo
		text = fmt.Sprintf("Cancelled — %d of %d uploaded (%s).", msg.uploaded, totalForMsg, humanSize(msg.uploadedBytes))
	case len(msg.failed) > 0:
		level = appshell.LevelWarn
		prefix := fmt.Sprintf("Uploaded %d of %d (%s). %d failed", msg.uploaded, totalForMsg, humanSize(msg.uploadedBytes), len(msg.failed))
		head := make([]string, 0, 3)
		for i, e := range msg.failed {
			if i >= 3 {
				break
			}
			head = append(head, e.blobName)
		}
		prefix += ": " + strings.Join(head, ", ")
		if len(msg.failed) > 3 {
			prefix += fmt.Sprintf(" (+ %d more)", len(msg.failed)-3)
		}
		text = prefix + "."
	default:
		level = appshell.LevelSuccess
		dest := msg.destPrefix
		if dest == "" {
			dest = "(root)"
		}
		text = fmt.Sprintf("Uploaded %d of %d (%s) to %s.", msg.uploaded, totalForMsg, humanSize(msg.uploadedBytes), dest)
	}
	m.Notify(level, text)

	// Reload even after a cancel or partial failure: whatever did get
	// uploaded is now in the container.
	if msg.uploaded > 0 && m.hasAccount && m.hasContainer {
		return m.refreshBlobs()
	}
	return m, nil
}

// HasPendingUploadConflict reports whether a conflict prompt is
// currently waiting for the user to answer. Used by the parent app
// to decide whether to overlay the prompt on top of every other layer
// (including the activity overlay).
func (m Model) HasPendingUploadConflict() bool {
	return m.uploadConflict != nil
}

// RenderUploadConflictPrompt overlays the conflict prompt on top of
// base using the given screen dimensions. No-op when no conflict is
// pending. Exported so the parent app can render it after the ops
// center, keeping the modal at the top of the Z-stack.
func (m Model) RenderUploadConflictPrompt(base string, width, height int) string {
	if m.uploadConflict == nil {
		return base
	}
	return ui.RenderUploadConflictPrompt(m.uploadConflict.blobName, m.Styles, width, height, base)
}

type uploadEvent struct {
	owner  *uploadProgress
	msg    tea.Msg
	stream <-chan tea.Msg
}

func newUploadCmd(msgs <-chan tea.Msg, owner *uploadProgress) tea.Cmd {
	return func() tea.Msg {
		msg, ok := <-msgs
		if !ok {
			return nil
		}
		return uploadEvent{owner: owner, msg: msg, stream: msgs}
	}
}

// uploadActivity adapts a live *uploadProgress as an activity.Activity
// so the activity overlay can render it uniformly with broker fetches.
type uploadActivity struct {
	progress *uploadProgress
	id       string
	title    string
	cancelFn context.CancelFunc // snapshotted at creation; safe if nil
}

func (a *uploadActivity) ID() string          { return a.id }
func (a *uploadActivity) Kind() activity.Kind { return activity.KindUpload }
func (a *uploadActivity) Title() string       { return a.title }

func (a *uploadActivity) Snapshot() activity.Snapshot {
	up := a.progress
	if up == nil {
		return activity.Snapshot{Status: activity.StatusCancelled}
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	status := activity.StatusRunning
	switch {
	case up.done && up.cancelled:
		status = activity.StatusCancelled
	case up.done && len(up.errors) > 0:
		status = activity.StatusErrored
	case up.done:
		status = activity.StatusDone
	case up.waitingInput:
		status = activity.StatusWaitingInput
	}
	var firstErr error
	if len(up.errors) > 0 {
		firstErr = up.errors[0].err
	}
	return activity.Snapshot{
		Status:      status,
		StartedAt:   up.startedAt,
		FinishedAt:  up.finishedAt,
		TotalBytes:  up.totalBytes,
		DoneBytes:   up.uploadedBytes,
		Skipped:     up.skipped,
		BytesPerSec: up.bytesPerSec,
		Detail:      up.currentFile,
		Err:         firstErr,
	}
}

func (a *uploadActivity) Cancel() {
	if a.cancelFn != nil {
		a.cancelFn()
	}
}

// resolveConflict sends the user's answer to the upload worker and
// clears the conflict prompt state (including the activity's
// waitingInput flag).
func (m *Model) resolveConflict(answer conflictAnswer) {
	if m.uploadConflict != nil {
		m.uploadConflict.reply <- answer
		m.uploadConflict = nil
	}
	if m.uploadProgress != nil {
		// Roll the upload's clock forward by the time spent waiting on
		// the prompt — otherwise elapsed / ETA keep ticking during a
		// paused upload, which is misleading.
		m.uploadProgress.mu.Lock()
		defer m.uploadProgress.mu.Unlock()
		if m.uploadProgress.waitingInput && !m.uploadProgress.waitingInputSince.IsZero() {
			pause := time.Since(m.uploadProgress.waitingInputSince)
			m.uploadProgress.startedAt = m.uploadProgress.startedAt.Add(pause)
			m.uploadProgress.lastSampleAt = m.uploadProgress.lastSampleAt.Add(pause)
		}
		m.uploadProgress.waitingInput = false
		m.uploadProgress.waitingInputSince = time.Time{}
	}
}

func formatUploadDest(destPrefix string) string {
	if destPrefix == "" {
		return "(root)"
	}
	return destPrefix
}

func (m *Model) applyUploadProgress(event tea.Msg) {
	up := m.uploadProgress
	if up == nil {
		return
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	switch msg := event.(type) {
	case uploadStartedMsg:
		up.total = msg.fileCount
		up.totalBytes = msg.totalBytes
	case uploadProgressMsg:
		up.uploadedBytes += msg.bytesDelta
		up.currentFile = msg.currentFile
		m.updateUploadThroughput()
	case uploadConflictMsg:
		m.uploadConflict = &pendingConflict{blobName: msg.blobName, reply: msg.reply}
		up.waitingInput = true
		up.waitingInputSince = time.Now()
	}
}

// Discard drains a cancelled upload so the worker can finish even
// when the progress buffer was full at tab close.
func (event uploadEvent) Discard() {
	if event.stream != nil {
		safego.Go(func() {
			for range event.stream {
			}
		})
	}
}
