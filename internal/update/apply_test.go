package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

type archiveFile struct {
	name string
	data []byte
}

func tarGz(t *testing.T, files ...archiveFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		hdr := &tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.data)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipOf(t *testing.T, files ...archiveFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// platformArchive packs files the way a release for this machine is
// packed: zip on Windows, tar.gz elsewhere.
func platformArchive(t *testing.T, files ...archiveFile) []byte {
	t.Helper()
	if runtime.GOOS == "windows" {
		return zipOf(t, files...)
	}
	return tarGz(t, files...)
}

// release describes what the fake release server hands out for one tag.
type release struct {
	tag       string
	archive   []byte
	checksums string
}

// goodRelease is a complete v0.36.0 release for this machine whose
// binary is the given bytes.
func goodRelease(t *testing.T, binary []byte) release {
	t.Helper()
	archive := platformArchive(t,
		archiveFile{"LICENSE", []byte("license")},
		archiveFile{binaryName(), binary},
		archiveFile{"README.md", []byte("readme")},
	)
	sum := sha256.Sum256(archive)
	return release{
		tag:     "v0.36.0",
		archive: archive,
		checksums: "0000000000000000000000000000000000000000000000000000000000000000  lazyaz_0.36.0_other_arch.tar.gz\n" +
			hex.EncodeToString(sum[:]) + "  " + archiveName("v0.36.0") + "\n",
	}
}

// serve starts a server laid out like GitHub's release downloads and
// counts the requests it receives.
func serve(t *testing.T, rel release) (Source, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	base := repoPath + "/releases/download/" + rel.tag + "/"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case base + archiveName(rel.tag):
			if rel.archive == nil {
				http.NotFound(w, r)
				return
			}
			w.Write(rel.archive)
		case base + "checksums.txt":
			fmt.Fprint(w, rel.checksums)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return Source{BaseURL: srv.URL}, &requests
}

// installedExe writes a stand-in executable holding "old" into a fresh
// directory and returns its path.
func installedExe(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), binaryName())
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestApplyReplacesExecutable(t *testing.T) {
	src, _ := serve(t, goodRelease(t, []byte("new binary")))
	exe := installedExe(t)

	if err := src.Apply(context.Background(), "v0.36.0", exe); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := readFile(t, exe); got != "new binary" {
		t.Fatalf("executable = %q, want %q", got, "new binary")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(exe)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("mode = %v, want 0755", info.Mode().Perm())
		}
		if names := dirNames(t, filepath.Dir(exe)); len(names) != 1 {
			t.Fatalf("directory holds %v, want only the executable", names)
		}
	}
}

func TestApplyFailureLeavesExecutable(t *testing.T) {
	cases := map[string]func(rel *release){
		"checksum mismatch": func(rel *release) {
			rel.checksums = strings.Repeat("ab", 32) + "  " + archiveName(rel.tag) + "\n"
		},
		"missing checksum entry": func(rel *release) {
			rel.checksums = strings.Repeat("ab", 32) + "  lazyaz_0.36.0_other_arch.tar.gz\n"
		},
		"checksum entry for a longer name": func(rel *release) {
			rel.checksums = strings.Replace(rel.checksums, archiveName(rel.tag), "x"+archiveName(rel.tag), 1)
		},
		"archive without the binary": func(rel *release) {
			rel.archive = platformArchive(t, archiveFile{"README.md", []byte("readme")})
			sum := sha256.Sum256(rel.archive)
			rel.checksums = hex.EncodeToString(sum[:]) + "  " + archiveName(rel.tag) + "\n"
		},
		"archive is not an archive": func(rel *release) {
			rel.archive = []byte("<html>rate limited</html>")
			sum := sha256.Sum256(rel.archive)
			rel.checksums = hex.EncodeToString(sum[:]) + "  " + archiveName(rel.tag) + "\n"
		},
		"download not found": func(rel *release) {
			rel.archive = nil
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			rel := goodRelease(t, []byte("new binary"))
			breakIt(&rel)
			src, _ := serve(t, rel)
			exe := installedExe(t)

			if err := src.Apply(context.Background(), rel.tag, exe); err == nil {
				t.Fatal("Apply succeeded, want an error")
			}
			if got := readFile(t, exe); got != "old" {
				t.Fatalf("executable = %q, want it untouched", got)
			}
			if names := dirNames(t, filepath.Dir(exe)); len(names) != 1 {
				t.Fatalf("directory holds %v, want only the executable", names)
			}
		})
	}
}

func TestApplyRejectsInvalidTag(t *testing.T) {
	src, requests := serve(t, goodRelease(t, []byte("new binary")))
	exe := installedExe(t)

	for _, tag := range []string{"../x", "", "latest", "v0.36.0/../../evil"} {
		if err := src.Apply(context.Background(), tag, exe); err == nil {
			t.Fatalf("Apply(%q) succeeded, want an error", tag)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("made %d requests for invalid tags, want 0", n)
	}
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable = %q, want it untouched", got)
	}
}

