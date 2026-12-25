package levels

import "testing"

// Above keeps the values the workspace set on the repository and drops the
// repository's own: what a repository follows when it sets none of its own
// (#327). Without the workspace's values a repository would follow the
// organization instead of the value copied from its project.
func TestAboveKeepsWorkspaceValues(t *testing.T) {
	t.Parallel()
	ws := &FromWorkspace{SetBy: SetByWorkspace, Value: 5, Lock: Stricter}
	c := Chain{
		Org: level(orgRef, one(StartBudget, set(20))),
		Repo: level(repoRef, map[Setting]Entry{
			StartBudget:  {Value: 2, Workspace: ws},
			ClaimMinutes: set(30),
		}),
	}
	eff, err := Resolve(Above(c), Level{Ref: Ref{Kind: Server}})
	if err != nil {
		t.Fatal(err)
	}
	if got := eff.Get(StartBudget).Value; got != 5 {
		t.Errorf("starts above the repository = %v, want the workspace's 5", got)
	}
	if got := eff.Get(ClaimMinutes); got.Set {
		t.Errorf("claim minutes above the repository = %v, want not set (the repository's own is dropped)", got.Value)
	}
	if c.Repo.Settings[StartBudget].Value != 2 {
		t.Error("Above changed the chain it was given")
	}
	if got := Above(Chain{Org: c.Org}); got.Repo != nil {
		t.Errorf("Above of a chain without a repository = %v, want none", got.Repo)
	}
	if got := Above(Chain{Repo: level(repoRef, one(ClaimMinutes, set(30)))}); got.Repo != nil {
		t.Errorf("Above of a repository with only its own values = %v, want none", got.Repo)
	}
}
