package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	// A release archive and the binary in it are tens of megabytes.
	// The caps only stop a broken or hostile response from filling memory.
	maxArchiveBytes   = 256 << 20
	maxBinaryBytes    = 512 << 20
	maxChecksumsBytes = 1 << 20
)

// binaryName is the executable's name inside a release archive.
func binaryName() string {
	if runtime.GOOS == "windows" {
		return "lazyaz.exe"
	}
	return "lazyaz"
}

// archiveName is the release asset built for this machine. It mirrors
// name_template in .goreleaser.yaml.
func archiveName(tag string) string {
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	return "lazyaz_" + strings.TrimPrefix(tag, "v") + "_" + runtime.GOOS + "_" + runtime.GOARCH + ext
}

// ExecutablePath returns the real path of the running binary. Symlinks
// are resolved so an update replaces the file itself, not a link to it.
func ExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// Apply downloads the release tagged tag for this machine, verifies it
// against the release's checksums.txt, and replaces the executable at
// exePath with it. Nothing on disk changes unless every step before the
// final swap succeeded.
func (s Source) Apply(ctx context.Context, tag, exePath string) error {
	// The tag is spliced into URLs below.
	if !Valid(tag) {
		return fmt.Errorf("%q is not a release version", tag)
	}
	base := s.BaseURL + repoPath + "/releases/download/" + tag + "/"
	name := archiveName(tag)

	archive, err := download(ctx, base+name, maxArchiveBytes)
	if err != nil {
		return err
	}
	checksums, err := download(ctx, base+"checksums.txt", maxChecksumsBytes)
	if err != nil {
		return err
	}
	if err := verifyChecksum(archive, name, string(checksums)); err != nil {
		return err
	}

	var bin []byte
	if strings.HasSuffix(name, ".zip") {
		bin, err = extractZip(archive, binaryName())
	} else {
		bin, err = extractTarGz(archive, binaryName())
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return swap(exePath, bin)
}

// download fetches url into memory, following redirects (GitHub serves
// release assets from a separate host). More than limit bytes is an error.
func download(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("download %s: larger than %d MB", url, limit>>20)
	}
	return data, nil
}

// verifyChecksum checks archive against the entry for name in a
// checksums.txt body, whose lines read "<sha256-hex>  <filename>".
func verifyChecksum(archive []byte, name, checksums string) error {
	want := ""
	for _, line := range strings.Split(checksums, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == name {
			want = fields[0]
			break
		}
	}
	if want == "" {
		return fmt.Errorf("checksums.txt has no entry for %s", name)
	}
	sum := sha256.Sum256(archive)
	got := hex.EncodeToString(sum[:])
	if !strings.EqualFold(got, want) {
		return fmt.Errorf("checksum mismatch for %s: got %s, want %s", name, got, want)
	}
	return nil
}

var errNoBinary = errors.New("archive does not contain the lazyaz binary")

// extractTarGz returns the contents of the top-level regular file
// called name. Entry paths are only compared, never written to disk.
func extractTarGz(archive []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil, errNoBinary
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg || hdr.Name != name {
			continue
		}
		return readBinary(tr)
	}
}

// extractZip is extractTarGz for the Windows archive format.
func extractZip(archive []byte, name string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if f.Name != name || !f.Mode().IsRegular() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return readBinary(rc)
	}
	return nil, errNoBinary
}

func readBinary(r io.Reader) ([]byte, error) {
	bin, err := io.ReadAll(io.LimitReader(r, maxBinaryBytes+1))
	if err != nil {
		return nil, err
	}
	if len(bin) == 0 || len(bin) > maxBinaryBytes {
		return nil, fmt.Errorf("binary in archive has an implausible size (%d bytes)", len(bin))
	}
	return bin, nil
}
