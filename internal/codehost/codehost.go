// Package codehost is what Mergepace asks of a code host beyond what every
// install gives: the optional permissions a choice needs (labels, the
// status issue, agents started in CI). Each code host's adapter lists what
// it can ask for and what a repository already allows; Plan turns a step's
// choices into one trip to the host, so a flow asks once, in the step that
// needs it (docs/design/ui, "Ask once, in the flow that needs it").
//
// Nothing here names a vendor: the GitHub adapter is in githubhost.
package codehost

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
)

// Need is something a choice needs the code host to allow. Stable across
// versions: pages, flows and stored state name them.
type Need string

// The needs known today. A host that allows one with every install simply
// reports it as allowed.
const (
	Labels      Need = "labels"       // create the task and question labels
	StatusIssue Need = "status_issue" // open and update the status issue
	CIAgents    Need = "ci_agents"    // start agents in CI
	Workflows   Need = "workflows"    // write workflow files, to open a pull request that adds one
)

// Ask is one optional permission a host can ask a person to accept.
type Ask struct {
	Need Need
	// Title is the plain name of what it allows, e.g. "Let Mergepace manage
	// labels".
	Title string
	// Button is the link's words without the arrow, e.g. "Allow labels".
	Button string
	// Permission is the permission in the host's own words, e.g. "Issues,
	// read and write", so the person knows what the host will show.
	Permission string
}

// Access is what a repository's install allows now.
type Access struct {
	// Allowed are the needs the install allows; a need missing is not
	// allowed.
	Allowed map[Need]bool
	// URL is the host page where a person accepts the asks for this
	// repository; "" when the host gave none.
	URL string
}

// Permissions is a code host's adapter for optional permissions.
type Permissions interface {
	integration.Named
	Spec() integration.Spec
	// Asks lists what this host can ask for here, in a stable order. A
	// need it can't ask for (on GitHub: the App's owner left the
	// permission out) isn't listed: a person does that part by hand.
	Asks(ctx context.Context) ([]Ask, error)
	// Access says what repo ("owner/name") allows now.
	Access(ctx context.Context, repo string) (Access, error)
}

// Rechecker is a Permissions that caches what a repository allows and can forget
// it, so a step a person comes back to (after accepting an ask on the
// host) reads it fresh.
type Rechecker interface {
	Recheck(repo string)
}

// Recheck makes h read repo's access fresh next time, when h caches it.
func Recheck(h Permissions, repo string) {
	if r, ok := h.(Rechecker); ok {
		r.Recheck(repo)
	}
}

// Web is a Permissions that knows the address of its web pages, so links to a
// repository, issue or pull request are right on every server of that host.
type Web interface {
	WebBase() string
}

// WebBase is h's web address without a closing slash; "" when h doesn't
// know it (the caller then keeps its default).
func WebBase(h Permissions) string {
	if w, ok := h.(Web); ok {
		return strings.TrimRight(w.WebBase(), "/")
	}
	return ""
}

// Link is a link to one of the host's own pages.
type Link struct {
	// Text is the link's words without the arrow, e.g. "Upgrade the
	// plan".
	Text string
	URL  string
}

// Planner names the plans that decide what a repository may use (on
// GitHub: required checks on a private repository). A Biller is one; so
// is a host's reader of the Setup facts, which has no Permissions to ask.
type Planner interface {
	// Plan names the plans that allow it, in the host's own words, to
	// finish "It needs …"; "" when the host doesn't say.
	Plan() string
}

// Biller is a Permissions whose plans decide what a repository may use, and that
// knows where a person changes the plan.
type Biller interface {
	Planner
	// Billing links to where owner's plan is changed, in the order pages
	// show them; empty when the host has nowhere to send the person.
	Billing(owner string) []Link
}

// PlanNeeded is the plan h (a Permissions, or anything else of the host's) names
// for what its plans decide; "" when h doesn't say (the page then keeps
// its plain words).
func PlanNeeded(h any) string {
	if p, ok := h.(Planner); ok {
		return strings.TrimSpace(p.Plan())
	}
	return ""
}

// Page is one of the host's own pages a screen links to. Stable across
// versions.
type Page string

// The pages known today. A host without one simply doesn't link to it.
const (
	// PageInstall is where the install's permissions are reviewed and
	// accepted (on GitHub: the list of installations).
	PageInstall Page = "install"
	// PageOwnerInstall is where the owners of repo's owner (an
	// organization) review and accept the install's permissions there (on
	// GitHub: the organization's list of installations).
	PageOwnerInstall Page = "owner_install"
	// PageRepo is the repository's own page on the host.
	PageRepo Page = "repo"
	// PageLabels is the repository's labels, where they are added.
	PageLabels Page = "labels"
	// PageRules is the repository's rules, where required checks are set.
	PageRules Page = "rules"
	// PageIssues is the repository's issues.
	PageIssues Page = "issues"
	// PageAlerts is the repository's security alerts.
	PageAlerts Page = "alerts"
	// PageAlertsOn is where an admin of the repository turns them on.
	PageAlertsOn Page = "alerts_on"
	// PageEvents is where the host shows what it sent Mergepace (for the
	// owner of Mergepace's install on the host).
	PageEvents Page = "events"
	// PageCISecrets is where the repository's CI secrets are added (the
	// agent's own key for a CI launcher).
	PageCISecrets Page = "ci_secrets"
	// PageAccess is where a person is given access to the repository.
	PageAccess Page = "access"
)

