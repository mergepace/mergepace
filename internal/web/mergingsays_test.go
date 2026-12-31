package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// What stands in the way of a value, said on its row and in its panel
// (mergingSays, workSays): the old Rules page said it.

func (p *panelSite) rulesAre(rules mergerule.Policy) {
	p.t.Helper()
	p.hl.set(&p.hl.repo, levelsRepo, levels.Merge, levels.Entry{Value: rules})
	p.app.LevelsChanged()
}

// approve makes logins the accounts that can approve, as a page has read them.
func (p *panelSite) approve(logins ...string) {
	p.t.Helper()
	p.app.approversFn = func(context.Context, string, string) ([]string, error) { return logins, nil }
	if _, ok := p.app.approversForRules(p.t.Context(), "acme/app", nil); !ok {
		p.t.Fatal("who can approve can't be read")
	}
}

// While the code host refuses the check, the row and the panel say so and
// what to do, and requiring it isn't offered: it would hold every merge.
func TestEnforceSaysTheCheckIsRefused(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	lacks(t, knowledgeRow(mergingOf(t, p.c, p.srv.URL, "?refreshed=1"), "enforce"), "refuses Mergepace's check")
	p.h.mu.Lock()
	p.h.refuse = true
	p.h.mu.Unlock()
	if wait := p.app.runCheck(t.Context(), "acme/app", 42, 0); wait != checkOffFor {
		t.Fatalf("the check wasn't refused: %v", wait)
	}
	const says = "refuses Mergepace's check here. In the app's settings on GitHub, give it Checks: Read and write"
	has(t, knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), "enforce"), says, "Needs fixing")
	panel := p.open("enforce")
	has(t, panel, says, `#setup-`+setupcheck.KeyPostCheck)
	lacks(t, panel, "Require Mergepace's check", "New branch ruleset")
}

func TestEnforceSaysItOnlyWatches(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	const says = "Mergepace is only watching: this check holds no merge"
	lacks(t, p.open("enforce"), says)
	p.save("who", url.Values{"mode": {"watch_only"}})
	has(t, p.open("enforce"), says)
}

// A rule nobody can meet is marked on its row and in its panel, with the way
// to fix it, and not once somebody can.
func TestRulesNobodyCanMeet(t *testing.T) {
	t.Parallel()
	people, _ := mergerule.Preset("people_approve")
	two, _ := mergerule.Preset("only_docs")
	for i := range two.Rules {
		if two.Rules[i].Name == mergerule.LineRisky || two.Rules[i].Name == mergerule.LineAlerts {
			two.Rules[i].Then = mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}
		}
	}
	const row, add = "Can't be met now", `href="/r/acme/app/agents?open=addagent"`
	for id, c := range map[string]struct {
		rules    mergerule.Policy
		why, fix string
	}{
		"level":   {people, "It can't be met now: it needs a person", add},
		"folders": {ownFolderRules(t), "It can't be met now: it needs a person", `href="/r/acme/app/merging/rules">Fix it</a>`},
		"risky":   {two, "your agents can give 1 review that counts here. With 2, these changes wait for a person.", add},
	} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			p.rulesAre(c.rules)
			p.approve("octo")
			has(t, knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), id), row)
			has(t, p.open(id), c.why, c.fix)

			ok := newPanelSite(t)
			if id == "risky" {
				ok.save("z_trusted", url.Values{"reviewers": {"review-bot[bot]"}})
			}
			ok.rulesAre(c.rules)
			ok.approve("octo", "dana", "sam")
			lacks(t, knowledgeRow(mergingOf(t, ok.c, ok.srv.URL, ""), id), row)
			lacks(t, ok.open(id), "It can't be met now")
		})
	}
}

// Who can approve is known to the code host alone: the page shows at once and
// asks again, and then the mark is there.
func TestCantBeMetComesBehindThePage(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	people, _ := mergerule.Preset("people_approve")
	p.rulesAre(people)
	p.app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }
	first := mergingOf(t, p.c, p.srv.URL, "")
	has(t, first, `hx-get="/r/acme/app/merging?refreshed=1"`)
	lacks(t, knowledgeRow(first, "level"), "Can't be met now")
	has(t, knowledgeRow(mergingOf(t, p.c, p.srv.URL, "?refreshed=1"), "level"), "Can't be met now")
}

