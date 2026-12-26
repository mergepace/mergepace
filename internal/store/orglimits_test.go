package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/testdb"
	"github.com/mergepace/mergepace/internal/workspaces"
)

func capOf(n int) *int { return &n }

// orgKey is an agent (access) key for repo, or a worker key for repos.
func orgKey(nonce, repo string, now time.Time, repos ...string) agenttoken.Issued {
	k := agenttoken.Issued{Nonce: nonce, Repo: repo, By: "octo", Issued: now, Expires: now.Add(time.Hour)}
	if len(repos) > 0 {
		k.Repo, k.Kind, k.Role, k.Repos = "", agenttoken.KindWorker, "builder", repos
	}
	return k
}

// fullOf is err's *orglimits.FullError, or nil.
func fullOf(err error) *orglimits.FullError {
	var fe *orglimits.FullError
	if errors.As(err, &fe) {
		return fe
	}
	return nil
}

// #1539: agent keys are capped per organization: worker and agent keys not
// cancelled count, start keys don't; a worker key counts in each of its
// organizations; the refusal names only the organization that is full.
func TestOrgKeysCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Keys: capOf(3),
		Orgs: map[string]config.OrgCaps{"Big": {Keys: capOf(5)}, "tiny": {Keys: capOf(1)}}}))
	k, ctx, now := db.Keys(), context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	add := func(key agenttoken.Issued) error { return k.Insert(ctx, key, now) }
	for _, key := range []agenttoken.Issued{
		orgKey("a1", "acme/one", now),
		orgKey("a2", "Acme/two", now),
		orgKey("w1", "", now, "acme/three", "other/x"), // counts for acme and other
	} {
		if err := add(key); err != nil {
			t.Fatalf("below the cap: %v", err)
		}
	}
	// A start key doesn't count, and isn't refused.
	if err := add(agenttoken.Issued{Nonce: "s1", Repo: "acme/one", Kind: agenttoken.KindStart, Parent: "w1", Issued: now, Expires: now.Add(time.Hour)}); err != nil {
		t.Fatalf("start key: %v", err)
	}
	err := add(orgKey("a4", "acme/four", now))
	fe := fullOf(err)
	if fe == nil || !strings.EqualFold(fe.Org, "acme") || fe.Kind != orglimits.Keys || fe.Cap != 3 {
		t.Fatalf("at the cap: %v", err)
	}
	if msg := fe.Error(); strings.Contains(msg, "other") || !strings.Contains(msg, "3 agent keys") {
		t.Fatalf("refusal: %q", msg)
	}
	// A worker key with one full organization is refused, naming that one.
	if fe := fullOf(add(orgKey("w2", "", now, "other/y", "acme/five"))); fe == nil || !strings.EqualFold(fe.Org, "acme") {
		t.Fatalf("worker key into a full organization: %+v", fe)
	}
	// Another organization isn't held by acme's count.
	if err := add(orgKey("o1", "other/two", now)); err != nil {
		t.Fatalf("another organization: %v", err)
	}
	// Cancelling one makes room.
	if _, _, err := k.Cancel(ctx, "a1", "octo", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := add(orgKey("a5", "acme/five", now)); err != nil {
		t.Fatalf("after a cancel: %v", err)
	}

	// An override wins both ways.
	for i := range 5 {
		if err := add(orgKey(fmt.Sprintf("b%d", i), fmt.Sprintf("big/r%d", i), now)); err != nil {
			t.Fatalf("big, key %d of 5: %v", i+1, err)
		}
	}
	if fe := fullOf(add(orgKey("b5", "big/r5", now))); fe == nil || fe.Cap != 5 {
		t.Fatalf("big at its 5: %v", fe)
	}
	if err := add(orgKey("t0", "tiny/r", now)); err != nil {
		t.Fatal(err)
	}
	if fe := fullOf(add(orgKey("t1", "tiny/s", now))); fe == nil || fe.Cap != 1 || fe.Org != "tiny" {
		t.Fatalf("tiny at its 1: %v", fe)
	}

	// A lowered cap keeps the keys there and refuses more.
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Keys: capOf(1)}))
	if fe := fullOf(add(orgKey("a6", "acme/six", now))); fe == nil || fe.Cap != 1 {
		t.Fatalf("lowered: %v", fe)
	}
	got, err := k.Keys(ctx, []string{"a2", "w1", "a5"})
	if err != nil || len(got) != 3 {
		t.Fatalf("the keys there: %d, %v", len(got), err)
	}
	for _, g := range got {
		if !g.Cancelled.IsZero() {
			t.Fatalf("a lowered cap cancelled %s", g.Nonce)
		}
	}
}

