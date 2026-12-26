package bitbucket

import (
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

func TestPageLinks(t *testing.T) {
	t.Parallel()
	for _, web := range []string{"", "https://bb.example.com/"} {
		base := DefaultWeb
		if web != "" {
			base = "https://bb.example.com"
		}
		a := New(Config{ID: "x", Web: web})
		if got := a.WebBase(); got != base {
			t.Errorf("WebBase(%q) = %q, want %q", web, got, base)
		}
		r := base + "/ws/repo"
		want := map[codehost.Page]codehost.Link{
			codehost.PageRepo:      {Text: "Open on Bitbucket", URL: r},
			codehost.PageRules:     {Text: "Open the rules on Bitbucket", URL: r + "/admin/branch-restrictions"},
			codehost.PageIssues:    {Text: "Open issues on Bitbucket", URL: r + "/issues"},
			codehost.PageEvents:    {Text: "See what Bitbucket sent", URL: r + "/admin/webhooks"},
			codehost.PageCISecrets: {Text: "Open the pipeline variables on Bitbucket", URL: r + "/admin/addon/admin/pipelines/repository-variables"},
		}
		for p, l := range want {
			if got, ok := a.PageLink(p, "ws/repo"); !ok || got != l {
				t.Errorf("%s %q: got %+v %v, want %+v", web, p, got, ok, l)
			}
		}
		for _, p := range []codehost.Page{codehost.PageLabels, codehost.PageAlerts, codehost.PageInstall, codehost.PageOwnerInstall} {
			if _, ok := a.PageLink(p, "ws/repo"); ok {
				t.Errorf("%q should have no link", p)
			}
		}
		if _, ok := a.PageLink(codehost.PageRepo, ""); ok {
			t.Error("no repository should give false")
		}
	}
}

func TestEditAndNewLinks(t *testing.T) {
	t.Parallel()
	a := New(Config{Web: "https://bb.example.com/"})
	if got, ok := a.EditLink("ws/repo", "feat/x y", "docs/a b.md"); !ok || got != "https://bb.example.com/ws/repo/src/feat/x%20y/docs/a%20b.md?mode=edit" {
		t.Errorf("EditLink = %q %v", got, ok)
	}
	if got, ok := a.NewFileLink("ws/repo", "feat/x", "a b.yml", "k: v&x\n"); !ok || got != "https://bb.example.com/ws/repo/create-file/feat/x?content=k%3A+v%26x%0A&filename=a+b.yml" {
		t.Errorf("NewFileLink = %q %v", got, ok)
	}
	if got, ok := a.NewIssueLink("ws/repo", "a & b", []string{"bug"}); !ok || got != "https://bb.example.com/ws/repo/issues/new?content=a+%26+b" {
		t.Errorf("NewIssueLink = %q %v", got, ok)
	}
	if got, ok := a.NewIssueLink("ws/repo", "", nil); !ok || got != "https://bb.example.com/ws/repo/issues/new" {
		t.Errorf("NewIssueLink empty = %q %v", got, ok)
	}
	for _, c := range [][3]string{{"", "b", "f"}, {"r", "", "f"}, {"r", "b", ""}} {
		if _, ok := a.EditLink(c[0], c[1], c[2]); ok {
			t.Errorf("EditLink%v should be false", c)
		}
		if _, ok := a.NewFileLink(c[0], c[1], c[2], "x"); ok {
			t.Errorf("NewFileLink%v should be false", c)
		}
	}
	if _, ok := a.NewIssueLink("", "x", nil); ok {
		t.Error("NewIssueLink without repo should be false")
	}
}

func TestChangeAndIssueLinks(t *testing.T) {
	t.Parallel()
	a := New(Config{ID: "x", Web: "https://bb.example.com/"})
	if got, ok := a.ChangeLink("ws/repo", 7); !ok || got != "https://bb.example.com/ws/repo/pull-requests/7" {
		t.Errorf("ChangeLink = %q, %v", got, ok)
	}
	if got, ok := a.IssueLink("ws/repo", 3); !ok || got != "https://bb.example.com/ws/repo/issues/3" {
		t.Errorf("IssueLink = %q, %v", got, ok)
	}
	if _, ok := a.ChangeLink("", 7); ok {
		t.Error("a change link without a repository")
	}
	if _, ok := a.IssueLink("", 3); ok {
		t.Error("an issue link without a repository")
	}
	if _, ok := a.ChangeLink("ws/repo", 0); ok {
		t.Error("a change link without a number")
	}
	if _, ok := a.IssueLink("ws/repo", 0); ok {
		t.Error("an issue link without a number")
	}
}
