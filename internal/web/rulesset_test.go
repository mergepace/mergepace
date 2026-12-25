package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// #2302: the Labels row names the label the repository is missing and
// gives one way on: Setup for the task label, the code host for the
// question label; nothing to do when both are there.
func TestLabelsRow(t *testing.T) {
	t.Parallel()

	const task, question = "agent-ready", "needs-answer"
	setupPage := "/r/acme/app/setup#setup-" + setupcheck.KeyTaskLabel
	onHost := "Open on " + hostName + " ↗"
	for _, c := range []struct {
		name     string
		labels   []string
		admin    bool
		setup    *fakeSetup
		says     string // in the text
		link     string
		href     string // "" with a link: the code host's labels page
		notSays  string
		labelsRd int // reads of the label list
	}{
		{name: "both there", labels: []string{"Agent-Ready", question, "bug"}, admin: true,
			notSays: "missing", labelsRd: 1},
		{name: "task label missing", labels: []string{question}, admin: true,
			says: "The task label “agent-ready” is missing on " + hostName + ".", link: "Create the task label on Setup", href: setupPage, labelsRd: 1},
		{name: "question label missing", labels: []string{task}, admin: true,
			says: "The question label “needs-answer” is missing on " + hostName + ": add it there.", link: onHost, labelsRd: 1},
		{name: "both missing", labels: nil, admin: true,
			says: "Both are missing on " + hostName + ".", link: "Create the task label on Setup", href: setupPage, labelsRd: 1},
		{name: "not an admin: from Setup", labels: []string{task, question},
			setup: problemRow(setupcheck.ProblemNoTaskLabel, task, question, setupcheck.Yes),
			says:  "The task label “agent-ready” is missing", link: "Create the task label on Setup", href: setupPage},
		{name: "not an admin: question label missing", labels: []string{task, question},
			setup: taskRow(setupcheck.Done, question, setupcheck.No),
			says:  "The question label “needs-answer” is missing on " + hostName + ": ask an admin of the repository to add it there."},
		{name: "not an admin: both there", labels: nil,
			setup: taskRow(setupcheck.Done, question, setupcheck.Yes), notSays: "missing"},
		{name: "not an admin: label there, no issues", labels: nil,
			setup: problemRow(setupcheck.ProblemNoLabelledIssues, task, question, setupcheck.Yes), notSays: "missing"},
		{name: "not an admin: task label not known, nothing labelled", labels: nil,
			setup: problemRow(setupcheck.ProblemTaskLabelNotKnown, task, question, setupcheck.Yes),
			says:  "add any that are missing on " + hostName + ".", link: onHost},
		// #2367: an answer about the task label before it was renamed
		// (or from a row saved before rows named it) is not known.
		{name: "not an admin: task label renamed", labels: nil,
			setup: problemRow(setupcheck.ProblemNoLabelledIssues, "old-ready", question, setupcheck.Yes),
			says:  "add any that are missing on " + hostName + ".", link: onHost},
		{name: "not an admin: renamed, done before", labels: nil,
			setup: &fakeSetup{ok: true, rows: []setupcheck.Row{{Key: setupcheck.KeyTaskLabel, State: setupcheck.Done, Label: "old-ready", Question: question, QuestionExists: setupcheck.Yes}}},
			says:  "add any that are missing on " + hostName + ".", link: onHost},
		{name: "not an admin: renamed, missing before", labels: nil,
			setup: problemRow(setupcheck.ProblemNoTaskLabel, "old-ready", question, setupcheck.Yes),
			says:  "add any that are missing on " + hostName + ".", link: onHost, notSays: "task label “agent-ready” is missing"},
		{name: "not an admin: row names no label", labels: nil,
			setup: &fakeSetup{ok: true, rows: []setupcheck.Row{{Key: setupcheck.KeyTaskLabel, State: setupcheck.Done, Question: question, QuestionExists: setupcheck.Yes}}},
			says:  "add any that are missing on " + hostName + ".", link: onHost},
		{name: "not an admin: both missing", labels: []string{task, question},
			setup: problemRow(setupcheck.ProblemNoTaskLabel, task, question, setupcheck.No),
			says:  "Both are missing on " + hostName + ".", link: "Create the task label on Setup", href: setupPage},
		{name: "not an admin: question label not read", labels: nil,
			setup: taskRow(setupcheck.Done, question, setupcheck.NotRead),
			says:  "add any that are missing on " + hostName + ".", link: onHost},
		{name: "not an admin: another question label read", labels: nil,
			setup: taskRow(setupcheck.Done, "old-label", setupcheck.Yes),
			says:  "add any that are missing on " + hostName + ".", link: onHost},
		{name: "not an admin: task label not read", labels: nil,
			setup: taskRow(setupcheck.Unknown, question, setupcheck.Yes),
			says:  "add any that are missing on " + hostName + ".", link: onHost},
		{name: "not known", labels: []string{task, question},
			says: "add any that are missing on " + hostName + ".", link: onHost},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fake := &pickerFake{head: "c1", labels: c.labels}
			_, app, _ := pickerSite(t, fake)
			if c.setup != nil {
				app.Setup = c.setup
			}
			r := app.labelsRow(context.Background(), "acme/app", task, question, c.admin)
			if !strings.HasPrefix(r.Text, "“agent-ready” for tasks, “needs-answer” for questions.") ||
				!strings.Contains(r.Text, c.says) || (c.notSays != "" && strings.Contains(r.Text, c.notSays)) {
				t.Errorf("text %q", r.Text)
			}
			href := c.href
			if c.link != "" && href == "" {
				href = app.webBase() + "/acme/app/labels"
			}
			if r.Link != c.link || r.Href != href {
				t.Errorf("link %q %q, want %q %q", r.Link, r.Href, c.link, href)
			}
			if _, _, _, n := fake.counts(); n != c.labelsRd {
				t.Errorf("labels read %d times, want %d", n, c.labelsRd)
			}
		})
	}
}

