package main

import (
	"runtime/debug"
	"strings"

	"github.com/karlssonsimon/lazyaz/internal/update"
)

// resolveVersion returns the version this binary reports. Release builds
// carry it in stamped, set at link time. A "go install <module>@<tag>"
// build is not linked that way, but Go records the tag it was built from
// in the build info, so that is used instead: such a binary is that
// release and should say so, and check for updates like one.
//
// Anything else keeps stamped. A build from a working tree can also
// report a tag, when HEAD happens to sit on one, but it may hold local
// changes and must not be taken for the release. Only a module built
// from the module cache has a checksum, which is what tells the two apart.
func resolveVersion(stamped string, info *debug.BuildInfo) string {
	if stamped != "dev" || info == nil {
		return stamped
	}
	if info.Main.Sum == "" || !update.Valid(info.Main.Version) {
		return stamped
	}
	// Stamped versions carry no "v"; match them.
	return strings.TrimPrefix(info.Main.Version, "v")
}
