package linear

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

const team = "ABC"

type fakeIssue struct {
	n         int
	team      string
	title     string
	desc      string
	labels    []string
	priority  int
	stateType string
	trashed   bool
	created   time.Time
	blockedBy []string
}

// fakeLinear plays Linear's GraphQL endpoint: one address, cursor paging in
// the request, an issue lookup and the state change.
type fakeLinear struct {
	mu     sync.Mutex
	issues []*fakeIssue
	states []map[string]any // the team's workflow states
	calls  []string         // "query-kind vars-json"
	badKey int
	hidden string // a team the key may not see
}

func defaultStates() []map[string]any {
	return []map[string]any{
		{"id": "s-todo", "type": "unstarted", "position": 1.0},
		{"id": "s-merged", "type": "completed", "position": 5.0},
		{"id": "s-done", "type": "completed", "position": 3.0},
		{"id": "s-cancel", "type": "canceled", "position": 6.0},
	}
}

func (f *fakeLinear) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Authorization") != "key" {
		f.badKey++
		http.Error(w, `{"errors":[{"message":"secret-detail"}]}`, http.StatusUnauthorized)
		return
	}
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	vars, _ := json.Marshal(req.Variables)
	reply := func(data any) { json.NewEncoder(w).Encode(map[string]any{"data": data}) }
	switch {
	case strings.Contains(req.Query, "issueUpdate"):
		f.calls = append(f.calls, "update "+string(vars))
		id, _ := req.Variables["id"].(string)
		for _, is := range f.issues {
			if "id-"+is.team+"-"+strconv.Itoa(is.n) == id {
				is.stateType = "completed"
				if req.Variables["state"] != "s-done" {
					is.stateType = "wrong-state"
				}
			}
		}
		reply(map[string]any{"issueUpdate": map[string]any{"success": true}})
	case strings.Contains(req.Query, "issue(id"):
		f.calls = append(f.calls, "lookup "+string(vars))
		id, _ := req.Variables["id"].(string)
		for _, is := range f.issues {
			if is.team+"-"+strconv.Itoa(is.n) == id {
				reply(map[string]any{"issue": map[string]any{"id": "id-" + id, "state": map[string]any{"type": is.stateType},
					"team": map[string]any{"key": is.team, "states": map[string]any{"nodes": f.states}}}})
				return
			}
		}
		reply(map[string]any{"issue": nil})
	case strings.Contains(req.Query, "place: teams"):
		place, all := []map[string]any{}, []map[string]any{{"key": "OPS", "name": "Operations"}}
		if tm, _ := req.Variables["team"].(string); tm != f.hidden {
			place = append(place, map[string]any{"key": tm, "name": "Alphabet"})
			all = append(all, place[0])
		}
		reply(map[string]any{"place": map[string]any{"nodes": place}, "teams": map[string]any{"nodes": all}})
	case strings.Contains(req.Query, "$number"):
		f.calls = append(f.calls, "state "+string(vars))
		tm, _ := req.Variables["team"].(string)
		n, _ := req.Variables["number"].(float64)
		teams, found := []map[string]any{}, []map[string]any{}
		if f.hidden != tm {
			teams = append(teams, map[string]any{"key": tm})
			for _, is := range f.issues {
				if is.team == tm && is.n == int(n) {
					found = append(found, map[string]any{"identifier": tm + "-" + strconv.Itoa(is.n), "trashed": is.trashed, "state": map[string]any{"type": is.stateType}})
				}
			}
		}
		reply(map[string]any{"issues": map[string]any{"nodes": found}, "teams": map[string]any{"nodes": teams}})
	case strings.Contains(req.Query, "issues("):
		f.calls = append(f.calls, "list "+string(vars))
		label, _ := req.Variables["label"].(string)
		tm, _ := req.Variables["team"].(string)
		var open []*fakeIssue
		for _, is := range f.issues {
			if is.team == tm && is.stateType != "completed" && is.stateType != "canceled" && contains(is.labels, label) {
				open = append(open, is)
			}
		}
		lo := 0
		if a, ok := req.Variables["after"].(string); ok {
			lo, _ = strconv.Atoi(a)
		}
		size := int(req.Variables["first"].(float64))
		hi := min(lo+size, len(open))
		nodes := []map[string]any{}
		for _, is := range open[min(lo, hi):hi] {
			nodes = append(nodes, map[string]any{"identifier": is.team + "-" + strconv.Itoa(is.n), "title": is.title,
				"description": is.desc, "url": "https://linear.app/acme/issue/" + is.team + "-" + strconv.Itoa(is.n),
				"createdAt": is.created.Format(time.RFC3339), "priority": is.priority, "inverseRelations": inverse(is.blockedBy)})
		}
		reply(map[string]any{"issues": map[string]any{"nodes": nodes,
			"pageInfo": map[string]any{"hasNextPage": hi < len(open), "endCursor": strconv.Itoa(hi)}}})
	default:
		http.Error(w, "unknown query", http.StatusBadRequest)
	}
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

