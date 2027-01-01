package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

func TestLauncherStarts(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	start := func(id, repo string, at time.Time) launcher.Start {
		return launcher.Start{ID: id, Repo: repo, LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleReviewer, Rule: "review",
			Reason: "Mergepace started you: PR #7 is waiting for review.", PR: 7, Head: "abc123", At: at, Result: launcher.ResultPending}
	}
	s1 := start("s-0000000001", "acme/app", now.Add(-time.Hour))
	s2 := start("s-0000000002", "acme/app", now.Add(-time.Minute))
	s2.Role, s2.Rule, s2.Task, s2.PR, s2.Head, s2.ReviewID = launcher.RoleBuilder, "changes", "#12", 9, "", "rev-1"
	old := start("s-0000000003", "acme/app", now.Add(-401*24*time.Hour))
	elsewhere := start("s-0000000001", "acme/other", now) // same ID, another repository: fine
	for _, s := range []launcher.Start{s1, s2, old, elsewhere} {
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatalf("add %s in %s: %v", s.ID, s.Repo, err)
		}
	}
	// A start's tier is its launcher's; none while the launcher is missing.
	if _, ok, err := db.StartTier(ctx, "acme/app", "s-0000000001"); ok || err != nil {
		t.Fatalf("tier without a launcher: %v, %v", ok, err)
	}
	l := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	l.Tier = "light"
	if err := db.SaveLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	if tier, ok, err := db.StartTier(ctx, "ACME/app", "s-0000000001"); !ok || err != nil || tier != "light" {
		t.Fatalf("tier: %q, %v, %v", tier, ok, err)
	}
	if _, ok, _ := db.StartTier(ctx, "acme/other", "s-0000000001"); ok {
		t.Fatal("a launcher of another repository gave its tier")
	}
	if err := func() error { _, err := db.DeleteLauncher(ctx, "acme/app", l.ID); return err }(); err != nil {
		t.Fatal(err)
	}
	// The same ID twice in one repository (any case) is refused.
	if err := db.AddStart(ctx, start("s-0000000001", "Acme/App", now)); !errors.Is(err, ErrStartIDTaken) {
		t.Fatalf("repeated start ID: %v, want ErrStartIDTaken", err)
	}
	bad := start("s-0000000004", "acme/app", now)
	bad.Result = ""
	if err := db.AddStart(ctx, bad); err == nil {
		t.Fatal("added a start without a result")
	}
	// Starts that don't validate are refused with what to fix.
	for name, edit := range map[string]func(*launcher.Start){
		"empty ID":      func(s *launcher.Start) { s.ID = "" },
		"bad ID":        func(s *launcher.Start) { s.ID = "S-12" },
		"no repository": func(s *launcher.Start) { s.Repo = "" },
		"unknown role":  func(s *launcher.Start) { s.Role = "admin" },
		"no time":       func(s *launcher.Start) { s.At = time.Time{} },
	} {
		s := start("s-0000000005", "acme/app", now)
		edit(&s)
		if err := db.AddStart(ctx, s); err == nil || !strings.Contains(err.Error(), "can't be recorded") {
			t.Errorf("%s: %v", name, err)
		}
	}

	if ok, err := db.SetStartResult(ctx, "acme/app", s1.ID, launcher.ResultSent); err != nil || !ok {
		t.Fatalf("set result: %v, %v", ok, err)
	}
	if _, err := db.SetStartResult(ctx, "acme/app", s1.ID, "done"); err == nil {
		t.Fatal("set an unknown result")
	}
	if ok, err := db.SetStartResult(ctx, "acme/app", "s-ffffffffff", launcher.ResultSent); err != nil || ok {
		t.Fatalf("result of an unknown start: %v, %v", ok, err)
	}
	calledAt := now.Add(-50 * time.Minute)
	if ok, err := db.MarkCalledInBy(ctx, "ACME/app", s1.ID, calledAt, "octo", 0); err != nil || !ok {
		t.Fatalf("mark called in: %v, %v", ok, err)
	}
	// Only the first call-in counts.
	if ok, err := db.MarkCalledInBy(ctx, "acme/app", s1.ID, now, "other", 0); err != nil || ok {
		t.Fatalf("second call-in: %v, %v", ok, err)
	}
	if ok, err := db.MarkCalledInBy(ctx, "acme/app", "s-ffffffffff", now, "", 0); err != nil || ok {
		t.Fatalf("unknown start: %v, %v", ok, err)
	}
	// A start called in without a login takes its first login later (#486).
	s4 := start("s-0000000004", "acme/third", now.Add(-time.Minute))
	if err := db.AddStart(ctx, s4); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.MarkCalledInBy(ctx, "acme/third", s4.ID, now, "", 0); err != nil || !ok {
		t.Fatalf("call-in without a login: %v, %v", ok, err)
	}
	if ok, err := db.MarkCalledInBy(ctx, "acme/third", s4.ID, now, "", 0); err != nil || ok {
		t.Fatalf("again without a login: %v, %v", ok, err)
	}
	if ok, err := db.MarkCalledInBy(ctx, "acme/third", s4.ID, now.Add(time.Minute), "rev", 0); err != nil || !ok {
		t.Fatalf("the login after: %v, %v", ok, err)
	}
	if ok, err := db.MarkCalledInBy(ctx, "acme/third", s4.ID, now, "other", 0); err != nil || ok {
		t.Fatalf("a second login: %v, %v", ok, err)
	}

	// #796: the connector account's ID is kept with its login, or added
	// by the same login's later call when the first didn't know it; never
	// by another login, and never changed once set.
	s5 := start("s-0000000005", "acme/third", now.Add(-time.Minute))
	s6 := start("s-0000000006", "acme/third", now.Add(-time.Minute))
	for _, s := range []launcher.Start{s5, s6} {
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	mcpOf := func(id string) (string, int64) {
		t.Helper()
		st, ok, err := db.Start(ctx, "acme/third", id)
		if err != nil || !ok {
			t.Fatalf("start %s: %v %v", id, ok, err)
		}
		return st.MCPLogin, st.MCPID
	}
	if ok, err := db.MarkCalledInBy(ctx, "acme/third", s5.ID, now, "octo", 1); err != nil || !ok {
		t.Fatalf("call-in with an ID: %v, %v", ok, err)
	}
	if l, id := mcpOf(s5.ID); l != "octo" || id != 1 {
		t.Fatalf("kept %q %d, want octo 1", l, id)
	}
	for _, c := range []struct {
		login string
		id    int64
	}{{"octo", 2}, {"OCTO", 2}, {"other", 3}} {
		if ok, err := db.MarkCalledInBy(ctx, "acme/third", s5.ID, now, c.login, c.id); err != nil || ok {
			t.Fatalf("%s %d after the ID was kept: %v, %v", c.login, c.id, ok, err)
		}
	}
	if l, id := mcpOf(s5.ID); l != "octo" || id != 1 {
		t.Fatalf("changed to %q %d, want octo 1", l, id)
	}
	if ok, err := db.MarkCalledInBy(ctx, "acme/third", s6.ID, now, "octo", 0); err != nil || !ok {
		t.Fatalf("call-in without an ID: %v, %v", ok, err)
	}
	if ok, err := db.MarkCalledInBy(ctx, "acme/third", s6.ID, now, "other", 3); err != nil || ok {
		t.Fatalf("another login's ID: %v, %v", ok, err)
	}
	if ok, err := db.MarkCalledInBy(ctx, "acme/third", s6.ID, now, "Octo", 1); err != nil || !ok {
		t.Fatalf("the same login's ID: %v, %v", ok, err)
	}
	if l, id := mcpOf(s6.ID); l != "octo" || id != 1 {
		t.Fatalf("kept %q %d, want octo 1", l, id)
	}
	// The accounts a launcher's starts keep (#1159): s5 and s6 keep
	// account 1 under login octo, the login their launcher runs as, of
	// their launcher only, any case of the repository.
	runner := testLauncher(t, s5.LauncherID, "acme/third")
	runner.RunsAs = "Octo"
	if err := db.SaveLauncher(ctx, runner); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		repo, launcher string
		account        int64
		want           bool
	}{
		{"acme/third", s5.LauncherID, 1, false},
		{"ACME/Third", s5.LauncherID, 2, true},
		{"acme/third", "l-none", 2, false},
		{"acme/other", s5.LauncherID, 2, false},
	} {
		if got, err := db.StartsKeepOtherAccount(ctx, c.repo, c.launcher, c.account); err != nil || got != c.want {
			t.Fatalf("other account than %d on %s %s: %v, %v, want %v", c.account, c.repo, c.launcher, got, err, c.want)
		}
	}
	// runs_as changed to another login (#1173): starts kept under the old
	// one don't block the new login's account.
	runner.RunsAs = "octocat"
	if err := db.SaveLauncher(ctx, runner); err != nil {
		t.Fatal(err)
	}
	if got, err := db.StartsKeepOtherAccount(ctx, "acme/third", s5.LauncherID, 2); err != nil || got {
		t.Fatalf("after runs_as changed: %v, %v; want the old login's starts not counted", got, err)
	}
	if _, err := db.DeleteLauncher(ctx, "acme/third", runner.ID); err != nil {
		t.Fatal(err)
	}

	got, err := db.RecentStarts(ctx, "Acme/App", now.Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != s2.ID || got[1].ID != s1.ID {
		t.Fatalf("recent starts: %+v", got)
	}
	if g := got[1]; g.Result != launcher.ResultSent || !g.CalledIn.Equal(calledAt) || g.Role != launcher.RoleReviewer ||
		g.Rule != "review" || g.PR != 7 || g.Head != "abc123" || g.LauncherID != "l-aaaaaaaaaaaa" || !g.At.Equal(s1.At) || g.Reason != s1.Reason ||
		g.MCPLogin != "octo" {
		t.Fatalf("first start read back: %+v", g)
	}
	if g := got[0]; g.Result != launcher.ResultPending || !g.CalledIn.IsZero() || g.Role != launcher.RoleBuilder ||
		g.Task != "#12" || g.PR != 9 || g.ReviewID != "rev-1" {
		t.Fatalf("second start read back: %+v", g)
	}
	if got, _ := db.RecentStarts(ctx, "acme/app", now.Add(-420*24*time.Hour)); len(got) != 3 {
		t.Fatalf("all of acme/app's starts: %d, want 3", len(got))
	}

	n, err := db.DeleteOldStarts(ctx, now, KeepStarts)
	if err != nil || n != 1 {
		t.Fatalf("cleanup deleted %d, %v; want 1", n, err)
	}
	if got, _ := db.RecentStarts(ctx, "acme/app", now.Add(-420*24*time.Hour)); len(got) != 2 {
		t.Fatalf("after cleanup: %d, want 2", len(got))
	}
	// Updating acme/app's s-0000000001 left acme/other's start with the
	// same ID alone.
	other, _ := db.RecentStarts(ctx, "acme/other", now.Add(-time.Hour))
	if len(other) != 1 {
		t.Fatalf("the other repository's start: %d, want 1", len(other))
	}
	if o := other[0]; o.ID != "s-0000000001" || o.Result != launcher.ResultPending || !o.CalledIn.IsZero() {
		t.Fatalf("acme/other's start was changed: %+v", o)
	}
}

