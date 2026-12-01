package main

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	// installed is build info as "go install <module>@<version>" leaves
	// it: built from the module cache, so the module has a checksum.
	installed := func(v string) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: v, Sum: "h1:YBSy8OpwzMVeMv+zfZN6OTKNEHtiiTGrsgk9L4BRHcY="}}
	}
	// checkout is build info from "go build" in a working tree, where
	// the module has no checksum.
	checkout := func(v string) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: v}}
	}
	cases := []struct {
		name    string
		stamped string
		info    *debug.BuildInfo
		want    string
	}{
		{"release build keeps its stamp", "0.38.0", checkout("v0.38.0"), "0.38.0"},
		{"release stamp wins over module version", "0.38.0", installed("v0.37.0"), "0.38.0"},
		{"go install of a tag", "dev", installed("v0.38.0"), "0.38.0"},
		{"go install of an untagged commit", "dev", installed("v0.38.1-0.20261201202236-b7388e9c0c61"), "dev"},
		{"local build", "dev", checkout("(devel)"), "dev"},
		{"local build on a tagged commit", "dev", checkout("v0.38.0"), "dev"},
		{"local build from a dirty tree", "dev", checkout("v0.38.0+dirty"), "dev"},
		{"no module version", "dev", checkout(""), "dev"},
		{"no build info", "dev", nil, "dev"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveVersion(tc.stamped, tc.info); got != tc.want {
				t.Fatalf("resolveVersion(%q) = %q, want %q", tc.stamped, got, tc.want)
			}
		})
	}
}
