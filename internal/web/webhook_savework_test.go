package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/claudecode"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/savework"
)

// holdsLaunchers is fakeLaunchers that keeps account holds too, as the
// database does.
type holdsLaunchers struct {
	*fakeLaunchers
	*interrupted.AccountMemory
}

// savedStopApp is a server with one claim on #6 by the run of start
// s-7f3c01a9b2, which called in as octo, and that claim's saved branch.
// reads counts the calls to the git host.
func savedStopApp(t *testing.T) (app *Server, url string, holds *interrupted.AccountMemory, claim lease.Lease, reads *atomic.Int64) {
	t.Helper()
	app, url, done := issuesApp(t)
	t.Cleanup(done)
	reads = &atomic.Int64{}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		io.WriteString(w, `{}`)
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.BranchPushes = &fakeBranchPushes{}
	holds = &interrupted.AccountMemory{}
	now := time.Now()
	app.Launch.Store = holdsLaunchers{&fakeLaunchers{starts: []launcher.Start{
		{ID: "s-7f3c01a9b2", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, At: now.Add(-time.Hour), CalledIn: now.Add(-time.Hour), MCPLogin: "octo", MCPID: 1},
	}}, holds}
	claim, err := app.Router.Leases.Grant("acme/app", "octo/builder-s-7f3c01a9b2", "#6", []string{"web/**"}, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	return app, url, holds, claim, reads
}

// savedPush is a signed push of a save to branch by sender, whose message
// has lines.
func savedPush(t *testing.T, url, branch, sender string, lines ...string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"ref": "refs/heads/" + branch, "after": "abc", "sender": map[string]any{"login": sender},
		"head_commit": map[string]any{"id": "abc", "message": "Saved work: the run stopped\n\n" + strings.Join(lines, "\n")},
		"repository":  map[string]any{"full_name": "acme/app", "default_branch": "main", "pushed_at": time.Now().Unix()},
	})
	if err != nil {
		t.Fatal(err)
	}
	deliverOK(t, url, "push", string(body))
}

const (
	saidStart   = savework.LineStart + ": s-7f3c01a9b2"
	saidCredits = savework.LineStopped + ": " + savework.Credits
)

// The last save of a run out of credits holds its account until the reset
// it names, from the push event alone: nothing is read from the git host.
// The same event again changes nothing, and the claim is left as it is. It
// counts just as well when the claim ended first (#1472).
func TestALastSaveHoldsTheAccountOutOfCredits(t *testing.T) {
	t.Parallel()
	for _, ended := range []bool{false, true} {
		app, url, holds, claim, reads := savedStopApp(t)
		if ended {
			if err := app.Router.Leases.NoteInterrupted(claim); err != nil {
				t.Fatal(err)
			}
			if err := app.Router.Leases.Release(claim.ID); err != nil {
				t.Fatal(err)
			}
		}
		var kicked atomic.Int64
		app.Launch.KickIfLaunchers = func(string) { kicked.Add(1) }
		branch := savework.BranchFor("#6", claim.ID, claim.Granted)
		resets := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
		for range 2 {
			savedPush(t, url, branch, "Octo", saidStart, saidCredits, savework.LineResetsAt+": "+resets.Format(time.RFC3339))
		}
		h, ok := holds.Hold("octo")
		if !ok || h.Freed() || !h.ResetsAt.Equal(resets) || h.Start != "s-7f3c01a9b2" || !strings.EqualFold(h.Repo, "acme/app") {
			t.Errorf("ended %v: hold %+v %v, want octo's until %v", ended, h, ok, resets)
		}
		if n := reads.Load(); n != 0 {
			t.Errorf("ended %v: %d reads of the git host, want none", ended, n)
		}
		if kicked.Load() == 0 {
			t.Errorf("ended %v: the next try isn't planned", ended)
		}
		if _, held := app.Router.Leases.Get(claim.ID, time.Now()); held == ended {
			t.Errorf("ended %v: the claim is held %v after the save", ended, held)
		}
	}
}

// The lines count for nothing on any other branch, from any other account,
// for any other start, or when they don't say credits; a save on the way
// says nothing at all (#1472).
func TestOnlyTheRunsOwnLastSaveIsRead(t *testing.T) {
	t.Parallel()
	_, url, holds, claim, _ := savedStopApp(t)
	branch := savework.BranchFor("#6", claim.ID, claim.Granted)
	for _, p := range []struct {
		name, branch, sender string
		lines                []string
	}{
		{"another account", branch, "mallory", []string{saidStart, saidCredits}},
		{"the task's own branch", "fix/6-web", "octo", []string{saidStart, saidCredits}},
		{"a saved branch of no claim", savework.BranchFor("#6", "made up", claim.Granted), "octo", []string{saidStart, saidCredits}},
		{"another task's saved branch", savework.BranchFor("#5", claim.ID, claim.Granted), "octo", []string{saidStart, saidCredits}},
		{"another start", branch, "octo", []string{savework.LineStart + ": s-00000000ff", saidCredits}},
		{"no start", branch, "octo", []string{saidCredits}},
		{"a time limit", branch, "octo", []string{saidStart, savework.LineStopped + ": " + savework.TimeLimit}},
		{"a save on the way", branch, "octo", []string{saidStart}},
	} {
		savedPush(t, url, p.branch, p.sender, p.lines...)
		for _, account := range []string{"octo", "mallory"} {
			if h, ok := holds.Hold(account); ok {
				t.Fatalf("%s: held %+v", p.name, h)
			}
		}
	}
	// A branch that was deleted, or a head the event doesn't describe.
	for _, more := range []string{`"after":"0000","deleted":true`, `"after":"def"`} {
		deliverOK(t, url, "push", `{"ref":"refs/heads/`+branch+`",`+more+`,"sender":{"login":"octo"},"head_commit":{"id":"abc","message":"`+saidStart+`\n`+saidCredits+
			`"},"repository":{"full_name":"acme/app","default_branch":"main"}}`)
		if h, ok := holds.Hold("octo"); ok {
			t.Fatalf("%s: held %+v", more, h)
		}
	}
	savedPush(t, url, branch, "octo", saidStart, saidCredits)
	if _, ok := holds.Hold("octo"); !ok {
		t.Fatal("the run's own last save isn't read")
	}
}

