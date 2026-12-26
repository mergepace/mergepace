package bitbucket

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
)

var (
	_ codehost.Web       = (*Adapter)(nil)
	_ codehost.Pages     = (*Adapter)(nil)
	_ codehost.Editor    = (*Adapter)(nil)
	_ codehost.NewFiler  = (*Adapter)(nil)
	_ codehost.NewIssuer = (*Adapter)(nil)
)

// ChangeLinker is how links to one change or issue are made.
var _ codehost.ChangeLinker = (*Adapter)(nil)

// WebBase is the address of Bitbucket's web pages, without a closing slash.
func (a *Adapter) WebBase() string { return a.web }

// PageLink links to one of Bitbucket's pages, in the words pages show. repo
// is "workspace/repository". A page Bitbucket has none for (labels, alerts,
// the install pages) gives false, so the screen keeps its fallback.
func (a *Adapter) PageLink(p codehost.Page, repo string) (codehost.Link, bool) {
	if repo == "" {
		return codehost.Link{}, false
	}
	base := a.web + "/" + escapePath(repo)
	switch p {
	case codehost.PageRepo:
		return codehost.Link{Text: "Open on Bitbucket", URL: base}, true
	case codehost.PageRules:
		return codehost.Link{Text: "Open the rules on Bitbucket", URL: base + "/admin/branch-restrictions"}, true
	case codehost.PageIssues:
		return codehost.Link{Text: "Open issues on Bitbucket", URL: base + "/issues"}, true
	case codehost.PageEvents:
		return codehost.Link{Text: "See what Bitbucket sent", URL: base + "/admin/webhooks"}, true
	case codehost.PageCISecrets:
		return codehost.Link{Text: "Open the pipeline variables on Bitbucket", URL: base + "/admin/addon/admin/pipelines/repository-variables"}, true
	}
	return codehost.Link{}, false
}

// ChangeLink links to pull request n of repo; false without a repository or a
// number.
func (a *Adapter) ChangeLink(repo string, n int) (string, bool) {
	return a.numbered(repo, "/pull-requests/", n)
}

// IssueLink links to issue n of repo; false without a repository or a number.
func (a *Adapter) IssueLink(repo string, n int) (string, bool) {
	return a.numbered(repo, "/issues/", n)
}

// numbered links to the page numbered n under kind in repo.
func (a *Adapter) numbered(repo, kind string, n int) (string, bool) {
	if repo == "" || n <= 0 {
		return "", false
	}
	return a.web + "/" + escapePath(repo) + kind + strconv.Itoa(n), true
}

// EditLink links to the source view of file on branch of repo in edit mode;
// false without a repository, branch or file. Each part of the branch and the
// file is escaped on its own, so a branch with a slash keeps it.
func (a *Adapter) EditLink(repo, branch, file string) (string, bool) {
	if repo == "" || branch == "" || file == "" {
		return "", false
	}
	return a.web + "/" + escapePath(repo) + "/src/" + escapePath(branch) + "/" + escapePath(file) + "?mode=edit", true
}

// NewFileLink links to Bitbucket's page for adding file on branch of repo,
// filled in with content; false without a repository, branch or file.
func (a *Adapter) NewFileLink(repo, branch, file, content string) (string, bool) {
	if repo == "" || branch == "" || file == "" {
		return "", false
	}
	q := url.Values{"filename": {file}, "content": {content}}
	return a.web + "/" + escapePath(repo) + "/create-file/" + escapePath(branch) + "?" + q.Encode(), true
}

// NewIssueLink links to Bitbucket's page for opening an issue in repo, filled
// in with body. Its form has no labels to fill in, so labels are left out;
// false without a repository.
func (a *Adapter) NewIssueLink(repo, body string, _ []string) (string, bool) {
	if repo == "" {
		return "", false
	}
	u := a.web + "/" + escapePath(repo) + "/issues/new"
	if body != "" {
		u += "?" + url.Values{"content": {body}}.Encode()
	}
	return u, true
}

// escapePath escapes each part of a slash-separated path.
func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}
