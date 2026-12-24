package web

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeAgentRecovery is fakeActionStore with an agent helper's case, start
// link and answer, as the database keeps them (store/recovery_agent.go).
type fakeAgentRecovery struct {
	fakeActionStore
}

func (f *fakeAgentRecovery) SaveRecoveryCase(_ context.Context, id int64, caseText string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || int(id) > len(f.checks) || !f.checks[id-1].Open() {
		return store.ErrRecoveryNotOpen
	}
	f.checks[id-1].Case = caseText
	return nil
}

func (f *fakeAgentRecovery) LinkRecoveryStart(_ context.Context, repo string, id int64, startID string) (store.RecoveryCheck, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || int(id) > len(f.checks) {
		return store.RecoveryCheck{}, store.ErrRecoveryNotOpen
	}
	c := &f.checks[id-1]
	if !c.Open() || !strings.EqualFold(c.Repo, repo) || c.Helper != string(recovery.HelperAgent) || (c.StartID != "" && c.StartID != startID) {
		return store.RecoveryCheck{}, store.ErrRecoveryNotOpen
	}
	c.StartID = startID
	return *c, nil
}

func (f *fakeAgentRecovery) AnswerRecoveryCheck(_ context.Context, repo, startID, raw string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.checks {
		c := &f.checks[i]
		if c.Repo == repo && c.StartID == startID && c.Open() && c.Answered.IsZero() {
			c.Answer, c.Answered = raw, now
			return nil
		}
	}
	return store.ErrRecoveryAnswered
}

// openAgentCheck opens an agent check on repo with case text, as the
// runner does.
func (f *fakeAgentRecovery) openAgentCheck(t *testing.T, repo, conn, caseText string, now time.Time) int64 {
	t.Helper()
	id, ok, err := f.OpenRecoveryCheck(context.Background(), repo, "k", string(recovery.HelperAgent), conn, now.Add(time.Hour), now)
	if err != nil || !ok {
		t.Fatalf("open: %v %v", ok, err)
	}
	if err := f.SaveRecoveryCase(context.Background(), id, caseText); err != nil {
		t.Fatal(err)
	}
	return id
}

// recoveryStartSite is mergeSite with a recovery start s-000000009a for
// check id through launcher l-1 (a routine for builders, run as octo).
func recoveryStartSite(t *testing.T) (string, *Server, *fakeAgentRecovery, launcher.Start) {
	t.Helper()
	srv, app, _ := mergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.CILogins = &fakeCIStore{used: map[string]bool{}}
	rec := &fakeAgentRecovery{}
	app.Recovery.Store = rec
	now := app.Now()
	id := rec.openAgentCheck(t, "acme/app", "l-1", "Stuck: PR #4 approved, not merged.", now)
	st := launcher.Start{ID: "s-000000009a", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleRecovery, Rule: string(dispatch.RuleRecovery),
		Task: dispatch.RecoveryTask(id), At: now.Add(-time.Minute), Result: launcher.ResultSent}
	db := newStartsDB(st)
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Host: "github.com", RepoID: "4242", Kind: "claude_code_task",
		Role: launcher.RoleBuilder, RunsAs: "octo", RunsAsID: 1}
	app.Launch.Store = db
	return srv.URL, app, rec, st
}

// start_info for a recovery start, with its own key: the start is linked
// to its check, and the answer is the recovery text and the case, with no
// decisions, data, logs, review text or key.
func TestRecoveryStartInfoGivesTheCaseOnly(t *testing.T) {
	t.Parallel()
	site, app, rec, st := recoveryStartSite(t)
	key, _, err := app.recoveryStartKey(context.Background(), agenttoken.Repo{}, st)
	if err != nil {
		t.Fatal(err)
	}
	code, body := getJSON(t, site+"/api/v1/starts/"+st.ID+"?repo=acme/app", key)
	if code != http.StatusOK {
		t.Fatalf("start_info: %d %v", code, body)
	}
	raw, _ := json.Marshal(body)
	var ans startInfoAnswer
	json.Unmarshal(raw, &ans)
	if ans.RoleText != prompts.Recovery("acme/app") || ans.RecoveryCase != "Stuck: PR #4 approved, not merged." || ans.Role != "recovery" || ans.Why.Rule != "recovery" {
		t.Fatalf("answer: %+v", ans)
	}
	for _, k := range []string{"decisions", "data", "failing_logs", "review_findings", "take_new_work", "recovery_key", "approval_key"} {
		if _, ok := body[k]; ok {
			t.Errorf("answer has %s: %v", k, body[k])
		}
	}
	if c, _, _ := rec.LastRecoveryCheck(context.Background(), "acme/app"); c.StartID != st.ID {
		t.Fatalf("not linked: %+v", c)
	}
}

