package web

import (
	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/lease"
)

// agentShown is how a page names an agent whose program is known (#1800,
// #1938): "Codex (alice)". The person it works for is the login in front of
// its name, else maker, the account that made the key it claimed with (what
// Mergepace saved with the claim, cut by agentname.Program). "" when the
// program isn't known: the caller then shows the agent's name as before. It
// is for showing only: no rule, limit or approval reads it.
func agentShown(program, agent, maker string) string {
	owner := lease.Owner(agent)
	if owner == "" {
		owner = maker
	}
	return agentname.Shown(program, "", owner)
}
