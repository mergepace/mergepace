package azuredevops

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

func webAdapter(t *testing.T, base string) *Adapter {
	t.Helper()
	a, err := New(Config{
		ID: "ado-1", BaseURL: base,
		Token: func(context.Context) (string, error) { return "x", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestPageLinks(t *testing.T) {
	t.Parallel()
	a := webAdapter(t, "https://dev.azure.com/acme/")
	repo := "acme/My Project/web app"
	p := "https://dev.azure.com/acme/My%20Project"
	want := map[codehost.Page]codehost.Link{
		codehost.PageRepo:      {Text: "Open on Azure DevOps", URL: p + "/_git/web%20app"},
		codehost.PageRules:     {Text: "Open the branch policies on Azure DevOps", URL: p + "/_settings/repositories?repo=web%20app&_a=policies"},
		codehost.PageIssues:    {Text: "Open work items on Azure DevOps", URL: p + "/_workitems"},
		codehost.PageEvents:    {Text: "Open the service hooks on Azure DevOps", URL: p + "/_settings/serviceHooks"},
		codehost.PageCISecrets: {Text: "Open the pipeline library on Azure DevOps", URL: p + "/_library"},
	}
	for page, l := range want {
		got, ok := a.PageLink(page, repo)
		if !ok || got != l {
			t.Errorf("%s: got %v, %v; want %v", page, got, ok, l)
		}
	}
	for _, page := range []codehost.Page{codehost.PageLabels, codehost.PageAlerts, codehost.PageInstall, codehost.PageOwnerInstall, "unknown"} {
		if _, ok := a.PageLink(page, repo); ok {
			t.Errorf("%s: want no page", page)
		}
	}
	for _, bad := range []string{"", "acme/p", "other/p/r", "acme/p/r/x", "acme/../r"} {
		if _, ok := a.PageLink(codehost.PageRepo, bad); ok {
			t.Errorf("repo %q: want false", bad)
		}
	}
}

func TestEditAndNewFileLinks(t *testing.T) {
	t.Parallel()
	a := webAdapter(t, "https://devops.example/tfs/DefaultCollection")
	repo := "DefaultCollection/proj/repo"
	got, ok := a.EditLink(repo, "feat/x y", "docs/my file.md")
	want := "https://devops.example/tfs/DefaultCollection/proj/_git/repo?path=/docs/my%20file.md&version=GBfeat/x%20y&_a=contents"
	if !ok || got != want {
		t.Errorf("EditLink = %q, %v; want %q", got, ok, want)
	}
	got, ok = a.NewFileLink(repo, "main", "a b.yml", "x: 1\n&y")
	want = "https://devops.example/tfs/DefaultCollection/proj/_git/repo?path=/a%20b.yml&version=GBmain&_a=contents&newFile=true&content=x%3A+1%0A%26y"
	if !ok || got != want {
		t.Errorf("NewFileLink = %q, %v; want %q", got, ok, want)
	}
	for _, c := range [][3]string{{"", "main", "f"}, {repo, "", "f"}, {repo, "main", ""}, {"x/y/z", "main", "f"}} {
		if _, ok := a.EditLink(c[0], c[1], c[2]); ok {
			t.Errorf("EditLink%v: want false", c)
		}
		if _, ok := a.NewFileLink(c[0], c[1], c[2], "c"); ok {
			t.Errorf("NewFileLink%v: want false", c)
		}
	}
}

func TestNewIssueLink(t *testing.T) {
	t.Parallel()
	a := webAdapter(t, "https://dev.azure.com/acme")
	got, ok := a.NewIssueLink("acme/p/r", "a & b", []string{"x", "y"})
	want := "https://dev.azure.com/acme/p/_workitems/create/Issue?%5BSystem.Description%5D=a+%26+b&%5BSystem.Tags%5D=x%3B+y"
	if !ok || got != want {
		t.Errorf("got %q, %v; want %q", got, ok, want)
	}
	got, ok = a.NewIssueLink("acme/p/r", "", nil)
	if !ok || got != "https://dev.azure.com/acme/p/_workitems/create/Issue" {
		t.Errorf("empty = %q, %v", got, ok)
	}
	if _, ok := a.NewIssueLink("", "b", nil); ok {
		t.Error("no repository: want false")
	}
	if a.WebBase() != "https://dev.azure.com/acme" {
		t.Errorf("WebBase = %q", a.WebBase())
	}
}

func TestChangeAndIssueLinks(t *testing.T) {
	t.Parallel()
	a := webAdapter(t, "https://dev.azure.com/acme/")
	repo := "acme/My Project/web app"
	p := "https://dev.azure.com/acme/My%20Project"
	if got, ok := a.ChangeLink(repo, 7); !ok || got != p+"/_git/web%20app/pullrequest/7" {
		t.Errorf("ChangeLink = %q, %v", got, ok)
	}
	if got, ok := a.IssueLink(repo, 3); !ok || got != p+"/_workitems/edit/3" {
		t.Errorf("IssueLink = %q, %v", got, ok)
	}
	for _, bad := range []string{"", "acme/web app", "other/My Project/web app"} {
		if _, ok := a.ChangeLink(bad, 7); ok {
			t.Errorf("ChangeLink(%q) should be false", bad)
		}
		if _, ok := a.IssueLink(bad, 3); ok {
			t.Errorf("IssueLink(%q) should be false", bad)
		}
	}
	if _, ok := a.ChangeLink(repo, 0); ok {
		t.Error("a change link without a number")
	}
	if _, ok := a.IssueLink(repo, 0); ok {
		t.Error("an issue link without a number")
	}
}