// taskRow is the Setup checks' task label row in state st, with the
// question label's answer.
func taskRow(st setupcheck.State, question string, exists setupcheck.Check) *fakeSetup {
	return &fakeSetup{ok: true, rows: []setupcheck.Row{{Key: setupcheck.KeyTaskLabel, State: st, Label: "agent-ready", Question: question, QuestionExists: exists}}}
}

// problemRow is the Setup checks' task label row as a problem card named
// problem, about the task label label, with the question label's answer.
func problemRow(problem, label, question string, exists setupcheck.Check) *fakeSetup {
	return &fakeSetup{ok: true, rows: []setupcheck.Row{{Key: setupcheck.KeyTaskLabel, State: setupcheck.Problem, Problem: problem,
		Label: label, Question: question, QuestionExists: exists}}}
}

// slowLabels is pickerFake whose label list doesn't come back until the
// test ends: a code host too slow for the Rules page.
type slowLabels struct {
	*pickerFake
	done chan struct{}
}

func (f slowLabels) ListLabels(ctx context.Context, owner, name string) ([]string, error) {
	<-f.done
	return f.pickerFake.ListLabels(ctx, owner, name)
}

// #2318: a slow label list doesn't hold the Rules page: past the wait the
// Labels row says it doesn't know, and the wait is short.
func TestLabelsRowSlowHost(t *testing.T) {
	t.Parallel()

	if labelsWaitDefault > 2*time.Second {
		t.Errorf("the Rules page waits %v for labels", labelsWaitDefault)
	}
	fake := slowLabels{&pickerFake{head: "c1"}, make(chan struct{})}
	defer close(fake.done)
	_, app, _ := pickerSite(t, fake.pickerFake)
	app.pickerHost = fake
	app.labelsWait = noWait
	r := app.labelsRow(context.Background(), "acme/app", "agent-ready", "needs-answer", true)
	if !strings.Contains(r.Text, "add any that are missing on "+hostName+".") || r.Href != app.webBase()+"/acme/app/labels" {
		t.Errorf("row %+v", r)
	}
}

// #2318: the repository and labels links come from the code host adapter,
// so they're right on a GitHub Enterprise server.
func TestHostLinksOnEnterprise(t *testing.T) {
	t.Parallel()

	key := testAppKey(t)
	fake := &pickerFake{head: "c1", labels: []string{"agent-ready"}}
	_, app, _ := pickerSite(t, fake)
	app.App = ghapp.New(1, key, "https://ghe.example.com/api/v3")
	if got := app.repoURL("acme/app"); got != "https://ghe.example.com/acme/app" {
		t.Errorf("repository link %q", got)
	}
	r := app.labelsRow(context.Background(), "acme/app", "agent-ready", "needs-answer", true)
	if r.Href != "https://ghe.example.com/acme/app/labels" {
		t.Errorf("labels link %q", r.Href)
	}
}

