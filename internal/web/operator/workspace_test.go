package operator

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"testing"
	"time"

	op "github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin"
)

func (f *fake) OperatorWorkspaceOf(_ context.Context, owner string) (store.OrgRow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wsDown["workspace"] {
		return store.OrgRow{}, false, errDown
	}
	o, ok := f.workspaces[strings.ToLower(owner)]
	return o, ok, nil
}

func (f *fake) OperatorWorkspaceCases(_ context.Context, owner string, open bool, _ int) ([]store.OperatorCase, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wsDown[map[bool]string{true: "open", false: "closed"}[open]] {
		return nil, errDown
	}
	var out []store.OperatorCase
	for i := len(f.cases) - 1; i >= 0; i-- {
		if c := f.cases[i]; c.Owner == owner && c.Open() == open {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fake) OperatorWorkspaceLog(_ context.Context, owner string, _ int) ([]store.OperatorAct, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wsDown["log"] {
		return nil, errDown
	}
	var out []store.OperatorAct
	for i := len(f.acts) - 1; i >= 0; i-- {
		if f.acts[i].Owner == owner {
			out = append(out, f.acts[i])
		}
	}
	return out, nil
}

// workspaceText is what the workspace page shows, one line each.
func workspaceText(w *WorkspaceView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "workspace %s\n", w.Name)
	for _, x := range []struct {
		on  bool
		say string
	}{{w.StuckUnread, "StuckUnread"}, {w.PlanUnread, "PlanUnread"}, {w.BeforeUnread, "BeforeUnread"}, {w.LogUnread, "LogUnread"}} {
		if x.on {
			b.WriteString(x.say + "\n")
		}
	}
	if w.FixLine != "" {
		b.WriteString("fixline: " + w.FixLine + "\n")
	}
	if w.Stuck != nil {
		for _, r := range w.Stuck.Rows {
			fmt.Fprintf(&b, "stuck: %v\n", plain(r))
		}
	}
	if w.Plan != nil {
		b.WriteString("plan: " + w.PlanLine + "\n")
		for _, r := range w.Plan.Rows {
			fmt.Fprintf(&b, "limit: %v\n", plain(r))
		}
	}
	for _, r := range w.Before {
		fmt.Fprintf(&b, "before: %s | %s | %s\n", r.Title, r.Line, r.Action.Href)
	}
	for _, e := range w.Log.Events {
		fmt.Fprintf(&b, "did: %s | %s\n", e.What, e.Why)
	}
	if r := w.Remove; r != nil {
		fmt.Fprintf(&b, "remove: %s removing=%v nohost=%v\n", r.Org, r.Removing, r.NoHost)
	}
	return b.String()
}

// plain is a table row without its bold markup.
func plain(row []template.HTML) []string {
	var out []string
	for _, c := range row {
		out = append(out, strings.NewReplacer("<strong>", "", "</strong>", "").Replace(string(c)))
	}
	return out
}

// deletions is the removals in memory.
type deletions struct {
	admin.DeleteStore
	rows map[string]store.OrgDelete
	down bool
}

func (d *deletions) OrgDeleteOf(_ context.Context, org string) (store.OrgDelete, bool, error) {
	if d.down {
		return store.OrgDelete{}, false, errDown
	}
	r, ok := d.rows[org]
	return r, ok, nil
}

// uses is the use of the limits in memory.
type uses struct {
	by   map[string]orglimits.Counts
	down bool
}

func (u uses) OrgUse(_ context.Context, orgs []string, _ time.Time) (map[string]orglimits.Counts, error) {
	if u.down {
		return nil, errDown
	}
	return u.by, nil
}

// wsFake is a workspace "acme" with stuck work, and an earlier closed case
// and a logged action, to read the page from.
func wsFake() *fake {
	f := twoCases()
	f.workspaces = map[string]store.OrgRow{"acme": {Org: "acme", Repos: 2, Added: t0.Add(-72 * time.Hour)}}
	f.cases = append(f.cases,
		store.OperatorCase{ID: 3, Owner: "acme", Source: op.Report, Title: "Our secret-app is broken", Opened: t0.Add(-48 * time.Hour), Closed: t0.Add(-40 * time.Hour), ClosedBy: "me", ClosedWhy: "Fixed"},
		store.OperatorCase{ID: 4, Owner: "other", Source: op.Stuck, Cause: "changes_not_fixed", Opened: t0, Places: []store.OperatorPlace{{Repo: "other/x", Ref: "#1", Since: t0}}})
	f.acts = []store.OperatorAct{
		{ID: 1, At: t0.Add(-40 * time.Hour), By: "me", Owner: "acme", What: "Closed a case", Why: "Fixed"},
		{ID: 2, At: t0, By: "me", Owner: "other", What: "Closed a case", Why: "Not a problem"},
	}
	return f
}

func wsTune(use uses, del *deletions, host string) func(*Deps) {
	return func(d *Deps) {
		d.Use = func() admin.UseReader { return use }
		d.Caps = func() orglimits.Limits { return orglimits.Default() }
		d.Deletes = func() admin.DeleteStore {
			if del == nil {
				return nil
			}
			return del
		}
		d.Host = func() string { return host }
	}
}

func wsPage(t *testing.T, f *fake, tune func(*Deps)) (int, string) {
	t.Helper()
	code, _, body := do(t, "GET", siteWith(t, f, true, "me", tune).URL+"/admin/workspace/acme", nil)
	return code, body
}

// Anyone who doesn't run the server gets "not found", exactly as for a
// workspace that doesn't exist; so does a workspace no repository holds.
func TestWorkspaceIsNotFoundForAnyoneWhoDoesNotRunTheServer(t *testing.T) {
	t.Parallel()
	f := wsFake()
	tune := wsTune(uses{}, nil, "")
	_, _, noOne := do(t, "GET", siteWith(t, f, false, "x", tune).URL+"/admin/workspace/acme", nil)
	code, _, unknownToOne := do(t, "GET", siteWith(t, f, false, "x", tune).URL+"/admin/workspace/nope", nil)
	if code != http.StatusNotFound || noOne != unknownToOne {
		t.Errorf("a stranger: %d, and %q is not the answer for an unknown workspace %q", code, noOne, unknownToOne)
	}
	admin := siteWith(t, f, true, "me", tune)
	if code, _, _ := do(t, "GET", admin.URL+"/admin/workspace/nope", nil); code != http.StatusNotFound {
		t.Errorf("unknown workspace: %d", code)
	}
	if code, _, _ := do(t, "GET", siteWith(t, nil, true, "me", tune).URL+"/admin/workspace/acme", nil); code != http.StatusNotFound {
		t.Errorf("no database: %d", code)
	}
}

// The name is the owner's in lower case; any case in the address finds it.
func TestWorkspaceReadsAnyCaseOfItsName(t *testing.T) {
	t.Parallel()
	s := siteWith(t, wsFake(), true, "me", wsTune(uses{}, nil, ""))
	if code, _, body := do(t, "GET", s.URL+"/admin/workspace/ACME", nil); code != http.StatusOK || !strings.Contains(body, "workspace acme\n") {
		t.Errorf("%d\n%s", code, body)
	}
}

func TestWorkspaceHeadAnswersInOneSentence(t *testing.T) {
	t.Parallel()
	_, body := wsPage(t, wsFake(), wsTune(uses{}, nil, ""))
	if !strings.Contains(body, "acme\nStuck: requested changes not made in Repository 2, for 4 hours.\n") {
		t.Errorf("stuck:\n%s", body)
	}
	if !strings.Contains(body, "stuck: [Repository 2 Requested changes not made 4 hours]") {
		t.Errorf("table:\n%s", body)
	}
	f := wsFake()
	f.cases = f.cases[1:] // nothing of acme's is open
	if _, body = wsPage(t, f, wsTune(uses{}, nil, "")); !strings.Contains(body, "acme\nRunning. Nothing is stuck.\n") {
		t.Errorf("running:\n%s", body)
	}
	f = wsFake()
	f.cases[0].Places = append(f.cases[0].Places, store.OperatorPlace{Repo: "acme/first", Ref: "#9", Since: t0.Add(-30 * time.Hour)})
	if _, body = wsPage(t, f, wsTune(uses{}, nil, "")); !strings.Contains(body, "Stuck: requested changes not made in Repository 1, for 30 hours. 1 more place.\n") {
		t.Errorf("longest first:\n%s", body)
	}
}

// A repository is a number, never a name, a report's words or a ref.
func TestWorkspaceNamesNoRepositoryOrTitle(t *testing.T) {
	t.Parallel()
	_, body := wsPage(t, wsFake(), wsTune(uses{}, nil, ""))
	for _, leak := range []string{"secret-app", "acme/first", "Our secret", "#4"} {
		if strings.Contains(body, leak) {
			t.Errorf("%q is on the page:\n%s", leak, body)
		}
	}
	if !strings.Contains(body, "before: acme sent a report. | Reports, closed 40 hours ago | /admin/case/3") {
		t.Errorf("cases before:\n%s", body)
	}
}

func TestWorkspaceShowsPlanLimitsAndWhatWasDone(t *testing.T) {
	t.Parallel()
	use := uses{by: map[string]orglimits.Counts{"acme": {orglimits.Repositories: 450, orglimits.Keys: 3}}}
	_, body := wsPage(t, wsFake(), wsTune(use, nil, ""))
	for _, want := range []string{
		"plan: 2 repositories. Added 3 days ago.",
		"limit: [Repositories 450 500 Yes]",
		"limit: [Agent keys 3 300 No]",
		"did: Closed a case | me, in acme: Fixed",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Not a problem") {
		t.Errorf("another workspace's log is on the page:\n%s", body)
	}
}

// A part that can't be read says so, and the rest still shows.
func TestWorkspacePartsFailOneByOne(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		down, flag string
		still      []string
	}{
		{"open", "StuckUnread", []string{"limit: [Repositories", "before: acme sent a report.", "did: Closed a case"}},
		{"closed", "BeforeUnread", []string{"stuck: [Repository 2", "limit: [Repositories", "did: Closed a case"}},
		{"log", "LogUnread", []string{"stuck: [Repository 2", "limit: [Repositories", "before: acme sent a report."}},
	} {
		f := wsFake()
		f.wsDown = map[string]bool{c.down: true}
		_, body := wsPage(t, f, wsTune(uses{}, nil, ""))
		if !strings.Contains(body, c.flag+"\n") {
			t.Errorf("%s down: no %s\n%s", c.down, c.flag, body)
		}
		for _, w := range c.still {
			if !strings.Contains(body, w) {
				t.Errorf("%s down: %q is gone\n%s", c.down, w, body)
			}
		}
	}
	_, body := wsPage(t, wsFake(), wsTune(uses{down: true}, nil, ""))
	if !strings.Contains(body, "PlanUnread\n") || !strings.Contains(body, "stuck: [Repository 2") {
		t.Errorf("use down:\n%s", body)
	}
	f := wsFake()
	f.wsDown = map[string]bool{"open": true}
	if _, body = wsPage(t, f, wsTune(uses{}, nil, "")); !strings.Contains(body, "couldn't read what is stuck") {
		t.Errorf("the head doesn't say it:\n%s", body)
	}
	f = wsFake()
	f.wsDown = map[string]bool{"workspace": true}
	if code, body := wsPage(t, f, wsTune(uses{}, nil, "")); code != http.StatusOK || !strings.Contains(body, "Unread\n") {
		t.Errorf("workspace down: %d\n%s", code, body)
	}
}

