package update

// swap replaces the executable at exePath with bin. Windows refuses to
// overwrite a running executable, so the old one is moved aside first.
func swap(exePath string, bin []byte) error {
	return swapAside(exePath, bin)
}