// #2927: with script, saving the budget answers with "Set for you" read after
// the save, so the row's label says the new number at once.
func TestBudgetSaveAnswersWithNewLabel(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	v := url.Values{"repo": {"acme/app"}, "action": {setBudget}, "daily_starts": {"12"}, "v": {setVersion(app.Settings.Config("acme/app"))}}
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app/settings", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	req.Header.Set("HX-Request", "true")
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	body := string(b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want the block itself (no redirect)\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "Saved.") || !strings.Contains(body, "12 agent starts a day") || strings.Contains(body, "24 agent starts a day") {
		t.Fatalf("label not the new number:\n%s", body)
	}
}

// #2859: "Raise the limit" on the Overview, and the Rules page's controls,
// save from the agents at once in force through the levels (a project
// sets 2), not the server's number: the version the Overview sends
// (limitVersion of usageNow) is the one the save compares with. While the
// levels can't be read, nothing is saved: 503, again in a minute (the
// settings check refuses first; usageBase's own refusal backs it up).
func TestRaiseLimitReadsTheLevels(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	if app.Settings.Base.Pace.MaxAgents == 2 {
		t.Fatal("the server's most agents is already 2: the test can't tell them apart")
	}
	fl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 2}})
	app.LevelsChanged()
	ctx := context.Background()
	shown := func() (config.Config, int) {
		t.Helper()
		cfg, rev, ok := app.usageNow(ctx, "acme/app")
		if !ok {
			t.Fatal("the settings in force can't be told")
		}
		return cfg, rev
	}
	cfg, rev := shown()
	if cfg.Pace.MaxAgents != 2 {
		t.Fatalf("in force: %d agents, want the project's 2", cfg.Pace.MaxAgents)
	}
	if _, b := get(t, noFollow(), site.URL+"/r/acme/app/rules"); !strings.Contains(b, "<p>2 at once · ") {
		t.Fatalf("the Rules page doesn't show the project's 2 agents at once:\n%s", b)
	}
	raise := func(action, field, value, v string) (*http.Response, string) {
		return sendForm(t, noFollow(), site.URL, url.Values{"repo": {"acme/app"}, "action": {action}, field: {value}, "v": {v}, "confirm": {"1"}})
	}
	if resp, b := raise(setAgents, "max_agents", "3", limitVersion(setAgents, cfg, rev)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("raise the most agents from 2 to 3: %d\n%s", resp.StatusCode, b)
	}
	if got, ok := heldWritten(fl)[levels.Agents].(levels.AgentRange); !ok || got.Most != 3 || got.Fewest != 1 {
		t.Fatalf("agents at the repository's level: %+v, want 1 to 3", heldWritten(fl)[levels.Agents])
	}
	app.LevelsChanged()
	cfg, rev = shown()
	if resp, b := raise(setReviewers, "review_parallel", strconv.Itoa(rev+1), limitVersion(setReviewers, cfg, rev)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("raise reviewers at once: %d\n%s", resp.StatusCode, b)
	}

	saves := len(fl.savesMade())
	fl.setFail(true)
	app.LevelsChanged()
	resp, b := raise(setAgents, "max_agents", "4", limitVersion(setAgents, cfg, rev))
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(b, "again in a minute.") || len(fl.savesMade()) != saves {
		t.Fatalf("levels unreadable: %d, %d saves (want %d)\n%s", resp.StatusCode, len(fl.savesMade()), saves, b)
	}
}

