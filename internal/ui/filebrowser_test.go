package ui

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/karlssonsimon/lazyaz/internal/keymap"
)

// fakeDirEntry implements os.DirEntry for test injection.
type fakeDirEntry struct {
	name  string
	isDir bool
}

func (f fakeDirEntry) Name() string { return f.name }
func (f fakeDirEntry) IsDir() bool  { return f.isDir }
func (f fakeDirEntry) Type() os.FileMode {
	if f.isDir {
		return os.ModeDir
	}
	return 0
}
func (f fakeDirEntry) Info() (os.FileInfo, error) { return fakeFileInfo{f}, nil }

type fakeFileInfo struct{ fakeDirEntry }

func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() os.FileMode  { return f.Type() }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) Sys() any           { return nil }

// mapDirReader is a test DirReader that returns predefined entries per path.
// Its keys use forward slashes on every system.
type mapDirReader struct {
	entries map[string][]os.DirEntry
}

func (r *mapDirReader) ReadDir(path string) ([]os.DirEntry, error) {
	if ents, ok := r.entries[filepath.ToSlash(path)]; ok {
		return ents, nil
	}
	return nil, os.ErrNotExist
}

func (r *mapDirReader) Stat(path string) (os.FileInfo, error) {
	if _, ok := r.entries[filepath.ToSlash(path)]; ok {
		return fakeFileInfo{fakeDirEntry{name: path, isDir: true}}, nil
	}
	return fakeFileInfo{fakeDirEntry{name: path, isDir: false}}, nil
}

func TestFileBrowserOpenPopulatesEntries(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/start": {
				fakeDirEntry{name: "b-dir", isDir: true},
				fakeDirEntry{name: "a-dir", isDir: true},
				fakeDirEntry{name: "readme.txt", isDir: false},
				fakeDirEntry{name: ".hidden", isDir: false},
			},
		},
	}
	var s FileBrowserState
	s.Open("/start", reader, keymap.Default())

	if s.Cwd() != "/start" {
		t.Fatalf("want cwd /start, got %q", s.Cwd())
	}
	if len(s.Entries()) != 4 {
		t.Fatalf("want 4 entries, got %d", len(s.Entries()))
	}
	// Sort order: dirs first (alpha), then files (alpha), hidden last.
	want := []string{"a-dir", "b-dir", "readme.txt", ".hidden"}
	for i, e := range s.Entries() {
		if e.Name() != want[i] {
			t.Fatalf("entry %d: want %q, got %q", i, want[i], e.Name())
		}
	}
}

func TestFileBrowserCursorJAndK(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a", isDir: false},
				fakeDirEntry{name: "b", isDir: false},
				fakeDirEntry{name: "c", isDir: false},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	if s.Cursor() != 0 {
		t.Fatalf("initial cursor: want 0, got %d", s.Cursor())
	}
	s.HandleKey("j")
	if s.Cursor() != 1 {
		t.Fatalf("after j: want 1, got %d", s.Cursor())
	}
	s.HandleKey("j")
	s.HandleKey("j") // should clamp at last index (2)
	if s.Cursor() != 2 {
		t.Fatalf("after 3×j: want 2, got %d", s.Cursor())
	}
	s.HandleKey("k")
	if s.Cursor() != 1 {
		t.Fatalf("after k: want 1, got %d", s.Cursor())
	}
}

func TestFileBrowserEnterDirectoryWithL(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/home":                        {fakeDirEntry{name: "docs", isDir: true}},
			filepath.Join("/home", "docs"): {fakeDirEntry{name: "readme.txt", isDir: false}},
		},
	}
	var s FileBrowserState
	s.Open("/home", reader, keymap.Default())
	s.HandleKey("l")
	want := filepath.Join("/home", "docs")
	if s.Cwd() != want {
		t.Fatalf("after l on dir: want cwd %q, got %q", want, s.Cwd())
	}
	if len(s.Entries()) != 1 || s.Entries()[0].Name() != "readme.txt" {
		t.Fatalf("after l on dir: want readme.txt in entries")
	}
}

