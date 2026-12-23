package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/azuredevops"
	"github.com/mergepace/mergepace/internal/codehost/bitbucket"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/codehost/gitlab"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/web"
)

// replayReader is what replay reads from a host other than the server's:
// the history, and the repository's own files for the found entries.
type replayReader interface {
	replay.Host
	codehost.TreeReader
}

// replayKind is a git host replay can read with --host.
type replayKind struct {
	spec integration.Spec
	// tokenEnv is the variable that holds the access token.
	tokenEnv string
	// public says a public repository reads without a token.
	public bool
	// example is a repository path the host's way.
	example string
	// ownServer says the host also runs on a company's own server, so
	// --host-url makes sense.
	ownServer bool
	// open makes the reader. address is --host-url or "", token may be
	// empty when public.
	open func(address, repo, token string) (replayReader, error)
}

// replayKinds are the hosts --host takes besides github. One more is one
// more entry.
func replayKinds() []replayKind {
	return []replayKind{
		{spec: gitlab.Spec(), tokenEnv: "GITLAB_TOKEN", public: true, example: "group/app", ownServer: true, open: openGitLab},
		{spec: bitbucket.Spec(), tokenEnv: "BITBUCKET_TOKEN", public: true, example: "workspace/app", open: openBitbucket},
		{spec: azuredevops.Spec(), tokenEnv: "AZURE_DEVOPS_EXT_PAT", example: "organization/project/repository", ownServer: true, open: openAzureDevOps},
	}
}

func fixedToken(token string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return token, nil }
}

func openGitLab(address, _, token string) (replayReader, error) {
	if address == "" {
		address = "https://gitlab.com"
	}
	return gitlab.New(gitlab.Config{ID: gitlab.Name, BaseURL: address, Token: fixedToken(token), Anonymous: token == ""})
}

func openBitbucket(_, _, token string) (replayReader, error) {
	c := bitbucket.Config{ID: bitbucket.Name}
	if token != "" {
		c.Token = fixedToken(token)
	}
	return bitbucket.New(c), nil
}

func openAzureDevOps(address, repo, token string) (replayReader, error) {
	c := azuredevops.Config{ID: azuredevops.Name, BaseURL: address, Token: fixedToken(token), PAT: true}
	if address == "" {
		org, _, _ := strings.Cut(repo, "/")
		c.BaseURL, c.IdentityURL = "https://dev.azure.com/"+org, "https://vssps.dev.azure.com/"+org
	}
	return azuredevops.New(c)
}

// replayHostNames lists what --host takes.
func replayHostNames() string {
	names := []string{"github"}
	for _, k := range replayKinds() {
		names = append(names, k.spec.Name)
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// replayFrom is where a replay reads its history from.
type replayFrom struct {
	host, url, repo string
	getenv          func(string) string
	now             func() time.Time
}

func (f replayFrom) kind() (replayKind, bool) {
	for _, k := range replayKinds() {
		if k.spec.Name == f.host {
			return k, true
		}
	}
	return replayKind{}, false
}

// check says what is wrong with the flags, before anything is read.
func (f replayFrom) check() error {
	if f.host == "github" {
		owner, name, ok := strings.Cut(f.repo, "/")
		if !ok || !github.ValidRepo(owner, name) {
			return errors.New("--repo must be owner/name, for example acme/app")
		}
		if f.url != "" {
			return errors.New("--host-url doesn't go with --host github: set GITHUB_API_URL to your server's API address instead")
		}
		return nil
	}
	k, ok := f.kind()
	if !ok {
		return fmt.Errorf("--host must be %s, not %q", replayHostNames(), f.host)
	}
	if strings.Count(f.repo, "/") < strings.Count(k.example, "/") || strings.HasPrefix(f.repo, "/") || strings.HasSuffix(f.repo, "/") {
		return fmt.Errorf("--repo must be the repository's path on %s, for example %s", k.spec.Title, k.example)
	}
	if f.url != "" && !k.ownServer {
		return fmt.Errorf("--host-url doesn't go with --host %s: Mergepace reads only %s", k.spec.Name, k.spec.Title)
	}
	if !k.public && f.getenv(k.tokenEnv) == "" {
		return fmt.Errorf("Set %s to an access token that can read %s on %s, then run replay again.", k.tokenEnv, f.repo, k.spec.Title)
	}
	return nil
}

// read gives the history in [from, to) and the entries found in the
// repository's own files. Its errors are in plain words.
func (f replayFrom) read(ctx context.Context, from, to time.Time, progress replay.Progress) (replay.Data, codehost.FoundNow, error) {
	if f.host == "github" {
		gh, err := github.FromEnv()
		if err != nil {
			return replay.Data{}, codehost.FoundNow{}, err
		}
		owner, name, _ := strings.Cut(f.repo, "/")
		data, err := replay.Fetch(ctx, githubhost.NewAdapter(gh, "github", "", ""), owner, name, from, to, progress)
		if err != nil {
			return data, codehost.FoundNow{}, replayError(f.repo, gh.Token != "", err)
		}
		return data, web.ReadFound(ctx, gh, f.repo), nil
	}
	k, _ := f.kind()
	token := f.getenv(k.tokenEnv)
	h, err := k.open(f.url, f.repo, token)
	if err != nil {
		return replay.Data{}, codehost.FoundNow{}, err
	}
	data, found, err := k.read(ctx, h, f.repo, from, to, progress)
	if err != nil {
		return data, found, k.explain(f.repo, token != "", f.now(), err)
	}
	return data, found, nil
}

// read reads the history and the found entries through an open reader.
func (k replayKind) read(ctx context.Context, h replayReader, repo string, from, to time.Time, progress replay.Progress) (replay.Data, codehost.FoundNow, error) {
	i := strings.LastIndexByte(repo, '/') // owners can be nested: the name is the last part
	data, err := replay.Fetch(ctx, h, repo[:i], repo[i+1:], from, to, progress)
	if err != nil {
		return data, codehost.FoundNow{}, err
	}
	t := &codehost.Trees{}
	t.SetCodeowners(codehost.CodeownersPaths(h))
	return data, t.Found(ctx, h, repo, data.DefaultBranch, time.Time{}), nil
}

// explain puts a host's refusal into plain words with what to check. Any
// other error is the adapter's own, already in plain words.
func (k replayKind) explain(repo string, tokenSet bool, now time.Time, err error) error {
	if l, ok := integration.AsLimit(err); ok {
		next := "Run replay again once it resets, or with fewer --days."
		if !tokenSet {
			next = fmt.Sprintf("Set %s to an access token for a higher limit, or run replay again once it resets.", k.tokenEnv)
		}
		return errors.New(l.LimitText(now) + " " + next)
	}
	if !errors.Is(err, codehost.ErrNotFound) {
		return err
	}
	if !tokenSet {
		return fmt.Errorf("Can't read %s on %s without a token. Check the name. If it's private, set %s to an access token that can read it.", repo, k.spec.Title, k.tokenEnv)
	}
	return fmt.Errorf("Can't read %s on %s. Check the name, and that the token in %s is right and can read it.", repo, k.spec.Title, k.tokenEnv)
}
