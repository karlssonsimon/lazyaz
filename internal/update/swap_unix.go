//go:build !windows

package update

// swap replaces the executable at exePath with bin.
func swap(exePath string, bin []byte) error {
	return swapRename(exePath, bin)
}
