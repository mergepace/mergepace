package jira

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	_ "github.com/mergepace/mergepace/internal/route/sources/githubissues"
	_ "github.com/mergepace/mergepace/internal/route/sources/gitlab"
	"github.com/mergepace/mergepace/internal/route/sources/sourcetest"
)

const (
	project = "MOB"
	email   = "me@example.com"
)

var goodAuth = "Basic bWVAZXhhbXBsZS5jb206dG9r" // me@example.com:tok

type fakeIssue struct {
	n         int
	project   string
	title     string
	desc      string
	labels    []string
	priority  string
	done      bool
	status    string // its name
	resolved  string // its resolution, "" for none
	created   time.Time
	blockedBy []string
}

// fakeJira plays Jira Cloud: the search, an issue lookup, its transitions.
type fakeJira struct {
	mu          sync.Mutex
	issues      []*fakeIssue
	transitions []map[string]any
	calls       []string
	badAuth     int
	queries     []string
	hidden      bool // the account may not see the project
}

func defaultTransitions() []map[string]any {
	cat := func(k string) map[string]any { return map[string]any{"statusCategory": map[string]any{"key": k}} }
	return []map[string]any{
		{"id": "11", "to": cat("indeterminate")},
		{"id": "31", "to": cat("done")},
		{"id": "41", "to": cat("done")},
	}
}

func key(is *fakeIssue) string { return is.project + "-" + strconv.Itoa(is.n) }