func TestApplyUnwritableDirNamesIt(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory write permission is not enforced here")
	}
	src, _ := serve(t, goodRelease(t, []byte("new binary")))
	exe := installedExe(t)
	dir := filepath.Dir(exe)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })

	err := src.Apply(context.Background(), "v0.36.0", exe)
	if err == nil {
		t.Fatal("Apply succeeded, want an error")
	}
	if strings.Count(err.Error(), dir) != 1 || !strings.Contains(err.Error(), "install") {
		t.Fatalf("error = %q, want it to name %s once and the install command", err, dir)
	}
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable = %q, want it untouched", got)
	}
}

func TestExtractBinaryFromTarGzAndZip(t *testing.T) {
	files := []archiveFile{
		{"LICENSE", []byte("license")},
		{"lazyaz", []byte("unix binary")},
		{"lazyaz.exe", []byte("windows binary")},
	}
	got, err := extractTarGz(tarGz(t, files...), "lazyaz")
	if err != nil || string(got) != "unix binary" {
		t.Fatalf("extractTarGz = %q, %v; want %q", got, err, "unix binary")
	}
	got, err = extractZip(zipOf(t, files...), "lazyaz.exe")
	if err != nil || string(got) != "windows binary" {
		t.Fatalf("extractZip = %q, %v; want %q", got, err, "windows binary")
	}
	if _, err := extractTarGz(tarGz(t, files[:1]...), "lazyaz"); err == nil {
		t.Fatal("extractTarGz found a binary in an archive without one")
	}
	if _, err := extractZip(zipOf(t, files[:1]...), "lazyaz.exe"); err == nil {
		t.Fatal("extractZip found a binary in an archive without one")
	}
}

// A directory entry named like the binary must not be taken for it.
func TestExtractIgnoresNestedLookalikes(t *testing.T) {
	nested := []archiveFile{{"sub/lazyaz", []byte("nested")}}
	if _, err := extractTarGz(tarGz(t, nested...), "lazyaz"); err == nil {
		t.Fatal("extractTarGz took sub/lazyaz for the binary")
	}
	if _, err := extractZip(zipOf(t, nested...), "lazyaz"); err == nil {
		t.Fatal("extractZip took sub/lazyaz for the binary")
	}
}

func TestSwapAside(t *testing.T) {
	exe := installedExe(t)
	old := exe + ".old"
	// Left behind by an earlier update whose cleanup never ran.
	if err := os.WriteFile(old, []byte("stale"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := swapAside(exe, []byte("new binary")); err != nil {
		t.Fatalf("swapAside: %v", err)
	}
	if got := readFile(t, exe); got != "new binary" {
		t.Fatalf("executable = %q, want %q", got, "new binary")
	}
	if got := readFile(t, old); got != "old" {
		t.Fatalf(".old = %q, want the previous executable", got)
	}

	CleanupOld(exe)
	if names := dirNames(t, filepath.Dir(exe)); len(names) != 1 {
		t.Fatalf("after CleanupOld the directory holds %v, want only the executable", names)
	}
}

func TestSwapAsideUnwritableDirLeavesExecutable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory write permission is not enforced here")
	}
	exe := installedExe(t)
	dir := filepath.Dir(exe)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })

	if err := swapAside(exe, []byte("new binary")); err == nil {
		t.Fatal("swapAside succeeded in a read-only directory")
	}
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable = %q, want it untouched", got)
	}
}

func TestCleanupOldWithoutLeftoverIsQuiet(t *testing.T) {
	exe := installedExe(t)
	CleanupOld(exe)
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable = %q, want it untouched", got)
	}
}

func TestExecutablePathIsAbsolute(t *testing.T) {
	path, err := ExecutablePath()
	if err != nil {
		t.Fatalf("ExecutablePath: %v", err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("ExecutablePath = %q, want an absolute path", path)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("ExecutablePath = %q does not exist: %v", path, err)
	}
}

// Once the old binary has been moved aside, a failure to put the new one
// in its place must move the old one back.
func TestPlaceAsideRestoresExecutableWhenPlacingFails(t *testing.T) {
	exe := installedExe(t)
	missing := filepath.Join(filepath.Dir(exe), ".lazyaz-update-gone")

	if err := placeAside(exe, missing); err == nil {
		t.Fatal("placeAside succeeded with no staged binary")
	}
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable = %q, want the previous binary moved back", got)
	}
	if names := dirNames(t, filepath.Dir(exe)); len(names) != 1 {
		t.Fatalf("directory holds %v, want only the executable", names)
	}
}

// A leftover .old that cannot be removed is one another lazyaz is still
// running from. The swap must stop before touching anything and say so.
func TestSwapAsideBlockedByLeftoverInUse(t *testing.T) {
	exe := installedExe(t)
	old := exe + ".old"
	// A non-empty directory is the portable way to make the removal fail.
	if err := os.MkdirAll(filepath.Join(old, "held"), 0o755); err != nil {
		t.Fatal(err)
	}

	err := swapAside(exe, []byte("new binary"))
	if err == nil {
		t.Fatal("swapAside succeeded over a leftover it could not remove")
	}
	if !strings.Contains(err.Error(), old) || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("error = %q, want it to name %s as still running", err, old)
	}
	if strings.Contains(err.Error(), "install command") {
		t.Fatalf("error = %q, blames the install directory for a file in use", err)
	}
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable = %q, want it untouched", got)
	}
	if names := dirNames(t, filepath.Dir(exe)); len(names) != 2 {
		t.Fatalf("directory holds %v, want only the executable and the leftover", names)
	}
}
