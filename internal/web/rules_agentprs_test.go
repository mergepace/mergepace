package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
)

// answerNameOf is the answer p's lines are, "" when none.
func answerNameOf(p mergerule.Policy) string { n, _ := answerOf(p); return n }

// agentsSection is "Which pull requests come from agents" on page.
func agentsSection(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="agent-prs"`)
	if i < 0 {
		t.Fatalf("no agents section:\n%s", page)
	}
	j := strings.Index(page[i:], "</section>")
	return page[i : i+j]
}

var agentsVersionField = regexp.MustCompile(`<input type="hidden" name="v" value="([^"]*)">`)

// agentsPost sends the agents' lists with the version the page shows now,
// and answers the status, Location and body.
func agentsPost(t *testing.T, c *http.Client, site string, form url.Values) (int, string, string) {
	t.Helper()
	if !form.Has("v") {
		_, page := get(t, c, site+"/r/acme/app/rules?open=more")
		m := agentsVersionField.FindStringSubmatch(agentsSection(t, page))
		if m == nil {
			t.Fatalf("no version:\n%s", agentsSection(t, page))
		}
		form.Set("v", m[1])
	}
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/rules/agents", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// ownDetection is the repository's own agent entries at its level.
func ownDetection(hl *histLevels) levels.Detection {
	hl.fakeLevels.mu.Lock()
	defer hl.fakeLevels.mu.Unlock()
	if hl.fakeLevels.repo == nil {
		return levels.Detection{}
	}
	d, _ := hl.fakeLevels.repo.Level.Settings[levels.AgentDetection].Value.(levels.Detection)
	return d
}

// undoPerHourSite is undoSite with the organization's merges per hour at
// 5 and the repository's own at 2, saved last (Saved: … · Undo puts the
// organization's 5 back, which is looser).
func undoPerHourSite(t *testing.T) (*httptest.Server, *histLevels, *http.Client, string) {
	t.Helper()
	srv, _, hl, c, loc := undoPerHourSiteApp(t)
	return srv, hl, c, loc
}

// undoPerHourSiteApp is undoPerHourSite with its Server.
func undoPerHourSiteApp(t *testing.T) (*httptest.Server, *Server, *histLevels, *http.Client, string) {
	t.Helper()
	srv, app, _, hl, c := undoSite(t)
	hl.fakeLevels.set(&hl.fakeLevels.org, levelsOrg, levels.MaxPerHour, levels.Entry{Value: 5})
	if _, err := hl.Save(context.Background(), levelsRepo, store.Who{Login: "octo", ID: "1"}, []store.Change{{Setting: levels.MaxPerHour, Op: store.SetValue, Value: 2}}); err != nil {
		t.Fatal(err)
	}
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?saved=all&changed="+string(levels.MaxPerHour))
	f := undoFields(page)
	if f.Get("setting") != string(levels.MaxPerHour) || f.Get("confirm") != "" {
		t.Fatalf("no Undo for merges per hour (%v):\n%s", f, page)
	}
	code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", f)
	if code != http.StatusSeeOther || !strings.Contains(loc, "?undo="+string(levels.MaxPerHour)+"&v=") {
		t.Fatalf("undo: %d %s", code, loc)
	}
	return srv, app, hl, c, loc
}

// undoPerHourLine is the "Looser:" line of undoPerHourSite's undo: the
// words a normal save of the same value shows (#4516).
const undoPerHourLine = "Looser: merges per hour was 2 an hour (from this repository), now 5 an hour (from workspace acme)."

// perHourOwn is the repository's own merges per hour, or nil.
func perHourOwn(hl *histLevels) any {
	hl.fakeLevels.mu.Lock()
	defer hl.fakeLevels.mu.Unlock()
	return hl.fakeLevels.repo.Level.Settings[levels.MaxPerHour].Value
}

// racingLevels is histLevels where someone else saves the repository's
// merges per hour just after each save of the merge rules, as two people
// saving at the same moment.
type racingLevels struct {
	*histLevels
}

func (r racingLevels) Save(ctx context.Context, level levels.Ref, who store.Who, changes []store.Change) (int64, error) {
	v, err := r.histLevels.Save(ctx, level, who, changes)
	if err != nil || !slices.ContainsFunc(changes, func(c store.Change) bool { return c.Setting == levels.Merge }) {
		return v, err
	}
	r.fakeLevels.mu.Lock()
	at := r.fakeLevels.repo.Version(levels.MaxPerHour)
	r.fakeLevels.mu.Unlock()
	if _, err := r.histLevels.Save(ctx, level, store.Who{Login: "someone-else", ID: "77"}, []store.Change{{Setting: levels.MaxPerHour, Op: store.SetValue, Value: 3, Version: at}}); err != nil {
		return 0, err
	}
	return v, nil
}

func (r racingLevels) SaveAsServer(ctx context.Context, level levels.Ref, changes []store.Change) (int64, error) {
	return r.Save(ctx, level, store.ServerWho, changes)
}

// changedQuery names only the settings the save wrote, whatever else moved
// meanwhile (Save all uses it too).
func TestChangedQueryOnlyWritten(t *testing.T) {
	t.Parallel()

	before := map[levels.Setting]int64{levels.Merge: 1, levels.MaxPerHour: 1}
	after := map[levels.Setting]int64{levels.Merge: 2, levels.MaxPerHour: 3, levels.Label: 4}
	if got := changedQuery(before, after, []levels.Setting{levels.Merge}); got != "&changed=merge" {
		t.Errorf("wrote merge: %q", got)
	}
	if got := changedQuery(before, after, nil); got != "" {
		t.Errorf("wrote nothing: %q", got)
	}
	if got := changedQuery(before, after, []levels.Setting{levels.Label, levels.Merge, levels.Mode}); got != "&changed=label,merge" {
		t.Errorf("wrote label, merge, mode: %q", got)
	}
}

// One stepper markup: Agents › How much, Customize and Rules › Advanced draw
// their numbers with the "stepper" block, and none of them types a number
// box of its own.
func TestOneStepperMarkup(t *testing.T) {
	t.Parallel()

	for _, f := range []string{"customize.html", "rules.html"} {
		b, err := os.ReadFile("templates/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `{{template "stepper" `) {
			t.Errorf("%s doesn't use the stepper block", f)
		}
		if strings.Contains(string(b), `type="number"`) {
			t.Errorf("%s draws a number box of its own", f)
		}
	}
}

// #2932: "Under the rules above" (the rules are above the pull requests),
// "Require Mergepace's check" is not a second heading beside its row, and
// "Stop using Mergepace" is a link at the bottom of More settings, after the
// Save bar, not a button.
func TestRulesPolishWording(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	b := getPage(t, srv.URL)
	if strings.Contains(b, "rules below") {
		t.Errorf("a line still says the rules are below:\n%s", b)
	}
	if strings.Contains(b, "<h3>Require Mergepace's check</h3>") {
		t.Error("Require Mergepace's check is shown as a second heading")
	}
	stop := `<a href="/settings?repo=acme/app&amp;open=leave">Stop using Mergepace</a>`
	i, j := strings.Index(b, `id="save-bar"`), strings.Index(b, stop)
	if j < 0 || i < 0 || j < i || strings.Contains(b, `class="button danger" href="/settings`) {
		t.Errorf("Stop using Mergepace isn't a link after the Save bar (%d, %d)", i, j)
	}
}

// A choice setting's undo line uses the option's own title, not the saved
// word with underscores removed (#3271).
func TestUndoValueTextUsesOptionTitles(t *testing.T) {
	t.Parallel()
	mode, _ := levels.Lookup(levels.Mode)
	stop, _ := levels.Lookup(levels.StopAfterBreak)
	for _, c := range []struct {
		d    levels.Def
		v    string
		want string
	}{
		{mode, "hand_out_work", "Hand out work"},
		{mode, "watch_only", "Watch only"},
		{stop, "until_person", "stop until a person resumes it"},
		{stop, "off", "don't stop"},
	} {
		if got := undoValueText(c.d, c.v); got != c.want {
			t.Errorf("%s %q: got %q, want %q", c.d.Name, c.v, got, c.want)
		}
	}
}

// branchSection is "Branch names" on page.
func branchSection(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="branch-names"`)
	if i < 0 {
		t.Fatalf("no branch names section:\n%s", page)
	}
	j := strings.Index(page[i:], "</section>")
	return page[i : i+j]
}

// branchPost sends the Branch names fields with the version the page shows.
func branchPost(t *testing.T, c *http.Client, site string, form url.Values) (int, string, string) {
	t.Helper()
	if !form.Has("v") {
		_, page := get(t, c, site+"/r/acme/app/rules?open=more")
		m := agentsVersionField.FindStringSubmatch(branchSection(t, page))
		if m == nil {
			t.Fatalf("no version:\n%s", branchSection(t, page))
		}
		form.Set("v", m[1])
	}
	return agentsPost(t, c, site, form)
}

// ownBranch is the repository's own pattern and types at its level.
func ownBranch(hl *histLevels) (string, map[string]string) {
	hl.fakeLevels.mu.Lock()
	defer hl.fakeLevels.mu.Unlock()
	if hl.fakeLevels.repo == nil {
		return "", nil
	}
	set := hl.fakeLevels.repo.Level.Settings
	name, _ := set[levels.BranchName].Value.(string)
	types, _ := set[levels.BranchTypes].Value.(map[string]string)
	return name, types
}

// A name with no stepper fails to draw, rather than a value that saves
// nothing.
func TestUnknownStepperFails(t *testing.T) {
	t.Parallel()
	if _, err := (settingsForm{}).Stepper("max_agnets"); err == nil {
		t.Error("an unknown stepper was drawn")
	}
}
