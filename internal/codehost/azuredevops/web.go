package azuredevops

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
)

// The adapter's own pages: links built from strings on the configured
// address, with no call to the host (docs/design/hosts, "Open on [host]").
var (
	_ codehost.Web       = (*Adapter)(nil)
	_ codehost.Pages     = (*Adapter)(nil)
	_ codehost.Editor    = (*Adapter)(nil)
	_ codehost.NewFiler  = (*Adapter)(nil)
	_ codehost.NewIssuer = (*Adapter)(nil)
)

// ChangeLinker is how links to one change or issue are made.
var _ codehost.ChangeLinker = (*Adapter)(nil)

// WebBase is the organization's web address, without a closing slash.
func (a *Adapter) WebBase() string { return a.base }

// project splits repo ("organization/project/repository") into the
// project's and the repository's names, each escaped for a path. False
// when repo isn't one of this organization's.
func (a *Adapter) project(repo string) (project, name string, ok bool) {
	parts, ok := segments(repo)
	if !ok || len(parts) != 3 || !strings.EqualFold(parts[0], a.org) {
		return "", "", false
	}
	return url.PathEscape(parts[1]), url.PathEscape(parts[2]), true
}

// PageLink links to one of Azure DevOps' pages, in the words pages show.
// It has no labels page and no alerts page (false), and its installs are
// the organization's own, so those pages are false too.
func (a *Adapter) PageLink(p codehost.Page, repo string) (codehost.Link, bool) {
	project, name, ok := a.project(repo)
	if !ok {
		return codehost.Link{}, false
	}
	proj := a.base + "/" + project
	switch p {
	case codehost.PageRepo:
		return codehost.Link{Text: "Open on " + title, URL: proj + "/_git/" + name}, true
	case codehost.PageRules:
		return codehost.Link{Text: "Open the branch policies on " + title, URL: proj + "/_settings/repositories?repo=" + name + "&_a=policies"}, true
	case codehost.PageIssues:
		return codehost.Link{Text: "Open work items on " + title, URL: proj + "/_workitems"}, true
	case codehost.PageEvents:
		return codehost.Link{Text: "Open the service hooks on " + title, URL: proj + "/_settings/serviceHooks"}, true
	case codehost.PageCISecrets:
		return codehost.Link{Text: "Open the pipeline library on " + title, URL: proj + "/_library"}, true
	}
	return codehost.Link{}, false
}

// ChangeLink links to pull request n of repo; false without a repository or a
// number.
func (a *Adapter) ChangeLink(repo string, n int) (string, bool) {
	project, name, ok := a.project(repo)
	if !ok || n <= 0 {
		return "", false
	}
	return a.base + "/" + project + "/_git/" + name + "/pullrequest/" + strconv.Itoa(n), true
}

// IssueLink links to work item n of repo's project; false without a
// repository or a number.
func (a *Adapter) IssueLink(repo string, n int) (string, bool) {
	project, _, ok := a.project(repo)
	if !ok || n <= 0 {
		return "", false
	}
	return a.base + "/" + project + "/_workitems/edit/" + strconv.Itoa(n), true
}

// file is the address of file on branch of repo, with extra query parts
// after it; false without a repository, branch or file. Each part of the
// branch and the file is escaped on its own, so a slash stays.
func (a *Adapter) file(repo, branch, file, extra string) (string, bool) {
	project, name, ok := a.project(repo)
	if !ok || branch == "" || file == "" {
		return "", false
	}
	return a.base + "/" + project + "/_git/" + name + "?path=/" + escapePath(strings.TrimPrefix(file, "/")) +
		"&version=GB" + escapePath(branch) + "&_a=contents" + extra, true
}

// EditLink links to the file on branch, where Azure DevOps' editor opens.
func (a *Adapter) EditLink(repo, branch, file string) (string, bool) {
	return a.file(repo, branch, file, "")
}

// NewFileLink links to adding file on branch, filled in with content.
func (a *Adapter) NewFileLink(repo, branch, file, content string) (string, bool) {
	extra := "&newFile=true"
	if content != "" {
		extra += "&content=" + url.QueryEscape(content)
	}
	return a.file(repo, branch, file, extra)
}

// NewIssueLink links to a new work item (an Issue) in repo's project,
// with body as its description and labels as its tags.
func (a *Adapter) NewIssueLink(repo, body string, labels []string) (string, bool) {
	project, _, ok := a.project(repo)
	if !ok {
		return "", false
	}
	var q []string
	if body != "" {
		q = append(q, url.QueryEscape("[System.Description]")+"="+url.QueryEscape(body))
	}
	if len(labels) > 0 {
		q = append(q, url.QueryEscape("[System.Tags]")+"="+url.QueryEscape(strings.Join(labels, "; ")))
	}
	u := a.base + "/" + project + "/_workitems/create/Issue"
	if len(q) > 0 {
		u += "?" + strings.Join(q, "&")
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