func TestFileBrowserGoUpWithH(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/":     {fakeDirEntry{name: "home", isDir: true}},
			"/home": {fakeDirEntry{name: "readme.txt", isDir: false}},
		},
	}
	var s FileBrowserState
	s.Open("/home", reader, keymap.Default())
	s.HandleKey("h")
	if want := filepath.FromSlash("/"); s.Cwd() != want {
		t.Fatalf("after h: want cwd %q, got %q", want, s.Cwd())
	}
}

func TestFileBrowserSpaceTogglesMark(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a", isDir: false},
				fakeDirEntry{name: "b", isDir: false},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey(" ")
	marks := s.Marked()
	if len(marks) != 1 || filepath.Base(marks[0]) != "a" {
		t.Fatalf("after space on a: want [a], got %v", marks)
	}
	s.HandleKey(" ")
	if len(s.Marked()) != 0 {
		t.Fatalf("second space: want unmarked, got %v", s.Marked())
	}
}

func TestFileBrowserVisualLineMarksRange(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a", isDir: false},
				fakeDirEntry{name: "b", isDir: false},
				fakeDirEntry{name: "c", isDir: false},
				fakeDirEntry{name: "d", isDir: false},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	// Anchor at index 1 (b), move down to index 3 (d), commit.
	s.HandleKey("j") // cursor = 1 (b)
	s.HandleKey("v")
	s.HandleKey("j") // cursor = 2
	s.HandleKey("j") // cursor = 3
	s.HandleKey("v") // commit
	marks := s.Marked()
	if len(marks) != 3 {
		t.Fatalf("want 3 marks (b,c,d), got %d: %v", len(marks), marks)
	}
	want := []string{"b", "c", "d"}
	for i, m := range marks {
		if filepath.Base(m) != want[i] {
			t.Fatalf("mark %d: want %q, got %q", i, want[i], filepath.Base(m))
		}
	}
}

func TestFileBrowserConfirmWithMarksReturnsSelected(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a", isDir: false},
				fakeDirEntry{name: "b", isDir: false},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey(" ") // mark a
	res := s.HandleKey("enter")
	if res.Action != FBActionConfirm {
		t.Fatalf("want Confirm, got %v", res.Action)
	}
	if len(res.Selected) != 1 || filepath.Base(res.Selected[0]) != "a" {
		t.Fatalf("want [a], got %v", res.Selected)
	}
}

func TestFileBrowserEnterSubmitsWhenDirIsMarked(t *testing.T) {
	// Regression: marking a directory and pressing Enter used to navigate
	// into the dir instead of submitting. Marks should win over the dir-nav
	// convenience — l/right is the explicit navigation key.
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/start": {
				fakeDirEntry{name: "mydir", isDir: true},
				fakeDirEntry{name: "myfile.txt", isDir: false},
			},
			filepath.Join("/start", "mydir"): {fakeDirEntry{name: "inner.txt", isDir: false}},
		},
	}
	var s FileBrowserState
	s.Open("/start", reader, keymap.Default())
	s.HandleKey(" ") // cursor at 0 = "mydir"; mark the dir
	res := s.HandleKey("enter")
	if res.Action != FBActionConfirm {
		t.Fatalf("want Confirm with marked dir, got %v (cwd=%q)", res.Action, s.Cwd())
	}
	if s.Cwd() != "/start" {
		t.Fatalf("cwd should not change on submit, got %q", s.Cwd())
	}
	if len(res.Selected) != 1 || filepath.Base(res.Selected[0]) != "mydir" {
		t.Fatalf("want selected [mydir], got %v", res.Selected)
	}
}

func TestFileBrowserEnterOnDirWithoutMarksStillNavigates(t *testing.T) {
	// Convenience preserved: with no marks, Enter on a directory navigates in.
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/start":                       {fakeDirEntry{name: "sub", isDir: true}},
			filepath.Join("/start", "sub"): {fakeDirEntry{name: "inner.txt", isDir: false}},
		},
	}
	var s FileBrowserState
	s.Open("/start", reader, keymap.Default())
	res := s.HandleKey("enter")
	if res.Action != FBActionNone {
		t.Fatalf("want None (navigation), got %v", res.Action)
	}
	if s.Cwd() != filepath.Join("/start", "sub") {
		t.Fatalf("want cwd to descend into sub, got %q", s.Cwd())
	}
}