func (f *fakeJira) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != goodAuth {
		f.badAuth++
		http.Error(w, `{"errorMessages":["secret-detail"]}`, http.StatusUnauthorized)
		return
	}
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/rest/api/2/search/jql":
		f.calls = append(f.calls, "list "+r.URL.RawQuery)
		q := r.URL.Query()
		f.queries = append(f.queries, q.Get("jql"))
		var open []*fakeIssue
		for _, is := range f.issues {
			if strings.Contains(q.Get("jql"), `project = "`+is.project+`"`) && !is.done && contains(is.labels, labelOf(q.Get("jql"))) {
				open = append(open, is)
			}
		}
		lo, _ := strconv.Atoi(q.Get("nextPageToken"))
		size, _ := strconv.Atoi(q.Get("maxResults"))
		hi := min(lo+size, len(open))
		nodes := []map[string]any{}
		for _, is := range open[min(lo, hi):hi] {
			fields := map[string]any{"summary": is.title, "description": is.desc, "created": is.created.Format("2006-01-02T15:04:05.000-0700")}
			if is.priority != "" {
				fields["priority"] = map[string]any{"name": is.priority}
			}
			links := []map[string]any{}
			for _, b := range is.blockedBy {
				links = append(links, map[string]any{"type": map[string]any{"name": "Blocks", "inward": "is blocked by"}, "inwardIssue": map[string]any{"key": b}})
			}
			fields["issuelinks"] = links
			nodes = append(nodes, map[string]any{"key": key(is), "fields": fields})
		}
		resp := map[string]any{"issues": nodes, "isLast": hi >= len(open)}
		if hi < len(open) {
			resp["nextPageToken"] = strconv.Itoa(hi)
		}
		json.NewEncoder(w).Encode(resp)
	case p == "/rest/api/2/project/"+project && !f.hidden:
		json.NewEncoder(w).Encode(map[string]any{"key": project, "name": "Mobile"})
	case p == "/rest/api/2/project/search":
		json.NewEncoder(w).Encode(map[string]any{"values": []map[string]any{{"key": "OPS", "name": "Operations"}, {"key": "not a key"}}})
	case strings.HasPrefix(p, "/rest/api/2/issue/"):
		rest := strings.TrimPrefix(p, "/rest/api/2/issue/")
		ref, sub, _ := strings.Cut(rest, "/")
		var is *fakeIssue
		for _, c := range f.issues {
			if key(c) == ref {
				is = c
			}
		}
		if is == nil || f.hidden {
			http.Error(w, "{}", http.StatusNotFound)
			return
		}
		switch {
		case sub == "" && r.Method == http.MethodGet:
			f.calls = append(f.calls, "lookup "+ref)
			cat := "indeterminate"
			if is.done {
				cat = "done"
			}
			fields := map[string]any{"project": map[string]any{"key": is.project},
				"status": map[string]any{"name": is.status, "statusCategory": map[string]any{"key": cat}}, "resolution": nil}
			if is.resolved != "" {
				fields["resolution"] = map[string]any{"name": is.resolved}
			}
			json.NewEncoder(w).Encode(map[string]any{"fields": fields})
		case sub == "transitions" && r.Method == http.MethodGet:
			f.calls = append(f.calls, "transitions "+ref)
			json.NewEncoder(w).Encode(map[string]any{"transitions": f.transitions})
		case sub == "transitions" && r.Method == http.MethodPost:
			var body struct {
				Transition struct{ ID string } `json:"transition"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			f.calls = append(f.calls, "move "+ref+" "+body.Transition.ID)
			is.done = body.Transition.ID == "31"
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

// labelOf reads the label out of the query the source sends.
func labelOf(jql string) string {
	_, rest, _ := strings.Cut(jql, `labels = "`)
	l, _, _ := strings.Cut(rest, `"`)
	return l
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

type resolver struct{ addr netip.Addr }

func (r resolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

func fakeClient(srv *httptest.Server) (*integration.Client, string) {
	u, _ := url.Parse(srv.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	hc := &safehttp.Client{TLS: &tls.Config{RootCAs: pool}, Resolver: resolver{ap.Addr()},
		AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() }}
	return &integration.Client{Name: Name, Title: "Jira", HTTP: hc}, "https://example.com:" + u.Port()
}

func opts() map[string]string {
	return map[string]string{OptURL: "https://acme.atlassian.net", OptEmail: email, OptProject: project}
}

func newFake(t *testing.T) (*Tracker, *fakeJira) {
	t.Helper()
	f := &fakeJira{transitions: defaultTransitions()}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	c, site := fakeClient(srv)
	tr, err := New(opts(), map[string]string{SecKey: "tok"}, c)
	if err != nil {
		t.Fatal(err)
	}
	tr.site = site
	return tr, f
}

func (f *fakeJira) seed(items []sourcetest.Item) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues = nil
	var refs []string
	for i, it := range items {
		body := toWiki(it.Description())
		pr := ""
		if it.Urgent {
			pr = "Highest"
		}
		f.issues = append(f.issues, &fakeIssue{n: i + 1, project: project, title: it.Title, desc: body, labels: []string{DefaultLabel},
			priority: pr, blockedBy: it.BlockedBy, created: time.Date(2026, 11, 1, 0, 0, i, 0, time.UTC)})
		refs = append(refs, project+"-"+strconv.Itoa(i+1))
	}
	return refs
}

func (f *fakeJira) isClosed(ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.issues {
		if key(is) == ref {
			return is.done
		}
	}
	return false
}

func TestPassesTheSourceKit(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, Spec(), func(t *testing.T) sourcetest.Fixture {
		tr, f := newFake(t)
		return sourcetest.Fixture{
			Source: tr, Repo: "acme/app", DoneCloses: true, ReadsAfter: true, ReadsLinks: true, ReadsText: true, Seed: f.seed, Closed: f.isClosed,
			Foreign: []string{"#12", "mp-1a2b3c", "acme/app#12", "mob-12", "MOB-0", "MOB-", "MOB 12", "M-1"}, Gone: "MOB-99999",
			Calls: func(t *testing.T, k *integrationtest.Fake) integrationtest.Call {
				tr, err := New(opts(), map[string]string{SecKey: k.Secret}, k.Client)
				if err != nil {
					t.Fatal(err)
				}
				tr.site = k.URL
				k.Answer = func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, `{"issues":[{"key":"MOB-1","fields":{"summary":"One"}}],"isLast":true}`)
				}
				return func(ctx context.Context) (string, error) {
					tasks, err := tr.Tasks(ctx, "acme/app")
					return titlesOf(tasks), err
				}
			},
		}
	})
}

func TestTasksReadsTheProjectAndMapsTheFields(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.issues = []*fakeIssue{
		{n: 7, project: project, title: "Add export", desc: "Intro.\n\nh2. Done when\n# the export works\n# it is documented\n\n*Paths:* {{api/export.go}}, {{docs/export.md}}\n",
			labels: []string{DefaultLabel}, priority: "High", created: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)},
		{n: 8, project: project, title: "No label", labels: []string{"bug"}},
		{n: 9, project: project, title: "Already done", labels: []string{DefaultLabel}, done: true},
		{n: 1, project: "OTH", title: "Other project", labels: []string{DefaultLabel}},
	}
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %v, err %v; want only the open issue of the project with the label", tasks, err)
	}
	want := route.Task{Ref: "MOB-7", Title: "Add export", URL: tr.site + "/browse/MOB-7",
		DoneWhen: "- the export works\n- it is documented", CheckText: "Intro.\n\n## Done when\n- the export works\n- it is documented\n\n**Paths:** `api/export.go`, `docs/export.md`\n", Paths: []string{"api/export.go", "docs/export.md"},
		Order: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC), Priority: 2, SourceName: "jira"}
	if fmt.Sprint(tasks[0]) != fmt.Sprint(want) {
		t.Errorf("got  %+v\nwant %+v", tasks[0], want)
	}
	if f.badAuth != 0 {
		t.Error("a call went out without the right sign-in")
	}
	if q := f.queries[0]; !strings.Contains(q, `project = "MOB"`) || !strings.Contains(q, "statusCategory != Done") {
		t.Errorf("query %q must name the project and leave out done issues", q)
	}
}

