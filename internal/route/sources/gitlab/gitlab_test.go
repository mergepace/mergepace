package gitlab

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
	"slices"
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
	"github.com/mergepace/mergepace/internal/route/sources/sourcetest"
)

const project = "acme/app-tasks"

// fakeGitLab serves one project's issues 100 to a page with a Link header,
// as GitLab does, and records what it was asked.
type fakeGitLab struct {
	mu     sync.Mutex
	base   string
	issues []map[string]any
	closed map[int]bool
	calls  []string // "METHOD escaped-path?query"
	badTok int
	hidden bool // the token may not open the project
}

func (f *fakeGitLab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.EscapedPath()+"?"+r.URL.RawQuery)
	if r.Header.Get("Private-Token") != "tok" {
		f.badTok++
		http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	prefix := "/api/v4/projects/" + url.PathEscape(project) + "/issues"
	switch {
	case f.hidden:
		http.NotFound(w, r)
	case r.Method == http.MethodGet && r.URL.EscapedPath()+"/issues" == prefix:
		w.Write([]byte(`{}`))
	case r.Method == http.MethodGet && r.URL.EscapedPath() == prefix:
		q := r.URL.Query()
		var open []map[string]any
		for _, is := range f.issues {
			if f.closed[is["iid"].(int)] || q.Get("state") != "opened" {
				continue
			}
			if !slices.Contains(is["labels"].([]string), q.Get("labels")) {
				continue
			}
			open = append(open, is)
		}
		p, _ := strconv.Atoi(q.Get("page"))
		p = max(p, 1)
		lo := min((p-1)*100, len(open))
		hi := min(lo+100, len(open))
		if hi < len(open) {
			nq := r.URL.Query()
			nq.Set("page", strconv.Itoa(p+1))
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, f.base, prefix, nq.Encode()))
		}
		json.NewEncoder(w).Encode(open[lo:hi])
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), prefix+"/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.EscapedPath(), prefix+"/"))
		if n < 1 || n > len(f.issues) {
			http.NotFound(w, r)
			return
		}
		state := "opened"
		if f.closed[n] {
			state = "closed"
		}
		json.NewEncoder(w).Encode(map[string]any{"iid": n, "state": state})
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.EscapedPath(), prefix+"/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.EscapedPath(), prefix+"/"))
		if r.URL.Query().Get("state_event") == "close" {
			f.closed[n] = true
		}
		w.Write([]byte(`{}`))
	default:
		http.NotFound(w, r)
	}
}

type resolver struct{ addr netip.Addr }

func (r resolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

func newFake(t *testing.T) (*Tracker, *fakeGitLab) {
	t.Helper()
	f := &fakeGitLab{closed: map[int]bool{}}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	hc := &safehttp.Client{TLS: &tls.Config{RootCAs: pool}, Resolver: resolver{ap.Addr()},
		AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() }}
	f.base = "https://example.com:" + u.Port()
	tr, err := New(map[string]string{OptBaseURL: f.base, OptProject: project}, map[string]string{SecToken: "tok"},
		&integration.Client{Name: Name, Title: "GitLab", HTTP: hc})
	if err != nil {
		t.Fatal(err)
	}
	return tr, f
}

// seed makes the fake hold exactly items; each gets the task label, and an
// urgent one the top priority label.
func (f *fakeGitLab) seed(items []sourcetest.Item) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues, f.closed = nil, map[int]bool{}
	var refs []string
	for i, it := range items {
		body := it.Description()
		labels := []string{DefaultLabel}
		if it.Urgent {
			labels = append(labels, "priority::1")
		}
		f.issues = append(f.issues, map[string]any{"iid": i + 1, "title": it.Title, "description": body,
			"web_url": f.base + "/" + project + "/-/issues/" + strconv.Itoa(i+1), "labels": labels,
			"created_at": time.Date(2026, 11, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339)})
		refs = append(refs, project+"#"+strconv.Itoa(i+1))
	}
	return refs
}

func (f *fakeGitLab) isClosed(ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, iid, _ := splitRef(ref)
	return f.closed[iid]
}

