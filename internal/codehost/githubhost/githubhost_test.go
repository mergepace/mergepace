package githubhost

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

type fakeApp struct {
	app     map[string]string
	install ghapp.Access
	err     error
	owner   string
	recheck string
	web     string // "" reads ghe.example.com; "-" an App that doesn't know it
}

func (f *fakeApp) WebBase() string {
	switch f.web {
	case "":
		return "https://ghe.example.com"
	case "-":
		return ""
	}
	return f.web
}
func (f *fakeApp) Recheck(owner, name string) { f.recheck = owner + "/" + name }

func (f *fakeApp) Permissions(context.Context) (map[string]string, error) { return f.app, f.err }
func (f *fakeApp) Access(_ context.Context, owner, name string) (ghapp.Access, error) {
	f.owner = owner + "/" + name
	return f.install, f.err
}

func TestSpec(t *testing.T) {
	if err := (Host{}).Spec().Check(); err != nil {
		t.Fatal(err)
	}
	if (Host{}).Name() != (Host{}).Spec().Name {
		t.Fatal("Name and Spec disagree")
	}
	if got := (Host{}).Spec().HostFolder; got != ".github" {
		t.Fatalf("host folder %q, want .github", got)
	}
}

func TestAsksOnlyWhatTheAppAsksFor(t *testing.T) {
	h := Host{App: &fakeApp{app: map[string]string{"issues": "write", "actions": "read", "checks": "write"}}}
	asks, err := h.Asks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var needs []codehost.Need
	for _, a := range asks {
		needs = append(needs, a.Need)
		if a.Permission != "Issues, read and write" || a.Button == "" || a.Title == "" {
			t.Errorf("ask %+v", a)
		}
	}
	if want := []codehost.Need{codehost.Labels, codehost.StatusIssue}; !reflect.DeepEqual(needs, want) {
		t.Fatalf("needs %v, want %v", needs, want)
	}

	h = Host{App: &fakeApp{app: map[string]string{"actions": "write"}}}
	if asks, _ := h.Asks(context.Background()); len(asks) != 1 || asks[0].Need != codehost.CIAgents || asks[0].Permission != "Actions, read and write" {
		t.Fatalf("asks %+v", asks)
	}

	h = Host{App: &fakeApp{app: map[string]string{"workflows": "write"}}}
	if asks, _ := h.Asks(context.Background()); len(asks) != 1 || asks[0].Need != codehost.Workflows || asks[0].Permission != "Workflows, read and write" {
		t.Fatalf("asks %+v", asks)
	}
}

