// Package githubhost is the GitHub App's adapter for codehost: which
// optional permissions the App can ask an installation to accept, and
// which an installation has. Calls go through internal/ghapp, the
// configured host's own client (AGENTS.md, "Until then").
package githubhost

import (
	"context"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
)

// App is what this adapter needs of the GitHub App (*ghapp.App).
type App interface {
	Permissions(ctx context.Context) (map[string]string, error)
	Access(ctx context.Context, owner, name string) (ghapp.Access, error)
	Recheck(owner, name string)
	WebBase() string
}

var _ App = (*ghapp.App)(nil)

// Host is GitHub, through the Mergepace GitHub App.
type Host struct {
	App App
}

var (
	_ codehost.Permissions  = Host{}
	_ codehost.Rechecker    = Host{}
	_ codehost.Biller       = Host{}
	_ codehost.Pages        = Host{}
	_ codehost.Editor       = Host{}
	_ codehost.StarterTests = Host{}

	_ codehost.CodeownersReader = Host{}
)

// optional are GitHub's optional permissions, in the order pages show
// them: the permission key in GitHub's API, its words on GitHub, and the
// needs it covers. docs/github-app.md lists the same.
var optional = []struct {
	key, words string
	asks       []codehost.Ask
}{
	{"issues", "Issues, read and write", []codehost.Ask{
		{Need: codehost.Labels, Title: "Let Mergepace manage labels", Button: "Allow labels"},
		{Need: codehost.StatusIssue, Title: "Let Mergepace keep a status issue", Button: "Allow the status issue"},
	}},
	{"actions", "Actions, read and write", []codehost.Ask{
		{Need: codehost.CIAgents, Title: "Let Mergepace start agents in CI", Button: "Allow CI agents"},
	}},
	{"workflows", "Workflows, read and write", []codehost.Ask{
		{Need: codehost.Workflows, Title: "Let Mergepace open a pull request with the workflow file", Button: "Allow workflows"},
	}},
}

// WebBase is the address of GitHub's web pages (or the Enterprise
// server's).
func (h Host) WebBase() string { return h.App.WebBase() }

// web is GitHub's pages at the App's address, github.com when the App
// doesn't know it (a bad API address), so links are never relative.
func (h Host) web() Web {
	if b := strings.TrimRight(h.WebBase(), "/"); b != "" {
		return Web(b)
	}
	return DefaultWeb
}

// Billing links to where owner's plan is changed (Web.Billing).
func (h Host) Billing(owner string) []codehost.Link { return h.web().Billing(owner) }

// Plan names the plans that allow required checks on a private repository.
func (h Host) Plan() string { return h.web().Plan() }

// PageLink links to one of GitHub's pages (Web.PageLink).
func (h Host) PageLink(p codehost.Page, repo string) (codehost.Link, bool) {
	return h.web().PageLink(p, repo)
}

// EditLink links to editing one file on one branch (Web.EditLink).
func (h Host) EditLink(repo, branch, file string) (string, bool) {
	return h.web().EditLink(repo, branch, file)
}

// NewFileLink links to adding one new file on one branch (Web.NewFileLink).
func (h Host) NewFileLink(repo, branch, file, content string) (string, bool) {
	return h.web().NewFileLink(repo, branch, file, content)
}

// NewIssueLink links to opening a new issue (Web.NewIssueLink).
func (h Host) NewIssueLink(repo, body string, labels []string) (string, bool) {
	return h.web().NewIssueLink(repo, body, labels)
}

// Web is GitHub's web pages at one address (no closing slash): the App's,
// or github.com (DefaultWeb) on a server without the App.
type Web string

// DefaultWeb is github.com's pages.
const DefaultWeb Web = "https://github.com"

var (
	_ codehost.Biller       = Web("")
	_ codehost.Pages        = Web("")
	_ codehost.Editor       = Web("")
	_ codehost.NewFiler     = Web("")
	_ codehost.NewIssuer    = Web("")
	_ codehost.StarterTests = Web("")

	_ codehost.CodeownersReader = Host{}
	_ codehost.CodeownersReader = Web("")
)

// Billing links to where owner's plan is changed: GitHub Team for an
// organization, GitHub Pro for a personal account. Which one owner is
// isn't asked (it would cost a call for a link), so both are offered.
func (w Web) Billing(owner string) []codehost.Link {
	web := strings.TrimRight(string(w), "/")
	return []codehost.Link{
		{Text: "GitHub Team for this organization", URL: web + "/organizations/" + url.PathEscape(owner) + "/settings/billing"},
		{Text: "GitHub Pro for a personal account", URL: web + "/settings/billing"},
	}
}

// Plan names the plans Billing links to (github.PlanNeeded, which the
// Setup facts carry too).
func (Web) Plan() string { return github.PlanNeeded }

