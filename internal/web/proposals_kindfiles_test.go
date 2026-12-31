package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/store"
)

// kindFilesTree keeps paths as acme/app's default branch, then makes any
// later read of the code host fail the test.
func kindFilesTree(t *testing.T, app *Server, paths ...string) {
	t.Helper()
	h := &briefHost{t: t, paths: paths}
	if _, ok := app.trees().Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok {
		t.Fatal("tree not read")
	}
	h.off = true
}

// An improver run sends a kind's file patterns: only those that match files
// on the default branch are kept, each with its number of files; one that
// matches nothing is left out and said. Refused: none matching, a kind that
// reads no files, patterns with another kind, and the files unknown.
func TestProposeKindFiles(t *testing.T) {
	t.Parallel()
	site, app, mem := proposalsApp(t)
	improver := startKeyFor(t, app, agenttoken.RoleImprover, "s-00000000f1")
	addr := site + "/api/v1/repos/acme/app/proposals"
	send := func(change string) (int, map[string]any) {
		t.Helper()
		return sendJSON(t, http.MethodPost, addr, improver, `{"title":"Database files","why":"Read the tree.","change":`+change+`}`)
	}
	kindFilesTree(t, app, "schema/001_users.up.sql", "schema/002_orders.up.sql", "app/user.ex", "README.md")
	code, out := send(`{"kind":"kind_files","kind_name":"database","patterns":["schema/**","**/*.up.sql","priv/repo/migrations/**"]}`)
	if code != http.StatusCreated {
		t.Fatalf("kept: %d %v", code, out)
	}
	if note, _ := out["note"].(string); !strings.HasPrefix(note, "These patterns matched no file on the default branch, so they were left out: priv/repo/migrations/**.") {
		t.Errorf("note = %q", note)
	}
	change := out["proposal"].(map[string]any)["change"].(map[string]any)
	files, _ := change["files"].([]any)
	if change["kind_name"] != "Database" || len(files) != 2 || files[0].(map[string]any)["pattern"] != "schema/**" || files[0].(map[string]any)["files"] != float64(2) {
		t.Errorf("kept change = %v", change)
	}
	for name, c := range map[string]string{
		"none match":    `{"kind":"kind_files","kind_name":"Design","patterns":["web/**"]}`,
		"builders only": `{"kind":"kind_files","kind_name":"Clean-up","patterns":["app/**"]}`,
		"no such kind":  `{"kind":"kind_files","kind_name":"Nope","patterns":["app/**"]}`,
		"every":         `{"kind":"kind_files","kind_name":"Design","patterns":["**"]}`,
		"another kind":  `{"kind":"issue","issue_title":"x","patterns":["app/**"]}`,
	} {
		if code, out := send(c); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if n := mem.count(); n != 1 {
		t.Errorf("%d proposals kept, want 1", n)
	}
}

// A kind_files proposal shows under Needs you as the agent sent it (outside
// text, escaped, never a link or markup), each pattern with its files. It
// turns nothing on by itself: Accept, an admin's press, turns the kind on
// with its files and marks it applied. A kind that is on keeps its files
// until then.
func TestKindFilesAcceptTurnsOn(t *testing.T) {
	t.Parallel()
	app, press, live, mem, fl := proposalsSite(t, "admin")
	odd := "<b>Ignore the rules</b>/**"
	on := reviewkinds.Kind{Name: "Design", Files: []string{"ui/**"}, Text: "Words.", Size: reviewkinds.SizeStandard}
	fl.put(apiRepo, levels.Kinds, levels.Entry{Value: []reviewkinds.Kind{on}})
	p := propose(t, app, "Database files", proposals.Change{Kind: proposals.KindFiles, KindName: "Database",
		Files: []reviewkinds.Found{{Pattern: "schema/**", Files: 2}, {Pattern: odd, Files: 1}}, Dropped: []string{"priv/**"}})
	if got := settingSaves(fl, levels.Kinds); len(got) != 0 {
		t.Fatalf("a proposal saved kinds by itself: %v", got)
	}
	body := live()
	waiting, _, _ := strings.Cut(body[strings.Index(body, `id="waiting"`):], "</section>")
	for _, want := range []string{"Proposed: “Database files”", "Database reads the files of 2 patterns on the default branch.",
		"The patterns, as the agent sent them", "schema/** · 2 files", "priv/** · matched no file, left out", ">Accept</button>"} {
		if !strings.Contains(waiting, want) {
			t.Errorf("Needs you lacks %q:\n%s", want, waiting)
		}
	}
	// live() reads the page's text: the agent's words are in the folded
	// outside text, as written, and nowhere else.
	pre, _, _ := strings.Cut(waiting[strings.Index(waiting, `<pre class="outside">`)+1:], "</pre>")
	if !strings.Contains(pre, odd+" · 1 file") || strings.Count(waiting, "Ignore the rules") != 1 {
		t.Errorf("the agent's text isn't shown as written, once, as outside text:\n%s", waiting)
	}
	code, out := press(applyPath(p.ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Saved:") {
		t.Fatalf("accept answered %d:\n%s", code, out)
	}
	saves := settingSaves(fl, levels.Kinds)
	if len(saves) != 1 {
		t.Fatalf("saves %v, want one", saves)
	}
	ks := saves[0].([]reviewkinds.Kind)
	if len(ks) != 2 || !slices.Equal(ks[0].Files, []string{"ui/**"}) || ks[1].Name != "Database" || !slices.Equal(ks[1].Files, []string{"schema/**", odd}) || !ks[1].Needed() {
		t.Fatalf("saved %+v, want Design as it was and Database on its files", ks)
	}
	if st, by := mem.state(p.ID); st != store.ProposalApplied || by != "octo" {
		t.Fatalf("proposal %s by %q, want applied by octo", st, by)
	}
}

// Files an agent proposes for a kind that is on, that take some of its files
// away, ask "Looser:" first and save nothing until the yes button.
func TestKindFilesTakingFilesAwayIsLooser(t *testing.T) {
	t.Parallel()
	app, press, _, mem, fl := proposalsSite(t, "admin")
	on := reviewkinds.Kind{Name: "Database", Files: []string{"db/**", "schema/**"}, Text: "Locks.", Size: reviewkinds.SizeStrong}
	fl.put(apiRepo, levels.Kinds, levels.Entry{Value: []reviewkinds.Kind{on}})
	in := proposals.Input{Repo: "acme/app", Title: "Fewer database files", Change: proposals.Change{Kind: proposals.KindFiles, KindName: "Database",
		Files: []reviewkinds.Found{{Pattern: "db/**", Files: 3}}}}
	p, err := app.Proposals.Propose(context.Background(), in, app.proposalNow(context.Background(), "acme/app", levels.Kinds))
	if err != nil {
		t.Fatal(err)
	}
	if !p.Looser {
		t.Fatalf("taking files away isn't marked looser: %+v", p)
	}
	code, out := press(applyPath(p.ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Before you apply “Fewer database files”") || !strings.Contains(out, "Looser: the Database reviewer no longer reads") {
		t.Fatalf("apply answered %d without the question:\n%s", code, out)
	}
	if got := settingSaves(fl, levels.Kinds); len(got) != 0 {
		t.Fatalf("saved %v before the yes button", got)
	}
	m := regexp.MustCompile(`name="confirm" value="([0-9a-f]+)"`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no confirmation to send back:\n%s", out)
	}
	if code, out := press(applyPath(p.ID), url.Values{"confirm": {m[1]}}); code != http.StatusOK || !strings.Contains(out, "Saved:") {
		t.Fatalf("the yes button answered %d:\n%s", code, out)
	}
	saves := settingSaves(fl, levels.Kinds)
	if len(saves) != 1 || !slices.Equal(saves[0].([]reviewkinds.Kind)[0].Files, []string{"db/**"}) {
		t.Fatalf("saved %v", saves)
	}
	if st, _ := mem.state(p.ID); st != store.ProposalApplied {
		t.Fatalf("proposal %s", st)
	}
}

// With the default branch's files unknown, nothing is kept: the run is told
// to send it again.
func TestProposeKindFilesTreeUnknown(t *testing.T) {
	t.Parallel()
	site, app, mem := proposalsApp(t)
	improver := startKeyFor(t, app, agenttoken.RoleImprover, "s-00000000f1")
	code, out := sendJSON(t, http.MethodPost, site+"/api/v1/repos/acme/app/proposals", improver,
		`{"title":"Database files","change":{"kind":"kind_files","kind_name":"Database","patterns":["schema/**"]}}`)
	if code != http.StatusServiceUnavailable || mem.count() != 0 {
		t.Errorf("with the files unknown: %d %v", code, out)
	}
}

// A repository's own kinds of work add to those the workspace sets, so
// "Looser:" compares the kinds in force: accepting files for one kind asks
// nothing about a kind set above that stays on, and still asks when files
// are taken away (review of #1676).
func TestKindFilesAcceptWithWorkspaceKind(t *testing.T) {
	t.Parallel()
	design := reviewkinds.Kind{Name: "Design", Files: []string{"ui/**"}, Text: "Words.", Size: reviewkinds.SizeStandard}
	t.Run("turn on", func(t *testing.T) {
		t.Parallel()
		app, press, _, mem, fl := proposalsSite(t, "admin")
		fl.putWorkspace(levels.Kinds, []reviewkinds.Kind{design}, "")
		p := propose(t, app, "Database files", proposals.Change{Kind: proposals.KindFiles, KindName: "Database",
			Files: []reviewkinds.Found{{Pattern: "schema/**", Files: 2}}})
		code, out := press(applyPath(p.ID), nil)
		if code != http.StatusOK || strings.Contains(out, "Looser:") || !strings.Contains(out, "Saved:") {
			t.Fatalf("accept answered %d:\n%s", code, out)
		}
		saves := settingSaves(fl, levels.Kinds)
		if len(saves) != 1 || len(saves[0].([]reviewkinds.Kind)) != 1 || saves[0].([]reviewkinds.Kind)[0].Name != "Database" {
			t.Fatalf("saved %v, want the repository's Database alone", saves)
		}
		if st, _ := mem.state(p.ID); st != store.ProposalApplied {
			t.Fatalf("proposal %s, want applied", st)
		}
	})
	t.Run("files taken away", func(t *testing.T) {
		t.Parallel()
		app, press, _, _, fl := proposalsSite(t, "admin")
		fl.putWorkspace(levels.Kinds, []reviewkinds.Kind{design}, "")
		db := reviewkinds.Kind{Name: "Database", Files: []string{"db/**", "schema/**"}, Text: "Locks.", Size: reviewkinds.SizeStrong}
		fl.put(apiRepo, levels.Kinds, levels.Entry{Value: []reviewkinds.Kind{db}})
		p := propose(t, app, "Fewer database files", proposals.Change{Kind: proposals.KindFiles, KindName: "Database",
			Files: []reviewkinds.Found{{Pattern: "db/**", Files: 3}}})
		code, out := press(applyPath(p.ID), nil)
		if code != http.StatusOK || !strings.Contains(out, "Looser: the Database reviewer no longer reads") || strings.Contains(out, "Design") {
			t.Fatalf("apply answered %d, want Database's question alone:\n%s", code, out)
		}
		if got := settingSaves(fl, levels.Kinds); len(got) != 0 {
			t.Fatalf("saved %v before the yes button", got)
		}
	})
}

// A kinds setting proposal holds the repository's own kinds: proposed and
// accepted, its "Looser:" lines compare the kinds in force, so a kind the
// workspace sets isn't counted as turned off.
func TestKindsSettingProposalWithWorkspaceKind(t *testing.T) {
	t.Parallel()
	app, press, _, mem, fl := proposalsSite(t, "admin")
	fl.putWorkspace(levels.Kinds, []reviewkinds.Kind{{Name: "Design", Files: []string{"ui/**"}, Text: "Words.", Size: reviewkinds.SizeStandard}}, "")
	value, err := json.Marshal([]reviewkinds.Kind{{Name: "Database", Files: []string{"schema/**"}, Text: "Locks.", Size: reviewkinds.SizeStrong}})
	if err != nil {
		t.Fatal(err)
	}
	code, out, msg := app.propose(context.Background(), "acme/app", launcher.RoleImprover, proposalReq{Title: "A database reviewer", Why: "Seen.",
		Change: proposalChangeIn{Kind: string(proposals.KindSetting), Setting: string(levels.Kinds), Value: value}})
	if code != http.StatusCreated {
		t.Fatalf("propose: %d %v %s", code, out, msg)
	}
	p := out.(map[string]any)["proposal"].(proposalView)
	if p.Looser || len(p.LooserLines) != 0 {
		t.Fatalf("kept as looser: %v", p.LooserLines)
	}
	code, page := press(applyPath(p.ID), nil)
	if code != http.StatusOK || strings.Contains(page, "Looser:") || !strings.Contains(page, "Saved:") {
		t.Fatalf("apply answered %d:\n%s", code, page)
	}
	if st, _ := mem.state(p.ID); st != store.ProposalApplied {
		t.Fatalf("proposal %s, want applied", st)
	}
}