func TestFileBrowserEnterOnFileWithoutMarksSubmitsThatFile(t *testing.T) {
	// With no marks, Enter on a file submits just that file — no need
	// to space-mark a single selection first.
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {fakeDirEntry{name: "a", isDir: false}},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	res := s.HandleKey("enter")
	if res.Action != FBActionConfirm {
		t.Fatalf("want Confirm (cursor on file, no marks), got %v", res.Action)
	}
	if len(res.Selected) != 1 || filepath.Base(res.Selected[0]) != "a" {
		t.Fatalf("want selected [a], got %v", res.Selected)
	}
}

func TestFileBrowserEnterOnEmptyDirIsNoOp(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{"/x": {}},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	res := s.HandleKey("enter")
	if res.Action != FBActionNone {
		t.Fatalf("want None (empty dir, no marks), got %v", res.Action)
	}
}

func TestFileBrowserEscCancels(t *testing.T) {
	var s FileBrowserState
	s.Open("/", &mapDirReader{entries: map[string][]os.DirEntry{"/": nil}}, keymap.Default())
	res := s.HandleKey("esc")
	if res.Action != FBActionCancel {
		t.Fatalf("want Cancel, got %v", res.Action)
	}
}

func TestFileBrowserSlashOpensFilterAndTypingNarrowsList(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "alpha.txt", isDir: false},
				fakeDirEntry{name: "beta.txt", isDir: false},
				fakeDirEntry{name: "gamma.log", isDir: false},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("/")
	if !s.FilterInputOpen() {
		t.Fatalf("after /: want filter input open")
	}
	s.HandleKey("b")
	s.HandleKey("e")
	s.HandleKey("t")
	if q := s.FilterQuery(); q != "bet" {
		t.Fatalf("want query %q, got %q", "bet", q)
	}
	visible := s.VisibleEntries()
	if len(visible) != 1 || visible[0].Name() != "beta.txt" {
		t.Fatalf("want filtered to [beta.txt], got %v", namesOf(visible))
	}
}

func TestFileBrowserFilterEnterClosesInputKeepsQuery(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "alpha.txt", isDir: false},
				fakeDirEntry{name: "beta.txt", isDir: false},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("/")
	s.HandleKey("b")
	s.HandleKey("enter")
	if s.FilterInputOpen() {
		t.Fatalf("enter should close filter input")
	}
	if s.FilterQuery() != "b" {
		t.Fatalf("query should persist after enter, got %q", s.FilterQuery())
	}
	if len(s.VisibleEntries()) != 1 {
		t.Fatalf("want filtered view after closing input, got %d", len(s.VisibleEntries()))
	}
}

func TestFileBrowserFilterEscapeClearsAndEscapeAgainCancels(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {fakeDirEntry{name: "alpha", isDir: false}},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("/")
	s.HandleKey("a")
	// First esc closes the input AND clears the query (single press).
	res := s.HandleKey("esc")
	if res.Action != FBActionNone {
		t.Fatalf("first esc (in filter input): want None, got %v", res.Action)
	}
	if s.FilterInputOpen() || s.FilterQuery() != "" {
		t.Fatalf("filter should be fully cleared after esc")
	}
	// Next esc cancels the browser.
	res = s.HandleKey("esc")
	if res.Action != FBActionCancel {
		t.Fatalf("second esc: want Cancel, got %v", res.Action)
	}
}

func TestFileBrowserFilterBackspaceRemovesChar(t *testing.T) {
	reader := &mapDirReader{entries: map[string][]os.DirEntry{"/x": {fakeDirEntry{name: "a"}}}}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("/")
	s.HandleKey("a")
	s.HandleKey("b")
	s.HandleKey("backspace")
	if s.FilterQuery() != "a" {
		t.Fatalf("after backspace: want 'a', got %q", s.FilterQuery())
	}
}

func TestFileBrowserFilterSurvivesAcrossEnterExitButClearsOnDirChange(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/root": {
				fakeDirEntry{name: "sub", isDir: true},
				fakeDirEntry{name: "other", isDir: false},
			},
			filepath.Join("/root", "sub"): {fakeDirEntry{name: "inner", isDir: false}},
		},
	}
	var s FileBrowserState
	s.Open("/root", reader, keymap.Default())
	s.HandleKey("/")
	s.HandleKey("s")
	s.HandleKey("enter") // closes input, filter stays
	if s.FilterQuery() != "s" {
		t.Fatalf("want query 's' after enter, got %q", s.FilterQuery())
	}
	// Move cursor to the only visible (sub) and descend.
	s.HandleKey("l")
	if s.Cwd() != filepath.Join("/root", "sub") {
		t.Fatalf("want cwd %q, got %q", filepath.Join("/root", "sub"), s.Cwd())
	}
	if s.FilterQuery() != "" {
		t.Fatalf("filter should clear on directory change, got %q", s.FilterQuery())
	}
}

