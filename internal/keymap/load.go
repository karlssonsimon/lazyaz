package keymap

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
)

//go:embed keymaps/*.json
var stockKeymapsFS embed.FS

type keymapFile struct {
	Name     string              `json:"name"`
	Bindings map[string][]string `json:"bindings"`
}

// Load reads the active keymap from the config directory. Stock keymaps are
// refreshed in configDir/keymaps/ on startup. The active keymap name is read
// from configDir/config.json (field "keymap", default "default"). Any
// bindings present in the keymap file override the defaults; omitted actions
// keep their default bindings. Inline "bindings" in config.json are applied
// on top of the keymap file, allowing per-user overrides without a custom
// keymap file.
//
// The second result describes everything that was skipped, so a typo
// shows up as a message instead of as a binding that quietly does nothing.
func Load(configDir string) (Keymap, []string) {
	if configDir == "" {
		return Default(), nil
	}

	keymapsDir := filepath.Join(configDir, "keymaps")
	ensureStockKeymaps(keymapsDir)

	name, inlineBindings, warnings := readKeymapConfig(configDir)
	km := Default()

	file := "keymaps/" + name + ".json"
	data, err := os.ReadFile(filepath.Join(keymapsDir, name+".json"))
	if err != nil {
		// The default keymap is also compiled in, so its file is only a
		// copy for reference and nothing is lost without it.
		if name != "default" {
			warnings = append(warnings, fmt.Sprintf("Keymap %q not loaded: %s is missing or unreadable. Using default bindings.", name, file))
		}
	} else {
		var f keymapFile
		if err := json.Unmarshal(data, &f); err != nil {
			warnings = append(warnings, JSONProblem(file, data, err)+". Using default bindings.")
		} else {
			warnings = append(warnings, mergeBindings(&km, f.Bindings, file)...)
		}
	}

	// Inline bindings from config.json override the keymap file.
	warnings = append(warnings, mergeBindings(&km, inlineBindings, "config.json")...)

	return km, warnings
}

// JSONProblem describes a decoding error. A syntax error gets the line
// it was found on, which encoding/json only gives as a byte offset. A
// value of the wrong type is named by its setting instead.
func JSONProblem(file string, data []byte, err error) string {
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntaxErr):
		return fmt.Sprintf("%s line %d: %s", file, lineAt(data, syntaxErr.Offset), syntaxErr.Error())
	case errors.As(err, &typeErr):
		return fmt.Sprintf("%s: %q is a %s, expected %s", file, typeErr.Field, typeErr.Value, typeErr.Type)
	default:
		return fmt.Sprintf("%s: %s", file, err.Error())
	}
}

func lineAt(data []byte, offset int64) int {
	offset = min(max(offset, 0), int64(len(data)))
	return 1 + bytes.Count(data[:offset], []byte("\n"))
}

func ensureStockKeymaps(keymapsDir string) {
	if err := os.MkdirAll(keymapsDir, 0o755); err != nil {
		return
	}
	entries, err := fs.ReadDir(stockKeymapsFS, "keymaps")
	if err != nil {
		return
	}
	for _, e := range entries {
		path := filepath.Join(keymapsDir, e.Name())
		// Stock keymap files are the app's property and are rewritten on
		// every launch, matching how stock themes behave. Copy-if-missing
		// pinned old bindings forever: an install predating the digit→alt
		// tab-jump rebind kept jump_1 = ["1"] on disk, which ate digits as
		// tab jumps and killed vim counts. Customization belongs in
		// config.json inline bindings (which override these files) or a
		// keymap file under a different name, which is never touched.
		data, err := stockKeymapsFS.ReadFile("keymaps/" + e.Name())
		if err != nil {
			continue
		}
		os.WriteFile(path, data, 0o644)
	}
}

// readKeymapConfig reads the keymap name and optional inline bindings from
// config.json. A file that isn't valid JSON gives the defaults without a
// warning: the config loader reads the same file and reports that.
func readKeymapConfig(configDir string) (string, map[string][]string, []string) {
	data, err := os.ReadFile(filepath.Join(configDir, "config.json"))
	if err != nil {
		return "default", nil, nil
	}
	var cfg struct {
		Keymap   string              `json:"keymap"`
		Bindings map[string][]string `json:"bindings"`
	}
	var warnings []string
	if err := json.Unmarshal(data, &cfg); err != nil {
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) {
			return "default", nil, nil
		}
		// The decoder carries on past a value of the wrong type and
		// leaves that binding nil. Drop it so the action keeps its
		// default keys instead of losing them all.
		warnings = append(warnings, JSONProblem("config.json", data, err)+". That setting is ignored.")
		for action, keys := range cfg.Bindings {
			if keys == nil {
				delete(cfg.Bindings, action)
			}
		}
	}
	name := cfg.Keymap
	if name == "" {
		name = "default"
	}
	return name, cfg.Bindings, warnings
}

// mergeBindings overlays JSON bindings onto the keymap struct using
// reflection on json tags. It returns a warning for each name in
// bindings that isn't an action.
func mergeBindings(km *Keymap, bindings map[string][]string, file string) []string {
	v := reflect.ValueOf(km).Elem()
	t := v.Type()
	known := make(map[string]bool, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		known[tag] = true
		if keys, ok := bindings[tag]; ok {
			v.Field(i).Set(reflect.ValueOf(Binding{Keys: keys}))
		}
	}
	var unknown []string
	for action := range bindings {
		if !known[action] {
			unknown = append(unknown, action)
		}
	}
	slices.Sort(unknown)
	var warnings []string
	for _, action := range unknown {
		warnings = append(warnings, fmt.Sprintf("%s: %q is not an action, so that binding is ignored.", file, action))
	}
	return warnings
}
