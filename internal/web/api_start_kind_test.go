package web

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// kindStartsDB is a startsDB that lists the kinds started for a head, as
// store.DB.KindsOnHead does.
type kindStartsDB struct{ *startsDB }

func (d kindStartsDB) KindsOnHead(_ context.Context, repo string, pr int, head string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, st := range d.starts {
		if strings.EqualFold(st.Repo, repo) && st.PR == pr && strings.EqualFold(st.Head, head) && st.Kind != "" && !slices.Contains(out, st.Kind) {
			out = append(out, st.Kind)
		}
	}
	return out, nil
}

// databaseStart is s-00000000e1, a Database reviewer start on pull
// request 42's head abc123 through launcher l-1, made a minute ago.
func databaseStart() launcher.Start {
	return launcher.Start{ID: "s-00000000e1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, Rule: "review_kind", Kind: "Database",
		PR: 42, Head: "abc123", At: time.Now().Add(-time.Minute), Result: launcher.ResultSent}
}

// kindStartApp is startInfoApp's server with the Database kind in force
// for acme/app, and s-00000000e1 a reviewer start made for it on pull
// request 42's head abc123, beside the general reviewer's s-00000000a1. A
// rule block names reviewer/database, another names reviewer.
func kindStartApp(t *testing.T) (*Server, *kindStartsDB) {
	t.Helper()
	_, app, db, _ := startInfoApp(t)
	db.starts = append(db.starts, databaseStart())
	kdb := &kindStartsDB{db}
	app.Launch.Store = kdb
	app.Settings = &settings.Store{Base: app.Router.Config}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Kinds = []reviewkinds.Kind{{Name: "Database", Files: []string{"**/migrations/**"}, Text: "Locks on large tables.", Size: reviewkinds.SizeStrong}}
		st.AgentRules = []agentrules.Block{
			{Title: "Only databases", Text: "Read the migration guide.", Roles: []string{"reviewer/database"}},
			{Title: "Every reviewer", Text: "Read the diff whole.", Roles: []string{"reviewer"}},
		}
	}); err != nil {
		t.Fatal(err)
	}
	return app, kdb
}

// A reviewer started for one kind gets that kind's text, its files and
// the rules naming reviewer/<kind> or reviewer, told to approve when its
// approval is needed (#1234); the
// general reviewer is told which kinds also look, and gets no kind's own
// rules (#1233).
func TestStartInfoKind(t *testing.T) {
	t.Parallel()
	app, _ := kindStartApp(t)
	ans := startInfoAs(t, app, "s-00000000e1")
	for _, want := range []string{"You are the Database reviewer agent for acme/app", "Locks on large tables.", "`**/migrations/**`", "Only databases", "Every reviewer"} {
		if !strings.Contains(ans.RoleText, want) {
			t.Errorf("kind's text doesn't say %q:\n%s", want, ans.RoleText)
		}
	}
	if ans.Kind != "Database" || ans.Why.Rule != "review_kind" || ans.Role != "reviewer" || len(ans.KindsAlsoLook) != 0 {
		t.Fatalf("kind's answer: kind %q, why %+v, role %q, also %v", ans.Kind, ans.Why, ans.Role, ans.KindsAlsoLook)
	}
	if !strings.Contains(ans.RoleText, "approve it with approve_pr, naming that head") {
		t.Fatal("a needed kind's run isn't told to approve (#1234)")
	}

	general := startInfoAs(t, app, "s-00000000a1")
	if !slices.Equal(general.KindsAlsoLook, []string{"Database"}) || !strings.Contains(general.RoleText, "Reviewers of these kinds also look at #42, each with its own verdict: Database.") {
		t.Fatalf("general reviewer not told which kinds look: %v\n%s", general.KindsAlsoLook, general.RoleText)
	}
	if general.Kind != "" || strings.Contains(general.RoleText, "Only databases") || !strings.Contains(general.RoleText, "Every reviewer") {
		t.Fatalf("general reviewer's rules: kind %q\n%s", general.Kind, general.RoleText)
	}
}

// A kind turned off since its start was made stops its run: there is no
// text to review with.
func TestStartInfoKindGone(t *testing.T) {
	t.Parallel()
	app, _ := kindStartApp(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Kinds = nil }); err != nil {
		t.Fatal(err)
	}
	st, _, _ := app.readStart(context.Background(), "acme/app", "s-00000000e1")
	_, err := app.startInfo(connectorCtx("octo", 1), st, "account:1", "octo")
	if err == nil || !strings.Contains(err.Error(), "This run was started for the Database reviewer, which is no longer on for acme/app. Stop") {
		t.Fatalf("start_info for a kind no longer on: %v", err)
	}
}