// LastStarts reads each launcher's newest starts that count for its
// health, newest first.
func TestLastStarts(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	n := 0
	add := func(repo, launcherID string, ago time.Duration, result launcher.Result, calledIn bool) string {
		t.Helper()
		n++
		st := launcher.Start{ID: fmt.Sprintf("s-%010x", n), Repo: repo, LauncherID: launcherID, Role: launcher.RoleBuilder, Rule: "task",
			Reason: "Mergepace started you.", At: now.Add(-ago), Result: result}
		if calledIn {
			st.CalledIn = st.At.Add(time.Minute)
		}
		if err := db.AddStart(ctx, st); err != nil {
			t.Fatal(err)
		}
		return st.ID
	}
	var aIDs []string
	for i := range 5 {
		aIDs = append(aIDs, add("acme/app", "l-a", time.Duration(i+1)*time.Hour, launcher.ResultSent, false))
	}
	failed := add("acme/app", "l-a", time.Minute, launcher.ResultFailed, false)
	failedButCalled := add("acme/app", "l-a", 30*time.Hour, launcher.ResultFailed, true)
	b1 := add("acme/app", "l-b", 2*time.Hour, launcher.ResultPending, false)
	add("acme/other", "l-a", time.Minute, launcher.ResultSent, false)

	got, err := db.LastStarts(ctx, "ACME/app", "", 3)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, st := range got {
		ids = append(ids, st.ID)
	}
	want := []string{aIDs[0], aIDs[1], b1, aIDs[2]}
	if !slices.Equal(ids, want) {
		t.Fatalf("all launchers: %v, want %v (not %s, failed)", ids, want, failed)
	}
	got, err = db.LastStarts(ctx, "acme/app", "l-a", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 || got[5].ID != failedButCalled {
		t.Fatalf("one launcher: %+v", got)
	}
}

// What the server does at startup (cmd/mergepace, persister.fillIDs): fill
// the IDs in the database, then give memory the same ones. A name the code
// host doesn't have is marked gone once, and never filled in later, in the
// database or in memory.
func TestStartupFillsIDsInDatabaseAndMemory(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	signer, _ := agenttoken.NewSigner(tokenKey)
	prefs := &settings.Store{Base: config.Default()}
	prefs.Restore([]settings.Settings{repoSettings("acme/app", 5, now), repoSettings("acme/gone", 3, now)})
	reg := &agenttoken.Registry{}
	if err := reg.UseBackend(ctx, db.Keys(), now); err != nil {
		t.Fatal(err)
	}
	tok, c, _ := signer.Make("acme/app", "octo", now)
	gtok, g, _ := signer.Make("acme/gone", "octo", now)
	if err := reg.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(g, now); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSettings(ctx, prefs.All()); err != nil {
		t.Fatal(err)
	}
	sync := func() int {
		saved, _, err := db.LoadSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n, err := reg.RefreshCount(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		return prefs.FillIDsFrom(saved) + n
	}

	res, err := db.FillRepoIDs(ctx, "github.com", codeHost(map[string]string{"acme/app": "42"}))
	if err != nil || res.Names != 2 || res.Missing != 1 {
		t.Fatalf("fill: %+v, %v", res, err)
	}
	if n := sync(); n != 4 {
		t.Fatalf("memory took %d IDs, want 4 (two settings, two tokens)", n)
	}
	if st, err := prefs.Checked("acme/app", "github.com", "42"); err != nil || st.MaxAgents != 5 {
		t.Fatalf("settings in memory: %+v, %v", st, err)
	}
	if _, err := reg.CheckFor(signer, tok, "acme/app", "github.com", "42", now); err != nil {
		t.Fatalf("token in memory: %v", err)
	}

	// A repository takes the gone name later: nothing is filled in again.
	res, err = db.FillRepoIDs(ctx, "github.com", codeHost(map[string]string{"acme/app": "42", "acme/gone": "77"}))
	if err != nil || res.Names != 0 {
		t.Fatalf("second fill: %+v, %v; want nothing looked up", res, err)
	}
	if n := sync(); n != 0 {
		t.Fatalf("memory took %d IDs the second time, want 0", n)
	}
	if _, err := prefs.Checked("acme/gone", "github.com", "77"); !errors.Is(err, settings.ErrReplaced) {
		t.Fatalf("gone settings, new repository: %v, want ErrReplaced", err)
	}
	if _, err := reg.CheckFor(signer, gtok, "acme/gone", "github.com", "77", now); !errors.Is(err, agenttoken.ErrReplaced) {
		t.Fatalf("gone token, new repository: %v, want ErrReplaced", err)
	}
}

// Start reads one start, StartsByID finds a start ID in every repository,
// and BindStart binds a start to its first asker only (#662).
func TestStartBinding(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	a := launcher.Start{ID: "s-00000000a1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, Rule: "review", PR: 7, At: now, Result: launcher.ResultSent}
	b := a
	b.Repo, b.At = "acme/other", now.Add(time.Minute)
	for _, s := range []launcher.Start{a, b} {
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := db.Start(ctx, "ACME/app", "s-00000000a1")
	if err != nil || !ok || got.Role != launcher.RoleReviewer || got.PR != 7 || got.Repo != "acme/app" {
		t.Fatalf("start: %+v %v %v", got, ok, err)
	}
	if _, ok, err := db.Start(ctx, "acme/app", "s-00000000ff"); ok || err != nil {
		t.Fatalf("unknown start: %v %v", ok, err)
	}
	all, err := db.StartsByID(ctx, "s-00000000a1", 10)
	if err != nil || len(all) != 2 || all[0].Repo != "acme/other" || all[1].Repo != "acme/app" {
		t.Fatalf("by ID: %+v %v", all, err)
	}
	if one, _ := db.StartsByID(ctx, "s-00000000a1", 1); len(one) != 1 {
		t.Fatalf("by ID, at most 1: %d", len(one))
	}
	for _, c := range []struct {
		repo, holder string
		want         bool
	}{
		{"acme/app", "account:1", true},
		{"ACME/app", "account:1", true},   // the same holder again
		{"acme/app", "token:abc", false},  // anyone else: taken
		{"acme/other", "token:abc", true}, // the same ID elsewhere is another start
		{"acme/app2", "account:1", false}, // no such start
	} {
		if ok, err := db.BindStart(ctx, c.repo, "s-00000000a1", c.holder, ""); err != nil || ok != c.want {
			t.Errorf("bind %s to %s: %v %v, want %v", c.repo, c.holder, ok, err, c.want)
		}
	}
	if _, err := db.BindStart(ctx, "acme/app", "s-00000000a1", "", ""); err == nil {
		t.Fatal("bound to no holder")
	}
	// Every read of the start says who took it (#2440: their calls count
	// as its call-ins).
	if st, ok, err := db.Start(ctx, "acme/app", "s-00000000a1"); err != nil || !ok || st.BoundTo != "account:1" {
		t.Fatalf("read back: %+v %v %v, want bound to account:1", st, ok, err)
	}
}

// #2203: a start read as answered to one worker can't be bound with that
// worker's key once it went to another worker since; the worker it is
// answered to now binds it.
func TestBindStartChecksWorker(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	if err := db.AddStart(ctx, launcher.Start{ID: "s-00000000c1", Repo: "acme/app", LauncherID: "w-1", Role: launcher.RoleBuilder, Reason: "2 free tasks", At: now, Result: launcher.ResultPending}); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.OfferStart(ctx, "acme/app", "s-00000000c1", "standard", now); !ok || err != nil {
		t.Fatalf("offer: %v %v", ok, err)
	}
	if ok, err := db.AnswerStart(ctx, "acme/app", "s-00000000c1", "key1", now); !ok || err != nil {
		t.Fatalf("answer to key1: %v %v", ok, err)
	}
	// Worker 1 reads the start as its own...
	read, ok, err := db.Start(ctx, "acme/app", "s-00000000c1")
	if err != nil || !ok || read.Holder != "key1" {
		t.Fatalf("read: %+v %v %v", read, ok, err)
	}
	// ...then, before it binds, the start is offered again and answered to
	// worker 2.
	if got, err := db.ExpireAnswers(ctx, now.Add(time.Second), "none confirmed", now.Add(time.Minute)); err != nil || len(got) != 1 {
		t.Fatalf("expire: %+v %v", got, err)
	}
	if ok, err := db.AnswerStart(ctx, "acme/app", "s-00000000c1", "key2", now.Add(time.Minute)); !ok || err != nil {
		t.Fatalf("answer to key2: %v %v", ok, err)
	}
	if ok, err := db.BindStart(ctx, "acme/app", "s-00000000c1", "token:key1", read.Holder); err != nil || ok {
		t.Fatalf("worker 1 bound a start answered to worker 2: %v %v", ok, err)
	}
	// Nor a caller that read it while it was answered to nobody.
	if ok, err := db.BindStart(ctx, "acme/app", "s-00000000c1", "account:1", ""); err != nil || ok {
		t.Fatalf("bound with a stale holder: %v %v", ok, err)
	}
	if ok, err := db.BindStart(ctx, "acme/app", "s-00000000c1", "token:key2", "key2"); err != nil || !ok {
		t.Fatalf("worker 2 binds: %v %v", ok, err)
	}
}

func TestStartClaimed(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	claim := func(repo, agent string) events.Event {
		return events.Event{At: now, Repo: repo, Kind: events.ClaimGranted, Agent: agent, Task: "#5"}
	}
	err := db.AddEvents(ctx, []events.Event{
		claim("acme/app", "octo/b-S-00000000A1"),
		claim("acme/app", "octo/-s-00000000a2"), // nothing before the start ID
		claim("acme/app", "-s-00000000a3"),
		claim("acme/other", "b-s-00000000a4"),
		claim("acme/app", "b-s-1100000000a5"), // a longer start ID
		{At: now, Repo: "acme/app", Kind: events.ClaimReleased, Agent: "b-s-00000000a6"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{
		"s-00000000a1":   true,
		"s-00000000a2":   false,
		"s-00000000a3":   false,
		"s-00000000a4":   false,
		"s-00000000a5":   false,
		"s-1100000000a5": true,
		"s-00000000a6":   false,
		"s-%":            false,
		"":               false,
	} {
		if got, err := db.StartClaimed(ctx, "ACME/app", id); err != nil || got != want {
			t.Errorf("StartClaimed(%q) = %v %v, want %v", id, got, err, want)
		}
	}
}

// #796: a launcher keeps the account ID of the login it runs as; a save
// without it (same runs_as) keeps the one stored, and AddLauncher stores it
// too. A changed runs_as takes the new ID, 0 included.
func TestLauncherRunsAsID(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	runsAsID := func(id string) int64 {
		t.Helper()
		ls, err := db.RepoLaunchers(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range ls {
			if l.ID == id {
				return l.RunsAsID
			}
		}
		t.Fatalf("launcher %s not found", id)
		return 0
	}
	a := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	a.RunsAs, a.RunsAsID = "octo", 7
	if err := db.SaveLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got := runsAsID(a.ID); got != 7 {
		t.Fatalf("saved account %d, want 7", got)
	}
	a.RunsAs, a.RunsAsID, a.Paused = "Octo", 0, true
	if err := db.SaveLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got := runsAsID(a.ID); got != 7 {
		t.Fatalf("after a save without the ID: %d, want 7 kept", got)
	}
	a.RunsAs = "other"
	if err := db.SaveLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got := runsAsID(a.ID); got != 0 {
		t.Fatalf("after runs_as changed: %d, want 0", got)
	}
	b := testLauncher(t, "l-bbbbbbbbbbbb", "acme/app")
	b.RunsAs, b.RunsAsID = "octo", 9
	if err := db.AddLauncher(ctx, b); err != nil {
		t.Fatal(err)
	}
	if got := runsAsID(b.ID); got != 9 {
		t.Fatalf("added account %d, want 9", got)
	}
}

// "Stop this run" (#1020) is saved with the start: only the first stop and
// who made it are kept, the run counts as ended (an earlier end stays), and
// another repository's start with the same ID is left alone.
func TestStopStart(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 18, 6, 0, 0, 0, time.UTC)
	for _, repo := range []string{"acme/app", "acme/other", "acme/ended"} {
		s := launcher.Start{ID: "s-00000000f1", Repo: repo, LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder, Rule: "new_work",
			Reason: "Mergepace started you.", At: now.Add(-5 * time.Minute), Result: launcher.ResultSent}
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SetStartOutcome(ctx, "acme/app", "s-00000000f1", launcher.ResultSent, "run-42", "started"); err != nil {
		t.Fatal(err)
	}
	if stopped, err := db.StartStopped(ctx, "acme/app", "s-00000000f1"); err != nil || stopped {
		t.Fatalf("before the stop: %v, %v", stopped, err)
	}
	if stopped, err := db.StartStoppedAnywhere(ctx, "s-00000000f1"); err != nil || stopped {
		t.Fatalf("anywhere before the stop: %v, %v", stopped, err)
	}
	at := now.Add(-time.Minute)
	got, ok, err := db.StopStart(ctx, "ACME/app", "S-00000000F1", at, "octo", 7)
	if err != nil || !ok || !got.First || got.LauncherID != "l-aaaaaaaaaaaa" || got.RunID != "run-42" {
		t.Fatalf("stop: %+v, %v, %v", got, ok, err)
	}
	// A second stop is found, but isn't first, and keeps the first one's.
	got, ok, err = db.StopStart(ctx, "acme/app", "s-00000000f1", now, "hubot", 8)
	if err != nil || !ok || got.First {
		t.Fatalf("second stop: %+v, %v, %v", got, ok, err)
	}
	var stopped, ended time.Time
	var by string
	var byID int64
	if err := db.pool.QueryRow(ctx, `SELECT stopped, stopped_by, stopped_by_id, ended FROM launcher_starts WHERE repo = 'acme/app'`).Scan(&stopped, &by, &byID, &ended); err != nil {
		t.Fatal(err)
	}
	if !stopped.Equal(at) || by != "octo" || byID != 7 || !ended.Equal(at) {
		t.Fatalf("saved: %v %q %d ended %v", stopped, by, byID, ended)
	}
	for _, c := range []struct {
		repo, id string
		want     bool
	}{{"acme/app", "s-00000000f1", true}, {"Acme/App", "S-00000000F1", true}, {"acme/other", "s-00000000f1", false}, {"acme/app", "s-ffffffffff", false}} {
		if got, err := db.StartStopped(ctx, c.repo, c.id); err != nil || got != c.want {
			t.Errorf("StartStopped(%s, %s): %v, %v; want %v", c.repo, c.id, got, err, c.want)
		}
	}
	// A name ending in the start ID is that run's in any repository.
	for _, c := range []struct {
		id   string
		want bool
	}{{"s-00000000f1", true}, {"S-00000000F1", true}, {"s-ffffffffff", false}} {
		if got, err := db.StartStoppedAnywhere(ctx, c.id); err != nil || got != c.want {
			t.Errorf("StartStoppedAnywhere(%s): %v, %v; want %v", c.id, got, err, c.want)
		}
	}
	// A run that ended before it was stopped keeps its end.
	end := now.Add(-3 * time.Minute)
	if _, err := db.MarkStartEnded(ctx, "acme/ended", "s-00000000f1", end); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.StopStart(ctx, "acme/ended", "s-00000000f1", at, "", 0); err != nil || !ok {
		t.Fatalf("stop an ended run: %v, %v", ok, err)
	}
	if st, _, err := db.Start(ctx, "acme/ended", "s-00000000f1"); err != nil || !st.Ended.Equal(end) {
		t.Fatalf("ended run: %+v, %v; want its end kept", st, err)
	}
	if _, ok, err := db.StopStart(ctx, "acme/app", "s-ffffffffff", now, "octo", 7); err != nil || ok {
		t.Fatalf("unknown start: %v, %v", ok, err)
	}
}

// A start's run end is saved with the start (#1939): every read of the
// start carries it, only the first end is kept, and another repository's
// start with the same ID is left alone.
func TestMarkStartEnded(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 14, 6, 0, 0, 0, time.UTC)
	for _, repo := range []string{"acme/app", "acme/other"} {
		s := launcher.Start{ID: "s-00000000e1", Repo: repo, LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder, Rule: "fix_main",
			Reason: "Mergepace started you: main is broken.", At: now.Add(-5 * time.Minute), Result: launcher.ResultSent}
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if got, _, err := db.Start(ctx, "acme/app", "s-00000000e1"); err != nil || !got.Ended.IsZero() {
		t.Fatalf("before its end: %+v, %v", got, err)
	}
	ended := now.Add(-time.Minute)
	if ok, err := db.MarkStartEnded(ctx, "ACME/app", "S-00000000E1", ended); err != nil || !ok {
		t.Fatalf("mark ended: %v, %v", ok, err)
	}
	if ok, err := db.MarkStartEnded(ctx, "acme/app", "s-00000000e1", now); err != nil || ok {
		t.Fatalf("a second end: %v, %v", ok, err)
	}
	if ok, err := db.MarkStartEnded(ctx, "acme/app", "s-ffffffffff", now); err != nil || ok {
		t.Fatalf("unknown start: %v, %v", ok, err)
	}
	got, _, err := db.Start(ctx, "acme/app", "s-00000000e1")
	if err != nil || !got.Ended.Equal(ended) {
		t.Fatalf("Start: %+v, %v; want ended at %v", got, err, ended)
	}
	recent, err := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour))
	if err != nil || len(recent) != 1 || !recent[0].Ended.Equal(ended) {
		t.Fatalf("RecentStarts: %+v, %v", recent, err)
	}
	last, err := db.LastStarts(ctx, "acme/app", "", 5)
	if err != nil || len(last) != 1 || !last[0].Ended.Equal(ended) {
		t.Fatalf("LastStarts: %+v, %v", last, err)
	}
	byID, err := db.StartsByID(ctx, "s-00000000e1", 5)
	if err != nil || len(byID) != 2 {
		t.Fatalf("StartsByID: %+v, %v", byID, err)
	}
	for _, s := range byID {
		if (s.Repo == "acme/app") == s.Ended.IsZero() {
			t.Fatalf("StartsByID: %s's end is %v", s.Repo, s.Ended)
		}
	}
}

// Every read of a start carries the worker key it was answered to
// (holder), as the offer reads do (#2055): a worker key approving or
// calling in under its start's name is then told apart from others.
func TestStartReadsKeepTheHolder(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	for _, id := range []string{"s-00000000f1", "s-00000000f2"} {
		s := launcher.Start{ID: id, Repo: "acme/app", LauncherID: "w-1", Role: launcher.RoleReviewer, Rule: "review", Head: "aaa", PR: 3,
			Reason: "a review", At: now.Add(-time.Minute), Result: launcher.ResultPending}
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.OfferStart(ctx, "acme/app", id, "standard", now); !ok || err != nil {
			t.Fatalf("offer %s: %v %v", id, ok, err)
		}
	}
	if ok, err := db.AnswerStart(ctx, "acme/app", "s-00000000f1", "nonce1", now); !ok || err != nil {
		t.Fatalf("answer: %v %v", ok, err)
	}
	if got, ok, err := db.Start(ctx, "acme/app", "s-00000000f1"); err != nil || !ok || got.Holder != "nonce1" {
		t.Fatalf("Start: %+v, %v, %v; want holder nonce1", got, ok, err)
	}
	if got, ok, err := db.Start(ctx, "acme/app", "s-00000000f2"); err != nil || !ok || got.Holder != "" {
		t.Fatalf("Start of a start not answered: %+v, %v, %v; want no holder", got, ok, err)
	}
	recent, err := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour))
	if err != nil || len(recent) != 2 {
		t.Fatalf("RecentStarts: %+v, %v", recent, err)
	}
	for _, s := range recent {
		if want := map[string]string{"s-00000000f1": "nonce1"}[s.ID]; s.Holder != want {
			t.Errorf("RecentStarts: %s's holder %q, want %q", s.ID, s.Holder, want)
		}
	}
	byID, err := db.StartsByID(ctx, "s-00000000f1", 5)
	if err != nil || len(byID) != 1 || byID[0].Holder != "nonce1" {
		t.Fatalf("StartsByID: %+v, %v", byID, err)
	}
	head, err := db.HeadStarts(ctx, "acme/app", []string{"aaa"})
	if err != nil || len(head) != 2 {
		t.Fatalf("HeadStarts: %+v, %v", head, err)
	}
	for _, s := range head {
		if want := map[string]string{"s-00000000f1": "nonce1"}[s.ID]; s.Holder != want {
			t.Errorf("HeadStarts: %s's holder %q, want %q", s.ID, s.Holder, want)
		}
	}
}

// A run that called in can still say it couldn't open the code
// (launcher.RefusedNoCode), unlike start_info's own refusals, and the end of
// its run is kept beside it.
func TestNoteNoCodeAfterTheCallIn(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := t.Context()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	st := launcher.Start{ID: "s-00000000c0", Repo: "acme/app", LauncherID: "l-a", Role: launcher.RoleReviewer, Rule: "review", At: now, Result: launcher.ResultSent, CalledIn: now.Add(time.Minute)}
	if err := db.AddStart(ctx, st); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.NoteStartRefused(ctx, "acme/app", st.ID, launcher.RefusedNoAccess); err != nil || ok {
		t.Fatalf("start_info's refusal after the call-in: %v %v, want no change", ok, err)
	}
	if ok, err := db.NoteStartRefused(ctx, "acme/app", st.ID, launcher.RefusedNoCode); err != nil || !ok {
		t.Fatalf("no code after the call-in: %v %v, want it kept", ok, err)
	}
	if ok, err := db.MarkStartEnded(ctx, "acme/app", st.ID, now.Add(2*time.Minute)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	last, err := db.LastStarts(ctx, "acme/app", "l-a", 1)
	if err != nil || len(last) != 1 || last[0].Refused != launcher.RefusedNoCode || last[0].Ended.IsZero() {
		t.Fatalf("read back: %+v %v", last, err)
	}
	if broken, why := launcher.Broken(last, now.Add(3*time.Minute)); !broken || why != launcher.NoCodeReason {
		t.Errorf("its launcher: %v %q, want it stopped", broken, why)
	}
}
