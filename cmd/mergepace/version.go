package main

import "runtime/debug"

// resolveVersion says which version this program is. A version set with
// -ldflags wins; otherwise the module version Go keeps in the build info
// (what `go install ...@v1.2.3` leaves); a build from a checkout, where Go
// knows none ("(devel)" or empty), is "unknown".
func resolveVersion(set string, info *debug.BuildInfo) string {
	if set != "" && set != "unknown" {
		return set
	}
	if info != nil && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "unknown"
}

// programVersion is the version for the version command, the log line and
// the pages.
func programVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		info = nil
	}
	return resolveVersion(version, info)
}