// #1539: two server copies adding an organization's last key at once add
// one.
func TestOrgKeysCapTwoCopies(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	one, two := openTest(t, url), openTest(t, url)
	limits := orglimits.From(config.OrgLimits{Keys: capOf(5)})
	one.SetOrgLimits(limits)
	two.SetOrgLimits(limits)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	for i := range 4 {
		if err := one.Keys().Insert(ctx, orgKey(fmt.Sprintf("k%d", i), fmt.Sprintf("acme/r%d", i), now), now); err != nil {
			t.Fatal(err)
		}
	}
	const racers = 16
	errs := make(chan error, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		db := one
		if i%2 == 1 {
			db = two
		}
		key := orgKey(fmt.Sprintf("race%d", i), fmt.Sprintf("Acme/x%d", i), now)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- db.Keys().Insert(ctx, key, now)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	added := 0
	for err := range errs {
		switch {
		case err == nil:
			added++
		case fullOf(err) == nil:
			t.Fatalf("not a refusal: %v", err)
		}
	}
	if added != 1 {
		t.Fatalf("%d keys added at once with room for one", added)
	}
}

// #1539: launchers are capped per organization, across its repositories;
// worker launchers neither count nor are refused; a lowered cap keeps the
// launchers there.
func TestOrgLaunchersCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Launchers: capOf(2),
		Orgs: map[string]config.OrgCaps{"big": {Launchers: capOf(3)}}}))
	ctx := context.Background()
	if err := db.AddLauncher(ctx, testLauncher(t, "l-aaaaaaaaaaa1", "acme/one")); err != nil {
		t.Fatal(err)
	}
	if err := db.AddLauncher(ctx, testLauncher(t, "l-aaaaaaaaaaa2", "Acme/two")); err != nil {
		t.Fatal(err)
	}
	err := db.AddLauncher(ctx, testLauncher(t, "l-aaaaaaaaaaa3", "acme/three"))
	fe := fullOf(err)
	if fe == nil || fe.Kind != orglimits.Launchers || fe.Cap != 2 || !strings.EqualFold(fe.Org, "acme") {
		t.Fatalf("at the cap: %v", err)
	}
	if !strings.Contains(fe.Error(), "Agents › Connections") {
		t.Fatalf("refusal: %q", fe.Error())
	}
	w := testLauncher(t, "l-aaaaaaaaaaw1", "acme/three")
	w.Kind, w.URL = launcher.KindWorker, ""
	if err := db.AddLauncher(ctx, w); err != nil {
		t.Fatalf("a worker launcher: %v", err)
	}
	if err := db.AddLauncher(ctx, testLauncher(t, "l-bbbbbbbbbbb1", "other/one")); err != nil {
		t.Fatalf("another organization: %v", err)
	}
	for i := range 3 {
		if err := db.AddLauncher(ctx, testLauncher(t, fmt.Sprintf("l-big%09d", i), "big/app")); err != nil {
			t.Fatalf("big, launcher %d of 3: %v", i+1, err)
		}
	}
	if fe := fullOf(db.AddLauncher(ctx, testLauncher(t, "l-big999999999", "big/app"))); fe == nil || fe.Cap != 3 {
		t.Fatalf("big at its 3: %v", fe)
	}
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Launchers: capOf(1)}))
	if fullOf(db.AddLauncher(ctx, testLauncher(t, "l-bbbbbbbbbbb2", "other/two"))) == nil {
		t.Fatal("lowered: another launcher added")
	}
	if got, err := db.RepoLaunchers(ctx, "acme/one"); err != nil || len(got) != 1 {
		t.Fatalf("a lowered cap removed launchers: %d, %v", len(got), err)
	}
}