// A recovery start whose check ended gets no case: start_info says to
// stop.
func TestRecoveryStartInfoUnknownCheck(t *testing.T) {
	t.Parallel()
	_, app, rec, st := recoveryStartSite(t)
	if err := rec.CloseRecoveryCheck(context.Background(), 1, store.RecoveryEnd{Decision: "none"}, app.Now()); err != nil {
		t.Fatal(err)
	}
	ans, err := app.startInfo(context.Background(), st, "token:x", "")
	var se *startInfoErr
	if !errors.As(err, &se) || !strings.Contains(se.msg, "isn't waiting for an answer") || ans.RecoveryCase != "" {
		t.Fatalf("closed check: %v %+v", err, ans)
	}
	// A start whose task names no check, too.
	st.Task = "recovery-check:x"
	if _, err := app.startInfo(context.Background(), st, "token:y", ""); !errors.As(err, &se) {
		t.Fatalf("no check: %v", err)
	}
}

// Through a person's connector session the run keeps that person's rights
// for other tools; only the recovery key, given once in start_info, can
// answer: the session's own call is refused, the key's is saved.
func TestRecoveryConnectorAnswersWithTheKey(t *testing.T) {
	t.Parallel()
	_, app, rec, st := recoveryStartSite(t)
	octo := connectorCtx("octo", 1)
	ans, err := app.startInfo(octo, st, lease.AccountHolder(1), "octo")
	if err != nil || !strings.HasPrefix(ans.RecoveryKey, agenttoken.Prefix) || strings.Contains(ans.RoleText, ans.RecoveryKey) {
		t.Fatalf("start_info: %v, key given %v", err, ans.RecoveryKey != "")
	}
	if again, err := app.startInfo(octo, st, lease.AccountHolder(1), "octo"); err != nil || again.RecoveryKey != "" {
		t.Fatalf("asked again: %v, key given again %v", err, again.RecoveryKey != "")
	}
	answer := map[string]any{"cause": "The merge check missed an event.", "action": "ask_person", "sure": "medium"}
	call := func(args map[string]any) error {
		raw, _ := json.Marshal(args)
		_, err := app.mcpRecoveryAnswer(octo, raw)
		return err
	}
	if err := call(map[string]any{"answer": answer}); err == nil || !strings.Contains(err.Error(), "Only a recovery run") {
		t.Fatalf("the session's own answer: %v", err)
	}
	other, _, _ := app.Tokens.Make("acme/app", "octo", app.Now())
	if err := call(map[string]any{"answer": answer, "key": other}); err == nil {
		t.Fatal("answered with another kind of key")
	}
	if err := call(map[string]any{"answer": answer, "key": ans.RecoveryKey}); err != nil {
		t.Fatalf("with the key: %v", err)
	}
	if c, _, _ := rec.LastRecoveryCheck(context.Background(), "acme/app"); c.Answered.IsZero() || !strings.Contains(c.Answer, `"action":"ask_person"`) {
		t.Fatalf("not saved: %+v", c)
	}
}

// A recovery start through a builder's waiting worker gets a recovery key,
// never the worker's builder key: it can't claim.
func TestRecoveryWorkerGetsARecoveryKey(t *testing.T) {
	t.Parallel()
	app, srv, db := workHubServer(t)
	now := app.Now()
	wtok, _ := worker(t, app, "builder")
	row := workerRowID("acme/app", "builder", "standard")
	l := launcher.Launcher{ID: row, Repo: "acme/app", Host: "github.com", RepoID: "4242", Kind: launcher.KindWorker, Role: launcher.RoleBuilder, Tier: "standard"}
	db.mu.Lock()
	db.saved[row] = l
	db.mu.Unlock()
	if err := db.AddStart(context.Background(), launcher.Start{ID: "s-0000ace1", Repo: "acme/app", LauncherID: row, Role: launcher.RoleRecovery,
		Rule: string(dispatch.RuleRecovery), Task: dispatch.RecoveryTask(1), At: now, Result: launcher.ResultPending}); err != nil {
		t.Fatal(err)
	}
	req := launcher.Request{Repo: "acme/app", Role: launcher.RoleRecovery, StartID: "s-0000ace1", Task: dispatch.RecoveryTask(1), Tier: "standard"}
	app.WaitLength = 5 * time.Second
	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", wtok)
	waiting(app, 1)
	done := make(chan launcher.Outcome, 1)
	kind := workerKind{app}
	go func() {
		out, _ := kind.Start(context.Background(), l, "", req)
		done <- out
	}()
	offer, _ := (<-got)["start"].(map[string]any)
	if offer == nil || offer["start_id"] != "s-0000ace1" {
		t.Fatalf("offer %v", offer)
	}
	code, ack := post(t, srv.URL+"/api/v1/work/ack", wtok, `{"start_id":"s-0000ace1"}`)
	if code != http.StatusOK || ack["role"] != "recovery" {
		t.Fatalf("ack: %d %v", code, ack)
	}
	<-done
	c, err := app.Issued.Check(app.Tokens, ack["token"].(string), app.Now())
	if err != nil || !c.Recovery() || c.Role != agenttoken.RoleRecovery || c.AllowsTool("claim_task") || !c.AllowsTool("recovery_answer") {
		t.Fatalf("key: %v %+v", err, c)
	}
	if code, _ := post(t, srv.URL+"/api/v1/claim", ack["token"].(string), `{"repo":"acme/app","agent":"a-s-0000ace1","task":"#1"}`); code != http.StatusForbidden {
		t.Fatalf("claim with the recovery key: %d", code)
	}
}