func TestTasksFollowsJirasPageToken(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	items := make([]sourcetest.Item, 250)
	for i := range items {
		items[i].Title = "t"
	}
	f.seed(items)
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 250 {
		t.Fatalf("got %d tasks, err %v; want 250", len(tasks), err)
	}
	if len(f.calls) != 3 || strings.Contains(f.calls[0], "nextPageToken") || !strings.Contains(f.calls[2], "nextPageToken=200") {
		t.Errorf("calls %v, want 3 pages passing the token on", f.calls)
	}
}

func TestLabelWithQuotesCantChangeTheQuery(t *testing.T) {
	t.Parallel()
	if got := jql(`a" OR project = "X`); got != `"a\" OR project = \"X"` {
		t.Errorf("jql escaped to %s", got)
	}
	if _, err := New(map[string]string{OptURL: "https://acme.atlassian.net", OptEmail: email, OptProject: project, OptLabel: `a" OR 1=1`}, map[string]string{SecKey: "k"}, &integration.Client{}); err == nil {
		t.Error("a label with a quote and spaces was accepted")
	}
}

func TestPriorityScale(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int{"Highest": route.UrgentPriority, "High": 2, "Medium": 0, "Low": 0, "Lowest": 0, "": 0, "odd": 0} {
		if got := priority(in); got != want {
			t.Errorf("priority(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestDoneUsesTheTransitionToADoneStatus(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	ctx := context.Background()
	f.seed([]sourcetest.Item{{Title: "a"}, {Title: "b"}})
	f.issues = append(f.issues, &fakeIssue{n: 5, project: "OTH", title: "other", labels: []string{DefaultLabel}})
	if err := tr.Done(ctx, "acme/app", "MOB-2"); err != nil {
		t.Fatal(err)
	}
	if !f.issues[1].done || f.issues[0].done {
		t.Error("want only MOB-2 moved, by the first transition that leads to done")
	}
	n := len(f.calls)
	for _, ref := range []string{"MOB-2", "MOB-99", "OTH-5", "#1", "mp-1a2b3c", "MOB-0", ""} {
		if err := tr.Done(ctx, "acme/app", ref); err != nil {
			t.Errorf("Done(%q): %v", ref, err)
		}
	}
	for _, c := range f.calls[n:] {
		if strings.HasPrefix(c, "move") || strings.Contains(c, "OTH-5") || strings.Contains(c, "mp-") {
			t.Errorf("Done on a ref it shouldn't change made a call: %v", c)
		}
	}
}

// A token that reaches other projects never moves their issues, even when
// a ref of the set project's form is read wrongly from another project's
// issue.
func TestDoneChecksTheIssuesOwnProject(t *testing.T) {
	t.Parallel()
	tr, _ := newFake(t)
	// The lookup answers MOB-1 with an issue of another project.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			t.Error("moved an issue of another project")
		}
		fmt.Fprint(w, `{"fields":{"project":{"key":"OTH"},"status":{"statusCategory":{"key":"new"}}},"transitions":[{"id":"31","to":{"statusCategory":{"key":"done"}}}]}`)
	}))
	defer srv.Close()
	c, site := fakeClient(srv)
	tr.client, tr.site = c, site
	if err := tr.Done(context.Background(), "acme/app", "MOB-1"); err != nil {
		t.Fatal(err)
	}
}

