package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/azuredevops"
	"github.com/mergepace/mergepace/internal/codehost/bitbucket"
	"github.com/mergepace/mergepace/internal/codehost/gitlab"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/settings"
)

// replaySource is a git host other than GitHub that `mergepace replay`
// reads, read-only and with no server (docs/design/hosts/README.md).
type replaySource struct {
	host     replay.Host
	trees    codehost.TreeReader
	title    string // the host's name on screen, e.g. "GitLab"
	tokenVar string // the variable that holds its token
	tokenSet bool
	// anonymous is true when the host reads a public repository without a
	// token (GitLab, Bitbucket).
	anonymous bool
	// now is the clock a limit's reset time is told against.
	now func() time.Time
}

// replayHostKinds are the --host values besides github.
const replayHostKinds = "github, gitlab, bitbucket or azuredevops"

// newReplaySource makes the reader for --host kind. hostURL is the
// company's own server (--host-url), "" for the host's public address.
// getenv reads the token's variable; now is the clock. Anything it can't make is a plain
// sentence saying what to change.
func newReplaySource(kind, hostURL string, getenv func(string) string, now func() time.Time) (*replaySource, error) {
	hostURL = strings.TrimRight(strings.TrimSpace(hostURL), "/")
	switch kind {
	case gitlab.Name:
		if hostURL == "" {
			hostURL = "https://gitlab.com"
		}
		s := &replaySource{title: "GitLab", tokenVar: "GITLAB_TOKEN", anonymous: true, now: now}
		tok := getenv(s.tokenVar)
		s.tokenSet = tok != ""
		a, err := gitlab.New(gitlab.Config{ID: "gitlab", BaseURL: hostURL, Anonymous: !s.tokenSet, Token: tokenFunc(tok)})
		if err != nil {
			return nil, fmt.Errorf("--host-url %q isn't a GitLab address. Use one that starts with https://, for example https://gitlab.example.com.", hostURL)
		}
		s.host, s.trees = a, a
		return s, nil
	case bitbucket.Name:
		if hostURL != "" {
			return nil, errors.New("--host-url is for a server of your own, and Bitbucket Cloud has none. Leave --host-url out.")
		}
		s := &replaySource{title: "Bitbucket", tokenVar: "BITBUCKET_TOKEN", anonymous: true, now: now}
		tok := getenv(s.tokenVar)
		s.tokenSet = tok != ""
		a := bitbucket.New(bitbucket.Config{ID: "bitbucket", Token: tokenFunc(tok)})
		s.host, s.trees = a, a
		return s, nil
	case azuredevops.Name:
		s := &replaySource{title: "Azure DevOps", tokenVar: "AZURE_DEVOPS_TOKEN", now: now}
		tok := getenv(s.tokenVar)
		s.tokenSet = tok != ""
		if hostURL == "" {
			return nil, errors.New("Azure DevOps needs --host-url with your organization, for example --host-url https://dev.azure.com/your-organization.")
		}
		if !s.tokenSet {
			return nil, errors.New("Azure DevOps needs a token to read a repository: set AZURE_DEVOPS_TOKEN to a personal access token that can read code, pull requests and builds, then run replay again.")
		}
		a, err := azuredevops.New(azuredevops.Config{ID: "azuredevops", BaseURL: hostURL, Token: tokenFunc(tok), PAT: true})
		if err != nil {
			return nil, fmt.Errorf("--host-url %q isn't an Azure DevOps address. Use one that starts with https:// and ends with your organization, for example https://dev.azure.com/your-organization.", hostURL)
		}
		s.host, s.trees = a, a
		return s, nil
	}
	return nil, fmt.Errorf("--host must be %s, not %q.", replayHostKinds, kind)
}

// tokenFunc is the token as the adapters ask for it; nil when there is none.
func tokenFunc(tok string) func(context.Context) (string, error) {
	if tok == "" {
		return nil
	}
	return func(context.Context) (string, error) { return tok, nil }
}

// splitHostRepo splits --repo at its last slash: GitLab's subgroups
// (group/sub/app) and Azure DevOps's organization and project
// (org/project/repo) live in the owner.
func splitHostRepo(repo string) (owner, name string, ok bool) {
	i := strings.LastIndex(repo, "/")
	if i <= 0 || i == len(repo)-1 {
		return "", "", false
	}
	owner, name = repo[:i], repo[i+1:]
	for _, part := range strings.Split(repo, "/") {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, " \t?#\\") {
			return "", "", false
		}
	}
	return owner, name, true
}

// foundConfig is cfg with repo's found entries joined in, as for GitHub
// (replayConfig), read through the host's own tree reader.
func (s *replaySource) foundConfig(ctx context.Context, cfg config.Config, repo string) config.Config {
	return settings.JoinFound(cfg, codehost.ReadFound(ctx, s.trees, codehost.CodeownersPaths(s.host), repo), nil)
}

// error puts the host's refusal into plain words with what to check.
func (s *replaySource) error(repo string, err error) error {
	var ie *integration.Error
	if errors.As(err, &ie) {
		switch {
		case ie.RateLimited:
			said := ie.LimitText(s.now()) + " "
			if !s.tokenSet {
				return fmt.Errorf("%sSet %s to a token that can read the repository, then run replay again.", said, s.tokenVar)
			}
			return errors.New(said + "Run replay again once it resets, or with fewer --days.")
		case ie.Status == http.StatusUnauthorized || ie.Status == http.StatusForbidden:
			return s.refused(repo)
		}
		return errors.New(ie.Error() + " Try again in a few minutes.")
	}
	if errors.Is(err, codehost.ErrNotFound) {
		return s.refused(repo)
	}
	return err
}

// refused is what replay says for a repository that isn't there, one the
// token can't read and a token the host refused: the host answers all
// three alike.
func (s *replaySource) refused(repo string) error {
	if !s.tokenSet {
		if s.anonymous {
			return fmt.Errorf("Can't read %s on %s without a token. Check the name; if it is private, set %s to a token that can read it.", repo, s.title, s.tokenVar)
		}
		return fmt.Errorf("Can't read %s on %s. Check the name, and set %s to a token that can read it.", repo, s.title, s.tokenVar)
	}
	return fmt.Errorf("Can't read %s on %s. Check the name, and that %s is right, not expired, and can read it.", repo, s.title, s.tokenVar)
}
