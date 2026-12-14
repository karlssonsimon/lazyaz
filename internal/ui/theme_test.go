package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFallbackScheme(t *testing.T) {
	s := FallbackScheme()
	if s.Name != "fallback" {
		t.Fatalf("expected name=fallback, got %s", s.Name)
	}
	if s.Base0D == "" {
		t.Fatal("expected Base0D to be non-empty")
	}
}

func TestEnsureStockThemes_WritesWhenMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "themes")
	ensureStockThemes(dir)

	for _, name := range []string{"bamboo.yaml", "default-dark.yaml", "rose-pine.yaml", "dracula.yaml"} {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected stock theme %s to be written, got err: %v", name, err)
		}
	}
}

func TestEnsureStockThemes_OverwritesStockFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "themes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	old := []byte("name: dracula\nui_colors:\n  accent: \"#old\"\n")
	if err := os.WriteFile(filepath.Join(dir, "dracula.yaml"), old, 0o644); err != nil {
		t.Fatal(err)
	}

	ensureStockThemes(dir)

	data, err := os.ReadFile(filepath.Join(dir, "dracula.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == string(old) {
		t.Fatal("expected stock theme to be overwritten with new format")
	}
	if !strings.Contains(string(data), "base16") {
		t.Fatal("expected overwritten file to contain base16 format")
	}
}

func TestEnsureStockThemes_DoesNotTouchUserFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "themes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	custom := []byte("system: base16\nname: my-custom\npalette:\n  base0D: \"abcdef\"\n")
	if err := os.WriteFile(filepath.Join(dir, "my-custom.yaml"), custom, 0o644); err != nil {
		t.Fatal(err)
	}

	ensureStockThemes(dir)

	data, err := os.ReadFile(filepath.Join(dir, "my-custom.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(custom) {
		t.Fatal("expected user theme file to be untouched")
	}
}

func TestLoadConfig_MissingFile(t *testing.T) {
	cfg := loadConfigFromDir(t.TempDir())
	if cfg.ThemeName != "Default Dark" {
		t.Fatalf("expected theme=Default Dark, got %s", cfg.ThemeName)
	}
	if len(cfg.Schemes) < 100 {
		t.Fatalf("expected many schemes (auto-created from embedded), got %d", len(cfg.Schemes))
	}
}

func TestLoadConfig_ThemeName(t *testing.T) {
	dir := t.TempDir()
	data := []byte(`{"theme": "Rose Pine"}`)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := loadConfigFromDir(dir)
	if cfg.ThemeName != "Rose Pine" {
		t.Fatalf("expected theme=Rose Pine, got %s", cfg.ThemeName)
	}

	active := cfg.ActiveScheme()
	if active.Name != "Rose Pine" {
		t.Fatalf("expected active scheme=Rose Pine, got %s", active.Name)
	}
	if active.Base0B == "" {
		t.Fatal("expected Base0B to be non-empty")
	}
}

func TestLoadConfig_DefaultsWhenConfigMissing(t *testing.T) {
	dir := t.TempDir()

	cfg := loadConfigFromDir(dir)
	if cfg.ThemeName != "Default Dark" {
		t.Fatalf("expected theme=Default Dark, got %s", cfg.ThemeName)
	}
	if len(cfg.Schemes) == 0 {
		t.Fatal("expected schemes to be populated from stock themes")
	}
}

func TestActiveScheme_FallbackToFirst(t *testing.T) {
	fb := FallbackScheme()
	cfg := Config{ThemeName: "nonexistent", Schemes: []Scheme{fb}}
	active := cfg.ActiveScheme()
	if active.Name != "fallback" {
		t.Fatalf("expected fallback to first scheme, got %s", active.Name)
	}
}

func TestNewStyles_ProducesSyntax(t *testing.T) {
	s := FallbackScheme()
	styles := NewStyles(s)

	rendered := styles.Syntax.HighlightJSON(`{"key":"value"}`)
	if rendered == "" {
		t.Fatal("expected non-empty rendered output")
	}
}