func TestAccess(t *testing.T) {
	app := &fakeApp{install: ghapp.Access{ID: 1, Permissions: map[string]string{"issues": "write", "actions": "read"}, URL: "https://github.com/settings/installations/1"}}
	acc, err := Host{App: app}.Access(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	want := map[codehost.Need]bool{codehost.Labels: true, codehost.StatusIssue: true, codehost.CIAgents: false, codehost.Workflows: false}
	if !reflect.DeepEqual(acc.Allowed, want) || acc.URL != "https://github.com/settings/installations/1" || app.owner != "acme/app" {
		t.Fatalf("access %+v (asked for %s)", acc, app.owner)
	}
	if _, err := (Host{App: &fakeApp{err: ghapp.ErrNotInstalled}}).Access(context.Background(), "acme/app"); !errors.Is(err, ghapp.ErrNotInstalled) {
		t.Fatalf("err = %v", err)
	}
}

func TestPlanOnGitHub(t *testing.T) {
	// The App asks for Issues: write; this installation hasn't accepted it.
	app := &fakeApp{app: map[string]string{"issues": "write"},
		install: ghapp.Access{Permissions: map[string]string{"issues": "read"}, URL: "https://github.com/settings/installations/9"}}
	got := codehost.Plan(context.Background(), Host{App: app}, "acme/app", codehost.Labels, codehost.CIAgents)
	if len(got.Ask) != 1 || got.Ask[0].Button != "Allow labels" || got.Link != "https://github.com/settings/installations/9" ||
		!reflect.DeepEqual(got.Cannot, []codehost.Need{codehost.CIAgents}) {
		t.Fatalf("trip %+v", got)
	}
}

func TestRecheck(t *testing.T) {
	f := &fakeApp{}
	codehost.Recheck(Host{App: f}, "acme/app")
	if f.recheck != "acme/app" {
		t.Fatalf("rechecked %q", f.recheck)
	}
}

func TestWebBase(t *testing.T) {
	h := Host{App: &fakeApp{}}
	if got := codehost.WebBase(h); got != "https://ghe.example.com" {
		t.Fatalf("WebBase = %q", got)
	}
}

func TestBilling(t *testing.T) {
	h := Host{App: &fakeApp{}}
	want := []codehost.Link{
		{Text: "GitHub Team for this organization", URL: "https://ghe.example.com/organizations/acme/settings/billing"},
		{Text: "GitHub Pro for a personal account", URL: "https://ghe.example.com/settings/billing"},
	}
	if got := codehost.Billing(h, "acme"); !reflect.DeepEqual(got, want) {
		t.Fatalf("Billing = %v", got)
	}
	// Without the App, on github.com; a closing slash isn't doubled.
	if got := Web("https://github.com/").Billing("acme"); got[0].URL != "https://github.com/organizations/acme/settings/billing" || got[1].URL != "https://github.com/settings/billing" {
		t.Fatalf("Web.Billing = %v", got)
	}
	// An App that doesn't know its address (a bad API URL): github.com,
	// never a relative link.
	if got := codehost.Billing(Host{App: &fakeApp{web: "-"}}, "acme"); got[1].URL != "https://github.com/settings/billing" {
		t.Fatalf("Billing without an address = %v", got)
	}
}

func TestPlan(t *testing.T) {
	want := "GitHub Team for an organization, or GitHub Pro for a personal account"
	if got := codehost.PlanNeeded(Host{App: &fakeApp{}}); got != want {
		t.Fatalf("PlanNeeded = %q", got)
	}
}

func TestPageLink(t *testing.T) {
	h := Host{App: &fakeApp{}}
	for p, want := range map[codehost.Page]codehost.Link{
		codehost.PageRepo:         {Text: "Open on GitHub", URL: "https://ghe.example.com/acme/app"},
		codehost.PageLabels:       {Text: "Open labels on GitHub", URL: "https://ghe.example.com/acme/app/labels"},
		codehost.PageInstall:      {Text: "Review on GitHub", URL: "https://ghe.example.com/settings/installations"},
		codehost.PageOwnerInstall: {Text: "Review on GitHub", URL: "https://ghe.example.com/organizations/acme/settings/installations"},
		codehost.PageRules:        {Text: "Open the rules on GitHub", URL: "https://ghe.example.com/acme/app/settings/rules"},
		codehost.PageIssues:       {Text: "Open issues on GitHub", URL: "https://ghe.example.com/acme/app/issues"},
		codehost.PageAlerts:       {Text: "Open on GitHub", URL: "https://ghe.example.com/acme/app/security"},
		codehost.PageAlertsOn:     {Text: "Turn them on in GitHub", URL: "https://ghe.example.com/acme/app/settings/security_analysis"},
		codehost.PageEvents:       {Text: "See what GitHub sent", URL: "https://ghe.example.com/settings/apps"},
		codehost.PageAccess:       {Text: "Add someone on GitHub", URL: "https://ghe.example.com/acme/app/settings/access"},
		codehost.PageCISecrets:    {Text: "Open the Actions secrets on GitHub", URL: "https://ghe.example.com/acme/app/settings/secrets/actions"},
	} {
		if got, ok := h.PageLink(p, "acme/app"); !ok || got != want {
			t.Errorf("%s: %+v, %v", p, got, ok)
		}
	}
	if _, ok := h.PageLink("nope", "acme/app"); ok {
		t.Error("an unknown page has a link")
	}
	// The owner is escaped, and without one there is no such page.
	if got, _ := h.PageLink(codehost.PageOwnerInstall, "a b/app"); got.URL != "https://ghe.example.com/organizations/a%20b/settings/installations" {
		t.Errorf("owner escaped: %+v", got)
	}
	if _, ok := h.PageLink(codehost.PageOwnerInstall, ""); ok {
		t.Error("an owner's installations without an owner")
	}
	if got, _ := (Host{App: &fakeApp{web: "-"}}).PageLink(codehost.PageInstall, ""); got.URL != "https://github.com/settings/installations" {
		t.Errorf("without an address: %+v", got)
	}
}

type noRepos struct{}

func (noRepos) InstalledRepos(context.Context) ([]string, error) { return nil, nil }

// #1280: the Setup facts name the same plan as the adapter, so the
// Required card never falls back to "a paid GitHub plan".
func TestSetupFactsNameThePlan(t *testing.T) {
	var f setupcheck.Facts
	if err := (&github.SetupReader{App: noRepos{}}).Read(context.Background(), "acme/app", &f); err != nil {
		t.Fatal(err)
	}
	if want := codehost.PlanNeeded(Host{App: &fakeApp{}}); f.PlanNeeded != want || want == "" {
		t.Fatalf("PlanNeeded = %q, want %q", f.PlanNeeded, want)
	}
	f.Host, f.Installed, f.Require = "GitHub", setupcheck.Yes, setupcheck.RequirePlan
	found := false
	for _, r := range setupcheck.Rows(f) {
		if r.Key != setupcheck.KeyRequired {
			continue
		}
		found = true
		if strings.Contains(r.NoteDetail, "paid") || !strings.Contains(r.NoteDetail, f.PlanNeeded) {
			t.Fatalf("Required card: %q", r.NoteDetail)
		}
	}
	if !found {
		t.Fatal("no Required row")
	}
}

// #1385: CODEOWNERS is read where GitHub reads it: .github/ first, then
// the root, then docs/.
func TestCodeownersPaths(t *testing.T) {
	var cr codehost.CodeownersReader = Host{}
	want := []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}
	if got := cr.CodeownersPaths(); !reflect.DeepEqual(got, want) {
		t.Fatalf("CodeownersPaths = %v, want %v", got, want)
	}
}

