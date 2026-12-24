package route

import (
	"context"
	"errors"

	"github.com/mergepace/mergepace/internal/codehost"
)

// A head's added lines, read through the git host adapter, for rules that
// look at what a change writes (adds_pattern; projects design, "Rule
// checks (no AI)"). The types are the core's own: no git host type is in
// them. Callers keep results (does a line match) and never the text: the
// patch text is never stored, logged or put in an error.

// MaxPatchFiles is the most files a PatchSource reads for one pull
// request; with more, Patches.Complete is false.
const MaxPatchFiles = 300

// Patches, FilePatch and AddedLine are a pull request's added lines, as every
// code host gives them.
type (
	Patches   = codehost.Patches
	FilePatch = codehost.FilePatch
	AddedLine = codehost.AddedLine
)

// PatchSource is the optional part of a Source that reads a pull request's
// added lines. Read it when the head, or the principles in force, change
// (once per head per burst), never on a timer. A Source without it makes
// adds_pattern fail closed.
type PatchSource interface {
	PullPatches(ctx context.Context, owner, name string, number int) (Patches, error)
}

// PatchesOf returns src's PatchSource, or false when it has none.
func PatchesOf(src Source) (PatchSource, bool) {
	ps, ok := src.(PatchSource)
	return ps, ok
}

// ErrNoPatchSource is what ReadPatches answers for a Source that can't read
// added lines.
var ErrNoPatchSource = errors.New("this git host can't list a pull request's added lines")

// ReadPatches reads pull request number's added lines through src. An
// error is the host's (never carrying patch text) or ErrNoPatchSource.
func ReadPatches(ctx context.Context, src Source, owner, name string, number int) (Patches, error) {
	ps, ok := PatchesOf(src)
	if !ok {
		return Patches{}, ErrNoPatchSource
	}
	return ps.PullPatches(ctx, owner, name, number)
}