func TestFileBrowserMarkOperatesOnFilteredView(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "alpha.txt"},
				fakeDirEntry{name: "beta.txt"},
				fakeDirEntry{name: "gamma.txt"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("/")
	s.HandleKey("b")
	s.HandleKey("enter") // close input; "beta.txt" is the only visible
	s.HandleKey(" ")     // mark it
	marks := s.Marked()
	if len(marks) != 1 || filepath.Base(marks[0]) != "beta.txt" {
		t.Fatalf("want [beta.txt] marked, got %v", marks)
	}
}

func TestFileBrowserVisualOSwapsAnchor(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
				fakeDirEntry{name: "c"},
				fakeDirEntry{name: "d"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("j") // cursor = 1
	s.HandleKey("v") // anchor = 1, visual on
	s.HandleKey("j") // cursor = 2
	s.HandleKey("j") // cursor = 3
	// anchor=1, cursor=3. After 'o': anchor=3, cursor=1.
	s.HandleKey("o")
	if s.Cursor() != 1 || s.anchor != 3 {
		t.Fatalf("after o: want cursor=1 anchor=3, got cursor=%d anchor=%d", s.Cursor(), s.anchor)
	}
	// Extending up from the swapped cursor should grow downward (toward 0).
	s.HandleKey("k") // cursor = 0
	s.HandleKey("v") // commit; range = [0..3] = a,b,c,d
	marks := s.Marked()
	if len(marks) != 4 {
		t.Fatalf("after o + k + commit: want 4 marks (a,b,c,d), got %d: %v", len(marks), marks)
	}
}

func TestFileBrowserVisualOOutsideVisualIsNoOp(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("j")
	s.HandleKey("o")
	if s.Cursor() != 1 {
		t.Fatalf("o outside visual should be a no-op, cursor moved to %d", s.Cursor())
	}
}

func TestFileBrowserHalfPageDown(t *testing.T) {
	ents := make([]os.DirEntry, 30)
	for i := range ents {
		ents[i] = fakeDirEntry{name: "f" + string(rune('a'+i%26)) + string(rune('0'+i%10))}
	}
	reader := &mapDirReader{entries: map[string][]os.DirEntry{"/x": ents}}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("ctrl+d")
	if s.Cursor() != 9 {
		t.Fatalf("ctrl+d should move +9 (halfPageStep), got cursor %d", s.Cursor())
	}
	s.HandleKey("ctrl+d")
	if s.Cursor() != 18 {
		t.Fatalf("second ctrl+d should be at 18, got %d", s.Cursor())
	}
	s.HandleKey("ctrl+u")
	if s.Cursor() != 9 {
		t.Fatalf("ctrl+u should move -9, got %d", s.Cursor())
	}
}

func TestFileBrowserHalfPageClampsAtBounds(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
				fakeDirEntry{name: "c"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("ctrl+d")
	if s.Cursor() != 2 {
		t.Fatalf("ctrl+d on 3-item list should clamp at 2, got %d", s.Cursor())
	}
	s.HandleKey("ctrl+u")
	if s.Cursor() != 0 {
		t.Fatalf("ctrl+u from 2 should clamp at 0, got %d", s.Cursor())
	}
}

func TestFileBrowserGGJumpsToTop(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
				fakeDirEntry{name: "c"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("j")
	s.HandleKey("j")
	if s.Cursor() != 2 {
		t.Fatalf("setup: want cursor 2, got %d", s.Cursor())
	}
	s.HandleKey("g")
	if s.Cursor() != 2 {
		t.Fatalf("first g should be silent, got cursor %d", s.Cursor())
	}
	s.HandleKey("g")
	if s.Cursor() != 0 {
		t.Fatalf("second g should jump to top, got %d", s.Cursor())
	}
}

func TestFileBrowserCapitalGJumpsToBottom(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
				fakeDirEntry{name: "c"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("G")
	if s.Cursor() != 2 {
		t.Fatalf("G should jump to last (2), got %d", s.Cursor())
	}
}

func TestFileBrowserGPrimeResetsOnUnrelatedKey(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
				fakeDirEntry{name: "c"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("j") // cursor = 1
	s.HandleKey("g") // primes
	s.HandleKey("j") // unrelated key resets prime AND moves cursor
	if s.Cursor() != 2 {
		t.Fatalf("after primed g + j: want cursor 2, got %d", s.Cursor())
	}
	s.HandleKey("g") // should NOT jump — prime was reset
	if s.Cursor() != 2 {
		t.Fatalf("g after reset should stay at 2, got %d", s.Cursor())
	}
}

func TestFileBrowserUsesProvidedKeymap(t *testing.T) {
	// Custom keymap: 'X' moves cursor down instead of 'j'.
	km := keymap.Default()
	km.CursorDown = keymap.New("X")
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, km)
	s.HandleKey("X")
	if s.Cursor() != 1 {
		t.Fatalf("custom CursorDown=X should have moved cursor to 1, got %d", s.Cursor())
	}
	// And 'j' should no longer move because it's not bound.
	s.HandleKey("j")
	if s.Cursor() != 1 {
		t.Fatalf("'j' should be inert under custom keymap, got cursor %d", s.Cursor())
	}
}

func namesOf(entries []os.DirEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}
	return out
}

// pasteTree builds root/docs/{a.txt,my file.txt,sub/} on real disk and
// returns a browser opened at root.
func pasteTree(t *testing.T) (root string, s *FileBrowserState) {
	t.Helper()
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "my file.txt"} {
		if err := os.WriteFile(filepath.Join(root, "docs", name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s = &FileBrowserState{}
	s.Open(root, OSDirReader{}, keymap.Default())
	return root, s
}

func focusedName(s *FileBrowserState) string {
	v := s.VisibleEntries()
	if len(v) == 0 {
		return ""
	}
	return v[s.Cursor()].Name()
}

func TestFileBrowserPasteNavigatesToPath(t *testing.T) {
	root, _ := pasteTree(t)
	docs := filepath.Join(root, "docs")
	// The home directory comes from USERPROFILE on Windows, HOME elsewhere.
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)

	// A URL path starts with a slash, also in front of a drive letter.
	docsURL := "file:///" + strings.TrimPrefix(filepath.ToSlash(docs), "/")

	cases := []struct {
		name, paste, wantCwd, wantFocus string
	}{
		{"directory", docs, docs, "sub"},
		{"trailing newline", docs + "\n", docs, "sub"},
		{"file focuses it", filepath.Join(docs, "a.txt"), docs, "a.txt"},
		{"single quoted", "'" + filepath.Join(docs, "my file.txt") + "'", docs, "my file.txt"},
		{"double quoted", `"` + docs + `"`, docs, "sub"},
		{"escaped space", filepath.Join(docs, `my\ file.txt`), docs, "my file.txt"},
		{"file url", docsURL + "/my%20file.txt", docs, "my file.txt"},
		{"tilde", "~/docs", docs, "sub"},
		{"relative", "docs/sub", filepath.Join(docs, "sub"), ""},
		{"first of several lines", docs + "\n" + root + "\n", docs, "sub"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "escaped space" && runtime.GOOS == "windows" {
				t.Skip("backslash separates directories on Windows")
			}
			s := &FileBrowserState{}
			s.Open(root, OSDirReader{}, keymap.Default())
			s.Paste(tc.paste)
			if s.Cwd() != tc.wantCwd {
				t.Fatalf("cwd = %q, want %q", s.Cwd(), tc.wantCwd)
			}
			if got := focusedName(s); got != tc.wantFocus {
				t.Fatalf("focused = %q, want %q", got, tc.wantFocus)
			}
		})
	}
}

func TestFileBrowserPasteUnknownPathStaysAndSaysSo(t *testing.T) {
	root, s := pasteTree(t)
	s.Paste(filepath.Join(root, "nope"))
	if s.Cwd() != root {
		t.Fatalf("cwd = %q, want unchanged %q", s.Cwd(), root)
	}
	// The header wraps on long paths, so compare with whitespace collapsed.
	render := func() string {
		return strings.Join(strings.Fields(RenderFileBrowser(*s, Styles{}, 120, 40, "")), " ")
	}
	if view := render(); !strings.Contains(view, "no such path") {
		t.Fatalf("view does not report the bad path:\n%s", view)
	}
	s.HandleKey("j")
	if strings.Contains(render(), "no such path") {
		t.Fatal("notice still shown after the next key press")
	}
}

func TestFileBrowserPasteKeepsMarksAndDropsFilter(t *testing.T) {
	root, s := pasteTree(t)
	docs := filepath.Join(root, "docs")
	s.Paste(docs)
	s.HandleKey("j") // a.txt
	s.HandleKey(" ")
	for _, k := range []string{"/", "s", "u", "enter"} {
		s.HandleKey(k)
	}
	s.Paste(root)
	if s.FilterQuery() != "" {
		t.Fatalf("filter = %q, want cleared", s.FilterQuery())
	}
	if got := s.Marked(); len(got) != 1 || got[0] != filepath.Join(docs, "a.txt") {
		t.Fatalf("marked = %v, want a.txt kept", got)
	}
}

func TestFileBrowserPasteWhileFilteringTypesIntoFilter(t *testing.T) {
	root, s := pasteTree(t)
	s.HandleKey("/")
	s.Paste("doc\n")
	if s.Cwd() != root || s.FilterQuery() != "doc" {
		t.Fatalf("cwd = %q filter = %q, want %q and \"doc\"", s.Cwd(), s.FilterQuery(), root)
	}
	s.HandleKey("backspace")
	if s.FilterQuery() != "do" {
		t.Fatalf("filter after backspace = %q, want \"do\"", s.FilterQuery())
	}
}

// A filter that is cleared by leaving the directory must not leave its caret
// behind: the next filter starts empty, so its caret starts at 0.
func TestFileBrowserFilterEditsCleanlyAfterDirChangeClearedIt(t *testing.T) {
	sub := filepath.Join("/root", "sub")
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/root": {fakeDirEntry{name: "sub", isDir: true}},
			sub:     {fakeDirEntry{name: "inner", isDir: false}},
		},
	}
	leave := map[string]func(s *FileBrowserState){
		"descend with l":     func(s *FileBrowserState) { s.HandleKey("l") },
		"descend with enter": func(s *FileBrowserState) { s.HandleKey("enter") },
		"go up with h":       func(s *FileBrowserState) { s.HandleKey("l"); s.HandleKey("h") },
		"esc peels filter":   func(s *FileBrowserState) { s.HandleKey("esc") },
	}
	for name, clearFilter := range leave {
		t.Run(name, func(t *testing.T) {
			var s FileBrowserState
			s.Open("/root", reader, keymap.Default())
			for _, k := range []string{"/", "s", "u", "b", "enter"} {
				s.HandleKey(k)
			}
			clearFilter(&s)
			if s.FilterQuery() != "" {
				t.Fatalf("setup: filter should be cleared, got %q", s.FilterQuery())
			}

			for _, k := range []string{"/", "i", "n", "backspace"} {
				s.HandleKey(k)
			}
			if s.FilterQuery() != "i" {
				t.Fatalf("want query %q after typing 'in' and backspace, got %q", "i", s.FilterQuery())
			}
		})
	}
}

func baseNames(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = filepath.Base(p)
	}
	return out
}