// #3037: "Fewest agents at once" is a stepper in "Set for you", saved at
// once like the most; it can't go above the most, and the most can't go
// below it.
func TestSetForYouFewestAgents(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	most := routerCfg(t, app.Router, "acme/app").Pace.MaxAgents

	// Up to 3 (not looser: no confirmation): saved.
	if resp, body := sendSet(t, c, site.URL, app, setFewest, "min_agents", "3", false); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("raise the fewest: %d\n%s", resp.StatusCode, body)
	}
	if got := routerCfg(t, app.Router, "acme/app").Pace.MinAgents; got != 3 {
		t.Fatalf("fewest agents %d, want 3", got)
	}
	// The same again saves nothing.
	if resp, _ := sendSet(t, c, site.URL, app, setFewest, "min_agents", "3", false); resp.Header.Get("Location") != "/r/acme/app/rules?saved=set&unchanged=1#set-for-you" {
		t.Fatalf("same value: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Above the most: refused, nothing saved, saying what to do.
	if resp, body := sendSet(t, c, site.URL, app, setFewest, "min_agents", strconv.Itoa(most+1), false); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "Fewest agents at once can&#39;t be above the most") {
		t.Fatalf("above the most: %d\n%s", resp.StatusCode, body)
	}
	// Out of range.
	if resp, body := sendSet(t, c, site.URL, app, setFewest, "min_agents", "0", false); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Fewest agents at once must be from 1 to") {
		t.Fatalf("zero: %d\n%s", resp.StatusCode, body)
	}
	// The most can't go below the fewest.
	if resp, body := sendSet(t, c, site.URL, app, setAgents, "max_agents", "2", false); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "Most agents at once can&#39;t be below the fewest (3).") {
		t.Fatalf("most below the fewest: %d\n%s", resp.StatusCode, body)
	}
	if got := routerCfg(t, app.Router, "acme/app").Pace.MinAgents; got != 3 {
		t.Fatalf("fewest agents %d after refusals, want 3", got)
	}
}

// The Rules page's one-line card names the Agents choice as the page does
// and its button opens it (#3271, #3135).
func TestReviewersLinkNamesHowMuchAgentsMayDo(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/rules")
	if !strings.Contains(body, `<a class="button secondary" href="/r/acme/app/team#how-much">Change on Team</a>`) || !strings.Contains(body, "<h3 id=\"how-much-title\">How much agents may do</h3>") ||
		strings.Contains(body, "How much can agents use?") || strings.Contains(body, "tasks a day") {
		t.Errorf("the reviewers link is wrong:\n%s", body)
	}
}

// foundLevelsSite is pickerSite with found entries and settings at levels
// read from a fakeLevels (levelsSite), so levels above acme/app can lock
// or floor its found files turned off.
func foundLevelsSite(t *testing.T) (string, *Server, *fakeLevels) {
	t.Helper()
	site, app, _ := pickerSite(t, &pickerFake{head: "c1", paths: foundPaths})
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	return site, app, fl
}

// ownFoundOff is the repository level's own risky_found_off.
func ownFoundOff(fl *fakeLevels) []string {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.repo == nil {
		return nil
	}
	v, _ := fl.repo.Level.Settings[levels.RiskyFoundOff].Value.([]string)
	return v
}

// #1199: with risky_found_off locked above the repository, the found
// entries show the lock's marker, not "Don't treat as risky", and a post
// of it (or of "Treat as risky again") is refused with 403, nothing saved.
func TestRulesFoundOffLockedAbove(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name  string
		above func(fl *fakeLevels)
		place string
	}{
		{"organization", func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.RiskyFoundOff, levels.Entry{Value: []string{}, Lock: levels.Locked})
		}, "organization acme"},
		{"set by the workspace", func(fl *fakeLevels) {
			fl.setWorkspace(levels.RiskyFoundOff, levels.Entry{Value: []string{}, Lock: levels.Locked})
		}, "organization acme"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			site, app, fl := foundLevelsSite(t)
			c.above(fl)
			app.LevelsChanged()
			_, page := get(t, noFollow(), site+"/r/acme/app/rules")
			page = strings.ReplaceAll(page, "&#39;", "'")
			if strings.Contains(page, `value="found_off"`) || !strings.Contains(found(page), "🔒 Locked by "+c.place) {
				t.Fatalf("page offers the button or lacks the marker:\n%s", found(page))
			}
			resp, body := sendFound(t, site, setFoundOff, "db/migrate/**", foundVersion(nil), true)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(strings.ReplaceAll(body, "&#39;", "'"), "is locked by "+c.place+", so this repository can't change it.") {
				t.Fatalf("off: %d\n%s", resp.StatusCode, body)
			}
			if resp, _ := sendFound(t, site, setFoundOn, "db/migrate/**", foundVersion(nil), false); resp.StatusCode != http.StatusForbidden {
				t.Fatalf("on: %d", resp.StatusCode)
			}
			if got := ownFoundOff(fl); len(got) != 0 || len(fl.savesMade()) != 0 {
				t.Fatalf("saved %v (%d saves)", got, len(fl.savesMade()))
			}
			if st, _ := app.Settings.Get("acme/app"); len(st.RiskyFoundOff) != 0 {
				t.Fatalf("row saved %v", st.RiskyFoundOff)
			}
		})
	}
}