func newFake(t *testing.T) (*Tracker, *fakeLinear) {
	t.Helper()
	f := &fakeLinear{states: defaultStates()}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	hc := &safehttp.Client{TLS: &tls.Config{RootCAs: pool}, Resolver: resolver{ap.Addr()},
		AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() }}
	tr, err := New(map[string]string{OptTeam: team}, map[string]string{SecKey: "key"},
		&integration.Client{Name: Name, Title: "Linear", HTTP: hc})
	if err != nil {
		t.Fatal(err)
	}
	tr.endpoint = "https://example.com:" + u.Port() + "/graphql"
	return tr, f
}

// seed makes the fake hold exactly items; each gets the task label, and an
// urgent one Linear's top priority.
func (f *fakeLinear) seed(items []sourcetest.Item) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues = nil
	var refs []string
	for i, it := range items {
		body := it.Description()
		p := 0
		if it.Urgent {
			p = 1
		}
		f.issues = append(f.issues, &fakeIssue{n: i + 1, team: team, title: it.Title, desc: body, labels: []string{DefaultLabel},
			priority: p, blockedBy: it.BlockedBy, stateType: "unstarted", created: time.Date(2026, 11, 1, 0, 0, i, 0, time.UTC)})
		refs = append(refs, team+"-"+strconv.Itoa(i+1))
	}
	return refs
}

// inverse is the relations other issues have to one: each blocker.
func inverse(blockers []string) map[string]any {
	nodes := []map[string]any{}
	for _, b := range blockers {
		nodes = append(nodes, map[string]any{"type": "blocks", "issue": map[string]any{"identifier": b}})
	}
	return map[string]any{"nodes": nodes}
}

func (f *fakeLinear) isClosed(ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.issues {
		if is.team+"-"+strconv.Itoa(is.n) == ref {
			return is.stateType == "completed"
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
			Foreign: []string{"#12", "mp-1a2b3c", "acme/app#12", "abc-12", "ABC-0", "ABC-", "ABC 12"}, Gone: "ABC-99999",
			Calls: func(t *testing.T, k *integrationtest.Fake) integrationtest.Call {
				tr, err := New(map[string]string{OptTeam: team}, map[string]string{SecKey: k.Secret}, k.Client)
				if err != nil {
					t.Fatal(err)
				}
				tr.endpoint = k.URL
				k.Answer = func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, `{"data":{"issues":{"nodes":[{"identifier":"ABC-1","title":"One","description":"","priority":0}],"pageInfo":{"hasNextPage":false,"endCursor":""}}}}`)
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

func TestTasksReadsTheTeamAndMapsTheFields(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.issues = []*fakeIssue{
		{n: 7, team: team, title: "Add export", desc: "Intro.\n\n## Done when\n- the export works\n- it is documented\n\nPaths: api/export.go, docs/export.md\n",
			labels: []string{DefaultLabel}, priority: 2, stateType: "started", created: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)},
		{n: 8, team: team, title: "No label", labels: []string{"bug"}, stateType: "unstarted"},
		{n: 9, team: team, title: "Already done", labels: []string{DefaultLabel}, stateType: "completed"},
		{n: 1, team: "OTH", title: "Other team", labels: []string{DefaultLabel}, stateType: "unstarted"},
	}
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %v, err %v; want only the open issue of the team with the label", tasks, err)
	}
	want := route.Task{Ref: "ABC-7", Title: "Add export", URL: "https://linear.app/acme/issue/ABC-7",
		DoneWhen: "- the export works\n- it is documented", CheckText: "Intro.\n\n## Done when\n- the export works\n- it is documented\n\nPaths: api/export.go, docs/export.md\n", Paths: []string{"api/export.go", "docs/export.md"},
		Order: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC), Priority: 2, SourceName: "linear"}
	if fmt.Sprint(tasks[0]) != fmt.Sprint(want) {
		t.Errorf("got  %+v\nwant %+v", tasks[0], want)
	}
	if f.badKey != 0 {
		t.Error("a call went out without the key")
	}
}