// "Won't do" is in Jira's done category as well: merged work never goes there.
func TestDoneNeverSaysTheWorkWasDropped(t *testing.T) {
	t.Parallel()
	to := func(id, name string) map[string]any {
		return map[string]any{"id": id, "to": map[string]any{"name": name, "statusCategory": map[string]any{"key": "done"}}}
	}
	for want, steps := range map[string][]map[string]any{
		"31": {to("21", "Won't do"), to("22", "Released"), to("31", "Done")},
		"22": {to("21", "Cancelled"), to("22", "Released"), to("23", "Closed")},
		"":   {to("21", "Won't do"), to("24", "Duplicate")},
	} {
		tr, f := newFake(t)
		f.seed([]sourcetest.Item{{Title: "a"}})
		f.transitions = steps
		err := tr.Done(context.Background(), "acme/app", "MOB-1")
		moved := ""
		for _, c := range f.calls {
			if id, ok := strings.CutPrefix(c, "move MOB-1 "); ok {
				moved = id
			}
		}
		if moved != want || (err != nil) != (want == "") {
			t.Errorf("steps %v: moved by %q (error %v), want %q", steps, moved, err, want)
		}
	}
}

func TestDoneSaysWhenTheWorkflowHasNoWayToDone(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.seed([]sourcetest.Item{{Title: "a"}})
	f.transitions = defaultTransitions()[:1]
	err := tr.Done(context.Background(), "acme/app", "MOB-1")
	if err == nil || !strings.Contains(err.Error(), "no step that leads to a done status") || !strings.Contains(err.Error(), "move the issue by hand") {
		t.Fatalf("error %v, want plain words saying there is no way to done and what to do", err)
	}
	if f.issues[0].done {
		t.Error("moved anyway")
	}
}

func TestErrorsDontShowTheTokenOrJirasText(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	tr.auth = "Basic d3Jvbmc6d3Jvbmc="
	_, err := tr.Tasks(context.Background(), "")
	if err == nil {
		t.Fatal("a wrong token was accepted")
	}
	for _, leak := range []string{"d3Jvbmc6", "secret-detail"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error %v shows %q: want a refusal in plain words", err, leak)
		}
	}
	if f.badAuth == 0 {
		t.Error("the fake never saw the call")
	}
}

func TestNewChecksWhatPeopleGive(t *testing.T) {
	t.Parallel()
	with := func(k, v string) map[string]string {
		o := opts()
		if v == "-" {
			delete(o, k)
		} else {
			o[k] = v
		}
		return o
	}
	tok := map[string]string{SecKey: "k"}
	cases := []struct {
		name string
		opts map[string]string
		sec  map[string]string
		err  string
	}{
		{"defaults", opts(), tok, ""},
		{"no project", with(OptProject, "-"), tok, "which Jira project"},
		{"project with a dash", with(OptProject, "MOB-1"), tok, "key in Jira"},
		{"no site", with(OptURL, "-"), tok, "https://"},
		{"private site", with(OptURL, "https://192.168.0.1"), tok, "public"},
		{"site with a path", with(OptURL, "https://acme.atlassian.net/jira"), tok, "nothing after"},
		{"no email", with(OptEmail, "-"), tok, "email"},
		{"no token", opts(), nil, "API token"},
		{"token with a line break", opts(), map[string]string{SecKey: "a\nb"}, "API token"},
		{"unknown option", with("x", "y"), tok, "no option"},
		{"unknown secret", opts(), map[string]string{SecKey: "k", "y": "z"}, "no secret"},
	}
	for _, c := range cases {
		tr, err := New(c.opts, c.sec, &integration.Client{})
		wantError(t, c.name, err, c.err)
		if c.name == "defaults" && err == nil && (tr.label != DefaultLabel || tr.site != "https://acme.atlassian.net") {
			t.Errorf("defaults are %q and %q", tr.label, tr.site)
		}
	}
	if tr, err := New(with(OptProject, " mob "), tok, &integration.Client{}); err != nil || tr.project != "MOB" {
		t.Errorf("a project typed in lower case: %v, %v; want MOB", tr, err)
	}
}

func TestSpec(t *testing.T) {
	t.Parallel()
	spec := Spec()
	if spec.Name != "jira" || spec.Title != "Jira" {
		t.Errorf("name %q, title %q", spec.Name, spec.Title)
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].Key != SecKey || spec.Secrets[0].Made {
		t.Errorf("secrets %+v, want one pasted token", spec.Secrets)
	}
	if _, err := spec.CheckOptions(opts()); err != nil {
		t.Errorf("CheckOptions: %v", err)
	}
	if _, err := spec.CheckOptions(map[string]string{OptURL: "https://acme.atlassian.net", OptEmail: email, OptProject: "nope-1"}); err == nil {
		t.Error("the project option must refuse an issue key")
	}
}

