package ui

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// homeDir is split out so tests could swap it; in normal use it's just
// os.UserHomeDir.
var homeDir = os.UserHomeDir

// schemeFile is the YAML structure of a Base16 scheme file.
// The palette field contains the 16 base colors as hex strings (no #).
type schemeFile struct {
	System  string            `yaml:"system"`
	Name    string            `yaml:"name"`
	Author  string            `yaml:"author"`
	Variant string            `yaml:"variant"`
	Palette map[string]string `yaml:"palette"`
}

// Config holds the loaded configuration and available schemes.
type Config struct {
	ThemeName   string      `json:"theme"`
	DownloadDir string      `json:"download_dir"`
	Tabs        []TabConfig `json:"tabs"`
	// Nerdfonts selects the icon set for tab badges. Defaults to enabled
	// when unset; users without a Nerd Font installed should set
	// "nerdfonts": false explicitly to fall back to terminal-safe
	// Unicode glyphs. The pointer type is what lets the loader
	// distinguish "absent" (use the on default) from "explicit false".
	// There is no reliable runtime detection of which fonts the
	// terminal has loaded, so the choice is config-driven.
	Nerdfonts *bool `json:"nerdfonts,omitempty"`
	// Scrolloff is how many rows of context stay between the cursor and
	// the top or bottom of a pane before it starts scrolling, matching
	// vim's option of the same name. Same tristate treatment as
	// Nerdfonts: absent means the default, while an explicit 0 means
	// "only scroll once the cursor reaches the edge".
	Scrolloff *int `json:"scrolloff,omitempty"`
	// SearchScanLimitMB bounds how much of a blob a single preview
	// search will pull down. These reads are billed, so an unbounded
	// scan of a very large blob is a cost question, not just a slow one.
	// Hitting the limit stops the scan and reports where to resume.
	SearchScanLimitMB *int `json:"search_scan_limit_mb,omitempty"`
	// YankLimitMB bounds how much a preview yank will put on the
	// clipboard, fetching from Azure when the selection exceeds the
	// loaded window. Over the limit the yank refuses — clipboards are
	// not databases.
	YankLimitMB *int `json:"yank_limit_mb,omitempty"`
	// FormatLimitMB bounds how large a blob the in-memory format action
	// will fetch and pretty-print. Formatting needs the whole document in
	// memory, and indented output roughly doubles the bytes, so this is a
	// memory ceiling as much as a transfer one.
	FormatLimitMB *int     `json:"format_limit_mb,omitempty"`
	Schemes       []Scheme `json:"-"`
	// PIM holds Privileged Identity Management settings.
	PIM PIMConfig `json:"pim"`
	// UpdateCheck controls the daily lookup for a newer release. Absent
	// means on; "update_check": false is for users who do not want the
	// app contacting github.com on its own.
	UpdateCheck *bool `json:"update_check,omitempty"`
	// Warnings lists what loading skipped or could not read, for the app
	// to show at startup.
	Warnings []string `json:"-"`
}

// PIMConfig is the "pim" section of config.json.
type PIMConfig struct {
	// DefaultDuration is the raw activation duration prefill (e.g. "2h").
	// It is stored unparsed; the consumer parses it and falls back to 1h.
	DefaultDuration string `json:"default_duration"`
}

// DefaultScrolloff is used when the config leaves scrolloff unset.
const DefaultScrolloff = 3

// DefaultSearchScanLimitMB is how much of a blob one search reads when
// the config says nothing.
const DefaultSearchScanLimitMB = 256

// DefaultYankLimitMB is the yank bound when the config says nothing.
const DefaultYankLimitMB = 16

// DefaultFormatLimitMB is the format bound when the config says nothing.
const DefaultFormatLimitMB = 16

// ScrolloffValue resolves the tristate Scrolloff field. Values are
// clamped at zero; ScrollWindow caps the upper end against the pane
// height, since that varies per pane and per resize.
// SearchScanLimitBytes resolves the scan budget for one search. Zero or
// negative disables streaming entirely, leaving search confined to the
// window already in memory.
func (c Config) SearchScanLimitBytes() int64 {
	limit := DefaultSearchScanLimitMB
	if c.SearchScanLimitMB != nil {
		limit = *c.SearchScanLimitMB
	}
	if limit < 0 {
		limit = 0
	}
	return int64(limit) << 20
}

// YankLimitBytes resolves the preview yank bound.
func (c Config) YankLimitBytes() int64 {
	limit := DefaultYankLimitMB
	if c.YankLimitMB != nil {
		limit = *c.YankLimitMB
	}
	if limit < 0 {
		limit = 0
	}
	return int64(limit) << 20
}

// FormatLimitBytes resolves the in-memory format bound.
func (c Config) FormatLimitBytes() int64 {
	limit := DefaultFormatLimitMB
	if c.FormatLimitMB != nil {
		limit = *c.FormatLimitMB
	}
	if limit < 0 {
		limit = 0
	}
	return int64(limit) << 20
}

func (c Config) ScrolloffValue() int {
	if c.Scrolloff == nil {
		return DefaultScrolloff
	}
	if *c.Scrolloff < 0 {
		return 0
	}
	return *c.Scrolloff
}