// PageLink links to one of GitHub's pages, in the words pages show.
func (w Web) PageLink(p codehost.Page, repo string) (codehost.Link, bool) {
	web := strings.TrimRight(string(w), "/")
	gh := web + "/" + repo
	switch p {
	case codehost.PageInstall:
		return codehost.Link{Text: "Review on GitHub", URL: web + "/settings/installations"}, true
	case codehost.PageOwnerInstall:
		owner, _, _ := strings.Cut(repo, "/")
		if owner == "" {
			return codehost.Link{}, false
		}
		return codehost.Link{Text: "Review on GitHub", URL: web + "/organizations/" + url.PathEscape(owner) + "/settings/installations"}, true
	case codehost.PageRepo:
		return codehost.Link{Text: "Open on GitHub", URL: gh}, true
	case codehost.PageLabels:
		return codehost.Link{Text: "Open labels on GitHub", URL: gh + "/labels"}, true
	case codehost.PageRules:
		return codehost.Link{Text: "Open the rules on GitHub", URL: gh + "/settings/rules"}, true
	case codehost.PageIssues:
		return codehost.Link{Text: "Open issues on GitHub", URL: gh + "/issues"}, true
	case codehost.PageAlerts:
		return codehost.Link{Text: "Open on GitHub", URL: gh + "/security"}, true
	case codehost.PageAlertsOn:
		return codehost.Link{Text: "Turn them on in GitHub", URL: gh + "/settings/security_analysis"}, true
	case codehost.PageEvents:
		return codehost.Link{Text: "See what GitHub sent", URL: web + "/settings/apps"}, true
	case codehost.PageCISecrets:
		return codehost.Link{Text: "Open the Actions secrets on GitHub", URL: gh + "/settings/secrets/actions"}, true
	case codehost.PageAccess:
		return codehost.Link{Text: "Add someone on GitHub", URL: gh + "/settings/access"}, true
	}
	return codehost.Link{}, false
}

// EditLink links to GitHub's editor for file on branch of repo; false
// without a repository, branch or file. Each part of the branch and the
// file is escaped on its own, so a branch with a slash keeps it.
func (w Web) EditLink(repo, branch, file string) (string, bool) {
	if repo == "" || branch == "" || file == "" {
		return "", false
	}
	web := strings.TrimRight(string(w), "/")
	return web + "/" + repo + "/edit/" + escapePath(branch) + "/" + escapePath(file), true
}

// NewFileLink links to GitHub's page for adding file on branch of repo,
// filled in with content; false without a repository, branch or file. The
// branch keeps its slashes, as in EditLink.
func (w Web) NewFileLink(repo, branch, file, content string) (string, bool) {
	if repo == "" || branch == "" || file == "" {
		return "", false
	}
	web := strings.TrimRight(string(w), "/")
	q := url.Values{"filename": {file}, "value": {content}}
	return web + "/" + repo + "/new/" + escapePath(branch) + "?" + q.Encode(), true
}