// A needed kind's run may approve (#1234); an advice-only kind's or one no
// longer on is refused, with what to do instead. can_merge never hands a
// kind's run a head. The general reviewer's start still approves and is
// handed heads.
func TestKindCantApprove(t *testing.T) {
	t.Parallel()
	app, _ := kindStartApp(t)
	ctx := context.Background()
	if why, err := app.roleRefusal(ctx, "acme/app", "kind-reviewer-a-s-00000000e1", "", "", useApprove); err != nil || why != "" {
		t.Fatalf("needed kind's approval: %q %v", why, err)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Kinds[0].Advice = true }); err != nil {
		t.Fatal(err)
	}
	why, err := app.roleRefusal(ctx, "acme/app", "kind-reviewer-a-s-00000000e1", "", "", useApprove)
	if err != nil || why != KindCantApprove("Database", "s-00000000e1") {
		t.Fatalf("advice kind's approval: %q %v", why, err)
	}
	if !strings.Contains(why, "Send your findings with request_changes") {
		t.Fatalf("the refusal doesn't say what to do: %q", why)
	}
	if why, err := app.roleRefusal(ctx, "acme/app", "kind-reviewer-a", "s-00000000e1", "", useApprove); err != nil || why == "" {
		t.Fatalf("advice kind's start key: %q %v", why, err)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Kinds = nil }); err != nil {
		t.Fatal(err)
	}
	if why, err := app.roleRefusal(ctx, "acme/app", "kind-reviewer-a-s-00000000e1", "", "", useApprove); err != nil || why != KindGoneCantApprove("Database", "acme/app") {
		t.Fatalf("a kind no longer on: %q %v", why, err)
	}
	if why, err := app.roleRefusal(ctx, "acme/app", "reviewer-a-s-00000000a1", "", "", useApprove); err != nil || why != "" {
		t.Fatalf("general reviewer refused: %q %v", why, err)
	}
	if _, ok := app.reviewerStart(ctx, "acme/app", "s-00000000e1"); ok {
		t.Fatal("a kind's run counts as a reviewer run for hand-outs")
	}
	if _, ok := app.reviewerStart(ctx, "acme/app", "s-00000000a1"); !ok {
		t.Fatal("the general reviewer's run isn't a reviewer run")
	}
}

// The dispatcher's facts for kinds come from reads already made: each
// waiting head's files and labels, whole only when the router read them
// and the host can't have cut them short; settings that can't be read give
// no kinds, so no reviewer of a kind starts.
func TestKindFacts(t *testing.T) {
	t.Parallel()
	many := make([]string, dispatch.HostFileCap)
	for i := range many {
		many[i] = "f" + strconv.Itoa(i)
	}
	waiting := []dispatch.PRHead{{PR: 1}, {PR: 2}, {PR: 3}}
	kindChanges(waiting, []route.InFlight{{PR: 1, Paths: []string{"db/x.sql"}}, {PR: 3, Paths: many}, {Paths: []string{"claimed.go"}}},
		[]codehost.Change{{Number: 1, Labels: []string{"database"}}, {Number: 2}})
	if c := waiting[0].Changes; c == nil || !c.Whole || !slices.Equal(c.Files, []string{"db/x.sql"}) || !slices.Equal(c.Labels, []string{"database"}) {
		t.Fatalf("#1: %+v", c)
	}
	if c := waiting[1].Changes; c == nil || c.Whole {
		t.Fatalf("#2, files not read, is whole: %+v", c)
	}
	if c := waiting[2].Changes; c == nil || c.Whole {
		t.Fatal("#3, as many files as a host lists, is whole")
	}
	db := []reviewkinds.Kind{{Name: "Database", Files: []string{"**/*.sql"}, Text: "t", Size: reviewkinds.SizeStandard}}
	sec := []reviewkinds.Kind{{Name: "Security", Files: []string{"auth/**"}, Text: "t", Size: reviewkinds.SizeStandard}}
	if got := kindsInForce(nil, nil, db, sec); len(got) != 2 {
		t.Fatalf("server and repository kinds: %+v", got)
	}
	if got := kindsInForce(nil, errors.New("down"), db, sec); got != nil {
		t.Fatalf("unread settings gave kinds: %+v", got)
	}
}

// A Try the app start (docs/design/kinds/tryit.md) gets its own text: start
// the pull request's exact commit with the Start it steps of docs/qa.md from
// the default branch. Advice only, it gets no approval key and isn't told
// to approve; needed, it gets one and approves as every needed kind does
// (#1524).
func TestStartInfoTryIt(t *testing.T) {
	t.Parallel()
	for _, needed := range []bool{false, true} {
		app, kdb := kindStartApp(t)
		st := databaseStart()
		st.ID, st.Kind = "s-00000000e2", reviewkinds.TryItName
		kdb.mu.Lock()
		kdb.starts = append(kdb.starts, st)
		kdb.mu.Unlock()
		if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) {
			s.Kinds = append(s.Kinds, reviewkinds.Kind{Name: reviewkinds.TryItName, Files: []string{reviewkinds.EveryPull}, Text: "Use the flows.", Size: reviewkinds.SizeStandard, Advice: !needed})
		}); err != nil {
			t.Fatal(err)
		}
		ans := startInfoAs(t, app, "s-00000000e2")
		for _, want := range []string{"You are the Try the app reviewer agent for acme/app", "Use the flows.", "`docs/qa.md` on acme/app's default branch, never from the pull request", "Check out exactly why.head"} {
			if !strings.Contains(ans.RoleText, want) {
				t.Errorf("needed %v: Try the app text doesn't say %q:\n%s", needed, want, ans.RoleText)
			}
		}
		// This server makes no keys: a needed kind's start says why it got
		// none (it asked for one), an advice only one's asks for none.
		keyed := ans.ApprovalKey != "" || ans.ApprovalKeyMissing != ""
		if ans.Kind != reviewkinds.TryItName || keyed != needed || strings.Contains(ans.RoleText, "approve it with approve_pr") != needed {
			t.Errorf("needed %v: kind %q, key asked %v, told to approve %v", needed, ans.Kind, keyed, strings.Contains(ans.RoleText, "approve it with approve_pr"))
		}
	}
}
