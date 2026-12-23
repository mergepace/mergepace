package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// A public GitLab or Bitbucket project reads with no token; Azure DevOps
// always needs one and its organization's address.
func TestNewReplaySource(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, kind, url string
		env             map[string]string
		wantTitle       string
		wantErr         string
	}{
		{name: "gitlab no token", kind: "gitlab", wantTitle: "GitLab"},
		{name: "gitlab own server", kind: "gitlab", url: "https://git.example.com/", env: map[string]string{"GITLAB_TOKEN": "x"}, wantTitle: "GitLab"},
		{name: "gitlab plain http", kind: "gitlab", url: "http://git.example.com", wantErr: "starts with https://"},
		{name: "bitbucket no token", kind: "bitbucket", wantTitle: "Bitbucket"},
		{name: "bitbucket has no own server", kind: "bitbucket", url: "https://x.example", wantErr: "Leave --host-url out"},
		{name: "azure needs the organization", kind: "azuredevops", env: map[string]string{"AZURE_DEVOPS_TOKEN": "x"}, wantErr: "--host-url"},
		{name: "azure needs a token", kind: "azuredevops", url: "https://dev.azure.com/acme", wantErr: "AZURE_DEVOPS_TOKEN"},
		{name: "azure", kind: "azuredevops", url: "https://dev.azure.com/acme", env: map[string]string{"AZURE_DEVOPS_TOKEN": "x"}, wantTitle: "Azure DevOps"},
		{name: "azure bad address", kind: "azuredevops", url: "ftp://x", env: map[string]string{"AZURE_DEVOPS_TOKEN": "x"}, wantErr: "organization"},
		{name: "unknown", kind: "svn", wantErr: "--host must be"},
	} {
		s, err := newReplaySource(c.kind, c.url, envOf(c.env), time.Now)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%s: err = %v; want %q", c.name, err, c.wantErr)
			}
			continue
		}
		if err != nil || s.title != c.wantTitle || s.host == nil || s.trees == nil {
			t.Errorf("%s: %+v, %v", c.name, s, err)
		}
	}
}

func TestSplitHostRepo(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in, owner, name string
		ok              bool
	}{
		{"acme/app", "acme", "app", true},
		{"group/sub/app", "group/sub", "app", true},
		{"org/project/repo", "org/project", "repo", true},
		{"app", "", "", false},
		{"/app", "", "", false},
		{"acme/", "", "", false},
		{"a//b", "", "", false},
		{"a/../b", "", "", false},
		{"a/b c", "", "", false},
	} {
		o, n, ok := splitHostRepo(c.in)
		if o != c.owner || n != c.name || ok != c.ok {
			t.Errorf("%q = %q, %q, %v", c.in, o, n, ok)
		}
	}
}

// Every refusal names the variable to set, and never the token's value.
func TestReplaySourceErrorsNameTheVariable(t *testing.T) {
	t.Parallel()
	anon, _ := newReplaySource("gitlab", "", envOf(nil), time.Now)
	withTok, _ := newReplaySource("gitlab", "", envOf(map[string]string{"GITLAB_TOKEN": "s3cret-value"}), time.Now)
	limit := &integration.Error{Status: http.StatusTooManyRequests, RateLimited: true, Until: time.Now().Add(10 * time.Minute)}
	for _, c := range []struct {
		name string
		s    *replaySource
		err  error
		want string
	}{
		{"not found, no token", anon, codehost.ErrNotFound, "set GITLAB_TOKEN"},
		{"not found, token", withTok, codehost.ErrNotFound, "GITLAB_TOKEN is right"},
		{"refused", withTok, &integration.Error{Status: http.StatusUnauthorized}, "GITLAB_TOKEN"},
		{"limit, no token", anon, limit, "Set GITLAB_TOKEN"},
		{"limit, token", withTok, limit, "fewer --days"},
	} {
		got := c.s.error("top/sub/app", c.err)
		if got == nil || !strings.Contains(got.Error(), c.want) || strings.Contains(got.Error(), "s3cret") {
			t.Errorf("%s: %v; want %q", c.name, got, c.want)
		}
	}
	other := errors.New("boom")
	if got := anon.error("a/b", other); got != other {
		t.Errorf("an unknown error changed to %v", got)
	}
}
