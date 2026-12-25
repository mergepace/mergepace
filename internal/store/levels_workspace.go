package store

import (
	"fmt"

	"github.com/mergepace/mergepace/internal/levels"
)

// goneProjectName names the project a workspace value was copied from once
// that project is gone for good (purged 30 days after its delete).
const goneProjectName = "a deleted project"

// readWorkspaceValue is the value and lock the workspace set on a
// repository for setting d, as level_settings keeps them next to the
// repository's own (migration 0198; levels.FromWorkspace): nil when the row
// carries none (no setter, no value, an open lock). A row that carries any
// of them counts, whatever the setter says: a setter or lock this binary
// doesn't know is passed on as it is, and levels.Resolve reads it as the
// strictest. A value that can't be read is an error, never dropped, and so
// is one on a row that isn't a repository's (only a repository carries
// them).
func readWorkspaceValue(at levels.Ref, d levels.Def, setBy string, raw []byte, lock string) (*levels.FromWorkspace, error) {
	if setBy == "" && raw == nil && (lock == "" || lock == string(levels.Open)) {
		return nil, nil
	}
	if at.Kind != levels.Repo {
		return nil, fmt.Errorf("%s at %s %s has a value set by the workspace, but only a repository carries those, so Mergepace won't use it. Set it again at %s %s.", d.Setting, at.Kind, at.Name, at.Kind, at.Name)
	}
	w := &levels.FromWorkspace{SetBy: levels.Setter(setBy), Lock: levels.Lock(lock)}
	if raw != nil {
		v, err := decodeValue(d, raw)
		if err != nil {
			return nil, fmt.Errorf("The value the workspace set for %s on repository %s can't be read (%v), so Mergepace won't use it. Ask a workspace admin to set it again.", d.Setting, at.Name, err)
		}
		w.Value = v
	}
	return w, nil
}