// Pages is a Permissions (or a host's web pages, for a server without an
// install) that links to its own pages.
type Pages interface {
	// PageLink is the link to page p for repo ("owner/name"; unused by
	// pages that aren't a repository's), with the link's words in the
	// host's own name and without the arrow; false when the host has no
	// such page.
	PageLink(p Page, repo string) (Link, bool)
}

// ChangeLinker is a Permissions (or a host's web pages) that links to one
// change or one issue of a repository on the host's own pages.
type ChangeLinker interface {
	// ChangeLink is the address of change n (a pull request, a merge
	// request) of repo ("owner/name"); false when the host has no such page.
	ChangeLink(repo string, n int) (string, bool)
	// IssueLink is the address of issue n of repo; false when the host has
	// no such page.
	IssueLink(repo string, n int) (string, bool)
}

// Editor is a Permissions (or a host's web pages) that links to editing one file
// on one branch in the host's own editor.
type Editor interface {
	// EditLink is the address of the page that edits file (a path from the
	// repository's root) on branch of repo ("owner/name"); false when the
	// host has no such page.
	EditLink(repo, branch, file string) (string, bool)
}

// NewFiler is a Permissions (or a host's web pages) that links to adding one new
// file on one branch, already filled in, in the host's own editor.
type NewFiler interface {
	// NewFileLink is the address of the page that adds file (a path from
	// the repository's root) with content on branch of repo ("owner/name");
	// false when the host has no such page.
	NewFileLink(repo, branch, file, content string) (string, bool)
}

// NewIssuer is a Permissions (or a host's web pages) that links to opening a new
// issue, already filled in.
type NewIssuer interface {
	// NewIssueLink is the address of the page that opens an issue in repo
	// ("owner/name") with body and labels filled in; false when the host
	// has no such page.
	NewIssueLink(repo, body string, labels []string) (string, bool)
}

// StarterTests is a Permissions (or a host's web pages) that has a starter
// test run: a file that runs a repository's tests on its pull requests, for
// repositories that have no test run at all.
type StarterTests interface {
	// StarterTestRun is the file's path from the repository's root and its
	// content; false when the host has none to offer.
	StarterTestRun() (path, content string, ok bool)
}

// StarterTestRun is the starter test run h offers; false when h has none
// (or is nil), and the page keeps its link to the guide.
func StarterTestRun(h any) (path, content string, ok bool) {
	if st, is := h.(StarterTests); is {
		path, content, ok = st.StarterTestRun()
		return path, content, ok && path != "" && content != ""
	}
	return "", "", false
}

// FirstStep is a Permissions (or a host's web pages) that has Mergepace's
// light first step for CI as a file to add (docs/ci.md).
type FirstStep interface {
	// LightFirstStep is the file's path from the repository's root and its
	// content; false when the host has none to offer.
	LightFirstStep() (path, content string, ok bool)
}

// LightFirstStep is the light first step h offers; false when h has none
// (or is nil), and the page keeps its link to the guide.
func LightFirstStep(h any) (path, content string, ok bool) {
	if f, is := h.(FirstStep); is {
		path, content, ok = f.LightFirstStep()
		return path, content, ok && path != "" && content != ""
	}
	return "", "", false
}

// Billing is where owner's plan is changed on h; nil when h doesn't say
// (the page then shows no link).
func Billing(h Permissions, owner string) []Link {
	if b, ok := h.(Biller); ok && owner != "" {
		return b.Billing(owner)
	}
	return nil
}

// Trip is what one step must still get from the host for its choices, in
// one trip.
type Trip struct {
	// Ask are the permissions to accept on the host, one per permission,
	// at Link, in the host's order. Empty: nothing to accept.
	Ask  []Ask
	Link string
	// Cannot are the needs the host can't be asked for here: the step says
	// how to do that part by hand.
	Cannot []Need
	// Unread is true when what the host allows couldn't be read: nothing
	// is decided, and the step keeps its plain way (it never takes a need
	// as allowed).
	Unread bool
}

// Ready says whether the step needs nothing more from the host.
func (t Trip) Ready() bool { return !t.Unread && len(t.Ask) == 0 && len(t.Cannot) == 0 }

// Plan says what repo still needs from h for needs: the asks for those not
// yet allowed, gathered into one trip, and the ones h can't ask for. Needs
// already allowed drop out. With a nil h, or when h can't be read, the
// trip is Unread.
func Plan(ctx context.Context, h Permissions, repo string, needs ...Need) Trip {
	if h == nil {
		return Trip{Unread: true}
	}
	acc, err := h.Access(ctx, repo)
	if err != nil {
		return Trip{Unread: true}
	}
	var missing []Need
	for _, n := range needs {
		if !acc.Allowed[n] && !slices.Contains(missing, n) {
			missing = append(missing, n)
		}
	}
	if len(missing) == 0 {
		return Trip{}
	}
	asks, err := h.Asks(ctx)
	if err != nil {
		return Trip{Unread: true}
	}
	var t Trip
	for _, n := range missing {
		i := slices.IndexFunc(asks, func(a Ask) bool { return a.Need == n })
		if i < 0 {
			t.Cannot = append(t.Cannot, n)
		}
	}
	// In the host's order, one per permission (labels and the status issue
	// may be the same permission).
	for _, a := range asks {
		if slices.Contains(missing, a.Need) && !slices.ContainsFunc(t.Ask, func(b Ask) bool { return b.Permission == a.Permission }) {
			t.Ask = append(t.Ask, a)
		}
	}
	if len(t.Ask) > 0 {
		t.Link = acc.URL
		if t.Link == "" {
			// Nowhere to send the person: they can't accept it from here.
			for _, a := range t.Ask {
				t.Cannot = append(t.Cannot, a.Need)
			}
			t.Ask = nil
		}
	}
	return t
}
