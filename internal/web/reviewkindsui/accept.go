package reviewkindsui

import (
	"errors"
	"slices"

	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// ErrSetAbove: the kind is set for the workspace or the whole server, so this
// repository can't change its files.
var ErrSetAbove = errors.New("This kind is set above this repository, for the workspace or the whole server, so its files can't be changed here. Ask an admin there.")

// errNoKind: the proposal names a kind that is neither on nor ready-made.
var errNoKind = errors.New("There's no such kind to read these files any more. Skip this proposal.")

// Accept is own, the repository's own kinds, once an admin accepted files
// for the kind called name (an agent's proposal, docs/design/kinds/README.md,
// "Which files, in any language"). A kind that is on reads files in place of
// its own patterns (one called on every pull request stays so). A
// ready-made kind that is off is turned on with them, both halves as Add one
// turns it on: only an admin's press does this, never the proposal itself.
// on is whether the kind was on already. Refused: a kind set above
// (ErrSetAbove), or a name that is no kind here.
func Accept(own, above []reviewkinds.Kind, name string, files []string) (out []reviewkinds.Kind, on bool, err error) {
	if find(above, name) >= 0 {
		return nil, false, ErrSetAbove
	}
	if out, on = reviewkinds.WithFiles(own, name, files); on {
		return out, true, nil
	}
	k, ok := ready(name)
	if !ok || forBuildersOnly(k) {
		return nil, false, errNoKind
	}
	k.Files = slices.Clone(files)
	out = append(out, k)
	if err := reviewkinds.ValidateList(out); err != nil {
		return nil, false, err
	}
	return out, false, nil
}