// #2337: the .mergepace.yml edit links come from the adapter, on the
// App's address, with each part of a branch escaped on its own.
func TestEditLink(t *testing.T) {
	t.Parallel()

	h := Host{App: &fakeApp{}}
	for _, c := range []struct{ branch, file, want string }{
		{"main", ".mergepace.yml", "https://ghe.example.com/acme/app/edit/main/.mergepace.yml"},
		{"release/1 x", "docs/a b.md", "https://ghe.example.com/acme/app/edit/release/1%20x/docs/a%20b.md"},
	} {
		if got, ok := h.EditLink("acme/app", c.branch, c.file); !ok || got != c.want {
			t.Errorf("%s %s: %q, %v", c.branch, c.file, got, ok)
		}
	}
	if got, _ := DefaultWeb.EditLink("acme/app", "main", ".mergepace.yml"); got != "https://github.com/acme/app/edit/main/.mergepace.yml" {
		t.Errorf("github.com: %q", got)
	}
	if got, _ := (Host{App: &fakeApp{web: "-"}}).EditLink("acme/app", "main", ".mergepace.yml"); got != "https://github.com/acme/app/edit/main/.mergepace.yml" {
		t.Errorf("without an address: %q", got)
	}
	for _, c := range [][3]string{{"", "main", "f"}, {"acme/app", "", "f"}, {"acme/app", "main", ""}} {
		if _, ok := h.EditLink(c[0], c[1], c[2]); ok {
			t.Errorf("%q: a link without every part", c)
		}
	}
}

// #2353: new-file links come from the adapter, on the App's address, the
// same bytes as the web package built before, with the branch's slashes
// kept.
func TestNewFileLink(t *testing.T) {
	t.Parallel()

	h := Host{App: &fakeApp{}}
	for _, c := range []struct{ branch, file, content, want string }{
		{"main", ".mergepace.yml", "tasks:\n  create_label: true\n", "https://ghe.example.com/acme/app/new/main?filename=.mergepace.yml&value=tasks%3A%0A++create_label%3A+true%0A"},
		{"release/1 x", ".github/workflows/a.yml", "x&y", "https://ghe.example.com/acme/app/new/release/1%20x?filename=.github%2Fworkflows%2Fa.yml&value=x%26y"},
	} {
		if got, ok := h.NewFileLink("acme/app", c.branch, c.file, c.content); !ok || got != c.want {
			t.Errorf("%s %s: %q, %v", c.branch, c.file, got, ok)
		}
	}
	if got, _ := DefaultWeb.NewFileLink("acme/app", "main", ".mergepace.yml", "a"); got != "https://github.com/acme/app/new/main?filename=.mergepace.yml&value=a" {
		t.Errorf("github.com: %q", got)
	}
	if got, _ := (Host{App: &fakeApp{web: "-"}}).NewFileLink("acme/app", "main", "f", ""); got != "https://github.com/acme/app/new/main?filename=f&value=" {
		t.Errorf("without an address: %q", got)
	}
	for _, c := range [][3]string{{"", "main", "f"}, {"acme/app", "", "f"}, {"acme/app", "main", ""}} {
		if _, ok := h.NewFileLink(c[0], c[1], c[2], "x"); ok {
			t.Errorf("%q: a link without every part", c)
		}
	}
}

