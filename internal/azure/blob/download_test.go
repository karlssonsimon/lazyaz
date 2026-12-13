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