// Linear pages with a cursor sent in the request, 100 at a time.
func TestTasksFollowsLinearsCursor(t *testing.T) {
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
		t.Fatalf("%d calls, want 3 pages of 100: %v", len(f.calls), f.calls)
	}
	if !strings.Contains(f.calls[0], `"after":null`) || !strings.Contains(f.calls[1], `"after":"100"`) || !strings.Contains(f.calls[2], `"after":"200"`) {
		t.Errorf("the cursor isn't passed on each time: %v", f.calls)
	}
	if !strings.Contains(f.calls[0], `"first":100`) {
		t.Errorf("page size isn't 100: %v", f.calls[0])
	}
}

func TestCustomLabelAndTeamKeyInCapitals(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	tr.label = "ready"
	f.issues = []*fakeIssue{{n: 1, team: team, title: "A", labels: []string{"ready"}}, {n: 2, team: team, title: "B", labels: []string{DefaultLabel}}}
	tasks, err := tr.Tasks(context.Background(), "")
	if err != nil || len(tasks) != 1 || tasks[0].Ref != "ABC-1" {
		t.Fatalf("got %v, %v; want only the issue with the label set", tasks, err)
	}
	low, err := New(map[string]string{OptTeam: " abc "}, map[string]string{SecKey: "k"}, &integration.Client{})
	if err != nil || low.team != "ABC" {
		t.Errorf("a team typed in lower case: %v, %v; want ABC", low, err)
	}
}

// Linear's scale is 0 none, 1 urgent, 2 high, 3 medium, 4 low.
func TestPriorityScale(t *testing.T) {
	t.Parallel()
	for in, want := range map[int]int{0: 0, 1: route.UrgentPriority, 2: 2, 3: 1, 4: 0, 5: 0, -1: 0, 99: 0} {
		if got := priority(in); got != want {
			t.Errorf("priority(%d) = %d, want %d", in, got, want)
		}
	}
}

// Done moves the issue to the team's first completed state by position, not
// the first listed, and does nothing for what it doesn't hold.
func TestDoneMovesToTheFirstCompletedState(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	ctx := context.Background()
	f.seed([]sourcetest.Item{{Title: "a"}, {Title: "b"}})
	if err := tr.Done(ctx, "acme/app", "ABC-2"); err != nil {
		t.Fatal(err)
	}
	if f.issues[1].stateType != "completed" || f.issues[0].stateType == "completed" {
		t.Errorf("states %q, %q; want only ABC-2 moved, to s-done (the completed state with the lowest position)", f.issues[0].stateType, f.issues[1].stateType)
	}
	if last := f.calls[len(f.calls)-1]; !strings.HasPrefix(last, "update ") || !strings.Contains(last, `"state":"s-done"`) {
		t.Errorf("last call %q, want an update to s-done", last)
	}
	n := len(f.calls)
	// Again: already completed, nothing to do. Other forms and teams: no call.
	for _, ref := range []string{"ABC-2", "ABC-99", "OTH-1", "#1", "mp-1a2b3c", "ABC-0", ""} {
		if err := tr.Done(ctx, "acme/app", ref); err != nil {
			t.Errorf("Done(%q): %v", ref, err)
		}
	}
	for _, c := range f.calls[n:] {
		if strings.HasPrefix(c, "update") {
			t.Errorf("Done on a ref it shouldn't change made a call: %v", c)
		}
	}
	for _, c := range f.calls[n:] {
		if strings.Contains(c, "OTH-1") || strings.Contains(c, "mp-1a2b3c") {
			t.Errorf("Done looked up a ref it doesn't own: %v", c)
		}
	}
}

