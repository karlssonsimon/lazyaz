package main

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/update"
)

// updateSource is what "lazyaz update" needs from a release source.
type updateSource interface {
	Latest(ctx context.Context) (string, error)
	Apply(ctx context.Context, tag string) error
}

// updateTimeout bounds "lazyaz update" end to end: the lookup and the
// download, which is tens of megabytes.
const updateTimeout = 5 * time.Minute

// runUpdate is "lazyaz update": install the newest release if it is
// newer than current, reporting progress on out.
func runUpdate(ctx context.Context, src updateSource, current string, out io.Writer) error {
	// A dev or snapshot build has no place in the release order, so
	// there is no telling whether the latest release is newer than it.
	if !update.Valid(current) {
		return fmt.Errorf("this build (%s) cannot update itself", current)
	}
	latest, err := src.Latest(ctx)
	if err != nil {
		return fmt.Errorf("looking up the latest release: %w", err)
	}
	if !update.Newer(current, latest) {
		fmt.Fprintf(out, "lazyaz %s is up to date\n", current)
		return nil
	}
	fmt.Fprintf(out, "downloading %s\n", latest)
	if err := src.Apply(ctx, latest); err != nil {
		return err
	}
	fmt.Fprintf(out, "updated lazyaz %s to %s\n", current, latest)
	return nil
}

// selfUpdater updates the running binary from GitHub Releases.
type selfUpdater struct{}

func (selfUpdater) Latest(ctx context.Context) (string, error) {
	return update.GitHub.Latest(ctx)
}

func (selfUpdater) Apply(ctx context.Context, tag string) error {
	exe, err := update.ExecutablePath()
	if err != nil {
		return err
	}
	return update.GitHub.Apply(ctx, tag, exe)
}

// cleanupOldBinary removes the previous binary a Windows update left
// next to the new one. Other platforms replace the file in place and
// leave nothing behind, so nothing is looked for there.
func cleanupOldBinary() {
	if runtime.GOOS != "windows" {
		return
	}
	if exe, err := update.ExecutablePath(); err == nil {
		update.CleanupOld(exe)
	}
}