func TestPassesTheSourceKit(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, Spec(), func(t *testing.T) sourcetest.Fixture {
		tr, f := newFake(t)
		return sourcetest.Fixture{
			Source: tr, Repo: "acme/app", DoneCloses: true, ReadsAfter: true, ReadsText: true, Seed: f.seed, Closed: f.isClosed,
			Foreign: []string{"#12", "mp-1a2b3c", "ENG-12", "acme/app#"}, Gone: project + "#99999",
			Calls: func(t *testing.T, k *integrationtest.Fake) integrationtest.Call {
				tr, err := New(map[string]string{OptBaseURL: k.URL, OptProject: project}, map[string]string{SecToken: k.Secret}, k.Client)
				if err != nil {
					t.Fatal(err)
				}
				k.Answer = func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, `[{"iid":1,"title":"One","description":"","labels":[]}]`)
				}
				return func(ctx context.Context) (string, error) {
					tasks, err := tr.Tasks(ctx, "acme/app")
					var titles []string
					for _, tk := range tasks {
						titles = append(titles, tk.Title)
					}
					return strings.Join(titles, ", "), err
				}
			},
		}
	})
}

func TestTasksReadsTheTaskLabelAndMapsTheFields(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.issues = []map[string]any{
		{"iid": 7, "title": "Add export", "description": "Intro.\n\n## Done when\n- the export works\n- it is documented\n\nPaths: api/export.go, docs/export.md\n",
			"web_url": "https://gitlab.example/x/7", "labels": []string{DefaultLabel, "priority::2"}, "created_at": "2026-11-03T10:00:00Z"},
		{"iid": 8, "title": "Not a task", "description": "", "labels": []string{"bug"}, "created_at": "2026-11-03T10:00:00Z"},
	}
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %v, err %v; want only the issue with the label", tasks, err)
	}
	got := tasks[0]
	want := route.Task{Ref: project + "#7", Title: "Add export", URL: "https://gitlab.example/x/7",
		DoneWhen: "- the export works\n- it is documented", CheckText: "Intro.\n\n## Done when\n- the export works\n- it is documented\n\nPaths: api/export.go, docs/export.md\n", Paths: []string{"api/export.go", "docs/export.md"},
		Order: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC), Priority: 2, SourceName: "gitlab"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	// The project's path is one escaped segment, the filters are GitLab's own.
	call := f.calls[0]
	for _, part := range []string{"GET /api/v4/projects/acme%2Fapp-tasks/issues?", "state=opened", "labels=agent-ready", "order_by=created_at", "sort=asc", "per_page=100"} {
		if !strings.Contains(call, part) {
			t.Errorf("the call %q lacks %q", call, part)
		}
	}
	if f.badTok != 0 {
		t.Error("a call went out without the token")
	}
}

func TestTasksFollowsGitLabsPages(t *testing.T) {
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
	if len(f.calls) != 3 {
		t.Errorf("%d calls, want 3 pages of 100: %v", len(f.calls), f.calls)
	}
}

func TestCustomLabel(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	tr.label = "ready"
	f.issues = []map[string]any{{"iid": 1, "title": "A", "labels": []string{"ready"}}, {"iid": 2, "title": "B", "labels": []string{DefaultLabel}}}
	tasks, err := tr.Tasks(context.Background(), "")
	if err != nil || len(tasks) != 1 || tasks[0].Ref != project+"#1" {
		t.Fatalf("got %v, %v; want only the issue with the label set", tasks, err)
	}
}

func TestPriorityScale(t *testing.T) {
	t.Parallel()
	cases := []struct {
		labels []string
		want   int
	}{
		{nil, 0},
		{[]string{DefaultLabel, "bug"}, 0},
		{[]string{"priority::4"}, 0},
		{[]string{"priority::3"}, 1},
		{[]string{"priority::2"}, 2},
		{[]string{"priority::1"}, route.UrgentPriority},
		{[]string{"Priority::1"}, route.UrgentPriority},
		{[]string{"priority::4", "priority::2"}, 2},
		{[]string{"priority::0", "priority::9", "priority::high", "priority::"}, 0},
	}
	for _, c := range cases {
		if got := priority(c.labels); got != c.want {
			t.Errorf("priority(%v) = %d, want %d", c.labels, got, c.want)
		}
	}
}

