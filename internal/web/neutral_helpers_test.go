package web

import (
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// neutral is pulls as the router gives them.
func neutral(pulls []github.PullRequest) []codehost.Change {
	out, _ := github.NeutralPulls(pulls, nil)
	return out
}