// A recovery start a CI job signs in for gets a recovery key; the CI
// job's own role key is never made for it.
func TestRecoveryCIGetsARecoveryKey(t *testing.T) {
	t.Parallel()
	srv, app, _, st := ciLoginSite(t)
	st.mu.Lock()
	run := st.starts["9001"]
	run[0].Role, run[0].ID, run[0].Rule = "recovery", "s-00000000c9", "recovery"
	st.mu.Unlock()
	code, out := ciLogin(t, srv, "good")
	if code != http.StatusOK || out["role"] != "recovery" {
		t.Fatalf("ci-login: %d %v", code, out)
	}
	c, err := app.Issued.Check(app.Tokens, out["token"].(string), app.Now())
	if err != nil || !c.Recovery() || c.FromCI() || c.Start != "s-00000000c9" || c.Host != "github.com" || c.RepoID != "4242" || c.AllowsTool("next_task") {
		t.Fatalf("key: %v %+v", err, c)
	}
	if exp := time.Unix(c.Expires, 0); !exp.Equal(app.Now().Add(agenttoken.RecoveryLifetime)) {
		t.Fatalf("expires %v", exp)
	}
}

// The connector's recovery key goes only to the account the start's
// connection runs as: another writer who calls start_info first gets the
// case but no key, with why, and doesn't use up the start's one key; the
// runs_as account then gets it, once.
func TestRecoveryConnectorKeyOnlyForRunsAs(t *testing.T) {
	t.Parallel()
	_, app, _, st := recoveryStartSite(t)
	ans, err := app.startInfo(connectorCtx("mona", 2), st, lease.AccountHolder(2), "mona")
	if err != nil || ans.RecoveryKey != "" || ans.RecoveryKeyMissing != keyMissingOtherAccount || ans.RecoveryCase == "" {
		t.Fatalf("another account: %v, key given %v, missing %q", err, ans.RecoveryKey != "", ans.RecoveryKeyMissing)
	}
	key, why, err := app.recoveryConnectorKey(connectorCtx("octo", 1), st)
	if err != nil || why != "" || !strings.HasPrefix(key, agenttoken.Prefix) {
		t.Fatalf("runs_as account: %v, why %q, key given %v", err, why, key != "")
	}
	if key, why, _ := app.recoveryConnectorKey(connectorCtx("octo", 1), st); key != "" || why != keyMissingGivenAlready {
		t.Fatalf("asked again: why %q, key given %v", why, key != "")
	}
}

// A saved answer asks for a dispatcher run on the repository at once, so
// it is acted on without waiting for the next timed run.
func TestRecoveryAnswerKicksTheDispatcher(t *testing.T) {
	t.Parallel()
	_, app, _, st := recoveryStartSite(t)
	var mu sync.Mutex
	var kicked []string
	app.Launch.Kick = func(repo string) { mu.Lock(); kicked = append(kicked, repo); mu.Unlock() }
	octo := connectorCtx("octo", 1)
	ans, err := app.startInfo(octo, st, lease.AccountHolder(1), "octo")
	if err != nil || ans.RecoveryKey == "" {
		t.Fatalf("start_info: %v", err)
	}
	mu.Lock()
	kicked = nil
	mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"key": ans.RecoveryKey, "answer": map[string]any{"cause": "x", "action": "ask_person", "sure": "low"}})
	if _, err := app.mcpRecoveryAnswer(octo, raw); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(kicked, "acme/app") {
		t.Fatalf("kicked %v", kicked)
	}
}