func TestDoneClosesOnlyItsOwnProjectsIssue(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	ctx := context.Background()
	f.seed([]sourcetest.Item{{Title: "a"}, {Title: "b"}})
	if err := tr.Done(ctx, "acme/app", project+"#2"); err != nil {
		t.Fatal(err)
	}
	if want := "PUT /api/v4/projects/acme%2Fapp-tasks/issues/2?state_event=close"; f.calls[len(f.calls)-1] != want {
		t.Errorf("call %q, want %q", f.calls[len(f.calls)-1], want)
	}
	if !f.closed[2] || f.closed[1] {
		t.Errorf("closed %v, want only 2", f.closed)
	}
	n := len(f.calls)
	for _, ref := range []string{"other/project#1", "#1", "ENG-1", "acme/app-tasks#0", ""} {
		if err := tr.Done(ctx, "acme/app", ref); err != nil {
			t.Errorf("Done(%q): %v", ref, err)
		}
	}
	if len(f.calls) != n {
		t.Errorf("Done on refs it doesn't hold made calls: %v", f.calls[n:])
	}
}

func TestErrorsDontShowTheToken(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	tr.token = "wrong-token-value"
	_, err := tr.Tasks(context.Background(), "")
	if err == nil || strings.Contains(err.Error(), "wrong-token-value") || strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("error %v: want a refusal in plain words, with no token and no GitLab text", err)
	}
	if f.badTok == 0 {
		t.Error("the fake never saw the call")
	}
}

func TestNewChecksWhatPeopleGive(t *testing.T) {
	t.Parallel()
	ok := func(o map[string]string) map[string]string {
		m := map[string]string{OptProject: "g/p"}
		for k, v := range o {
			m[k] = v
		}
		return m
	}
	tok := map[string]string{SecToken: "t"}
	cases := []struct {
		name string
		opts map[string]string
		sec  map[string]string
		err  string
	}{
		{"defaults", ok(nil), tok, ""},
		{"self-hosted", ok(map[string]string{OptBaseURL: "https://git.example.com/gitlab/"}), tok, ""},
		{"nested group", map[string]string{OptProject: "/a/b/c/"}, tok, ""},
		{"no project", map[string]string{}, tok, "which GitLab project"},
		{"bare project name", map[string]string{OptProject: "app"}, tok, "path in GitLab"},
		{"project with a query", map[string]string{OptProject: "g/p?x=1"}, tok, "path in GitLab"},
		{"http address", ok(map[string]string{OptBaseURL: "http://gitlab.example.com"}), tok, "https://"},
		{"address with a password", ok(map[string]string{OptBaseURL: "https://u:p@gitlab.example.com"}), tok, "https://"},
		{"private address", ok(map[string]string{OptBaseURL: "https://10.0.0.5"}), tok, "private or local"},
		{"no token", ok(nil), nil, "access token"},
		{"two labels", ok(map[string]string{OptLabel: "a,b"}), tok, "comma"},
		{"unknown option", ok(map[string]string{"x": "y"}), tok, "no option"},
		{"unknown secret", ok(nil), map[string]string{SecToken: "t", "y": "z"}, "no secret"},
	}
	for _, c := range cases {
		tr, err := New(c.opts, c.sec, &integration.Client{})
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: error %v, want one saying %q", c.name, err, c.err)
		case c.err != "" && strings.Contains(err.Error(), "t\n"):
		}
		if c.name == "defaults" && err == nil && (tr.base != DefaultBaseURL || tr.label != DefaultLabel) {
			t.Errorf("defaults are %q and %q", tr.base, tr.label)
		}
		if c.name == "self-hosted" && err == nil && tr.base != "https://git.example.com/gitlab" {
			t.Errorf("base %q", tr.base)
		}
		if c.name == "nested group" && err == nil && tr.project != "a/b/c" {
			t.Errorf("project %q", tr.project)
		}
	}
}

func TestSpecOptionsValidate(t *testing.T) {
	t.Parallel()
	spec := Spec()
	for _, o := range spec.Options {
		if o.Key == OptBaseURL && (o.Validate("http://x") == nil || o.Validate(DefaultBaseURL) != nil) {
			t.Error("the address option must refuse http and accept gitlab.com")
		}
		if o.Key == OptProject && (o.Validate("nope") == nil || o.Validate("g/p") != nil) {
			t.Error("the project option must refuse a bare name and accept a path")
		}
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].Key != SecToken || spec.Secrets[0].Made {
		t.Errorf("secrets %+v, want one pasted token", spec.Secrets)
	}
}