func TestRefFormAndRegistration(t *testing.T) {
	t.Parallel()
	tr := &Tracker{}
	for _, ref := range []string{"MOB-123", "AB-1", "WEB_2-999999999", "ABCDEFGHIJ-5"} {
		if !tr.Owns(ref) {
			t.Errorf("doesn't own %q", ref)
		}
	}
	for _, ref := range []string{"#12", "12", "MOB", "MOB-", "MOB-0", "mob-1", "MOB-1234567890", "ABCDEFGHIJK-1", "A-1", "1AB-1", "mp-1a2b3c",
		"acme/app#1", "MOB-1\n", " MOB-1", "MOB-1-2"} {
		if tr.Owns(ref) {
			t.Errorf("owns %q", ref)
		}
	}
	if _, ok := sources.Default.Lookup(Name); !ok {
		t.Fatal("the source isn't registered in sources.Default")
	}
	if err := sources.Default.CheckEnabled([]string{"github", "builtin", "gitlab", Name}); err != nil {
		t.Error(err)
	}
}

func TestClosingRefsReadsTheRef(t *testing.T) {
	t.Parallel()
	refs := route.ClosingRefs("Fixes MOB-123")
	if len(refs) == 0 {
		t.Fatal("no ref read from the pull request")
	}
	for _, ref := range refs {
		if !(&Tracker{}).Owns(ref) {
			t.Errorf("the ref %q read from the pull request isn't one the source owns", ref)
		}
	}
}

func TestTasksPassOnAnUnreadablePathsEntry(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.issues = []*fakeIssue{{n: 7, project: project, title: "x", desc: "Paths: api/x.go, and their _test.go files", labels: []string{DefaultLabel}}}
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 || tasks[0].PathsUnread != "and their _test.go files" {
		t.Fatalf("tasks %+v, err %v; want the unreadable entry passed on", tasks, err)
	}
}

// titlesOf is the titles of tasks, joined.
func titlesOf(tasks []route.Task) string {
	var titles []string
	for _, tk := range tasks {
		titles = append(titles, tk.Title)
	}
	return strings.Join(titles, ", ")
}

// wantError checks err says want, or is nil when want is empty.
func wantError(t *testing.T, name string, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: error %v, want one saying %q", name, err, want)
	}
}

// toWiki turns a plain task text into the markup Jira holds: bullets as
// "*", bold labels as "*x*" and code as "{{x}}". The headings and numbered
// lists are tested in wiki_test.go.
func toWiki(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if rest, ok := strings.CutPrefix(l, "- "); ok {
			l = "* " + rest
		}
		lines[i] = l
	}
	return strings.Join(lines, "\n")
}

// Won't do, done, deleted and a project the account can't see are told
// apart: only a deleted issue is missing.
func TestRefStateSaysHowAnIssueEnded(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.issues = []*fakeIssue{{n: 1, project: project, status: "In Progress"}, {n: 2, project: project, status: "Done", done: true, resolved: "Done"},
		{n: 3, project: project, status: "Cancelled", done: true}, {n: 4, project: project, status: "Done", done: true, resolved: "Won't Do"}}
	sourcetest.RefStates(t, tr, sourcetest.RefStateCase{Ref: "MOB-1", Want: route.RefOpen}, sourcetest.RefStateCase{Ref: "MOB-2", Want: route.RefClosed},
		sourcetest.RefStateCase{Ref: "MOB-3", Want: route.RefCanceled}, sourcetest.RefStateCase{Ref: "MOB-4", Want: route.RefCanceled}, sourcetest.RefStateCase{Ref: "MOB-999", Missing: true})
	f.hidden = true
	sourcetest.RefStates(t, tr, sourcetest.RefStateCase{Ref: "MOB-1", Unread: true})
}

// A project the account can't see is said so, with the ones it can.
func TestPlace(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	sourcetest.Places(t, tr, "Mobile (MOB)", func() { f.hidden = true }, "this token can't see a Jira project with the key MOB. Projects it can see: OPS. Give its account access to MOB in Jira, or choose another project.")
}

// An After: line Jira's text gives no readable task for holds the task, as for
// GitHub: every source reads it through taskform, so none hands it out early.
func TestAfterLineWithNoTaskHoldsTheTask(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.issues = []*fakeIssue{
		{n: 7, project: project, title: "Later", desc: "*Paths:* {{api/a.go}}\n\n*After:* the migration lands\n", labels: []string{DefaultLabel}},
	}
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %v, err %v", tasks, err)
	}
	if !tasks[0].PathsUnread.IsAfter() || tasks[0].PathsUnread.Entry() != "the migration lands" {
		t.Fatalf("unread %q, want the After: line held", tasks[0].PathsUnread)
	}
}
