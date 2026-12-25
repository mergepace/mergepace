package helptest

import (
	"context"
	"strings"
	"sync"

	"github.com/mergepace/mergepace/internal/store"
)

// Acts keeps the operator log's lines of each workspace (owner, lower
// case), oldest first, as store.DB.WorkspaceActs reads them. Set Err to
// make a read fail; Asked lists the owners read, in order.
type Acts struct {
	mu    sync.Mutex
	Lines map[string][]store.WorkspaceAct
	Err   error
	asked []string
}

// WorkspaceActs is owner's lines with an ID below before (0: all), newest
// first, at most limit.
func (f *Acts) WorkspaceActs(_ context.Context, owner string, before int64, limit int) ([]store.WorkspaceAct, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	owner = strings.ToLower(strings.TrimSpace(owner))
	f.asked = append(f.asked, owner)
	if f.Err != nil {
		return nil, f.Err
	}
	lines := f.Lines[owner]
	var out []store.WorkspaceAct
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		if before <= 0 || lines[i].ID < before {
			out = append(out, lines[i])
		}
	}
	return out, nil
}

// Asked is the owners read so far, in order.
func (f *Acts) Asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}