// The ref form is GitLab's own, never a bare number, and it doesn't overlap
// the other sources' (the registry would refuse a conflict).
func TestRefFormAndRegistration(t *testing.T) {
	t.Parallel()
	tr := &Tracker{}
	for _, ref := range []string{"group/project#12", "a/b/c-d.e#7", "g/p#123456789"} {
		if !tr.Owns(ref) {
			t.Errorf("doesn't own %q", ref)
		}
	}
	for _, ref := range []string{"#12", "12", "group/project", "group/project#", "group/project#0", "group/project#1234567890",
		"project#12", "/p#1", "a b/c#1", "g/p#1\n", "../x/y#1", "ENG-12", "mp-1a2b3c"} {
		if tr.Owns(ref) {
			t.Errorf("owns %q", ref)
		}
	}
	if long := strings.Repeat("a", 150) + "/" + strings.Repeat("b", 60) + "#1"; tr.Owns(long) {
		t.Error("owns a project path of more than 200 characters")
	}
	if _, ok := sources.Default.Lookup(Name); !ok {
		t.Fatal("the source isn't registered in sources.Default")
	}
	if err := sources.Default.CheckEnabled([]string{"github", "builtin", Name}); err != nil {
		t.Error(err)
	}
}

// "Fixes group/project#12" in a pull request names the task, so its merge
// ends it (tasks design, "Ending tasks").
func TestClosingRefsReadsTheRef(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"Fixes acme/app-tasks#12":                       {"acme/app-tasks#12"},
		"Closes: a/b/c#7.\nFixes #3 and done a/b/c#007": {"a/b/c#7", "#3"},
		"Resolved acme/app-tasks#12: the export":        {"acme/app-tasks#12"},
	} {
		got := route.ClosingRefs(text)
		if !slices.Equal(got, want) {
			t.Errorf("ClosingRefs(%q) = %v, want %v", text, got, want)
			continue
		}
		for _, ref := range got {
			if ref[0] != '#' && !(&Tracker{}).Owns(ref) {
				t.Errorf("the ref %q read from %q isn't one the source owns", ref, text)
			}
		}
	}
}

// An entry of the Paths line that can't be read is passed on, so the router
// holds the task for a person instead of handing out fewer files.
func TestTasksPassOnAnUnreadablePathsEntry(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.issues = []map[string]any{
		{"iid": 7, "title": "x", "description": "Paths: api/x.go, and their _test.go files",
			"labels": []string{DefaultLabel}, "created_at": "2026-11-03T10:00:00Z"},
	}
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %v, err %v", tasks, err)
	}
	if tasks[0].PathsUnread != "and their _test.go files" {
		t.Errorf("PathsUnread = %q, want the unreadable entry", tasks[0].PathsUnread)
	}
}

// #4849: the GitLab address goes through the shared public https check, and
// each refusal names the GitLab address and says what to do next.
func TestCleanBaseSaysWhatToDoNext(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"http://gitlab.example.com":      "give the full https:// address, e.g. " + DefaultBaseURL,
		"https://172.16.0.9":             "the GitLab address points to a private or local address (172.16.0.9); give a public one, or ask whoever runs this Mergepace server to allow it",
		"https://localhost":              "the GitLab address points to this computer (localhost); give a public one, or ask whoever runs this Mergepace server to allow it",
		"https://u:p@gitlab.example.com": "take the user name and password out of the GitLab address, so it reads like " + DefaultBaseURL,
		"https://gitlab.example.com?x":   "take the ?part off the end of the GitLab address",
		"https://gitlab.example.com?":    "take the ?part off the end of the GitLab address",
	} {
		if _, err := cleanBase(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("cleanBase(%q) = %v, want %q", raw, err, want)
		}
	}
}

// GitLab doesn't say why an issue was closed; one that isn't there is told
// apart from a project the token can't open.
func TestRefStateSaysHowAnIssueEnded(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	refs := f.seed([]sourcetest.Item{{Title: "Open"}, {Title: "Closed"}})
	f.closed[2] = true
	sourcetest.RefStates(t, tr, sourcetest.RefStateCase{Ref: refs[0], Want: route.RefOpen}, sourcetest.RefStateCase{Ref: refs[1], Want: route.RefClosedUnsaid},
		sourcetest.RefStateCase{Ref: project + "#99", Missing: true})
	f.hidden = true
	sourcetest.RefStates(t, tr, sourcetest.RefStateCase{Ref: refs[0], Unread: true})
}

func TestPlace(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	sourcetest.Places(t, tr, project, func() { f.hidden = true }, "GitLab can't find "+project+" with this token. Check the path, and that the token's account can open the project")
}