// NewIssueLink links to GitHub's page for opening an issue in repo, filled
// in with body and labels (GitHub reads them comma-separated); false
// without a repository.
func (w Web) NewIssueLink(repo, body string, labels []string) (string, bool) {
	if repo == "" {
		return "", false
	}
	web := strings.TrimRight(string(w), "/")
	q := url.Values{}
	if body != "" {
		q.Set("body", body)
	}
	if len(labels) > 0 {
		q.Set("labels", strings.Join(labels, ","))
	}
	u := web + "/" + repo + "/issues/new"
	if len(q) > 0 {
		u += "?" + q.Encode()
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

// CodeownersPaths is where GitHub reads CODEOWNERS from, first match wins:
// .github/, then the root, then docs/ (GitHub's docs, "About code owners").
func (Host) CodeownersPaths() []string { return Web("").CodeownersPaths() }

// CodeownersPaths is where GitHub reads CODEOWNERS from, as Host says, for
// a server without the App.
func (Web) CodeownersPaths() []string {
	return []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}
}

// Name is the registered name.
func (Host) Name() string { return "github" }

// Spec describes the adapter.
func (Host) Spec() integration.Spec {
	return integration.Spec{Name: "github", Title: "GitHub", Area: integration.AreaCodeHost, Docs: "docs/github-app.md", HostFolder: ".github"}
}

// Asks lists the optional permissions the App itself asks for (its owner
// set them on GitHub): an installation can accept only those.
func (h Host) Asks(ctx context.Context) ([]codehost.Ask, error) {
	perms, err := h.App.Permissions(ctx)
	if err != nil {
		return nil, err
	}
	var out []codehost.Ask
	for _, p := range optional {
		if !ghapp.Writes(perms[p.key]) {
			continue
		}
		for _, a := range p.asks {
			a.Permission = p.words
			out = append(out, a)
		}
	}
	return out, nil
}

// Access says which needs repo's installation allows, and links to its
// settings page on GitHub, where pending permission requests are accepted.
func (h Host) Access(ctx context.Context, repo string) (codehost.Access, error) {
	owner, name, _ := strings.Cut(repo, "/")
	acc, err := h.App.Access(ctx, owner, name)
	if err != nil {
		return codehost.Access{}, err
	}
	out := codehost.Access{Allowed: map[codehost.Need]bool{}, URL: acc.URL}
	for _, p := range optional {
		for _, a := range p.asks {
			out.Allowed[a.Need] = acc.Allows(p.key)
		}
	}
	return out, nil
}

// Recheck forgets what is cached about repo's installation, so the next
// Access reads it from GitHub again.
func (h Host) Recheck(repo string) {
	owner, name, _ := strings.Cut(repo, "/")
	h.App.Recheck(owner, name)
}

// StarterTestRunPath is where the starter test run goes.
const StarterTestRunPath = ".github/workflows/tests.yml"

// starterTestRun runs the tests of the repository's own kind on every pull
// request. It finds the kind by the files in the repository and stops with
// a plain line when it knows none, so nobody gets a green check that
// tested nothing. It sets up the Go, Node or Python version the repository
// asks for, each only when its version file is there. It uses no secrets.
const starterTestRun = `# Runs this repository's tests on every pull request. Mergepace added it.
# It picks the way to run them from the files in the repository. If yours
# isn't listed, replace the "Run the tests" step with your own command.
name: tests
on:
  pull_request:
permissions:
  contents: read
jobs:
  tests:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - name: Set up Go
        if: hashFiles('go.mod') != ''
        uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - name: Set up Node
        if: hashFiles('.nvmrc') != ''
        uses: actions/setup-node@v4
        with:
          node-version-file: .nvmrc
      - name: Set up Node
        if: hashFiles('.nvmrc') == '' && hashFiles('.node-version') != ''
        uses: actions/setup-node@v4
        with:
          node-version-file: .node-version
      - name: Set up Python
        if: hashFiles('.python-version') != ''
        uses: actions/setup-python@v5
        with:
          python-version-file: .python-version
      - name: Run the tests
        run: |
          if [ -f go.mod ]; then
            go test ./...
          elif [ -f package.json ]; then
            npm ci
            npm test
          elif [ -f Cargo.toml ]; then
            cargo test
          elif [ -f pyproject.toml ] || [ -f requirements.txt ]; then
            python -m pip install pytest
            if [ -f requirements.txt ]; then python -m pip install -r requirements.txt; fi
            python -m pytest
          elif [ -f Makefile ] && grep -q '^test:' Makefile; then
            make test
          else
            echo "No tests found to run. Edit .github/workflows/tests.yml and put your test command in the 'Run the tests' step."
            exit 1
          fi
`

// StarterTestRun is a GitHub Actions workflow that runs the repository's
// tests on pull requests.
func (Host) StarterTestRun() (string, string, bool) { return Web("").StarterTestRun() }

// StarterTestRun is a GitHub Actions workflow that runs the repository's
// tests on pull requests, for a server without the App.
func (Web) StarterTestRun() (string, string, bool) {
	return StarterTestRunPath, starterTestRun, true
}

// LightFirstStepPath is where the light first step goes.
const LightFirstStepPath = ".github/workflows/mergepace-first-step.yml"

// lightFirstStep is docs/ci.md's GitHub Actions job as a workflow of its
// own. It uses no secrets: only the run's own read-only token.
const lightFirstStep = `# Mergepace's light first step (docs/ci.md). Mergepace added it.
# It says run=false when a newer commit's run replaces this one. To use it,
# copy the pace job into the workflow file that runs your tests ("needs" only
# finds jobs of its own file). There, add "needs: pace" to your slow jobs and "if: ${{ !cancelled() && needs.pace.outputs.run != 'false' }}".
name: mergepace-first-step
on:
  pull_request:
  push:
permissions:
  contents: read
  actions: read
jobs:
  pace:
    runs-on: ubuntu-latest
    outputs:
      run: ${{ steps.gate.outputs.run }}
    steps:
      - uses: actions/setup-go@v5
        with:
          go-version: "1.27"
      - id: gate
        run: go run github.com/mergepace/mergepace/cmd/mergepace@v0.1.0 ci
        env:
          GITHUB_TOKEN: ${{ github.token }}
`

// LightFirstStep is Mergepace's light first step as a GitHub Actions
// workflow.
func (Host) LightFirstStep() (string, string, bool) { return Web("").LightFirstStep() }

// LightFirstStep is Mergepace's light first step as a GitHub Actions
// workflow, for a server without the App.
func (Web) LightFirstStep() (string, string, bool) {
	return LightFirstStepPath, lightFirstStep, true
}
