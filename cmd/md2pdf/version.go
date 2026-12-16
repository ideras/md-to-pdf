package main

import "runtime/debug"

// version returns the version the Go toolchain stamped into the binary. It comes
// from the git tags, so there is no version number to maintain in the source:
//
//   - v1.2.3 for a build of the tagged commit, or `go install ...@v1.2.3`;
//   - v1.2.4-0.<date>-<commit> for a commit after the tag;
//   - either one followed by +dirty when there were uncommitted changes;
//   - (devel) with `go run`, or when the build had no git information.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" {
		return "(devel)"
	}
	return info.Main.Version
}