// #1539: two server copies adding an organization's last launcher at once
// add one.
func TestOrgLaunchersCapTwoCopies(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	one, two := openTest(t, url), openTest(t, url)
	limits := orglimits.From(config.OrgLimits{Launchers: capOf(3)})
	one.SetOrgLimits(limits)
	two.SetOrgLimits(limits)
	ctx := context.Background()
	for i := range 2 {
		if err := one.AddLauncher(ctx, testLauncher(t, fmt.Sprintf("l-%012d", i), fmt.Sprintf("acme/r%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	const racers = 16
	errs := make(chan error, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		db := one
		if i%2 == 1 {
			db = two
		}
		l := testLauncher(t, fmt.Sprintf("l-race%08d", i), fmt.Sprintf("acme/x%d", i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- db.AddLauncher(ctx, l)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	added := 0
	for err := range errs {
		switch {
		case err == nil:
			added++
		case fullOf(err) == nil:
			t.Fatalf("not a refusal: %v", err)
		}
	}
	if added != 1 {
		t.Fatalf("%d launchers added at once with room for one", added)
	}
}

// #1685: the keys counted for an organization (orgKeysCount, a UNION of
// its own keys and the worker keys naming it): a worker key naming two of
// its repositories counts once; cancelled and expired keys, and start
// keys, count for nothing; other organizations' keys don't count.
func TestOrgKeysCountUnion(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	k, ctx, now := db.Keys(), context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	expired := orgKey("e1", "acme/old", now)
	expired.Issued, expired.Expires = now.Add(-2*time.Hour), now.Add(-time.Hour)
	for _, key := range []agenttoken.Issued{
		orgKey("a1", "Acme/one", now),
		orgKey("w1", "", now, "acme/two", "ACME/three", "other/x"),
		orgKey("w2", "", now, "other/y", "acme/four"),
		orgKey("o1", "other/z", now),
		{Nonce: "s1", Repo: "acme/one", Kind: agenttoken.KindStart, Parent: "w1", Issued: now, Expires: now.Add(time.Hour)},
		expired,
	} {
		if err := k.Insert(ctx, key, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := k.Cancel(ctx, "w2", "octo", 1, now); err != nil {
		t.Fatal(err)
	}
	count := func(org string) int {
		var n int
		if err := db.pool.QueryRow(ctx, orgKeysCount, org, now).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count("acme"); got != 2 {
		t.Errorf("acme: %d keys, want 2 (a1, w1)", got)
	}
	if got := count("other"); got != 2 {
		t.Errorf("other: %d keys, want 2 (w1, o1)", got)
	}
}

// #1542: OrgUse counts each stored cap as adding one does: repositories
// holding a place, worker and agent keys not cancelled (a worker key once
// in each organization), launchers but the worker ones, and each key's
// waiting slots once on copies seen lately; per organization, without case.
func TestOrgUse(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)

	for _, r := range []string{"Acme/one", "acme/two", "acme/three", "other/x"} {
		if _, err := db.TakeOnRepo(ctx, r, now, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.FreeRepo(ctx, "acme/three", now); err != nil {
		t.Fatal(err)
	}
	k := db.Keys()
	for _, key := range []agenttoken.Issued{
		orgKey("a1", "acme/one", now),
		orgKey("w1", "", now, "acme/one", "Acme/two", "other/x"), // once in acme, once in other
	} {
		if err := k.Insert(ctx, key, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.Insert(ctx, orgKey("a2", "acme/two", now), now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := k.Cancel(ctx, "a2", "octo", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := k.Insert(ctx, agenttoken.Issued{Nonce: "s1", Repo: "acme/one", Kind: agenttoken.KindStart, Parent: "w1", Issued: now, Expires: now.Add(time.Hour)}, now); err != nil {
		t.Fatal(err)
	}
	if err := db.AddLauncher(ctx, testLauncher(t, "l-aaaaaaaaaaa1", "acme/one")); err != nil {
		t.Fatal(err)
	}
	w := testLauncher(t, "l-aaaaaaaaaaw1", "acme/one")
	w.Kind, w.URL = launcher.KindWorker, ""
	if err := db.AddLauncher(ctx, w); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"A", "B"} {
		if err := db.SeeCopy(ctx, c, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SeeCopy(ctx, "gone", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, wt := range []Wait{
		{Copy: "A", Nonce: "w1", Role: "builder", Repos: []string{"acme/one", "acme/two", "other/x"}, Slots: 3, Until: now.Add(time.Minute)},
		{Copy: "B", Nonce: "w2", Role: "builder", Repos: []string{"acme/one"}, Slots: 2, Until: now.Add(time.Minute)},
		{Copy: "gone", Nonce: "w3", Role: "builder", Repos: []string{"acme/one"}, Slots: 50, Until: now.Add(time.Minute)},
	} {
		if _, full, err := db.JoinWait(ctx, wt, 100, now); err != nil || full.Any() {
			t.Fatalf("%s: %+v %v", wt.Nonce, full, err)
		}
	}

	got, err := db.OrgUse(ctx, []string{"ACME", "none"}, now)
	if err != nil {
		t.Fatal(err)
	}
	want := orglimits.Counts{orglimits.Repositories: 2, orglimits.Keys: 2, orglimits.Launchers: 1, orglimits.WaitingSlots: 5}
	if len(got) != 1 || fmt.Sprint(got["acme"]) != fmt.Sprint(want) {
		t.Errorf("acme only: %v, want acme %v", got, want)
	}
	all, err := db.OrgUse(ctx, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(all["acme"]) != fmt.Sprint(want) || fmt.Sprint(all["other"]) != fmt.Sprint(orglimits.Counts{orglimits.Repositories: 1, orglimits.Keys: 1, orglimits.WaitingSlots: 3}) {
		t.Errorf("every organization: %v", all)
	}
	if none, err := db.OrgUse(ctx, []string{}, now); err != nil || len(none) != 0 {
		t.Errorf("no organizations: %v %v", none, err)
	}
}

// #1721: a key of any counted kind whose repos name an organization counts
// there, as keyOrgs counts it when it is added: not only a worker key.
func TestOrgKeysCountAccessKeyRepos(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	k, ctx, now := db.Keys(), context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	access := orgKey("a1", "other/one", now)
	access.Repos = []string{"Acme/two"}
	if got := keyOrgs(access); len(got) != 2 {
		t.Fatalf("keyOrgs: %v, want other and acme", got)
	}
	if err := k.Insert(ctx, access, now); err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"acme", "other"} {
		var n int
		if err := db.pool.QueryRow(ctx, orgKeysCount, org, now).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("%s: %d keys, want 1", org, n)
		}
	}
}

// #1751: OrgUse counts a key of the default kind ("") whose repos name an
// organization there, as orgKeysCount does, not only a worker key.
func TestOrgUseCountsReposOfAnAgentKey(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)

	k := orgKey("a1", "", now)
	k.Repos = []string{"acme/one"} // kind "": an agent key
	if err := db.Keys().Insert(ctx, k, now); err != nil {
		t.Fatal(err)
	}
	got, err := db.OrgUse(ctx, []string{"acme"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if n := got["acme"][orglimits.Keys]; n != 1 {
		t.Fatalf("acme counts %d keys, want 1 (the agent key's repos)", n)
	}
}

// #5096: on a hosted server one person may make 5 organizations: the
// sixth is refused with the limit's sentence and nothing is made; another
// person, and Mergepace itself, aren't held by it; deleting one makes
// room.
func TestOrgsPerAccount(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.ForServer(config.OrgLimits{}, true))
	ctx := context.Background()
	alice := workspaces.Person{ID: "77", Login: "alice"}
	var first workspaces.Workspace
	for i := range 5 {
		o, err := db.MakeWorkspace(ctx, fmt.Sprintf("Org %d", i), fmt.Sprintf("org-%d", i), alice)
		if err != nil {
			t.Fatalf("organization %d: %v", i+1, err)
		}
		if i == 0 {
			first = o
		}
	}
	_, err := db.MakeWorkspace(ctx, "Sixth", "sixth", alice)
	fe := fullOf(err)
	if fe == nil || fe.Kind != orglimits.OrgsPerAccount || fe.Cap != 5 {
		t.Fatalf("the sixth organization: %v, want refused at 5", err)
	}
	if want := "You have made 5 organizations, the most this server allows each person. Delete one you no longer use, or ask whoever runs this server for more."; err.Error() != want {
		t.Errorf("refusal: %q", err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM workspaces WHERE lower(name) = 'sixth'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("the refused organization was made: %d, %v", n, err)
	}
	if _, err := db.MakeWorkspace(ctx, "Bob's", "bobs", workspaces.Person{ID: "78", Login: "bob"}); err != nil {
		t.Errorf("another person: %v", err)
	}
	if _, err := db.MakeWorkspace(ctx, "From the server file", "from-file", workspaces.Person{}); err != nil {
		t.Errorf("Mergepace itself: %v", err)
	}
	if err := db.DeleteWorkspace(ctx, first.ID, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MakeWorkspace(ctx, "Sixth", "sixth", alice); err != nil {
		t.Errorf("after deleting one: %v", err)
	}
	// A server people run for themselves has no cap.
	self := testDB(t)
	self.SetOrgLimits(orglimits.ForServer(config.OrgLimits{}, false))
	for i := range 6 {
		if _, err := self.MakeWorkspace(ctx, fmt.Sprintf("Org %d", i), fmt.Sprintf("org-%d", i), alice); err != nil {
			t.Fatalf("self-hosted, organization %d: %v", i+1, err)
		}
	}
}

// #5096: the cap of repositories counts the organization's repositories,
// over all its code accounts; the refusal names the organization. A code
// account linked to none counts alone.
func TestOrgReposCapCountsTheOrganization(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Repositories: capOf(3)}))
	ctx, now := context.Background(), time.Now().UTC()
	testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	for _, r := range []string{"acme/one", "acme/two", "beta/one"} {
		if ok, err := db.TakeOnRepo(ctx, r, now, false); err != nil || !ok {
			t.Fatalf("%s: %v, %v", r, ok, err)
		}
	}
	_, err := db.TakeOnRepo(ctx, "beta/two", now, false)
	if fe := fullOf(err); fe == nil || fe.Kind != orglimits.Repositories || fe.Org != "FABRIKAM" {
		t.Fatalf("the organization's fourth repository: %v, want refused naming FABRIKAM", err)
	}
	if _, err := db.CheckRepoAt(ctx, "acme/three", now); fullOf(err) == nil {
		t.Errorf("CheckRepoAt: %v, want refused", err)
	}
	use, err := db.OrgUse(ctx, []string{"acme", "beta"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if use["acme"][orglimits.Repositories] != 3 || use["beta"][orglimits.Repositories] != 3 {
		t.Errorf("OrgUse: %v, want 3 for each code account of the organization", use)
	}
	// Not linked: counted alone.
	for _, r := range []string{"else/one", "else/two"} {
		if ok, err := db.TakeOnRepo(ctx, r, now, false); err != nil || !ok {
			t.Fatalf("%s: %v, %v", r, ok, err)
		}
	}
	if all, err := db.OrgUse(ctx, nil, now); err != nil || all["else"][orglimits.Repositories] != 2 || all["acme"][orglimits.Repositories] != 3 {
		t.Errorf("OrgUse of every organization: %v, %v", all, err)
	}
}
