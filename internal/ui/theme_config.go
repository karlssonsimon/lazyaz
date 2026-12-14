package ui

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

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

func loadConfigFromDir(dir string) Config {
	cfg := Config{
		ThemeName: "Default Dark",
	}

	// Read shared config file.
	cfgFile := filepath.Join(dir, "config.json")
	data, err := os.ReadFile(cfgFile)
	if err == nil {
		var fileCfg struct {
			ThemeName   string      `json:"theme"`
			DownloadDir string      `json:"download_dir"`
			Tabs        []TabConfig `json:"tabs"`
			Nerdfonts   *bool       `json:"nerdfonts"`
			PIM         PIMConfig   `json:"pim"`
			UpdateCheck *bool       `json:"update_check"`
		}
		if json.Unmarshal(data, &fileCfg) == nil {
			if fileCfg.ThemeName != "" {
				cfg.ThemeName = fileCfg.ThemeName
			}
			cfg.DownloadDir = fileCfg.DownloadDir
			cfg.Tabs = fileCfg.Tabs
			cfg.Nerdfonts = fileCfg.Nerdfonts
			cfg.PIM = fileCfg.PIM
			cfg.UpdateCheck = fileCfg.UpdateCheck
		}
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

	return cfg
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