// A rule with a pattern that can't be read lets nothing merge: its row says
// so, and its panel leads to that very line.
func TestUnreadableRuleIsMarked(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	own := ownFolderRules(t)
	own.Rules[len(own.Rules)-1].When.Touches = []string{"billing/[a"}
	p.rulesAre(own)
	has(t, knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), "folders"), "A rule can't be read")
	has(t, p.open("folders"), "This can't be read: billing/[a", "/merging/rules#line-")
}

// With one account that can approve, How careful and Risky files say so and
// lead to adding another; with a second reviewer, Risky files says 2 can.
func TestOneApproverIsSaid(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.rulesAre(riskyReviewerRules())
	p.approve("octo")
	const add = `href="/r/acme/app/agents?open=addagent"`
	has(t, p.open("level"), noApproversText(""), add)
	has(t, p.open("risky"), riskyOneNote, add)
	p.save("z_trusted", url.Values{"reviewers": {"review-bot[bot]"}})
	panel := p.open("risky")
	has(t, panel, riskyTwoNote, `value="reviewer:2"`)
	lacks(t, panel, riskyOneNote)
}

// Setup's line about conflicts leads to the panel that turns them on or off.
func TestSetupLeadsToTheConflictPanel(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	const to = "/r/acme/app/merging?open=conflict"
	_, setup := get(t, p.c, p.srv.URL+"/settings?repo=acme/app&open=setup")
	has(t, setup, `href="`+to+`"`)
	page := mergingOf(t, p.c, p.srv.URL, "?open=conflict")
	has(t, page, `data-panel="conflict"`, `name="conflicts" value="on"`, `name="branch_updates" value="on"`, "Each fix by a builder is one more start.", "write access to contents")
}

// The calls to the code host this hour are in the Report's Tokens panel, with
// the reset in the person's own time.
func TestCallsAreInTheReport(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Router.Src = useSource{Source: p.app.Router.Src, use: github.HourUse{Calls: map[string]int{"page": 10}, Limit: 5000, Remaining: 4990, Reset: time.Now().Add(30 * time.Minute)}}
	_, page := get(t, p.c, p.srv.URL+"/r/acme/app/report?open=rp5")
	has(t, page, "This hour, for all your repositories on this GitHub account: 10 calls, against a limit of 5,000 an hour; 4,990 left until <time datetime=")
}

func TestSpeedSaysWhyTrainsArePaused(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	mem := &pauseTrains{memTrains: &memTrains{next: 1}, pause: &store.MergeTrainPause{Number: 1, Checks: []string{"cla"}}}
	p.app.train().store = mem
	p.save("z_train", url.Values{"merge.train": {config.TrainAuto}})
	has(t, knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), "speed"), "Testing changes together is paused")
	for _, id := range []string{"speed", "z_train"} {
		has(t, p.open(id), "Testing changes together is paused. ", "cla")
	}
	mem.mu.Lock()
	mem.pause = nil
	mem.mu.Unlock()
	lacks(t, p.open("speed"), "is paused")
}

// A re-run the code host refused waits for a permission: said while the
// setting is on, and gone once a re-run went through.
func TestFlakySaysItWaitsForAPermission(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Setup = &setupcheck.Runner{Now: time.Now}
	p.app.RerunRefused(t.Context(), "acme/app", true, p.app.Now())
	lacks(t, p.open("flaky"), "waits for a permission")
	p.save("flaky", url.Values{"ci.rerun_failed_on_main": {"on"}})
	has(t, knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), "flaky"), "It waits for a permission")
	has(t, p.open("flaky"), "The app needs Actions: Read and write.", `>See how to grant it</a>`)
	p.app.RerunRefused(t.Context(), "acme/app", false, p.app.Now().Add(time.Minute))
	lacks(t, p.open("flaky"), "waits for a permission")
}

