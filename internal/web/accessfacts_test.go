package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
)

// memFacts is an AccessFactStore in memory, with store.DB's rules (a newer
// answer is kept, an answer read before a drop isn't saved after it),
// shared by the server copies of a test as the database is.
type memFacts struct {
	LauncherStore // nil: only RepoLaunchers is used
	mu            sync.Mutex
	facts         map[string]store.AccessFact // kind|repo|key
	drops         map[string]time.Time        // kind|scope
	failRead      bool
}

func newMemFacts() *memFacts {
	return &memFacts{facts: map[string]store.AccessFact{}, drops: map[string]time.Time{}}
}

func (m *memFacts) RepoLaunchers(context.Context, string) ([]launcher.Launcher, error) {
	return nil, nil
}

func (m *memFacts) AccessFact(_ context.Context, kind, repo, key string) (store.AccessFact, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRead {
		return store.AccessFact{}, false, errors.New("database down")
	}
	f, ok := m.facts[kind+"|"+strings.ToLower(repo)+"|"+key]
	return f, ok, nil
}

func (m *memFacts) SaveAccessFact(_ context.Context, kind, repo, key, value string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	repo = strings.ToLower(repo)
	owner, _, _ := strings.Cut(repo, "/")
	for _, scope := range []string{repo, owner + "/"} {
		if d, ok := m.drops[kind+"|"+scope]; ok && !d.Before(at) {
			return nil
		}
	}
	k := kind + "|" + repo + "|" + key
	if f, ok := m.facts[k]; ok && f.At.After(at) {
		return nil
	}
	m.facts[k] = store.AccessFact{Value: value, At: at}
	return nil
}

func (m *memFacts) DropAccessFacts(_ context.Context, kinds []string, scope string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	scope = strings.ToLower(scope)
	for _, kind := range kinds {
		for k := range m.facts {
			parts := strings.SplitN(k, "|", 3)
			if parts[0] == kind && (parts[1] == scope || strings.HasSuffix(scope, "/") && strings.HasPrefix(parts[1], scope)) {
				delete(m.facts, k)
			}
		}
		m.drops[kind+"|"+scope] = at
	}
	return nil
}

// has says whether an answer of kind is saved for repo (any key).
func (m *memFacts) has(kind, repo string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.facts {
		if strings.HasPrefix(k, kind+"|"+repo+"|") {
			return true
		}
	}
	return false
}

// factsClock is a clock the test moves.
type factsClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *factsClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *factsClock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newFactsClock() *factsClock {
	return &factsClock{t: time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)}
}

// requireCopy is one server copy that reads whether the merge rules check
// is required on acme/app from a GitHub that requires it, counting the
// reads in reads, with its answers saved in facts.
func requireCopy(t *testing.T, facts *memFacts, clock *factsClock, reads *atomic.Int64) *Server {
	t.Helper()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/app":
			reads.Add(1)
			io.WriteString(w, `{"default_branch":"main"}`)
		case "/repos/acme/app/rules/branches/main":
			io.WriteString(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"`+CheckName+`","integration_id":7}]}}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	s := &Server{
		GitHub: &github.Client{BaseURL: gh.URL, HTTP: gh.Client()},
		App:    ghapp.New(7, mcpAppKey(t), gh.URL),
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    clock.now,
	}
	s.Launch.Store = facts
	return s
}

