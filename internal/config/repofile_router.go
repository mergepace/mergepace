package config

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxRepoAgentAuthors is the most agents.authors entries a repository's
// own .mergepace.yml may add; the rest are left out.
const MaxRepoAgentAuthors = 20

// githubLogin is a GitHub account name, a bot's included (my-bot[bot]).
var githubLogin = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})(?:\[bot\])?$`)

// RepoRouterSettings are the settings a repository's own .mergepace.yml
// gives the router (#6598): what its docs list as repository settings and
// the router reads from its config. Nothing here can loosen a merge rule.
type RepoRouterSettings struct {
	// HandoffOpen is true when the file turns handoff.open_pull_request on.
	HandoffOpen bool
	// AgentAuthors are the file's agents.authors: accounts whose pull
	// requests count as agents'. Only valid account names, at most
	// MaxRepoAgentAuthors.
	AgentAuthors []string
	// SetupSteps are the file's ci.setup_steps (#816), as SetupStepsOf
	// keeps them.
	SetupSteps SetupSteps
}

// RepoRouter reads only handoff.open_pull_request, agents.authors and
// ci.setup_steps from a repository's own .mergepace.yml (b); other keys
// are left alone, as RepoRerunFailedOnMain does. A file that can't be
// parsed or is larger than a .mergepace.yml may be gives nothing (fail
// closed); a value that isn't true, an entry that isn't an account name,
// or a step name SetupStepsOf doesn't keep is left out.
func RepoRouter(b []byte) RepoRouterSettings {
	var out RepoRouterSettings
	if len(b) > maxRepoFile {
		return out
	}
	var f struct {
		Handoff struct {
			OpenPullRequest yaml.Node `yaml:"open_pull_request"`
		} `yaml:"handoff"`
		Agents struct {
			Authors yaml.Node `yaml:"authors"`
		} `yaml:"agents"`
		CI struct {
			SetupSteps yaml.Node `yaml:"setup_steps"`
		} `yaml:"ci"`
	}
	if err := yaml.NewDecoder(bytes.NewReader(b)).Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return out
	}
	out.SetupSteps = SetupStepsOf(&f.CI.SetupSteps)
	n := f.Handoff.OpenPullRequest
	out.HandoffOpen = n.Kind == yaml.ScalarNode && n.Tag == "!!bool" && strings.EqualFold(n.Value, "true")
	if a := f.Agents.Authors; a.Kind == yaml.SequenceNode {
		for _, e := range a.Content {
			if len(out.AgentAuthors) == MaxRepoAgentAuthors {
				break
			}
			if e.Kind != yaml.ScalarNode {
				continue
			}
			if v := strings.TrimSpace(e.Value); githubLogin.MatchString(v) {
				out.AgentAuthors = append(out.AgentAuthors, v)
			}
		}
	}
	return out
}

// Apply is c with s on top: handoff.open_pull_request turns on when the
// file turns it on (never off: a person's own setting stays), and the
// file's agents.authors are added to c's (compared without regard to case),
// and so are its ci.setup_steps (exact names). c is never changed.
func (s RepoRouterSettings) Apply(c Config) Config {
	if len(s.SetupSteps) > 0 {
		c.CI.SetupSteps = c.CI.SetupSteps.With(s.SetupSteps)
	}
	if s.HandoffOpen {
		c.Handoff.OpenPullRequest = true
	}
	if len(s.AgentAuthors) > 0 {
		out := make([]string, 0, len(c.Agents.Authors)+len(s.AgentAuthors))
		out = append(out, c.Agents.Authors...)
		for _, a := range s.AgentAuthors {
			dup := false
			for _, h := range out {
				if strings.EqualFold(h, a) {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, a)
			}
		}
		c.Agents.Authors = out
	}
	return c
}