func TestLoadConfig_CustomBase16Scheme(t *testing.T) {
	dir := t.TempDir()
	themesDir := filepath.Join(dir, "themes")
	if err := os.MkdirAll(themesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	custom := []byte(`system: "base16"
name: "My Custom"
palette:
  base00: "111111"
  base01: "222222"
  base02: "333333"
  base03: "444444"
  base04: "555555"
  base05: "666666"
  base06: "777777"
  base07: "888888"
  base08: "990000"
  base09: "009900"
  base0A: "000099"
  base0B: "999900"
  base0C: "009999"
  base0D: "990099"
  base0E: "999999"
  base0F: "000000"
`)
	if err := os.WriteFile(filepath.Join(themesDir, "mycustom.yaml"), custom, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"theme": "My Custom"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := loadConfigFromDir(dir)
	if len(cfg.Schemes) < 100 {
		t.Fatalf("expected many schemes (stock + 1 custom), got %d", len(cfg.Schemes))
	}

	active := cfg.ActiveScheme()
	if active.Name != "My Custom" {
		t.Fatalf("expected active scheme=My Custom, got %s", active.Name)
	}
	if active.Base08 != "990000" {
		t.Fatalf("expected base08=990000, got %s", active.Base08)
	}
}

type testKey string

func (k testKey) Matches(key string) bool { return string(k) == key }

func testBindings() ThemeKeyBindings {
	return ThemeKeyBindings{
		Up:     testKey("up"),
		Down:   testKey("down"),
		Apply:  testKey("enter"),
		Cancel: testKey("esc"),
	}
}

func TestHandleKey(t *testing.T) {
	schemes := []Scheme{
		{Name: "alpha"},
		{Name: "beta"},
		{Name: "gamma"},
	}

	tests := []struct {
		name       string
		setup      func() ThemeOverlayState
		key        string
		schemes    []Scheme
		wantReturn bool
		check      func(t *testing.T, s ThemeOverlayState)
	}{
		{
			name: "up from middle moves cursor up",
			setup: func() ThemeOverlayState {
				s := ThemeOverlayState{Active: true, CursorIdx: 1}
				s.refilter(schemes)
				return s
			},
			key:        "up",
			schemes:    schemes,
			wantReturn: false,
			check: func(t *testing.T, s ThemeOverlayState) {
				if s.CursorIdx != 0 {
					t.Fatalf("expected CursorIdx=0, got %d", s.CursorIdx)
				}
			},
		},
		{
			name: "down at bottom stays at last",
			setup: func() ThemeOverlayState {
				s := ThemeOverlayState{Active: true, CursorIdx: 2}
				s.refilter(schemes)
				return s
			},
			key:        "down",
			schemes:    schemes,
			wantReturn: false,
			check: func(t *testing.T, s ThemeOverlayState) {
				if s.CursorIdx != 2 {
					t.Fatalf("expected CursorIdx=2, got %d", s.CursorIdx)
				}
			},
		},
		{
			name: "apply sets active index and returns true",
			setup: func() ThemeOverlayState {
				s := ThemeOverlayState{Active: true, CursorIdx: 2, ActiveThemeIdx: 0}
				s.refilter(schemes)
				return s
			},
			key:        "enter",
			schemes:    schemes,
			wantReturn: true,
			check: func(t *testing.T, s ThemeOverlayState) {
				if s.ActiveThemeIdx != 2 {
					t.Fatalf("expected ActiveThemeIdx=2, got %d", s.ActiveThemeIdx)
				}
				if s.Active {
					t.Fatal("expected Active=false after apply")
				}
			},
		},
		{
			name: "cancel deactivates overlay",
			setup: func() ThemeOverlayState {
				s := ThemeOverlayState{Active: true, CursorIdx: 1}
				s.refilter(schemes)
				return s
			},
			key:        "esc",
			schemes:    schemes,
			wantReturn: false,
			check: func(t *testing.T, s ThemeOverlayState) {
				if s.Active {
					t.Fatal("expected Active=false after cancel")
				}
			},
		},
		{
			name: "empty schemes does not panic",
			setup: func() ThemeOverlayState {
				return ThemeOverlayState{Active: true, CursorIdx: 0}
			},
			key:        "down",
			schemes:    nil,
			wantReturn: false,
			check: func(t *testing.T, s ThemeOverlayState) {
				if s.Active {
					t.Fatal("expected Active=false with empty schemes")
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.setup()
			got := s.HandleKey(tc.key, testBindings(), tc.schemes)
			if got != tc.wantReturn {
				t.Fatalf("expected HandleKey return=%v, got %v", tc.wantReturn, got)
			}
			tc.check(t, s)
		})
	}
}

func TestLoadConfigReadsPIMDefaultDuration(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"pim":{"default_duration":"2h"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadConfigFromDir(dir).PIM.DefaultDuration; got != "2h" {
		t.Fatalf("PIM.DefaultDuration = %q, want 2h", got)
	}
}

func TestLoadConfigPIMAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadConfigFromDir(dir).PIM.DefaultDuration; got != "" {
		t.Fatalf("PIM.DefaultDuration = %q, want empty", got)
	}
}

func TestLoadConfigUpdateCheck(t *testing.T) {
	cases := []struct {
		name, json string
		want       bool
	}{
		{"absent means on", `{"theme": "Default Dark"}`, true},
		{"explicit true", `{"update_check": true}`, true},
		{"explicit false", `{"update_check": false}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(tc.json), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := loadConfigFromDir(dir).UpdateCheckEnabled(); got != tc.want {
				t.Fatalf("UpdateCheckEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
	if !loadConfigFromDir(t.TempDir()).UpdateCheckEnabled() {
		t.Fatal("UpdateCheckEnabled() = false without a config file, want true")
	}
}

// config.json also holds keymaps, bindings and PIM settings. A file the
// user left half-edited must survive a theme change untouched.
func TestSaveThemeNameKeepsUnreadableConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	broken := `{"keymap": "mine", "bindings": {"quit": ["q"],}}`
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	saveThemeNameToFile(path, "Nord")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != broken {
		t.Fatalf("config rewritten to %q, %v", data, err)
	}
}

func TestSaveThemeNameKeepsOtherSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"keymap": "mine", "theme": "Old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	saveThemeNameToFile(path, "Nord")
	var cfg map[string]any
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &cfg) != nil {
		t.Fatalf("read config: %q, %v", data, err)
	}
	if cfg["keymap"] != "mine" || cfg["theme"] != "Nord" {
		t.Fatalf("got %v", cfg)
	}
}

func TestSaveThemeNameCreatesMissingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lazyaz", "config.json")
	saveThemeNameToFile(path, "Nord")
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `"theme": "Nord"`) {
		t.Fatalf("got %q, %v", data, err)
	}
}

func TestLoadConfigReadsEverySetting(t *testing.T) {
	dir := t.TempDir()
	settings := `{"scrolloff": 7, "search_scan_limit_mb": 1, "yank_limit_mb": 2, "format_limit_mb": 3, "download_dir": "/tmp/x"}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfigFromDir(dir)
	if cfg.ScrolloffValue() != 7 || cfg.SearchScanLimitBytes() != 1<<20 || cfg.YankLimitBytes() != 2<<20 || cfg.FormatLimitBytes() != 3<<20 {
		t.Fatalf("settings ignored: %+v", cfg)
	}
	if cfg.DownloadDir != "/tmp/x" || cfg.ThemeName != "Default Dark" || len(cfg.Warnings) != 0 {
		t.Fatalf("got %q, %q, %v", cfg.DownloadDir, cfg.ThemeName, cfg.Warnings)
	}
}

func TestLoadConfigWarnsAboutBrokenFile(t *testing.T) {
	for _, tc := range []struct{ json, want string }{
		{"{\n  \"theme\": \"Nord\",\n}", "config.json line 3"},
		{"{\n  \"theme\": \"Nord\",\n  \"scrolloff\": \"three\"\n}", "scrolloff"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(tc.json), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := loadConfigFromDir(dir)
		if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], tc.want) {
			t.Fatalf("warnings %q, want one mentioning %q", cfg.Warnings, tc.want)
		}
	}
	if warnings := loadConfigFromDir(t.TempDir()).Warnings; len(warnings) != 0 {
		t.Fatalf("missing config warned: %q", warnings)
	}
}

// One wrong value must not throw away the settings around it.
func TestLoadConfigKeepsValidSettingsBesideBadOne(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"scrolloff": "three", "download_dir": "/tmp/x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfigFromDir(dir)
	if cfg.DownloadDir != "/tmp/x" || cfg.ScrolloffValue() != DefaultScrolloff {
		t.Fatalf("got %q, %d", cfg.DownloadDir, cfg.ScrolloffValue())
	}
}

func configWarnings(t *testing.T, config string) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	return loadConfigFromDir(dir).Warnings
}

func TestLoadConfigWarnsAboutUnknownNames(t *testing.T) {
	for _, tc := range []struct{ config, want string }{
		{`{"them": "Nord"}`, `"them" is not a setting`},
		{`{"theme": "No Such Theme"}`, `Theme "No Such Theme" not found`},
	} {
		warnings := configWarnings(t, tc.config)
		if len(warnings) != 1 || !strings.Contains(warnings[0], tc.want) {
			t.Fatalf("%s: warnings %q, want one mentioning %q", tc.config, warnings, tc.want)
		}
	}
}

// The keymap loader reads its own two settings from the same file.
func TestLoadConfigAcceptsEveryDocumentedSetting(t *testing.T) {
	config := `{"theme": "Default Dark", "download_dir": "~/x", "tabs": [], "nerdfonts": true, "scrolloff": 1,
		"search_scan_limit_mb": 1, "yank_limit_mb": 1, "format_limit_mb": 1, "pim": {}, "update_check": true,
		"keymap": "default", "bindings": {}}`
	if warnings := configWarnings(t, config); len(warnings) != 0 {
		t.Fatalf("warned: %q", warnings)
	}
}