// A start whose run never called in has no account to hold.
func TestALastSaveOfARunThatNeverCalledIn(t *testing.T) {
	t.Parallel()
	app, url, holds, claim, _ := savedStopApp(t)
	app.Launch.Store.(holdsLaunchers).starts[0].MCPLogin = ""
	savedPush(t, url, savework.BranchFor("#6", claim.ID, claim.Granted), "octo", saidStart, saidCredits)
	if h, ok := holds.Hold("octo"); ok {
		t.Errorf("held %+v", h)
	}
	if list, err := holds.AccountHolds(context.Background(), []string{""}, nil); err != nil || len(list) != 0 {
		t.Errorf("holds %v %v", list, err)
	}
}

// unreadLaunchers is holdsLaunchers whose launchers can't be read.
type unreadLaunchers struct{ holdsLaunchers }

func (unreadLaunchers) RepoLaunchers(context.Context, string) ([]launcher.Launcher, error) {
	return nil, errors.New("the database is down")
}

// savedStopWith is savedStopApp whose start s-7f3c01a9b2 went through
// launcher l-1 of kind ("" : no such launcher is saved), with the kinds
// claudecode (one provider) and "hook" (no provider Mergepace can tell).
func savedStopWith(t *testing.T, kind string) (*Server, string, *interrupted.AccountMemory, string) {
	t.Helper()
	app, url, holds, claim, _ := savedStopApp(t)
	kinds := new(launcher.Registry)
	kinds.Register(&claudecode.Kind{})
	kinds.Register(&launcher.Fake{KindName: "hook"})
	app.Launch.Kinds = kinds
	db := app.Launch.Store.(holdsLaunchers)
	db.saved = map[string]launcher.Launcher{"l-2": {ID: "l-2", Repo: "acme/app", Kind: claudecode.Name, Role: launcher.RoleBuilder}}
	if kind != "" {
		db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: kind, Role: launcher.RoleBuilder}
	}
	return app, url, holds, savework.BranchFor("#6", claim.ID, claim.Granted)
}

// heldKeys is every hold of octo, by what it holds.
func heldKeys(t *testing.T, holds *interrupted.AccountMemory) []interrupted.AccountKey {
	t.Helper()
	list, err := holds.AccountHolds(context.Background(), []string{"octo"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []interrupted.AccountKey
	for _, h := range list {
		out = append(out, h.Key())
	}
	return out
}

// A last save out of credits holds what a final report holds: the
// provider's account of the launcher of the start Mergepace saved for the
// claim, else that launcher alone; with the launcher gone or unreadable,
// the whole login, as before. The message naming another start, launcher
// or provider changes nothing (#1759).
func TestALastSaveHoldsOnlyItsProvidersAccount(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, kind string
		unread     bool
		want       interrupted.AccountKey
	}{
		{"a launcher whose kind runs one provider", claudecode.Name, false, interrupted.AccountKey{Account: "octo", Provider: "anthropic"}},
		{"a launcher whose provider can't be told", "hook", false, interrupted.AccountKey{Account: "octo", Connection: "l-1"}},
		{"a launcher that is gone", "", false, interrupted.AccountKey{Account: "octo"}},
		{"launchers that can't be read", claudecode.Name, true, interrupted.AccountKey{Account: "octo"}},
	} {
		app, url, holds, branch := savedStopWith(t, c.kind)
		if c.unread {
			app.Launch.Store = unreadLaunchers{app.Launch.Store.(holdsLaunchers)}
		}
		savedPush(t, url, branch, "octo", saidStart, saidCredits, savework.LineStart+": s-00000000ff",
			"Launcher: l-2", "Connection: l-2", "Provider: openai", "Stopped by: openai")
		if got := heldKeys(t, holds); len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: holds %+v, want only %+v", c.name, got, c.want)
		}
	}
}

// A report and a last save about the same stop make one hold: the save
// merges into the report's hold of the same scope, adds nothing beside one
// of another scope (the report named its provider), and never holds again
// once that stop's hold was freed (#1759).
func TestAReportAndALastSaveMakeOneHold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		provider string
		freed    bool
	}{
		{"the same scope", "anthropic", false},
		{"another scope", "openai", false},
		{"freed", "anthropic", true},
	} {
		_, url, holds, branch := savedStopWith(t, claudecode.Name)
		ctx := context.Background()
		since := time.Now().Add(-time.Minute)
		report := interrupted.AccountHold{Account: "octo", Provider: c.provider, Repo: "acme/app", Start: "s-7f3c01a9b2", Since: since, Launchers: []string{"l-1"}}
		if _, err := holds.HoldAccount(ctx, report); err != nil {
			t.Fatal(err)
		}
		if c.freed {
			if _, err := holds.FreeAccount(ctx, report.Key(), since, since.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		savedPush(t, url, branch, "octo", saidStart, saidCredits)
		want := interrupted.AccountKey{Account: "octo", Provider: c.provider}
		if got := heldKeys(t, holds); len(got) != 1 || got[0] != want {
			t.Errorf("%s: holds %+v, want only the report's %+v", c.name, got, want)
		}
		if h, _ := holds.HoldOf(want); h.Freed() != c.freed {
			t.Errorf("%s: hold %+v", c.name, h)
		}
	}
}