// ownAgentOrg makes acme/app organization 42's repository with ID 7, kept
// in memory as its owner, on a code host that answers nothing; an ID read
// fresh comes from the Fetch stub (also 7). Every launcher in ls is made
// the repository's own, saved for that ID. It returns the code host.
func ownAgentOrg(t *testing.T, s *Server, ls *fakeLaunchers) string {
	t.Helper()
	gh := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(gh.Close)
	s.GitHub = &github.Client{BaseURL: gh.URL, HTTP: gh.Client()}
	host := s.GitHub.Host()
	s.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) { return "7", nil }}
	s.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		return store.Repository{Name: repo, Host: host, OwnerID: "42", RepoID: "7", OwnerLogin: "acme"}, nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for id, l := range ls.saved {
		l.Host, l.RepoID = host, "7"
		ls.saved[id] = l
	}
	return host
}

// atLevelLaunchers is fakeLaunchers with launchers set at a level that
// are in force for the repository (store.LaunchersInForce).
type atLevelLaunchers struct {
	*fakeLaunchers
	above []launcher.Launcher
}

func (f atLevelLaunchers) LaunchersInForce(context.Context, store.LauncherRepo) ([]launcher.Launcher, error) {
	return f.above, nil
}

// An agent check of acme/app (organization 42) starts and counts only a
// connection of organization 42: the repository's own launcher, or one set
// at organization 42 or shared by its repositories, starts once and counts under
// that organization and connection, apart from model keys. Another
// organization's connection (one set at organization 77 or shared by its repositories,
// or one saved for organization 77's earlier repository of the same
// name), one saved before IDs were kept and a repository whose
// organization isn't known are never started nor counted: the check
// closes telling a person why.
func TestRecoveryAgentOnlyTheOrganizationsOwnConnection(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		conn string
		// change sets up the connection's organization.
		change  func(s *Server, ls *fakeLaunchers, host string)
		started bool
		why     string // part of the told why, when not started
	}{
		"shared by its organization's repositories": {conn: "l-8", started: true, change: func(s *Server, ls *fakeLaunchers, host string) {
			s.Launch.Store = atLevelLaunchers{ls, []launcher.Launcher{sharedAgent(host, "acme", "42")}}
		}},
		"shared by another organization's repositories": {conn: "l-8", why: "isn't this organization's", change: func(s *Server, ls *fakeLaunchers, host string) {
			s.Launch.Store = atLevelLaunchers{ls, []launcher.Launcher{sharedAgent(host, "fabrikam", "77")}}
		}},
		"the repository's own": {conn: "l-1", started: true},
		"set at its organization": {conn: "l-9", started: true, change: func(s *Server, ls *fakeLaunchers, host string) {
			s.Launch.Store = atLevelLaunchers{ls, []launcher.Launcher{orgAgent(host, "42")}}
		}},
		"set at another organization": {conn: "l-9", why: "isn't this organization's", change: func(s *Server, ls *fakeLaunchers, host string) {
			s.Launch.Store = atLevelLaunchers{ls, []launcher.Launcher{orgAgent(host, "77")}}
		}},
		"another organization's repository of the same name": {conn: "l-1", why: "isn't this organization's", change: func(s *Server, ls *fakeLaunchers, host string) {
			l := ls.saved["l-1"]
			l.RepoID = "5" // organization 77's acme/app, since replaced
			ls.saved["l-1"] = l
		}},
		"saved before IDs were kept": {conn: "l-1", why: "set it up again on the Team page", change: func(s *Server, ls *fakeLaunchers, host string) {
			l := ls.saved["l-1"]
			l.Host, l.RepoID = "", ""
			ls.saved["l-1"] = l
		}},
		"organization not known": {conn: "l-1", why: recoveryOrgUnknown, change: func(s *Server, ls *fakeLaunchers, host string) {
			s.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
				return store.Repository{}, errors.New("not kept")
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
			s, db, ls, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
			if tc.change != nil {
				tc.change(s, ls, s.GitHub.Host())
			}
			cfg.Recovery.Connection = tc.conn
			runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
			c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
			ask := s.takeRecoveryStart("acme/app")
			db.mu.Lock()
			counts := maps.Clone(db.counts)
			db.mu.Unlock()
			if !tc.started {
				if ask != nil || len(counts) != 0 {
					t.Fatalf("started %+v, counted %v: want nothing", ask, counts)
				}
				if c.Open() || c.Action != string(recovery.AskPerson) || c.Case != "" || !strings.Contains(c.Result, tc.why) {
					t.Fatalf("check: %+v", c)
				}
				return
			}
			want := askwho.CountKey(askwho.CountAgent, store.OrgKey(s.GitHub.Host(), "42"), tc.conn)
			if ask == nil || ask.Launcher != tc.conn || !c.Open() || len(counts) != 1 || counts[want] != 1 {
				t.Fatalf("ask %+v, check %+v, counted %v: want one start counted under %q", ask, c, counts, want)
			}
		})
	}
}

