package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/integration"
)

func TestReplayFromCheck(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		host, url, repo, token string
		want                   string // part of the error; "" for none
	}{
		{host: "github", repo: "acme/app"},
		{host: "github", repo: "acme", want: "owner/name"},
		{host: "github", repo: "acme/app", url: "https://git.example", want: "GITHUB_API_URL"},
		{host: "gitlab", repo: "acme/app"},
		{host: "gitlab", repo: "acme/web/app", url: "https://git.example"},
		{host: "gitlab", repo: "acme", want: "group/app"},
		{host: "gitlab", repo: "acme/", want: "group/app"},
		{host: "bitbucket", repo: "acme/app"},
		{host: "bitbucket", repo: "acme/app", url: "https://git.example", want: "--host-url"},
		{host: "azuredevops", repo: "acme/web/app", token: "t"},
		{host: "azuredevops", repo: "acme/web/app", want: "AZURE_DEVOPS_EXT_PAT"},
		{host: "azuredevops", repo: "acme/app", token: "t", want: "organization/project/repository"},
		{host: "svn", repo: "acme/app", want: "github, gitlab, bitbucket or azuredevops"},
	} {
		f := replayFrom{host: c.host, url: c.url, repo: c.repo, getenv: func(string) string { return c.token }}
		err := f.check()
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// Every host opens with a token and, when public repositories read without
// one, without.
func TestReplayKindsOpen(t *testing.T) {
	t.Parallel()
	for _, k := range replayKinds() {
		if _, err := k.open("", "acme/web/app", "t"); err != nil {
			t.Errorf("%s with a token: %v", k.spec.Name, err)
		}
		if _, err := k.open("", "acme/web/app", ""); k.public && err != nil {
			t.Errorf("%s without a token: %v", k.spec.Name, err)
		}
	}
}

// replayFake is the code host fake with a repository's files.
type replayFake struct {
	*codehosttest.Fake
	owner, name string // what the tree was asked for
}

func (f *replayFake) DefaultBranch(context.Context, string, string) (string, error) {
	return "main", nil
}

func (f *replayFake) BranchHead(_ context.Context, owner, name, _ string) (string, error) {
	f.owner, f.name = owner, name
	return "c1", nil
}

func (f *replayFake) TreePaths(context.Context, string, string, string) ([]string, bool, error) {
	return []string{"api/go.sum"}, true, nil
}

func TestReplayKindRead(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	f := &replayFake{Fake: codehosttest.NewFake()}
	f.AddRepo("7", "top/sub/app")
	f.AddMerged("7", 3, to.Add(-5*time.Hour), to.Add(-2*time.Hour))
	k := replayKinds()[0]
	data, _, err := k.read(context.Background(), f, "top/sub/app", to.AddDate(0, 0, -1), to, nil)
	if err != nil || data.Repo != "top/sub/app" || len(data.Pulls) != 1 {
		t.Fatalf("read = %+v, %v; want one pull request", data, err)
	}
	if f.owner != "top/sub" || f.name != "app" {
		t.Errorf("the tree was asked for %q, %q; want the subgroup in the owner", f.owner, f.name)
	}
	if _, _, err := k.read(context.Background(), f, "top/other", to.AddDate(0, 0, -1), to, nil); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a repository it can't read: %v; want ErrNotFound", err)
	}
}

func TestReplayKindExplain(t *testing.T) {
	t.Parallel()
	k := replayKinds()[0]
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	limit := &integration.Error{Status: 429, RateLimited: true, Until: now.Add(time.Hour)}
	other := errors.New("GitLab answered with something else")
	for _, c := range []struct {
		err   error
		token bool
		want  string
	}{
		{codehost.ErrNotFound, false, "without a token"},
		{codehost.ErrNotFound, true, "the token in GITLAB_TOKEN"},
		{limit, false, "Set GITLAB_TOKEN"},
		{limit, true, "fewer --days"},
		{other, true, other.Error()},
	} {
		if got := k.explain("a/b", c.token, now, c.err).Error(); !strings.Contains(got, c.want) {
			t.Errorf("explain(%v, %v) = %q; want %q in it", c.err, c.token, got, c.want)
		}
	}
}