// A restart (a new copy) doesn't read whether the check is required again
// while the saved answer is younger than its backstop: requireTTL until the
// owner's branch rule events arrive, then the repository's pace (#4009).
func TestRequireStateSavedAcrossRestart(t *testing.T) {
	t.Parallel()
	facts, clock := newMemFacts(), newFactsClock()
	var reads atomic.Int64
	ctx := context.Background()
	state := func() string {
		t.Helper()
		return requireCopy(t, facts, clock, &reads).requireState(ctx, "acme/app")
	}
	if st := state(); st != github.Required || reads.Load() != 1 {
		t.Fatalf("first read: %q after %d reads, want yes after 1", st, reads.Load())
	}
	clock.add(requireTTL - time.Second)
	if st := state(); st != github.Required || reads.Load() != 1 {
		t.Fatalf("after a restart: %q after %d reads, want the saved answer", st, reads.Load())
	}
	// Without the events that would drop it, as old as before #4009.
	clock.add(time.Second)
	if st := state(); st != github.Required || reads.Load() != 2 {
		t.Fatalf("past requireTTL without events: %d reads, want 2", reads.Load())
	}
	// Once they arrive, kept an hour while the repository is busy.
	s := requireCopy(t, facts, clock, &reads)
	noteGroup(ctx, s, eventsRules, "acme")
	clock.add(59 * time.Minute)
	if st := state(); st != github.Required || reads.Load() != 2 {
		t.Fatalf("an hour with events: %d reads, want 2", reads.Load())
	}
	clock.add(time.Minute)
	if st := state(); st != github.Required || reads.Load() != 3 {
		t.Fatalf("past the backstop: %d reads, want 3", reads.Load())
	}
	// Events that stopped long ago count as none.
	clock.add(AccessEventsFor)
	s = requireCopy(t, facts, clock, &reads)
	s.saveAccessFact(ctx, factRequire, "acme/app", "", github.Required, clock.now())
	clock.add(requireTTL)
	if st := state(); st != github.Required || reads.Load() != 4 {
		t.Fatalf("events stopped: %d reads, want 4", reads.Load())
	}
	// A saved value that isn't an answer is no answer.
	clock.add(requireTTL)
	s.saveAccessFact(ctx, factRequire, "acme/app", "", "maybe", clock.now())
	if st := state(); st != github.Required || reads.Load() != 5 {
		t.Fatalf("a bad saved value: %q after %d reads, want GitHub's answer", st, reads.Load())
	}
}

// The repository's pace sets the long backstop: an hour while busy, then
// longer as it goes quiet, never past AccessBackstopMax.
func TestAccessPace(t *testing.T) {
	t.Parallel()
	clock := newFactsClock()
	s := &Server{Now: clock.now}
	if got := s.accessPace("acme/app"); got != time.Hour {
		t.Fatalf("not seen yet: %v, want an hour", got)
	}
	q := s.queue()
	q.mu.Lock()
	q.paces = map[string]*repoSweep{"acme/app": {active: clock.now()}}
	q.mu.Unlock()
	for _, c := range []struct {
		after time.Duration
		want  time.Duration
	}{{0, time.Hour}, {30 * time.Minute, 2 * time.Hour}, {2 * time.Hour, 4 * time.Hour}, {7 * time.Hour, AccessBackstopMax}, {30 * 24 * time.Hour, AccessBackstopMax}} {
		c2 := &factsClock{t: clock.now().Add(c.after)}
		s.Now = c2.now
		if got := s.accessPace("ACME/app"); got != c.want {
			t.Errorf("quiet %v: %v, want %v", c.after, got, c.want)
		}
	}
}