// UpdateCheckEnabled resolves the tristate UpdateCheck field: on unless
// the config explicitly turns it off.
func (c Config) UpdateCheckEnabled() bool {
	if c.UpdateCheck == nil {
		return true
	}
	return *c.UpdateCheck
}

// NerdfontsEnabled resolves the tristate Nerdfonts field to a bool.
// Absent (nil) means use the default — which is enabled. Callers
// constructing Icons should go through this helper rather than
// reading the pointer directly.
func (c Config) NerdfontsEnabled() bool {
	if c.Nerdfonts == nil {
		return true
	}
	return *c.Nerdfonts
}

// ResolvedDownloadDir returns the directory under which marked blobs
// should be saved. Resolution order:
//
//  1. If DownloadDir is configured, expand `~`/`~/...` against $HOME
//     and return it as-is (absolute or relative — caller's choice).
//  2. Otherwise return the OS-conventional user Downloads folder
//     (`$HOME/Downloads` on Unix and macOS, `%USERPROFILE%\Downloads`
//     on Windows — both resolved via os.UserHomeDir).
//
// Returns an empty string only if neither the configured nor the
// default path can be resolved (no $HOME and no explicit config).
// Callers MUST treat that as an error and surface it to the user
// instead of inventing a fallback path — silent fallbacks hide the
// problem and put files somewhere unexpected.
func (c Config) ResolvedDownloadDir() string {
	if c.DownloadDir != "" {
		if c.DownloadDir == "~" {
			home, err := homeDir()
			if err != nil {
				return ""
			}
			return home
		}
		if strings.HasPrefix(c.DownloadDir, "~/") {
			home, err := homeDir()
			if err != nil {
				return ""
			}
			return home + c.DownloadDir[1:]
		}
		return c.DownloadDir
	}
	home, err := homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Downloads")
}

// TabConfig is one startup-tab entry from the user config. Kind names
// the tab type (matched case-insensitively against "blob",
// "servicebus", "keyvault", "dashboard", "appconfig"). Subscription is an optional Azure
// subscription ID to auto-select once subscriptions are loaded.
type TabConfig struct {
	Kind         string `json:"kind"`
	Subscription string `json:"subscription,omitempty"`
}

// ActiveScheme returns the scheme matching ThemeName, or the first available.
func (c Config) ActiveScheme() Scheme {
	for _, s := range c.Schemes {
		if s.Name == c.ThemeName {
			return s
		}
	}
	if len(c.Schemes) > 0 {
		return c.Schemes[0]
	}
	return FallbackScheme()
}

// ActiveSchemeIndex returns the index of the active scheme.
func ActiveSchemeIndex(cfg Config) int {
	active := cfg.ActiveScheme()
	for i, s := range cfg.Schemes {
		if s.Name == active.Name {
			return i
		}
	}
	return 0
}

// parseSchemeFile converts a parsed YAML scheme file into a Scheme.
func parseSchemeFile(sf schemeFile) Scheme {
	return Scheme{
		Name:   sf.Name,
		Author: sf.Author,
		Base00: sf.Palette["base00"],
		Base01: sf.Palette["base01"],
		Base02: sf.Palette["base02"],
		Base03: sf.Palette["base03"],
		Base04: sf.Palette["base04"],
		Base05: sf.Palette["base05"],
		Base06: sf.Palette["base06"],
		Base07: sf.Palette["base07"],
		Base08: sf.Palette["base08"],
		Base09: sf.Palette["base09"],
		Base0A: sf.Palette["base0A"],
		Base0B: sf.Palette["base0B"],
		Base0C: sf.Palette["base0C"],
		Base0D: sf.Palette["base0D"],
		Base0E: sf.Palette["base0E"],
		Base0F: sf.Palette["base0F"],
	}
}

// fallbackScheme returns a minimal embedded scheme used only when no
// theme files exist at all (should never happen in practice since
// stock themes are auto-copied).
func FallbackScheme() Scheme {
	return Scheme{
		Name:   "fallback",
		Base00: "1e293b",
		Base01: "4B5563",
		Base02: "334155",
		Base03: "94A3B8",
		Base04: "94A3B8",
		Base05: "E5E7EB",
		Base06: "F8FAFC",
		Base07: "F8FAFC",
		Base08: "F87171",
		Base09: "F59E0B",
		Base0A: "F59E0B",
		Base0B: "22C55E",
		Base0C: "38BDF8",
		Base0D: "60A5FA",
		Base0E: "C084FC",
		Base0F: "94A3B8",
	}
}

// mergeSchemeDefaults fills any empty Base16 slot in target with the
// corresponding value from defaults.
func mergeSchemeDefaults(defaults, target *Scheme) {
	dv := reflect.ValueOf(defaults).Elem()
	tv := reflect.ValueOf(target).Elem()
	for i := 0; i < tv.NumField(); i++ {
		f := tv.Field(i)
		if f.Kind() == reflect.String && f.String() == "" {
			f.SetString(dv.Field(i).String())
		}
	}
}