func TestFileBrowserEnterSubmitsOpenVisualRange(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
				fakeDirEntry{name: "c"},
				fakeDirEntry{name: "d"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("v")
	s.HandleKey("j")
	s.HandleKey("j")
	res := s.HandleKey("enter")
	if res.Action != FBActionConfirm {
		t.Fatalf("want Confirm, got %v", res.Action)
	}
	if got := baseNames(res.Selected); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("want [a b c], got %v", got)
	}
}

func TestFileBrowserEnterSubmitsMarksAndOpenVisualRange(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
				fakeDirEntry{name: "c"},
				fakeDirEntry{name: "d"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey(" ") // mark a
	s.HandleKey("j")
	s.HandleKey("j")
	s.HandleKey("v") // range starts at c
	s.HandleKey("j")
	res := s.HandleKey("enter")
	if got := baseNames(res.Selected); !slices.Equal(got, []string{"a", "c", "d"}) {
		t.Fatalf("want [a c d], got %v", got)
	}
}

func TestFileBrowserChangingDirectoryEndsVisualRange(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "sub", isDir: true},
				fakeDirEntry{name: "a"},
			},
			"/x/sub": {
				fakeDirEntry{name: "p"},
				fakeDirEntry{name: "q"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("v")
	s.HandleKey("l") // into sub
	s.HandleKey("j")
	res := s.HandleKey("enter")
	if got := baseNames(res.Selected); !slices.Equal(got, []string{"q"}) {
		t.Fatalf("want [q], got %v", got)
	}
}

func TestFileBrowserRendersMarksAsBarsAndCountsThem(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "a"},
				fakeDirEntry{name: "b"},
				fakeDirEntry{name: "c"},
				fakeDirEntry{name: "d"},
			},
		},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey(" ") // mark a
	s.HandleKey("j")
	s.HandleKey("j")
	s.HandleKey("v") // range over c and d
	s.HandleKey("j")

	out := ansi.Strip(RenderFileBrowser(s, Styles{}, 120, 40, ""))
	if !strings.Contains(out, "SELECT FILES (1 MARKED)") {
		t.Fatalf("title does not count the marks:\n%s", out)
	}
	for _, name := range []string{"a", "c", "d"} {
		if !strings.Contains(out, "▌ "+name) {
			t.Fatalf("%s has no bar:\n%s", name, out)
		}
	}
	if strings.Contains(out, "▌ b") {
		t.Fatalf("b is neither marked nor in the range but has a bar:\n%s", out)
	}
}

