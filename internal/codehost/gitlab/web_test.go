package gitlab

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

var (
	_ codehost.Web       = (*Adapter)(nil)
	_ codehost.Pages     = (*Adapter)(nil)
	_ codehost.Editor    = (*Adapter)(nil)
	_ codehost.NewFiler  = (*Adapter)(nil)
	_ codehost.NewIssuer = (*Adapter)(nil)
)

func webAdapter(t *testing.T, base string) *Adapter {
	t.Helper()
	a, err := New(Config{ID: "gl", BaseURL: base, Token: func(context.Context) (string, error) { return "x", nil }})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestWebBase(t *testing.T) {
	t.Parallel()
	if got := webAdapter(t, "https://git.example.com/gl/").WebBase(); got != "https://git.example.com/gl" {
		t.Errorf("WebBase = %q", got)
	}
}

func TestPageLink(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"https://gitlab.com", "https://git.example.com/gl"} {
		a := webAdapter(t, base)
		gl := base + "/group/sub/proj"
		for _, c := range []struct {
			p         codehost.Page
			text, url string
		}{
			{codehost.PageRepo, "Open on GitLab", gl},
			{codehost.PageLabels, "Open labels on GitLab", gl + "/-/labels"},
			{codehost.PageRules, "Open the protected branches on GitLab", gl + "/-/settings/repository"},
			{codehost.PageIssues, "Open issues on GitLab", gl + "/-/issues"},
			{codehost.PageEvents, "See what GitLab sent", gl + "/-/hooks"},
			{codehost.PageCISecrets, "Open the CI/CD variables on GitLab", gl + "/-/settings/ci_cd"},
		} {
			l, ok := a.PageLink(c.p, "group/sub/proj")
			if !ok || l.Text != c.text || l.URL != c.url {
				t.Errorf("%s %s: got %+v %v, want %q %q", base, c.p, l, ok, c.text, c.url)
			}
			if _, ok := a.PageLink(c.p, ""); ok {
				t.Errorf("%s %s without a repository: want false", base, c.p)
			}
		}
		for _, p := range []codehost.Page{codehost.PageInstall, codehost.PageOwnerInstall, codehost.PageAlerts, "unknown"} {
			if l, ok := a.PageLink(p, "group/proj"); ok {
				t.Errorf("%s: want no link, got %+v", p, l)
			}
		}
	}
}

func TestEditLink(t *testing.T) {
	t.Parallel()
	a := webAdapter(t, "https://git.example.com/gl")
	got, ok := a.EditLink("g/p", "feat/x y", "docs/my file.md")
	if want := "https://git.example.com/gl/g/p/-/edit/feat/x%20y/docs/my%20file.md"; !ok || got != want {
		t.Errorf("got %q %v, want %q", got, ok, want)
	}
	for _, c := range [][3]string{{"", "main", "f"}, {"g/p", "", "f"}, {"g/p", "main", ""}} {
		if _, ok := a.EditLink(c[0], c[1], c[2]); ok {
			t.Errorf("%v: want false", c)
		}
	}
}

func TestNewFileLink(t *testing.T) {
	t.Parallel()
	a := webAdapter(t, "https://gitlab.com")
	got, ok := a.NewFileLink("g/p", "feat/x", "dir/a b.yml", "k: v & w\n")
	want := "https://gitlab.com/g/p/-/new/feat/x?content=k%3A+v+%26+w%0A&file_name=dir%2Fa+b.yml"
	if !ok || got != want {
		t.Errorf("got %q %v, want %q", got, ok, want)
	}
	for _, c := range [][3]string{{"", "main", "f"}, {"g/p", "", "f"}, {"g/p", "main", ""}} {
		if _, ok := a.NewFileLink(c[0], c[1], c[2], "c"); ok {
			t.Errorf("%v: want false", c)
		}
	}
}

func TestNewIssueLink(t *testing.T) {
	t.Parallel()
	a := webAdapter(t, "https://gitlab.com")
	for _, c := range []struct {
		body   string
		labels []string
		want   string
	}{
		{"", nil, "https://gitlab.com/g/p/-/issues/new"},
		{"a & b", nil, "https://gitlab.com/g/p/-/issues/new?issue%5Bdescription%5D=a+%26+b"},
		{"hi", []string{"mergepace:task", `bad"one`}, "https://gitlab.com/g/p/-/issues/new?issue%5Bdescription%5D=hi%0A%0A%2Flabel+~%22mergepace%3Atask%22"},
		{"", []string{"x"}, "https://gitlab.com/g/p/-/issues/new?issue%5Bdescription%5D=%2Flabel+~%22x%22"},
	} {
		got, ok := a.NewIssueLink("g/p", c.body, c.labels)
		if !ok || got != c.want {
			t.Errorf("%q %v: got %q, want %q", c.body, c.labels, got, c.want)
		}
	}
	if _, ok := a.NewIssueLink("", "b", nil); ok {
		t.Error("without a repository: want false")
	}
}

var _ codehost.ChangeLinker = (*Adapter)(nil)

func TestChangeAndIssueLinks(t *testing.T) {
	t.Parallel()
	a := webAdapter(t, "https://git.example.com/gl")
	if got, ok := a.ChangeLink("group/sub/proj", 7); !ok || got != "https://git.example.com/gl/group/sub/proj/-/merge_requests/7" {
		t.Errorf("ChangeLink = %q, %v", got, ok)
	}
	if got, ok := a.IssueLink("group/proj", 3); !ok || got != "https://git.example.com/gl/group/proj/-/issues/3" {
		t.Errorf("IssueLink = %q, %v", got, ok)
	}
	if _, ok := a.ChangeLink("", 7); ok {
		t.Error("a link without a repository")
	}
	if _, ok := a.IssueLink("group/proj", 0); ok {
		t.Error("a link without a number")
	}
}