// Smaller things the old page said beside a value.
func TestPanelsSayWhatTheirValueDependsOn(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{{Key: setupcheck.KeyTaskLabel, State: setupcheck.Done,
		Label: p.app.Config.Tasks.Label, Question: p.app.Config.Tasks.QuestionLabel, QuestionExists: setupcheck.No}}}
	p.hl.setWorkspace(levels.OneAtATime, levels.Entry{Value: []string{"go.sum"}, Lock: levels.Stricter})
	p.app.LevelsChanged()
	for id, want := range map[string]string{
		"z_det":    "This server already counts branches starting with",
		"z_bn":     "An example: ",
		"eng":      "This server has no database, so what is saved lasts until it restarts.",
		"issues":   "The label for questions, ",
		"z_labels": "Work never goes to a weaker agent than it asks for.",
		"z_one":    "Always on this list: go.sum (from ",
	} {
		has(t, p.open(id), want)
	}
	settleBackground(t, p.app)
	p.app.SettingsKept = true
	lacks(t, p.open("eng"), "This server has no database")
	p.save("issues", url.Values{"sources.github": {"off"}})
	has(t, p.open("z_ptasks"), "Mergepace can write them only as GitHub issues.")
	if code, _, _ := p.hx(http.MethodGet, "/r/acme/app/panel/errors", nil); code != http.StatusOK || !strings.Contains(p.open("errors"), "Errors your tool sends are counted here") {
		t.Error("Errors from your app doesn't say what it would have made")
	}
}

// Failing tests stop every merge under this server's minimum, whatever the
// repository's own rules say: the panel says it is fixed there, and only then.
func TestFoldersSayWhatTheServerFixes(t *testing.T) {
	t.Parallel()
	for _, lock := range []string{config.LockStricter, config.LockOpen} {
		p := newPanelSite(t)
		p.app.Config.Lock.Merge = config.MergeLock{Mode: lock}
		own := ownFolderRules(t)
		own.Rules = own.Rules[1:] // without the tests line
		p.rulesAre(own)
		text := panelText(p.open("folders"))
		fixed := "Tests fail or haven't run Fixed on this server."
		if got, want := strings.Contains(text, fixed), lock == config.LockStricter; got != want {
			t.Errorf("lock %s: says it is fixed %v, want %v:\n%s", lock, got, want, text)
		}
	}
}

// When the repository, or the list Mergepace saved, can't be read, Risky files
// says that what it shows may be old, or not all.
func TestRiskySaysWhenFoundFilesCantBeRead(t *testing.T) {
	t.Parallel()
	open := func(site, query string) string {
		_, _, body := panelHX(t, noFollow(), site, http.MethodGet, "/r/acme/app/panel/risky"+query, nil)
		return body
	}
	const cant = "can't be read just now"
	fake := &pickerFake{head: "c1", paths: foundPaths}
	site, _, now := pickerSite(t, fake)
	body := open(site, "?live=1")
	has(t, body, "db/migrate/")
	lacks(t, body, cant, "live=1")
	fake.mu.Lock()
	fake.fail = true
	fake.mu.Unlock()
	*now = now.Add(48 * time.Hour)
	body = open(site, "") // from what is kept, and it asks again behind
	has(t, body, "db/migrate/", "/r/acme/app/panel/risky?live=1")
	has(t, open(site, "?live=1"), "db/migrate/", "Your repository can't be read just now, so this is what was found on 8 Nov 2026.")

	site, _, _ = pickerSite(t, &pickerFake{head: "c1", paths: foundPaths, fail: true})
	has(t, open(site, "?live=1"), "Your repository can't be read just now, so only the list above is used.")

	site, app, _ := pickerSite(t, &pickerFake{head: "c1", paths: foundPaths})
	app.pickers.own.Saved = func() codehost.FoundStore { return failingFound{} }
	has(t, open(site, "?live=1"), "The list Mergepace saved can't be read just now, so more files than shown may count as risky.")
}

// Reviewers you trust names who reviewed here lately, to pick from, and leaves
// out the ones already trusted.
func TestTrustedReviewersNamesRecentOnes(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	lacks(t, p.open("z_trusted"), "Reviewed here in the last 30 days")
	for login, ago := range map[string]time.Duration{"review-bot[bot]": time.Hour, "old-bot[bot]": 31 * 24 * time.Hour} {
		p.app.Events.Add(events.Event{At: p.app.Now().Add(-ago), Repo: "acme/app", Kind: events.Review, PR: 8, Agent: login, Detail: "approved bbb111222233"})
	}
	has(t, p.open("z_trusted"), "Reviewed here in the last 30 days: review-bot[bot].")
	p.save("z_trusted", url.Values{"reviewers": {"review-bot[bot]"}})
	lacks(t, p.open("z_trusted"), "Reviewed here in the last 30 days")
}