func TestFileBrowserFilteringKeepsTheVisualRangeThatWasOnScreen(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{
			"/x": {
				fakeDirEntry{name: "apple"},
				fakeDirEntry{name: "berry"},
				fakeDirEntry{name: "cherry"},
				fakeDirEntry{name: "date"},
			},
		},
	}

	// Opening the filter with a range open marks that range.
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("j")
	s.HandleKey("v")
	s.HandleKey("j") // range over berry and cherry
	s.HandleKey("/")
	s.HandleKey("d") // only date is listed now
	s.HandleKey("enter")
	res := s.HandleKey("enter")
	if got := baseNames(res.Selected); !slices.Equal(got, []string{"berry", "cherry"}) {
		t.Fatalf("want [berry cherry], got %v", got)
	}

	// So does clearing a filter the range was made under.
	s.Open("/x", reader, keymap.Default())
	s.HandleKey("/")
	s.HandleKey("r")
	s.HandleKey("r") // berry and cherry are listed
	s.HandleKey("enter")
	s.HandleKey("v")
	s.HandleKey("j")
	s.HandleKey("esc") // back to the full listing
	res = s.HandleKey("enter")
	if got := baseNames(res.Selected); !slices.Equal(got, []string{"berry", "cherry"}) {
		t.Fatalf("want [berry cherry], got %v", got)
	}
}