func TestWorkspaceRemoveStates(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		del  *deletions
		host string
		want string
	}{
		{"without a database for it", nil, "git.example", ""},
		{"nothing asked, host known", &deletions{rows: map[string]store.OrgDelete{}}, "git.example", "remove: acme removing=false nohost=false"},
		{"nothing asked, no host", &deletions{rows: map[string]store.OrgDelete{}}, "", "remove: acme removing=false nohost=true"},
		{"asked before with its host", &deletions{rows: map[string]store.OrgDelete{"acme": {Org: "acme", Host: "git.example", Reason: store.OrgDeleteAsked, Asked: t0, Due: t0, Started: t0, Done: 1, Total: 2}}}, "", "remove: acme removing=true nohost=false"},
		{"unread: never says they stay", &deletions{down: true}, "", "remove: acme removing=false nohost=false"},
	} {
		_, body := wsPage(t, wsFake(), wsTune(uses{}, c.del, c.host))
		if got := strings.Contains(body, "remove: "); (c.want != "") != got || (c.want != "" && !strings.Contains(body, c.want)) {
			t.Errorf("%s: want %q:\n%s", c.name, c.want, body)
		}
	}
}

func TestCaseLinksToItsWorkspace(t *testing.T) {
	t.Parallel()
	if got := workspaceLink("acme"); got != "/admin/workspace/acme" {
		t.Errorf("link %q", got)
	}
	h := &handler{Deps{Now: func() time.Time { return t0 }}}
	if v, _ := h.caseView(context.Background(), wsFake(), 1); v.Case.Owner != "acme" {
		t.Errorf("a stuck case of acme links to %q", v.Case.Owner)
	}
	if v, _ := h.caseView(context.Background(), wsFake(), 2); v.Case.Owner != "" {
		t.Errorf("the server's own case links to %q", v.Case.Owner)
	}
}