// #1199: under "only stricter" from the organization, turning off an
// entry it treats as risky is refused (no button for it, 403 on a post)
// while one it turns off itself may be; turning one back on saves.
func TestRulesFoundOffOnlyStricterAbove(t *testing.T) {
	t.Parallel()

	site, app, fl := foundLevelsSite(t)
	fl.set(&fl.org, levelsOrg, levels.RiskyFoundOff, levels.Entry{Value: []string{"Gemfile"}, Lock: levels.Stricter})
	app.LevelsChanged()
	_, page := get(t, noFollow(), site+"/r/acme/app/rules")
	page = strings.ReplaceAll(page, "&#39;", "'")
	if strings.Contains(page, `aria-label="Don't treat db/migrate/** as risky"`) || !strings.Contains(page, `aria-label="Don't treat Gemfile as risky"`) ||
		!strings.Contains(found(page), "Only stricter from organization acme") {
		t.Fatalf("buttons under the floor:\n%s", found(page))
	}
	resp, body := sendFound(t, site, setFoundOff, "db/migrate/**", foundVersion(nil), true)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(strings.ReplaceAll(body, "&#39;", "'"), "Only stricter from organization acme") {
		t.Fatalf("looser off: %d\n%s", resp.StatusCode, body)
	}
	if got := ownFoundOff(fl); len(got) != 0 {
		t.Fatalf("saved %v", got)
	}
	// One the organization turns off itself is no looser: it saves.
	if resp, _ := sendFound(t, site, setFoundOff, "Gemfile", foundVersion(nil), true); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("allowed off: %d", resp.StatusCode)
	}
	if got := ownFoundOff(fl); strings.Join(got, ",") != "Gemfile" {
		t.Fatalf("saved %v, want Gemfile", got)
	}
	// Back on is stricter: it saves at once.
	if resp, _ := sendFound(t, site, setFoundOn, "Gemfile", foundVersion([]string{"Gemfile"}), false); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("on: %d", resp.StatusCode)
	}
	if got := ownFoundOff(fl); len(got) != 0 {
		t.Fatalf("still off: %v", got)
	}
}

// #1199: when the levels above can't be read, nothing is turned off or on
// (fail closed): the page offers no button and says to try again, a post
// is refused with 503 and the same sentence, and nothing is saved.
func TestRulesFoundOffLevelsUnread(t *testing.T) {
	t.Parallel()

	site, app, fl := foundLevelsSite(t)
	get(t, noFollow(), site+"/r/acme/app/rules") // the found entries read
	fl.setFail(true)
	app.LevelsChanged()
	resp, body := sendFound(t, site, setFoundOff, "db/migrate/**", foundVersion(nil), true)
	body = strings.ReplaceAll(body, "&#39;", "'")
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Try again in a minute.") {
		t.Fatalf("off: %d\n%s", resp.StatusCode, body)
	}
	if resp, _ := sendFound(t, site, setFoundOn, "db/migrate/**", foundVersion(nil), false); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("on: %d", resp.StatusCode)
	}
	fl.setFail(false)
	if got := ownFoundOff(fl); len(got) != 0 || len(fl.savesMade()) != 0 {
		t.Fatalf("saved %v", got)
	}

	// The block itself, drawn with the levels unread.
	var b strings.Builder
	v := foundView{Repo: "acme/app", CanEdit: true, Unread: true, Entries: []foundEntry{{"db/migrate/**", "Gemfile"}}, Kinds: []foundKind{{Name: "database changes"}}}
	if err := app.pageTemplates("rules").ExecuteTemplate(&b, "found-risky", &v); err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(b.String(), "&#39;", "'"); strings.Contains(got, `value="found_off"`) || !strings.Contains(got, foundUnreadText) {
		t.Fatalf("unread block:\n%s", got)
	}
}