func TestDoneSaysWhenTheTeamHasNoCompletedState(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.seed([]sourcetest.Item{{Title: "a"}})
	f.states = []map[string]any{{"id": "s-todo", "type": "unstarted", "position": 1.0}}
	err := tr.Done(context.Background(), "acme/app", "ABC-1")
	if err == nil || !strings.Contains(err.Error(), "completed") {
		t.Fatalf("error %v, want one saying the team has no completed state", err)
	}
}

func TestErrorsDontShowTheKeyOrLinearsText(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	tr.key = "wrong-key-value"
	_, err := tr.Tasks(context.Background(), "")
	if err == nil || strings.Contains(err.Error(), "wrong-key-value") || strings.Contains(err.Error(), "secret-detail") {
		t.Fatalf("error %v: want a refusal in plain words, with no key and no Linear text", err)
	}
	if f.badKey == 0 {
		t.Error("the fake never saw the call")
	}
}

func TestGraphQLErrorsAreRefusedInPlainWords(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"errors":[{"message":"Entity not found: Team (secret-detail)"}]}`)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	hc := &safehttp.Client{TLS: &tls.Config{RootCAs: pool}, Resolver: resolver{ap.Addr()}, AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() }}
	tr, _ := New(map[string]string{OptTeam: team}, map[string]string{SecKey: "k"}, &integration.Client{HTTP: hc})
	tr.endpoint = "https://example.com:" + u.Port() + "/graphql"
	_, err := tr.Tasks(context.Background(), "")
	if err == nil || strings.Contains(err.Error(), "secret-detail") || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("error %v, want plain words naming the API key, with no Linear text", err)
	}
}

func TestNewChecksWhatPeopleGive(t *testing.T) {
	t.Parallel()
	key := map[string]string{SecKey: "k"}
	cases := []struct {
		name string
		opts map[string]string
		sec  map[string]string
		err  string
	}{
		{"defaults", map[string]string{OptTeam: "ENG"}, key, ""},
		{"no team", map[string]string{}, key, "which Linear team"},
		{"team with a dash", map[string]string{OptTeam: "ENG-1"}, key, "key in Linear"},
		{"team starting with a digit", map[string]string{OptTeam: "1NG"}, key, "key in Linear"},
		{"no key", map[string]string{OptTeam: "ENG"}, nil, "API key"},
		{"key with a line break", map[string]string{OptTeam: "ENG"}, map[string]string{SecKey: "a\nb"}, "API key"},
		{"invisible label", map[string]string{OptTeam: "ENG", OptLabel: "a‮b"}, key, "label"},
		{"unknown option", map[string]string{OptTeam: "ENG", "x": "y"}, key, "no option"},
		{"unknown secret", map[string]string{OptTeam: "ENG"}, map[string]string{SecKey: "k", "y": "z"}, "no secret"},
	}
	for _, c := range cases {
		tr, err := New(c.opts, c.sec, &integration.Client{})
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: error %v, want one saying %q", c.name, err, c.err)
		}
		if c.name == "defaults" && err == nil && (tr.label != DefaultLabel || tr.endpoint != Endpoint) {
			t.Errorf("defaults are %q and %q", tr.label, tr.endpoint)
		}
	}
}

func TestSpec(t *testing.T) {
	t.Parallel()
	spec := Spec()
	if spec.Name != "linear" || spec.Title != "Linear" {
		t.Errorf("name %q, title %q", spec.Name, spec.Title)
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].Key != SecKey || spec.Secrets[0].Made {
		t.Errorf("secrets %+v, want one pasted key", spec.Secrets)
	}
	for _, o := range spec.Options {
		if o.Key == OptTeam && (o.Validate("nope-1") == nil || o.Validate("ENG") != nil) {
			t.Error("the team option must refuse an issue ID and accept a key")
		}
	}
	if _, err := spec.CheckOptions(map[string]string{OptTeam: "ENG"}); err != nil {
		t.Errorf("CheckOptions: %v", err)
	}
}

// The ref form is Linear's own, and registering it next to the built-in list
// and the other sources doesn't conflict.
func TestRefFormAndRegistration(t *testing.T) {
	t.Parallel()
	tr := &Tracker{}
	for _, ref := range []string{"ABC-123", "ENG-1", "A1-999999999", "ABCDEFGHIJ-5"} {
		if !tr.Owns(ref) {
			t.Errorf("doesn't own %q", ref)
		}
	}
	for _, ref := range []string{"#12", "12", "ABC", "ABC-", "ABC-0", "abc-1", "ABC-1234567890", "ABCDEFGHIJK-1", "1AB-1", "mp-1a2b3c",
		"acme/app#1", "ABC-1\n", " ABC-1", "ABC-1-2"} {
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

// "Fixes ABC-123" in a pull request names the task, so its merge ends it.
func TestClosingRefsReadsTheRef(t *testing.T) {
	t.Parallel()
	for _, ref := range route.ClosingRefs("Fixes ABC-123") {
		if !(&Tracker{}).Owns(ref) {
			t.Errorf("the ref %q read from the pull request isn't one the source owns", ref)
		}
	}
}

// An entry of the Paths line that can't be read is passed on, so the router
// holds the task for a person instead of handing out fewer files.
func TestTasksPassOnAnUnreadablePathsEntry(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.issues = []*fakeIssue{
		{n: 7, team: team, title: "x", desc: "Paths: api/x.go, and their _test.go files",
			labels: []string{DefaultLabel}, stateType: "started"},
	}
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %v, err %v", tasks, err)
	}
	if tasks[0].PathsUnread != "and their _test.go files" {
		t.Errorf("PathsUnread = %q, want the unreadable entry", tasks[0].PathsUnread)
	}
}

// Canceled, duplicate, done, deleted and a team the key can't see are told
// apart: only a deleted issue is missing.
func TestRefStateSaysHowAnIssueEnded(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	for i, st := range []string{"started", "completed", "canceled", "duplicate", "started"} {
		f.issues = append(f.issues, &fakeIssue{n: i + 1, team: team, stateType: st, trashed: i == 4})
	}
	sourcetest.RefStates(t, tr, sourcetest.RefStateCase{Ref: "ABC-1", Want: route.RefOpen}, sourcetest.RefStateCase{Ref: "ABC-2", Want: route.RefClosed},
		sourcetest.RefStateCase{Ref: "ABC-3", Want: route.RefCanceled}, sourcetest.RefStateCase{Ref: "ABC-4", Want: route.RefCanceled},
		sourcetest.RefStateCase{Ref: "ABC-5", Missing: true}, sourcetest.RefStateCase{Ref: "ABC-999", Missing: true})
	f.hidden = team
	sourcetest.RefStates(t, tr, sourcetest.RefStateCase{Ref: "ABC-1", Unread: true}, sourcetest.RefStateCase{Ref: "ABC-999", Unread: true})
}

// A team the key can't see is said so, with the ones it can: Linear itself
// answers that it has no issues.
func TestPlace(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	all, err := tr.teams(context.Background())
	if err != nil || fmt.Sprint(all) != "[Alphabet (ABC) Operations (OPS)]" {
		t.Errorf("teams %v %v", all, err)
	}
	sourcetest.Places(t, tr, "Alphabet (ABC)", func() { f.hidden = team }, "this key can't see a Linear team with the key ABC. Teams it can see: OPS. Give the key access to ABC in Linear, or choose another team.")
}