func TestFileBrowserFooterListsTheKeysThatWork(t *testing.T) {
	reader := &mapDirReader{
		entries: map[string][]os.DirEntry{"/x": {fakeDirEntry{name: "a"}}},
	}
	var s FileBrowserState
	s.Open("/x", reader, keymap.Default())
	render := func(width int) string {
		return ansi.Strip(RenderFileBrowser(s, Styles{}, width, 40, ""))
	}

	// One row, even in an 80-column terminal.
	want := "h/l dir  space mark  v range  / filter  enter select  esc close"
	if out := render(80); !strings.Contains(out, want) {
		t.Fatalf("footer is not %q on one row:\n%s", want, out)
	}
	if out := render(120); !strings.Contains(out, "/x") {
		t.Fatalf("header does not show the directory as written:\n%s", out)
	}

	s.HandleKey("/")
	out := render(120)
	if !strings.Contains(out, "enter apply  esc clear") || strings.Contains(out, "mark") {
		t.Fatalf("footer while typing a filter should list only its own keys:\n%s", out)
	}
}

func TestTruncateMiddleKeepsCharactersWhole(t *testing.T) {
	got := truncateMiddle("/hem/åäö/överföringar/räkningar", 12)
	if !utf8.ValidString(got) || len([]rune(got)) != 12 {
		t.Fatalf("got %q", got)
	}
}