// A restart doesn't ask GitHub for a person's permission again for a
// read while the saved answer is younger than its backstop; a write always
// asks; a saved answer for a repository the app isn't installed on, one
// that doesn't read as an answer, or one that can't be read is never used,
// and a permission that can't be read refuses writes (fail closed).
func TestPermissionSavedAcrossRestart(t *testing.T) {
	t.Parallel()
	facts, clock := newMemFacts(), newFactsClock()
	ctx := context.Background()
	copyOf := func(perm string) (*Server, func(string), func() int) {
		t.Helper()
		_, app := connectorApp(t, perm)
		app.Now = clock.now
		app.Launch.Store = facts
		set, lookups := permSwitch(t, app, perm)
		return app, set, lookups
	}
	octoCtx := context.WithValue(ctx, mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	a, _, lookupsA := copyOf("write")
	if p, err := a.permission(ctx, "octo", 1, "acme/app", false); err != nil || p != "write" || lookupsA() != 1 {
		t.Fatalf("first read: %q %v after %d lookups", p, err, lookupsA())
	}
	if !facts.has(factPerm, "acme/app") {
		t.Fatal("the answer wasn't saved")
	}
	clock.add(permTTL - time.Second)
	b, setB, lookupsB := copyOf("write")
	if p, err := b.permission(ctx, "octo", 1, "acme/app", false); err != nil || p != "write" || lookupsB() != 0 {
		t.Fatalf("after a restart: %q %v after %d lookups, want the saved answer", p, err, lookupsB())
	}
	if !b.keptWrite(octoCtx, "acme/app") || lookupsB() != 0 {
		t.Fatalf("keptWrite after a restart asked GitHub (%d lookups)", lookupsB())
	}
	// A write asks GitHub, whatever is saved.
	setB("read")
	if p, err := b.permission(ctx, "octo", 1, "acme/app", true); err != nil || p != "read" || lookupsB() != 1 {
		t.Fatalf("a write: %q %v after %d lookups, want GitHub's answer", p, err, lookupsB())
	}

	// Past its backstop, GitHub is asked; when it can't answer, the person
	// has no access to show and no write (fail closed).
	clock.add(permTTL)
	c, setC, lookupsC := copyOf("write")
	setC("outage")
	if _, err := c.permission(ctx, "octo", 1, "acme/app", false); err == nil || lookupsC() != githubtest.Attempts {
		t.Fatalf("past the backstop during an outage: %v after %d lookups, want an error", err, lookupsC())
	}
	if c.keptWrite(octoCtx, "acme/app") {
		t.Fatal("a permission that can't be read counts as write")
	}

	// A saved answer that can't be read, or doesn't read as one, isn't used.
	setC("write")
	facts.SaveAccessFact(ctx, factPerm, "acme/app", permKey("octo", 1, "acme/app", false), "admin|1", clock.now())
	facts.mu.Lock()
	facts.failRead = true
	facts.mu.Unlock()
	d, _, lookupsD := copyOf("write")
	if p, _ := d.permission(ctx, "octo", 1, "acme/app", false); p != "write" || lookupsD() != 1 {
		t.Fatalf("the database down: %q after %d lookups, want GitHub's answer", p, lookupsD())
	}
	facts.mu.Lock()
	facts.failRead = false
	facts.mu.Unlock()
	clock.add(time.Second)
	facts.SaveAccessFact(ctx, factPerm, "acme/app", permKey("octo", 1, "acme/app", false), "owner|1", clock.now())
	e, _, lookupsE := copyOf("write")
	if p, _ := e.permission(ctx, "octo", 1, "acme/app", false); p != "write" || lookupsE() != 1 {
		t.Fatalf("a bad saved value: %q after %d lookups, want GitHub's answer", p, lookupsE())
	}

	// Not installed there: the saved answer isn't used, nothing is saved.
	facts.SaveAccessFact(ctx, factPerm, "other/secret", permKey("octo", 1, "other/secret", false), "admin|1", clock.now())
	if p, err := e.permission(ctx, "octo", 1, "other/secret", false); err != nil || p != "none" {
		t.Fatalf("a repository the app isn't on: %q %v, want none", p, err)
	}
}

// approversCopy is a server copy counting reads of who can approve in
// calls, its answers saved in facts.
func approversCopy(facts *memFacts, clock *factsClock, list []string, calls *atomic.Int64) *Server {
	s := &Server{Now: clock.now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.Launch.Store = facts
	s.approversFn = func(ctx context.Context, owner, name string) ([]string, error) {
		calls.Add(1)
		return list, nil
	}
	return s
}

// A restart doesn't read who can approve again while the saved count is
// younger than its backstop; other trusted reviewer accounts read again.
func TestApproversSavedAcrossRestart(t *testing.T) {
	t.Parallel()
	facts, clock := newMemFacts(), newFactsClock()
	var calls atomic.Int64
	ctx := context.Background()
	count := func(reviewers ...string) int {
		t.Helper()
		n, ok := approversCopy(facts, clock, []string{"ann", "bob", "rev"}, &calls).approversForRules(ctx, "acme/app", reviewers)
		if !ok {
			t.Fatal("count unknown")
		}
		return n
	}
	if n := count(); n != 2 || calls.Load() != 1 {
		t.Fatalf("first read: %d after %d calls", n, calls.Load())
	}
	clock.add(approversTTL - time.Second)
	if n := count(); n != 2 || calls.Load() != 1 {
		t.Fatalf("after a restart: %d after %d calls, want the saved count", n, calls.Load())
	}
	if n := count("rev"); n != 1 || calls.Load() != 2 {
		t.Fatalf("other reviewer accounts: %d after %d calls, want a read", n, calls.Load())
	}
	clock.add(approversTTL)
	if n := count("rev"); n != 1 || calls.Load() != 3 {
		t.Fatalf("past its backstop: %d after %d calls, want a read", n, calls.Load())
	}
	// With the owner's access events arriving, kept an hour while busy.
	noteGroup(ctx, approversCopy(facts, clock, nil, &calls), eventsAccess, "acme")
	clock.add(59 * time.Minute)
	if n := count("rev"); n != 1 || calls.Load() != 3 {
		t.Fatalf("with events: %d after %d calls, want the saved count", n, calls.Load())
	}
}

// Each webhook that says an answer may have changed drops it, in memory
// and saved, for its repository or every repository of its organization,
// and no other; each group's events note that they arrive (#4009).
func TestAccessEventsDropAnswers(t *testing.T) {
	t.Parallel()
	all := []string{factRequire, factPerm, factApprovers}
	repos := []string{"acme/app", "acme/other", "else/app"}
	for _, c := range []struct {
		event, body string
		kinds       []string // dropped
		repos       []string // dropped for
		seen        string   // the event noted for acme, if any
	}{
		{"branch_protection_rule", `{"action":"edited","repository":{"full_name":"acme/app"}}`, []string{factRequire}, []string{"acme/app"}, "branch_protection_rule"},
		{"branch_protection_configuration", `{"action":"disabled","repository":{"full_name":"acme/app"}}`, []string{factRequire}, []string{"acme/app"}, ""},
		{"repository_ruleset", `{"action":"edited","repository":{"full_name":"acme/app"}}`, []string{factRequire}, []string{"acme/app"}, "repository_ruleset"},
		{"repository_ruleset", `{"action":"created","organization":{"login":"acme"}}`, []string{factRequire}, []string{"acme/app", "acme/other"}, "repository_ruleset"},
		{"member", `{"action":"added","repository":{"full_name":"acme/app"},"member":{"login":"bob"}}`, []string{factPerm, factApprovers}, []string{"acme/app"}, "member"},
		{"membership", `{"action":"removed","scope":"team","organization":{"login":"acme"},"member":{"login":"bob"}}`, []string{factPerm, factApprovers}, []string{"acme/app", "acme/other"}, "membership"},
		{"team", `{"action":"added_to_repository","organization":{"login":"acme"},"repository":{"full_name":"acme/app"}}`, []string{factPerm, factApprovers}, []string{"acme/app", "acme/other"}, "team"},
		{"team", `{"action":"edited","organization":{"login":"acme"}}`, []string{factPerm, factApprovers}, []string{"acme/app", "acme/other"}, "team"},
		{"organization", `{"action":"member_removed","organization":{"login":"acme"}}`, []string{factPerm, factApprovers}, []string{"acme/app", "acme/other"}, ""},
		{"repository", `{"action":"privatized","repository":{"full_name":"acme/app"}}`, []string{factPerm, factApprovers}, []string{"acme/app"}, ""},
		{"repository", `{"action":"edited","repository":{"full_name":"acme/app"}}`, nil, nil, ""},
		{"installation", `{"action":"new_permissions_accepted","installation":{"id":7,"account":{"login":"acme"}}}`, all, []string{"acme/app", "acme/other"}, ""},
		{"installation_repositories", `{"action":"removed","installation":{"id":7},"repositories_removed":[{"full_name":"acme/app"}]}`, all, []string{"acme/app"}, ""},
		{"push", `{"ref":"refs/heads/main","repository":{"full_name":"acme/app"}}`, nil, nil, ""},
	} {
		t.Run(c.event+" "+c.body, func(t *testing.T) {
			t.Parallel()
			facts, clock := newMemFacts(), newFactsClock()
			ctx := context.Background()
			s := &Server{Now: clock.now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			s.Launch.Store = facts
			for _, r := range repos {
				for _, k := range all {
					facts.SaveAccessFact(ctx, k, r, "k", "v", clock.now())
				}
			}
			s.requires, s.approvers, s.perms = listcache.NewLRU[string, requireEntry](requiresMax, requiresMax, ownerOf), newApproversCache(), permsFrom(nil)
			for _, r := range repos {
				s.requires.Put(r, requireEntry{state: "yes", at: clock.now()})
				s.approvers.Put(r, approversEntry{at: clock.now()})
				s.perms.Put(permKey("octo", 1, r, false), permEntry{perm: "write", at: clock.now(), repo: r})
			}
			var p webhookPayload
			if err := json.Unmarshal([]byte(c.body), &p); err != nil {
				t.Fatal(err)
			}
			clock.add(time.Second)
			s.accessEvent(ctx, c.event, &p)
			for _, r := range repos {
				for _, k := range all {
					want := !(hasString(c.kinds, k) && hasString(c.repos, r))
					if got := facts.has(k, r); got != want {
						t.Errorf("%s of %s saved: %v, want %v", k, r, got, want)
					}
					var kept bool
					switch k {
					case factRequire:
						_, kept = s.requires.Get(r)
					case factApprovers:
						_, kept = s.approvers.Get(r)
					case factPerm:
						_, kept = s.perms.Get(permKey("octo", 1, r, false))
					}
					if kept != want {
						t.Errorf("%s of %s in memory: %v, want %v", k, r, kept, want)
					}
				}
			}
			for _, e := range []string{"branch_protection_rule", "repository_ruleset", "member", "membership", "team", "organization", "branch_protection_configuration"} {
				if got, want := s.accessEventSeen(ctx, facts, e, "acme"), e == c.seen; got != want {
					t.Errorf("%s noted: %v, want %v", e, got, want)
				}
			}
			// One event never turns a group's long backstop on.
			for _, g := range []string{eventsRules, eventsAccess} {
				if s.accessEventsOn(ctx, facts, g, "acme") {
					t.Errorf("%s events on after one %s", g, c.event)
				}
			}
			// An answer read before the drop isn't saved after it.
			for _, k := range c.kinds {
				s.saveAccessFact(ctx, k, c.repos[0], "k", "old", clock.now().Add(-time.Second))
				if facts.has(k, c.repos[0]) {
					t.Errorf("%s read before the drop was saved after it", k)
				}
			}
		})
	}
}

// noteGroup notes that every event of group arrives from owner.
func noteGroup(ctx context.Context, s *Server, group, owner string) {
	for _, e := range accessGroupEvents[group] {
		s.noteAccessEvent(ctx, e, owner)
	}
}

// The long backstop needs every event that drops a group's answers: an
// organization delivery (which many apps already get, for renames), or
// only some of a group's events, leave the short one, so an answer
// nothing would drop is never kept longer (#4009).
func TestAccessBackstopNeedsEveryEvent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		events      []string
		rules, perm bool // long backstop for require, for perm and approvers
	}{
		{nil, false, false},
		{[]string{"organization"}, false, false},
		{[]string{"member"}, false, false},
		{[]string{"organization", "member", "membership"}, false, false},
		{[]string{"member", "membership", "team"}, false, true},
		{[]string{"repository_ruleset"}, false, false},
		{[]string{"branch_protection_configuration", "repository_ruleset"}, false, false},
		{[]string{"branch_protection_rule", "repository_ruleset"}, true, false},
	} {
		t.Run(strings.Join(c.events, "+"), func(t *testing.T) {
			t.Parallel()
			facts, clock := newMemFacts(), newFactsClock()
			ctx := context.Background()
			s := &Server{Now: clock.now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			s.Launch.Store = facts
			for _, e := range c.events {
				var p webhookPayload
				if err := json.Unmarshal([]byte(`{"action":"edited","organization":{"login":"acme"}}`), &p); err != nil {
					t.Fatal(err)
				}
				s.accessEvent(ctx, e, &p)
			}
			for _, k := range []struct {
				kind string
				long bool
			}{{factRequire, c.rules}, {factPerm, c.perm}, {factApprovers, c.perm}} {
				got, short := s.accessBackstop(ctx, facts, k.kind, "acme/app"), shortBackstop(k.kind)
				if long := got > short; long != k.long {
					t.Errorf("%s backstop %v, long %v, want %v", k.kind, got, long, k.long)
				}
			}
		})
	}
	// One event of a group gone quiet past AccessEventsFor turns it off.
	facts, clock := newMemFacts(), newFactsClock()
	ctx := context.Background()
	s := &Server{Now: clock.now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.Launch.Store = facts
	s.noteAccessEvent(ctx, "member", "acme")
	clock.add(AccessEventsFor - time.Hour)
	s.noteAccessEvent(ctx, "membership", "acme")
	s.noteAccessEvent(ctx, "team", "acme")
	if !s.accessEventsOn(ctx, facts, eventsAccess, "acme") {
		t.Fatal("every event within AccessEventsFor: off, want on")
	}
	clock.add(time.Hour)
	if s.accessEventsOn(ctx, facts, eventsAccess, "acme") {
		t.Fatal("member last seen AccessEventsFor ago: on, want off")
	}
}

func hasString(list []string, x string) bool {
	for _, l := range list {
		if l == x {
			return true
		}
	}
	return false
}

// A delivery through the webhook drops the saved answers it names: the
// handler calls accessEvent, on any signed delivery.
func TestWebhookDropsSavedAccess(t *testing.T) {
	t.Parallel()
	app, url, done := issuesApp(t)
	defer done()
	facts := newMemFacts()
	app.Launch.Store = facts
	ctx := context.Background()
	facts.SaveAccessFact(ctx, factApprovers, "acme/app", "", "{}", app.Now())
	facts.SaveAccessFact(ctx, factPerm, "acme/app", "k", "write|1", app.Now())
	body := `{"action":"removed","repository":{"full_name":"acme/app"},"member":{"login":"bob"}}`
	if code := deliver(t, url, "member", body, sign("s3cret", body)); code/100 != 2 {
		t.Fatalf("delivery answered %d", code)
	}
	if facts.has(factApprovers, "acme/app") || facts.has(factPerm, "acme/app") {
		t.Fatal("a member delivery left the saved answers")
	}
	body = `{"action":"removed","repository":{"full_name":"acme/app"},"member":{"login":"bob"}}`
	facts.SaveAccessFact(ctx, factPerm, "acme/app", "k", "write|1", app.Now().Add(time.Hour))
	if code := deliver(t, url, "member", body, "sha256=00"); code != http.StatusUnauthorized || !facts.has(factPerm, "acme/app") {
		t.Fatalf("an unsigned delivery: %d, saved answer kept %v", code, facts.has(factPerm, "acme/app"))
	}
}
