// Package archcheck keeps internal/web and its Server from growing (#405).
// Its test counts what makes them hard to change and fails when a count goes
// over the limit here. New logic goes in its own package:
// docs/web-packages.md.
package archcheck

// The limits. They only go down: a pull request that lowers a count may lower
// its limit too, but doesn't have to. Raising one is a rule change a person
// approves, which is why they sit in a file of their own.
const (
	// maxWebFiles is the source files directly in internal/web, and
	// maxServerMethods the methods of its Server. Both hold 2% more than
	// their count on 23 Dec 2026, so work already under way isn't blocked;
	// that room goes on 6 Jan 2027.
	maxWebFiles      = 405
	maxServerMethods = 3129
	// maxServerFields is the fields of Server.
	maxServerFields = 234
	// maxGlobalMaps is the package variables that are a sync.Map: state that
	// belongs in a field of the value it is about.
	maxGlobalMaps = 22
	// maxLongFuncs is the functions of more than longFunc lines.
	maxLongFuncs = 71
)

// longFunc is how many lines a function may have, its first and last included.
const longFunc = 150
