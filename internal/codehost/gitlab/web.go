package gitlab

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

// WebBase is the configured server's web address, without a closing slash.
func (a *Adapter) WebBase() string { return a.base }

// project is the address of repo's project page; repo is "group/project"
// (or "group/subgroup/project"), each part escaped on its own. "" without a
// repository.
func (a *Adapter) project(repo string) string {
	if repo == "" {
		return ""
	}
	return a.base + "/" + escapePath(repo)
}

// PageLink links to one of GitLab's pages, in the words pages show. GitLab
// has no install to review and no alerts page every plan has, so those give
// false and the screen keeps its fallback.
func (a *Adapter) PageLink(p codehost.Page, repo string) (codehost.Link, bool) {
	switch p {
	case codehost.PageRepo, codehost.PageLabels, codehost.PageRules,
		codehost.PageIssues, codehost.PageEvents, codehost.PageCISecrets:
	default:
		return codehost.Link{}, false
	}
	gl := a.project(repo)
	if gl == "" {
		return codehost.Link{}, false
	}
	switch p {
	case codehost.PageRepo:
		return codehost.Link{Text: "Open on GitLab", URL: gl}, true
	case codehost.PageLabels:
		return codehost.Link{Text: "Open labels on GitLab", URL: gl + "/-/labels"}, true
	case codehost.PageRules:
		return codehost.Link{Text: "Open the protected branches on GitLab", URL: gl + "/-/settings/repository"}, true
	case codehost.PageIssues:
		return codehost.Link{Text: "Open issues on GitLab", URL: gl + "/-/issues"}, true
	case codehost.PageEvents:
		return codehost.Link{Text: "See what GitLab sent", URL: gl + "/-/hooks"}, true
	}
	return codehost.Link{Text: "Open the CI/CD variables on GitLab", URL: gl + "/-/settings/ci_cd"}, true
}

// ChangeLink links to merge request n of repo; false without a repository or
// a number.
func (a *Adapter) ChangeLink(repo string, n int) (string, bool) {
	if repo == "" || n <= 0 {
		return "", false
	}
	return a.project(repo) + "/-/merge_requests/" + strconv.Itoa(n), true
}

// IssueLink links to issue n of repo; false without a repository or a number.
func (a *Adapter) IssueLink(repo string, n int) (string, bool) {
	if repo == "" || n <= 0 {
		return "", false
	}
	return a.project(repo) + "/-/issues/" + strconv.Itoa(n), true
}

// EditLink links to GitLab's editor for file on branch of repo; false
// without a repository, branch or file. Each part of the branch and the
// file is escaped on its own, so a branch with a slash keeps it.
func (a *Adapter) EditLink(repo, branch, file string) (string, bool) {
	if repo == "" || branch == "" || file == "" {
		return "", false
	}
	return a.project(repo) + "/-/edit/" + escapePath(branch) + "/" + escapePath(file), true
}

// NewFileLink links to GitLab's page for adding file on branch of repo,
// filled in with content; false without a repository, branch or file.
func (a *Adapter) NewFileLink(repo, branch, file, content string) (string, bool) {
	if repo == "" || branch == "" || file == "" {
		return "", false
	}
	q := url.Values{"file_name": {file}, "content": {content}}
	return a.project(repo) + "/-/new/" + escapePath(branch) + "?" + q.Encode(), true
}

// NewIssueLink links to GitLab's page for opening an issue in repo, filled
// in with body. GitLab's link has no labels field, so labels go in as a
// "/label" line at the end of the description, which GitLab applies when the
// issue is created; a label whose name has a double quote is left out (it
// can't be written there). False without a repository.
func (a *Adapter) NewIssueLink(repo, body string, labels []string) (string, bool) {
	if repo == "" {
		return "", false
	}
	desc := body
	var tags []string
	for _, l := range labels {
		if l != "" && !strings.ContainsAny(l, "\"\r\n") {
			tags = append(tags, `~"`+l+`"`)
		}
	}
	if len(tags) > 0 {
		if desc != "" {
			desc += "\n\n"
		}
		desc += "/label " + strings.Join(tags, " ")
	}
	u := a.project(repo) + "/-/issues/new"
	if desc != "" {
		u += "?" + url.Values{"issue[description]": {desc}}.Encode()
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
