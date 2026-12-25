package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

// "Most open pull requests per folder" set on an organization, a project or
// a repository reaches the settings in force, which the router reads to hand
// out tasks; a stricter one above still holds (#392).
func TestOpenPerFolderFromLevels(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	at := func(ref levels.Ref, n int, lock levels.Lock) *levels.Level {
		return &levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{levels.MaxOpenPerFolder: {Value: n, Lock: lock}}}
	}
	none := &levels.Level{Ref: levelsRepo}
	for name, tc := range map[string]struct {
		chain levels.Chain
		want  int
	}{
		"nothing set: the server's":      {levels.Chain{Repo: none}, config.DefaultMaxOpenPerFolder},
		"repository's own":               {levels.Chain{Repo: at(levelsRepo, 4, "")}, 4},
		"organization's":                 {levels.Chain{Org: at(levelsOrg, 5, ""), Repo: none}, 5},
		"the workspace's on it":          {levels.Chain{Repo: workspaceOn(levelsRepo, map[levels.Setting]levels.Entry{levels.MaxOpenPerFolder: {Value: 3}})}, 3},
		"a stricter one above holds":     {levels.Chain{Org: at(levelsOrg, 1, levels.Stricter), Repo: at(levelsRepo, 4, "")}, 1},
		"a lock above holds":             {levels.Chain{Org: at(levelsOrg, 3, levels.Locked), Repo: at(levelsRepo, 9, "")}, 3},
		"lower than a stricter one wins": {levels.Chain{Org: at(levelsOrg, 5, levels.Stricter), Repo: at(levelsRepo, 1, "")}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eff, err := levels.Resolve(tc.chain, serverLevelOf(cfg))
			if err != nil {
				t.Fatal(err)
			}
			out, _, err := effectiveConfig(cfg, eff)
			if err != nil {
				t.Fatal(err)
			}
			if got := out.OpenPerFolder(); got != tc.want {
				t.Errorf("in force %d, want %d", got, tc.want)
			}
		})
	}
}
