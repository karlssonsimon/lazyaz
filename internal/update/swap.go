package update

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// oldSuffix marks the previous binary that swapAside leaves next to the
// new one until CleanupOld removes it.
const oldSuffix = ".old"

// stage writes bin to a temporary file beside exePath and returns its
// path. Nothing about the installed binary changes yet, so a failure or
// a kill here costs the user nothing.
func stage(exePath string, bin []byte) (string, error) {
	dir := filepath.Dir(exePath)
	// Same directory as the target: a rename across filesystems is a
	// copy, and no longer atomic.
	tmp, err := os.CreateTemp(dir, ".lazyaz-update-*")
	if err != nil {
		return "", notWritable(dir, err)
	}
	tmpPath := tmp.Name()

	_, err = tmp.Write(bin)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmpPath, 0o755)
	}
	if err != nil {
		os.Remove(tmpPath)
		return "", fmt.Errorf("write %s: %w", tmpPath, err)
	}
	return tmpPath, nil
}

// swapRename stages bin and renames it over the executable. The rename
// is atomic, so exePath always holds either the complete old binary or
// the complete new one. A running process keeps its already-open old
// file, which is why this is safe mid-run on Unix.
func swapRename(exePath string, bin []byte) error {
	tmpPath, err := stage(exePath, bin)
	if err != nil {
		return err
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("replace %s: %w", exePath, err)
	}
	return nil
}

// swapAside is the swap for Windows, where a running executable cannot
// be overwritten or deleted but can be renamed. The new binary is fully
// written first, so the time without a file at exePath is two renames
// and not a download-sized write.
func swapAside(exePath string, bin []byte) error {
	tmpPath, err := stage(exePath, bin)
	if err != nil {
		return err
	}
	if err := placeAside(exePath, tmpPath); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
}

// placeAside moves the current binary to exePath+".old" and the staged
// one at tmpPath into its place. If the second move fails the first is
// undone.
func placeAside(exePath, tmpPath string) error {
	old := exePath + oldSuffix
	// A leftover from an earlier update would block the move below. One
	// that cannot be removed is the image of a lazyaz that is still
	// running, started before that update.
	if err := os.Remove(old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("a previous lazyaz is still running from %s; close other lazyaz windows and retry", old)
	}
	if err := os.Rename(exePath, old); err != nil {
		return notWritable(filepath.Dir(exePath), err)
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		if rerr := os.Rename(old, exePath); rerr != nil {
			return fmt.Errorf("replace %s: %w; the previous binary is at %s and could not be moved back: %v", exePath, err, old, rerr)
		}
		return fmt.Errorf("replace %s: %w", exePath, err)
	}
	return nil
}

// CleanupOld removes the previous binary a swapAside update left
// behind. It fails while a process started from that binary is still
// running, and then simply succeeds on a later start.
func CleanupOld(exePath string) {
	os.Remove(exePath + oldSuffix)
}

// notWritable is the error for an install directory the user cannot
// modify, typically a system directory the binary was installed into
// with elevated rights. Updating then needs the same rights again.
func notWritable(dir string, err error) error {
	// The OS errors repeat the full path of a file inside dir; the
	// cause on its own ("permission denied") reads better next to dir.
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	} else if errors.As(err, &linkErr) {
		err = linkErr.Err
	}
	return fmt.Errorf("cannot write to %s: %w; re-run the install command to update", dir, err)
}