// #1199: a locked level's list decides at merge time, even when the
// repository's own settings hold an entry turned off.
func TestFoundOffLockedDecidesAtMergeTime(t *testing.T) {
	t.Parallel()

	site, app, fl := foundLevelsSite(t)
	get(t, noFollow(), site+"/r/acme/app/rules")
	fl.set(&fl.repo, levelsRepo, levels.RiskyFoundOff, levels.Entry{Value: []string{"db/migrate/**"}})
	app.LevelsChanged()
	if p := policyOf(t, app, "acme/app"); strings.Contains(strings.Join(p.RiskyPaths(), " "), "db/migrate/**") {
		t.Fatalf("open: the repository's own entry should be off: %v", p.RiskyPaths())
	}
	fl.set(&fl.org, levelsOrg, levels.RiskyFoundOff, levels.Entry{Value: []string{}, Lock: levels.Locked})
	app.LevelsChanged()
	if p := policyOf(t, app, "acme/app"); !strings.Contains(strings.Join(p.RiskyPaths(), " "), "db/migrate/**") {
		t.Fatalf("locked: the repository's own entry still turns it off: %v", p.RiskyPaths())
	}
}

// #5135: under a lock from above, Customize and the Rules preview show a
// found entry as the rules in force treat it, not as the repository's own
// saved row (or level) turns it off.
func TestFoundOffShownAsInForceUnderLock(t *testing.T) {
	t.Parallel()

	site, app, fl := foundLevelsSite(t)
	get(t, noFollow(), site+"/r/acme/app/rules")
	st := app.Settings.For("acme/app")
	st.RiskyFoundOff = []string{"db/migrate/**"}
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	fl.set(&fl.repo, levelsRepo, levels.RiskyFoundOff, levels.Entry{Value: []string{"db/migrate/**"}})
	app.LevelsChanged()
	const shown = "without the found files you turned off: <code>db/migrate/**</code>"
	ctx := context.Background()
	// Open: the repository's own list is in force.
	if _, body := get(t, noFollow(), site+"/r/acme/app/rules/customize"); !strings.Contains(body, shown) {
		t.Fatalf("open: customize lacks the entry turned off:\n%s", body)
	}
	if p := app.policyWithFound(ctx, "acme/app", mergerule.Policy{}); slices.Contains(p.RiskyPaths(), "db/migrate/**") {
		t.Fatalf("open: preview treats the entry turned off as risky: %v", p.RiskyPaths())
	}

	fl.set(&fl.org, levelsOrg, levels.RiskyFoundOff, levels.Entry{Value: []string{}, Lock: levels.Locked})
	app.LevelsChanged()
	if _, body := get(t, noFollow(), site+"/r/acme/app/rules/customize"); strings.Contains(body, "without the found files you turned off") {
		t.Fatalf("locked: customize shows an entry off that the rules in force treat as risky:\n%s", body)
	}
	if p := app.policyWithFound(ctx, "acme/app", mergerule.Policy{}); !slices.Contains(p.RiskyPaths(), "db/migrate/**") {
		t.Fatalf("locked: preview doesn't treat the entry as risky: %v", p.RiskyPaths())
	}

	// Levels that can't be read turn nothing off (fail closed).
	fl.set(&fl.org, levelsOrg, levels.RiskyFoundOff, levels.Entry{})
	fl.setFail(true)
	app.LevelsChanged()
	if off := app.foundOffInForce(ctx, "acme/app"); len(off) != 0 {
		t.Fatalf("unread levels: %v turned off", off)
	}
}

// #5135: under "only stricter" from the organization, a repository that
// turned entries off before the floor was set can turn one back on while
// another the floor doesn't allow stays off.
func TestFoundOnUnderFloorWithOldEntryOff(t *testing.T) {
	t.Parallel()

	site, app, fl := foundLevelsSite(t)
	get(t, noFollow(), site+"/r/acme/app/rules")
	fl.set(&fl.repo, levelsRepo, levels.RiskyFoundOff, levels.Entry{Value: []string{"db/migrate/**", "Gemfile.lock"}})
	fl.set(&fl.org, levelsOrg, levels.RiskyFoundOff, levels.Entry{Value: []string{"Gemfile"}, Lock: levels.Stricter})
	app.LevelsChanged()
	resp, body := sendFound(t, site, setFoundOn, "Gemfile.lock", foundVersion([]string{"db/migrate/**", "Gemfile.lock"}), false)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("back on: %d\n%s", resp.StatusCode, body)
	}
	if got := ownFoundOff(fl); strings.Join(got, ",") != "db/migrate/**" {
		t.Fatalf("saved %v, want db/migrate/** kept", got)
	}
}