// #2353: new-issue links come from the adapter, on the App's address.
func TestNewIssueLink(t *testing.T) {
	t.Parallel()

	h := Host{App: &fakeApp{}}
	if got, ok := h.NewIssueLink("acme/app", "Paths: **", []string{"agent-ready"}); !ok || got != "https://ghe.example.com/acme/app/issues/new?body=Paths%3A+%2A%2A&labels=agent-ready" {
		t.Errorf("Enterprise: %q, %v", got, ok)
	}
	if got, _ := DefaultWeb.NewIssueLink("acme/app", "b", []string{"a", "c d"}); got != "https://github.com/acme/app/issues/new?body=b&labels=a%2Cc+d" {
		t.Errorf("github.com: %q", got)
	}
	if got, _ := DefaultWeb.NewIssueLink("acme/app", "", nil); got != "https://github.com/acme/app/issues/new" {
		t.Errorf("empty: %q", got)
	}
	if _, ok := h.NewIssueLink("", "b", nil); ok {
		t.Error("a link without a repository")
	}
}

func TestStarterTestRun(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]any{"host": Host{}, "web": Web("")} {
		p, c, ok := codehost.StarterTestRun(h)
		if !ok || p != ".github/workflows/tests.yml" {
			t.Fatalf("%s: StarterTestRun = %q, %v", name, p, ok)
		}
		for _, want := range []string{"pull_request:", "contents: read", "go test ./...", "npm test", "exit 1"} {
			if !strings.Contains(c, want) {
				t.Errorf("%s: the workflow lacks %q", name, want)
			}
		}
		if strings.Contains(c, "secrets.") {
			t.Errorf("%s: the starter workflow must use no secrets", name)
		}
		for _, want := range []string{
			"if: hashFiles('go.mod') != ''", "actions/setup-go@v5", "go-version-file: go.mod",
			"if: hashFiles('.nvmrc') != ''", "node-version-file: .nvmrc",
			"hashFiles('.node-version') != ''", "node-version-file: .node-version",
			"actions/setup-node@v4",
			"if: hashFiles('.python-version') != ''", "actions/setup-python@v5", "python-version-file: .python-version",
		} {
			if !strings.Contains(c, want) {
				t.Errorf("%s: the workflow lacks the version setup %q", name, want)
			}
		}
		if strings.Index(c, "name: Set up Go") > strings.Index(c, "name: Run the tests") {
			t.Errorf("%s: the version setup must come before the tests run", name)
		}
	}
}

// GitHub passes the integrations conformance kit: its calls go through the
// shared client, record one Health, back off and keep secrets out of errors.
func TestConformance(t *testing.T) {
	t.Parallel()
	integrationtest.Run(t, Host{}.Spec(), func(t *testing.T, f *integrationtest.Fake) integrationtest.Call {
		f.Answer = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"full_name":"acme/app","default_branch":"main"}`)
		}
		c := &github.Client{BaseURL: f.URL, Token: f.Secret, Call: f.Client, Now: f.Client.Now, Log: f.Log}
		return func(ctx context.Context) (string, error) {
			r, err := c.GetRepo(ctx, "acme", "app")
			return r.FullName, err
		}
	})
}

// The one place that says whether GitHub is answering is the client's
// Status, which the code host's Health is recorded under the Spec's name.
func TestSpecNamesTheHealth(t *testing.T) {
	t.Parallel()
	h := &integration.Health{}
	c := &github.Client{Health: h}
	h.Record(Host{}.Spec().Name, "api.github.com", time.Now(), time.Second, "answered 503")
	if st := c.Status(); st.State != integration.Unavailable {
		t.Fatalf("Status = %+v: the Spec's name %q isn't the one calls are recorded under", st, Host{}.Spec().Name)
	}
}

func TestLightFirstStep(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]any{"host": Host{}, "web": Web("")} {
		p, c, ok := codehost.LightFirstStep(h)
		if !ok || p != ".github/workflows/mergepace-first-step.yml" {
			t.Fatalf("%s: LightFirstStep = %q, %v", name, p, ok)
		}
		for _, want := range []string{"pull_request:", "contents: read", "actions: read", "cmd/mergepace@v0.1.0 ci", "outputs:"} {
			if !strings.Contains(c, want) {
				t.Errorf("%s: the workflow lacks %q", name, want)
			}
		}
		if strings.Contains(c, "secrets.") {
			t.Errorf("%s: the first step must use no secrets", name)
		}
	}
}
