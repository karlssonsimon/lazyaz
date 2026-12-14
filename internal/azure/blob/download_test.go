package blob

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSaveDownloadReplacesOnlyOnSuccess(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, tc := range []struct {
		value string
		err   error
		want  string
	}{
		{"original", nil, "original"},
		{"partial", context.Canceled, "original"},
		{"replacement", nil, "replacement"},
	} {
		err := saveDownload(root, "file", func(f *os.File) error {
			if _, err := f.WriteString(tc.value); err != nil {
				return err
			}
			return tc.err
		})
		if !errors.Is(err, tc.err) {
			t.Fatalf("save: %v", err)
		}
		data, err := root.ReadFile("file")
		if err != nil || string(data) != tc.want {
			t.Fatalf("got %q, %v", data, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("unexpected files: %v, %v", entries, err)
		}
	}
}

func TestSaveDownloadRejectsExternalDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "outside")); err != nil {
		t.Skip(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	err = saveDownload(root, "outside/file", func(*os.File) error { t.Fatal("opened file outside download root"); return nil })
	if err == nil {
		t.Fatal("accepted external directory")
	}
}

// A download gets the permissions of any other file the user creates,
// so the comparison file picks up the same umask.
func TestSaveDownloadUsesDefaultPermissions(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	plain, err := os.Create(filepath.Join(dir, "plain"))
	if err != nil {
		t.Fatal(err)
	}
	plain.Close()
	if err := saveDownload(root, "file", func(*os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}
	want, err := root.Stat("plain")
	if err != nil {
		t.Fatal(err)
	}
	got, err := root.Stat("file")
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode().Perm() != want.Mode().Perm() {
		t.Fatalf("download mode %v, want %v", got.Mode().Perm(), want.Mode().Perm())
	}
}