// orgAgent is agent connection l-9 set at organization ownerID on host.
func orgAgent(host, ownerID string) launcher.Launcher {
	return launcher.Launcher{ID: "l-9", Repo: "acme", Level: launcher.LevelOrg, LevelKey: store.OrgKey(host, ownerID), Host: host,
		Kind: "test_routine", Role: launcher.RoleBuilder, RunsAs: "octo", RunsAsID: 1}
}

// sharedAgent is agent connection l-8 shared by repositories of the
// organization with login owner and ID ownerID on host (once a project's,
// #806).
func sharedAgent(host, owner, ownerID string) launcher.Launcher {
	return launcher.Launcher{ID: "l-8", Repo: owner, Level: launcher.LevelShared, LevelKey: store.OrgKey(host, ownerID), Host: host,
		Kind: "test_routine", Role: launcher.RoleBuilder, RunsAs: "octo", RunsAsID: 1}
}

// noKeptRepoID keeps acme/app's owner (organization 42) without its ID,
// and makes every ID read from the code host fail.
func noKeptRepoID(s *Server) {
	host := s.GitHub.Host()
	s.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		return store.Repository{Name: repo, Host: host, OwnerID: "42", OwnerLogin: "acme"}, nil
	}
	s.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) { return "", errors.New("rate limited") }}
}

// While the repository's ID can't be read, a new agent check starts
// nothing and counts nothing, telling a person the organization isn't
// known yet; an open one keeps waiting rather than closing, and nothing is
// read from the code host for it.
func TestRecoveryAgentRepoIDUnknown(t *testing.T) {
	t.Parallel()
	t.Run("new check", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		s, db, _, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
		noKeptRepoID(s)
		runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
		c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
		db.mu.Lock()
		counted := len(db.counts)
		db.mu.Unlock()
		if ask := s.takeRecoveryStart("acme/app"); ask != nil || counted != 0 {
			t.Fatalf("started %+v, counted %d: want nothing", ask, counted)
		}
		if c.Open() || c.Action != string(recovery.AskPerson) || c.Result != recoveryOrgUnknown {
			t.Fatalf("check: %+v", c)
		}
	})
	t.Run("open check", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		s, db, _, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
		runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
		noKeptRepoID(s)
		var reads atomic.Int32
		s.RepoIDs.Fetch = func(context.Context, string, string) (string, error) {
			reads.Add(1)
			return "", errors.New("rate limited")
		}
		now = now.Add(time.Minute)
		runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
		if c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app"); !c.Open() || c.ID != 1 {
			t.Fatalf("check: %+v", c)
		}
		if n := reads.Load(); n != 0 {
			t.Fatalf("read the ID from the code host %d times", n)
		}
	})
}

// An open agent check whose connection stops being the organization's
// own (the repository was replaced by another organization's of the same
// name) closes telling a person, with nothing counted again.
func TestRecoveryAgentFollowDropsAnotherOrganizationsConnection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, ls, cfg := agentRecoveryServer(t, &now, recovery.ModeTell)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	if c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app"); !c.Open() {
		t.Fatalf("first check: %+v", c)
	}
	ls.mu.Lock()
	l := ls.saved["l-1"]
	l.RepoID = "5"
	ls.saved["l-1"] = l
	ls.mu.Unlock()
	now = now.Add(time.Minute)
	runAgentCheck(t, s, cfg, approvedNotMerged(4, now), now)
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Open() || c.Action != string(recovery.AskPerson) || !strings.Contains(c.Result, "isn't this organization's") {
		t.Fatalf("check: %+v", c)
	}
}

// An agent connection's checks are counted apart from a model key's, even
// with the same ID in the same organization, and each within its
// organization.
func TestRecoveryCountKeyKeepsKindsApart(t *testing.T) {
	t.Parallel()
	org := store.OrgKey("github.com", "42")
	agent, model := askwho.CountKey(askwho.CountAgent, org, "x-1"), askwho.CountKey(askwho.CountModel, org, "x-1")
	if agent == model || agent == askwho.CountKey(askwho.CountAgent, store.OrgKey("github.com", "77"), "x-1") {
		t.Fatalf("agent %q, model %q", agent, model)
	}
}
