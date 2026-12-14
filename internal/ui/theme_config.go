package ui

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/karlssonsimon/lazyaz/internal/keymap"
	"gopkg.in/yaml.v3"
)

//go:embed themes/*.yaml
var stockThemesFS embed.FS

// ConfigDir returns the shared configuration directory.
func ConfigDir() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "lazyaz")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "lazyaz")
}

// LoadConfig loads the shared configuration and all available Base16 schemes.
func LoadConfig() Config {
	dir := ConfigDir()
	if dir == "" {
		fb := FallbackScheme()
		return Config{ThemeName: fb.Name, Schemes: []Scheme{fb}}
	}
	return loadConfigFromDir(dir)
}

const defaultThemeName = "Default Dark"

func loadConfigFromDir(dir string) Config {
	cfg := Config{
		ThemeName: defaultThemeName,
	}

	cfgFile := filepath.Join(dir, "config.json")
	data, err := os.ReadFile(cfgFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		cfg.Warnings = append(cfg.Warnings, "config.json could not be read: "+err.Error()+". Using default settings.")
	}
	if err == nil {
		readSettings(&cfg, data)
	}

	// Ensure stock themes are present.
	themesDir := filepath.Join(dir, "themes")
	ensureStockThemes(themesDir)

	// Load all Base16 scheme files.
	cfg.Schemes = loadSchemes(themesDir)

	// Merge missing fields against the fallback.
	fb := FallbackScheme()
	for i := range cfg.Schemes {
		mergeSchemeDefaults(&fb, &cfg.Schemes[i])
	}

	if len(cfg.Schemes) == 0 {
		cfg.Schemes = []Scheme{FallbackScheme()}
	}

	// Only a theme the user asked for is worth a warning: the built-in
	// default can be absent when the themes directory isn't writable.
	active := cfg.ActiveScheme()
	if cfg.ThemeName != defaultThemeName && active.Name != cfg.ThemeName {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("Theme %q not found in themes/. Using %q.", cfg.ThemeName, active.Name))
	}

	return cfg
}

// readSettings decodes each top-level setting on its own, straight into
// Config so every field it declares is read. A value of the wrong type
// then costs only that setting: decoding the file in one go would leave
// it half-written and the settings around it in doubt.
func readSettings(cfg *Config, data []byte) {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(data, &settings); err != nil {
		cfg.Warnings = append(cfg.Warnings, keymap.JSONProblem("config.json", data, err)+". Using default settings.")
		return
	}
	names := make([]string, 0, len(settings))
	for name := range settings {
		names = append(names, name)
	}
	slices.Sort(names)
	known := settingNames()
	for _, name := range names {
		if !known[name] {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("config.json: %q is not a setting, so it is ignored.", name))
			continue
		}
		one, err := json.Marshal(map[string]json.RawMessage{name: settings[name]})
		if err != nil {
			continue
		}
		next := *cfg
		if err := json.Unmarshal(one, &next); err != nil {
			cfg.Warnings = append(cfg.Warnings, keymap.JSONProblem("config.json", one, err)+". That setting is ignored.")
			continue
		}
		*cfg = next
	}
	if cfg.ThemeName == "" {
		cfg.ThemeName = defaultThemeName
	}
}

// settingNames lists what config.json may hold: the fields of Config,
// plus the two settings the keymap loader reads from the same file.
func settingNames() map[string]bool {
	names := map[string]bool{"keymap": true, "bindings": true}
	t := reflect.TypeFor[Config]()
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			names[name] = true
		}
	}
	return names
}

func ensureStockThemes(themesDir string) {
	if err := os.MkdirAll(themesDir, 0o755); err != nil {
		return
	}
	entries, err := fs.ReadDir(stockThemesFS, "themes")
	if err != nil {
		return
	}
	for _, e := range entries {
		dest := filepath.Join(themesDir, e.Name())
		stockData, err := stockThemesFS.ReadFile("themes/" + e.Name())
		if err != nil {
			continue
		}
		// Always overwrite stock themes to pick up format changes.
		// User-created themes (not matching a stock filename) are never touched.
		os.WriteFile(dest, stockData, 0o644)
	}
}

func loadSchemes(themesDir string) []Scheme {
	entries, err := filepath.Glob(filepath.Join(themesDir, "*.yaml"))
	if err != nil {
		return nil
	}

	var schemes []Scheme
	for _, path := range entries {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var sf schemeFile
		if yaml.Unmarshal(data, &sf) != nil {
			continue
		}
		s := parseSchemeFile(sf)
		if s.Name == "" {
			stem := filepath.Base(path)
			s.Name = strings.TrimSuffix(stem, filepath.Ext(stem))
		}
		schemes = append(schemes, s)
	}
	return schemes
}

// SaveThemeName persists the theme name to the shared config file.
func SaveThemeName(name string) {
	dir := ConfigDir()
	if dir == "" {
		return
	}
	saveThemeNameToFile(filepath.Join(dir, "config.json"), name)
}

func saveThemeNameToFile(path, name string) {
	// The file also holds keymaps, bindings and other settings. When it
	// can't be read or parsed, leave it alone so a half-edited config
	// isn't replaced by one that only names the theme.
	cfg := make(map[string]any)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return
		}
	}
	if cfg == nil {
		cfg = make(map[string]any)
	}
	cfg["theme"] = name

	data, err = json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return
	}
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, append(data, '\n'), 0o644)
}
