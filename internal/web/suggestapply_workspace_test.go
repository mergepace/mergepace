package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// A value the workspace set on the repository with a lock (locked or
// "only stricter"), or by a setter Mergepace doesn't know, is locked
// above the repository: Mergepace never applies a suggestion over it, as
// it never did over a project's lock before projects became groups
// (#327). An open one, or the repository's own lock, isn't.
func TestLockedAboveCountsTheWorkspacesLock(t *testing.T) {
	t.Parallel()
	s := &Server{Config: config.Default()}
	const set = levels.OneAtATime
	ws := func(by levels.Setter, lock levels.Lock) levels.Entry {
		return levels.Entry{Workspace: &levels.FromWorkspace{SetBy: by, Value: true, Lock: lock}}
	}
	for _, tc := range []struct {
		name      string
		org, repo *levels.Entry
		want      bool
	}{
		{"nothing set", nil, nil, false},
		{"the workspace's value, open", nil, &levels.Entry{Workspace: &levels.FromWorkspace{SetBy: levels.SetByWorkspace, Value: true}}, false},
		{"the workspace's value, open lock", nil, ptrEntry(ws(levels.SetByWorkspace, levels.Open)), false},
		{"the workspace's value, locked", nil, ptrEntry(ws(levels.SetByWorkspace, levels.Locked)), true},
		{"the workspace's value, only stricter", nil, ptrEntry(ws(levels.SetByWorkspace, levels.Stricter)), true},
		{"set by a setter Mergepace doesn't know", nil, ptrEntry(ws("someone-else", "")), true},
		{"the repository's own lock", nil, &levels.Entry{Value: true, Lock: levels.Locked}, false},
		{"the organization's lock", &levels.Entry{Value: true, Lock: levels.Locked}, nil, true},
	} {
		chain := store.StoredChain{
			Org:  &store.StoredLevel{Level: levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{}}},
			Repo: &store.StoredLevel{Level: levels.Level{Ref: levelsRepo, Settings: map[levels.Setting]levels.Entry{}}},
		}
		if tc.org != nil {
			chain.Org.Level.Settings[set] = *tc.org
		}
		if tc.repo != nil {
			chain.Repo.Level.Settings[set] = *tc.repo
		}
		if got := s.lockedAbove(&levelCall{chain: chain}, set); got != tc.want {
			t.Errorf("%s: locked above %v, want %v", tc.name, got, tc.want)
		}
	}
}

func ptrEntry(e levels.Entry) *levels.Entry { return &e }
