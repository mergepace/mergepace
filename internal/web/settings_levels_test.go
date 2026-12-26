package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// levelsOnSite is settingsSite with the switch on: decisions and the pages
// read settings at levels from the fake, and a save writes the level.
func levelsOnSite(t *testing.T) (*httptest.Server, *Server, *fakeLevels) {
	t.Helper()
	site, app := settingsSite(t)
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	return site, app, fl
}

// The Rules page shows the repository's own values at its level, not the
// saved row's (kept as it was at the copy), and a save writes the level
// only: the row's copies of the settings levels hold stay as they were.
func TestLevelsOnPagesReadAndWriteLevels(t *testing.T) {
	t.Parallel()

	site, app, fl := levelsOnSite(t)
	row := settings.From("acme/app", app.Settings.Base)
	row.Label, row.ClaimMinutes = "at-the-copy", 45
	if err := app.Settings.Set(row); err != nil {
		t.Fatal(err)
	}
	fl.set(&fl.repo, levelsRepo, levels.Label, levels.Entry{Value: "since-the-copy"})
	c := noFollow()
	v := openRules(t, c, site.URL)
	if shown := formLabel(v, "label"); shown != "since-the-copy" {
		t.Fatalf("the page shows label %q, want the level's", shown)
	}
	if v.Get("claim_minutes") != strconv.Itoa(app.Settings.Base.Leases.TTLMinutes) {
		t.Errorf("the page shows claim minutes %q, want the server's (the level sets none)", v.Get("claim_minutes"))
	}
	v.Set("claim_minutes", "90")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	got := heldWritten(fl)
	if got[levels.ClaimMinutes] != 90 {
		t.Errorf("level got %+v, want claim minutes 90", got)
	}
	if _, ok := got[levels.Label]; ok {
		t.Errorf("the label was written though it didn't change: %+v", got)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Label != "at-the-copy" || st.ClaimMinutes != 45 {
		t.Errorf("the saved row changed: label %q, claim minutes %d; want them as at the copy", st.Label, st.ClaimMinutes)
	}
	if v := openRules(t, c, site.URL); v.Get("claim_minutes") != "90" || formLabel(v, "label") != "since-the-copy" {
		t.Errorf("after the save the page shows %q / %q", v.Get("claim_minutes"), formLabel(v, "label"))
	}
	// A save over a newer version at the level (saved again meanwhile, here
	// with the same value, so only the version tells) saves nothing, with
	// the design's sentence.
	v = openRules(t, c, site.URL)
	fl.set(&fl.repo, levelsRepo, levels.ClaimMinutes, levels.Entry{Value: 90})
	v.Set("claim_minutes", "60")
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Someone else changed this at 14:02. Reload to see their change, then make yours again.") {
		t.Fatalf("conflict: %d\n%s", resp.StatusCode, body)
	}
	if fl.repo.Level.Settings[levels.ClaimMinutes].Value != 90 {
		t.Errorf("the level after a conflict: %+v", fl.repo.Level.Settings[levels.ClaimMinutes])
	}
}

// While the copy hasn't moved a repository's saved settings, a save of a
// setting levels hold is refused with the design's sentence and saves
// nothing; while that can't be told, it waits too (fail closed).
func TestLevelsStillBeingMoved(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	fl := heldLevels(app)
	var moving atomic.Int32 // 0 no, 1 yes, 2 can't tell
	app.UseLevelsMoving(func(context.Context, string) (bool, error) {
		switch moving.Load() {
		case 1:
			return true, nil
		case 2:
			return false, errors.New("database down")
		}
		return false, nil
	})
	c := noFollow()
	// The page was opened before the move started (once it has, the page
	// is read-only: TestLevelsBeingMovedShownBeforeSave).
	v := openRules(t, c, site.URL)
	v.Set("label", "go")
	moving.Store(1)
	resp, body := sendForm(t, c, site.URL, v)
	// The page it answers with says so, read-only (the Save bar, which
	// would show the refusal, isn't drawn while moving).
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Your settings are being moved; you can change them again in a minute.") {
		t.Fatalf("still moving: %d\n%s", resp.StatusCode, body)
	}
	if _, ok := app.Settings.Get("acme/app"); ok || len(fl.savesMade()) != 0 {
		t.Fatal("saved while still being moved")
	}
	moving.Store(2)
	if resp, _ := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("can't tell: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok || len(fl.savesMade()) != 0 {
		t.Fatal("saved while it couldn't be told whether it is moving")
	}
	moving.Store(0)
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("moved: %d\n%s", resp.StatusCode, body)
	}
	if heldWritten(fl)[levels.Label] != "go" {
		t.Fatal("not saved once moved")
	}
}

// While a repository's saved settings are still being moved, the Rules
// page says so before anyone presses Save, and draws the settings forms
// read-only with no Save bar; once moved, they are editable again. When
// it can't be told, the page stays as it is (a save waits and says so).
func TestLevelsBeingMovedShownBeforeSave(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	heldLevels(app)
	var moving atomic.Int32 // 0 no, 1 yes, 2 can't tell
	moving.Store(1)
	app.UseLevelsMoving(func(context.Context, string) (bool, error) {
		switch moving.Load() {
		case 1:
			return true, nil
		case 2:
			return false, errors.New("database down")
		}
		return false, nil
	})
	const notice = "Your settings are being moved; you can change them again in a minute."
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, notice) {
		t.Errorf("no notice while moving:\n%s", body)
	}
	if strings.Contains(body, `id="save-bar"`) {
		t.Error("the Save bar shows while moving")
	}
	handout := regexp.MustCompile(`<details[^>]*id="more-labels"[^>]*>`)
	if d := handout.FindString(body); !strings.Contains(d, "open") {
		t.Errorf("the section holding the notice is closed while moving: %q", d)
	}
	if n := strings.Count(body, "<fieldset {{"); n != 0 {
		t.Fatalf("template not executed: %d", n)
	}
	open := regexp.MustCompile(`<fieldset[^>]*>`).FindAllString(body[strings.Index(body, `id="handout-fields"`):strings.Index(body, `id="more-conflicts"`)], -1)
	if len(open) == 0 {
		t.Fatal("no settings fieldsets")
	}
	for _, f := range open {
		if !strings.Contains(f, "disabled") {
			t.Errorf("an editable fieldset while moving: %s", f)
		}
	}
	// The merge rules' fields and answer buttons are read-only too.
	for _, id := range []string{"approvers", "agent-checks", "merge-brake-choices"} {
		if !safetyRowDisabled(body, id) {
			t.Errorf("merge safety row %s editable while moving", id)
		}
	}
	// And posts no markers: reviewer_pick or brake alone would empty the
	// reviewers or zero the brake on save.
	for _, name := range []string{"reviewer_pick", "brake"} {
		if m := regexp.MustCompile(`<input type="hidden" name="` + name + `"[^>]*>`).FindString(body); !strings.Contains(m, "disabled") {
			t.Errorf("marker %s still posts while moving: %q", name, m)
		}
	}
	// Change who may merge's choices too (#3353).
	if _, b := get(t, c, site.URL+"/r/acme/app/rules/merge"); !strings.Contains(b, `<fieldset class="answer-list" disabled>`) ||
		!strings.Contains(b, "Your settings are being moved; you can pick again in a minute.") {
		t.Errorf("choices editable while moving:\n%s", b)
	}
	for _, state := range []int32{0, 2} {
		moving.Store(state)
		_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
		if strings.Contains(body, notice) || !strings.Contains(body, `id="save-bar"`) {
			t.Errorf("moving state %d: notice shown or no Save bar", state)
		}
		if d := handout.FindString(body); strings.Contains(d, "open") {
			t.Errorf("moving state %d: the section is open: %q", state, d)
		}
		if safetyRowDisabled(body, "approvers") {
			t.Errorf("moving state %d: merge fields stay read-only", state)
		}
		if f := regexp.MustCompile(`<fieldset[^>]*>`).FindString(body[strings.Index(body, `id="handout-fields"`):]); strings.Contains(f, "disabled") {
			t.Errorf("moving state %d: the forms stay read-only: %s", state, f)
		}
	}
}

// Once the switch is on, the mode decisions read is the one at levels:
// the saved row's copy is stale, and levels that can't be read hold
// everything (Watch only, not known).
func TestLevelsOnModeFromLevels(t *testing.T) {
	t.Parallel()

	_, app, fl := levelsOnSite(t)
	row := settings.From("acme/app", app.Settings.Base)
	row.Mode = settings.ModeWatch // as at the copy
	if err := app.Settings.Set(row); err != nil {
		t.Fatal(err)
	}
	if m, known := app.modeOf("acme/app"); m != settings.ModeFull || !known {
		t.Errorf("mode = %s (%v), want Full: the level sets none, the row's copy is stale", m, known)
	}
	fl.set(&fl.repo, levelsRepo, levels.Mode, levels.Entry{Value: settings.ModeHandOut})
	app.LevelsChanged()
	if m, _ := app.modeOf("acme/app"); m != settings.ModeHandOut {
		t.Errorf("mode = %s, want the level's", m)
	}
	fl.setFail(true)
	app.LevelsChanged()
	if m, known := app.modeOf("acme/app"); m != settings.ModeWatch || known {
		t.Errorf("mode while levels can't be read = %s (%v), want Watch only, not known", m, known)
	}
}

// A person's pick on the Merging page holds over the mode the workspace
// sets, also when it is the server's own (Full): it is saved as the
// repository's, never as "follow the workspace", which would put the
// workspace's mode in force instead. A repository that follows the
// workspace can pick too, and is never told that someone changed it.
func TestSetModeOverTheWorkspaces(t *testing.T) {
	t.Parallel()

	by := heldBy{login: "octo", id: 7}
	for _, tc := range []struct{ name, workspace, own, pick string }{
		{"own mode to the server's", settings.ModeWatch, settings.ModeHandOut, settings.ModeFull},
		{"following, to the server's", settings.ModeWatch, "", settings.ModeFull},
		{"following, to another", settings.ModeWatch, "", settings.ModeHandOut},
		{"following, stricter", settings.ModeHandOut, "", settings.ModeWatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, app, fl := levelsOnSite(t)
			fl.set(&fl.org, levelsOrg, levels.Mode, levels.Entry{Value: tc.workspace})
			was := tc.workspace
			if tc.own != "" {
				fl.set(&fl.repo, levelsRepo, levels.Mode, levels.Entry{Value: tc.own})
				was = tc.own
			}
			app.LevelsChanged()
			lines := settings.ModeLooser(was, tc.pick)
			if changed, err := app.setMode(context.Background(), "acme/app", by, tc.pick, looserKey(lines)); err != nil || !changed {
				t.Fatalf("pick %s: %v %v", tc.pick, changed, err)
			}
			if m, known := app.modeOf("acme/app"); m != tc.pick || !known {
				t.Errorf("mode = %s (%v), want the one picked, %s", m, known, tc.pick)
			}
			if got := fl.repo.Level.Settings[levels.Mode].Value; got != tc.pick {
				t.Errorf("the repository's level has mode %v, want %s", got, tc.pick)
			}
		})
	}
}

// A workspace that locks the mode still refuses a pick, and a save of
// another setting leaves a repository that follows the workspace's mode
// following it.
func TestModeStaysTheWorkspacesUnlessPicked(t *testing.T) {
	t.Parallel()

	by := heldBy{login: "octo", id: 7}
	_, app, fl := levelsOnSite(t)
	fl.set(&fl.org, levelsOrg, levels.Mode, levels.Entry{Value: settings.ModeWatch, Lock: levels.Locked})
	app.LevelsChanged()
	lines := settings.ModeLooser(settings.ModeWatch, settings.ModeFull)
	var me *modeErr
	if _, err := app.setMode(context.Background(), "acme/app", by, settings.ModeFull, looserKey(lines)); !errors.As(err, &me) || !strings.Contains(me.msg, "locked by the workspace") {
		t.Errorf("a pick under the workspace's lock: %v, want it refused, naming the lock", err)
	}
	if _, _, err := app.updateHeld(context.Background(), by, "acme/app", func(st *settings.Settings) { st.ClaimMinutes = 90 }); err != nil {
		t.Fatal(err)
	}
	if fl.repo.Level.Settings[levels.Mode].IsSet() {
		t.Error("the repository has a mode of its own though nobody picked one")
	}
	if m, _ := app.modeOf("acme/app"); m != settings.ModeWatch {
		t.Errorf("mode = %s, want the workspace's", m)
	}
}

// formPick posts the Rules form as the page shows it with field set to
// pick, confirming "Looser:" lines, and gives the values the page showed
// and the answer's status.
func formPick(t *testing.T, site, field, pick string) (shown []string, code int) {
	t.Helper()
	c := noFollow()
	v := openRules(t, c, site)
	shown = slices.Clone(v[field])
	v.Set(field, pick)
	resp, body := sendForm(t, c, site, v)
	if confirm, action, ok := confirmIn(body); resp.StatusCode != http.StatusSeeOther && ok {
		v.Set("confirm", confirm)
		v.Set("action", action)
		resp, _ = sendForm(t, c, site, v)
	}
	return shown, resp.StatusCode
}

// panelPick is formPick in the panel that asks for field.
func panelPick(t *testing.T, site, panel, field, pick string) (shown []string, code int) {
	t.Helper()
	c, at := noFollow(), "/r/acme/app/panel/"+panel
	_, _, body := panelHX(t, c, site, http.MethodGet, at, nil)
	form := panelForm(body)
	shown = slices.Clone(form[field])
	if form.Set(field, pick); pick == config.PlannerOff { // Turn off, a button of its own
		form.Set(panels.TurnField, pick)
	}
	code, _, body = panelHX(t, c, site, http.MethodPost, at, form)
	if strings.Contains(body, `class="ui-looser"`) {
		code, _, _ = panelHX(t, c, site, http.MethodPost, at, panelUseIt(body))
	}
	return shown, code
}

// A value picked on the Rules form holds over the one its workspace sets,
// also when it is the server's own (#1449): before, it was saved as "follow
// the level above", so the workspace's stayed in force. A repository that
// follows the workspace sees the workspace's value on the form, whether the
// workspace sets it for all its repositories or on this one.
//
// The planner, who accepts ideas, the improver and the QA tester are picked in
// their panels on Agents.
func TestFormPickOverTheWorkspaces(t *testing.T) {
	t.Parallel()

	inPanel := map[levels.Setting]string{levels.Planner: "planner", levels.Ideas: "z_ideas", levels.Improver: "improver", levels.QA: "qa"}
	for _, tc := range []struct {
		set         levels.Setting
		field       string
		workspace   any
		shown, pick string
		want        any
	}{
		{levels.ClaimMinutes, "claim_minutes", 33, "33", "120", 120},
		{levels.AimHours, "target_merge_hours", 7.0, "7", "2", 2.0},
		{levels.Planner, "planner", config.PlannerAll, config.PlannerAll, config.PlannerOff, config.PlannerOff},
		{levels.Improver, "improver", config.ImproverOnceADay, config.ImproverOnceADay, config.ImproverOff, config.ImproverOff},
		{levels.Ideas, "ideas", config.IdeasDecide, config.IdeasDecide, config.IdeasAsk, config.IdeasAsk},
		{levels.QA, "qa", config.QADaily, config.QADaily, config.QAOff, config.QAOff},
		{levels.Train, "train", config.TrainOff, config.TrainOff, config.TrainAuto, config.TrainAuto},
		{levels.TrainSize, "train_size", 3, "3", "6", 6},
		{levels.TrainsAtOnce, "trains_at_once", "2", "2", config.TrainsAtOnceAuto, config.TrainsAtOnceAuto},
		{levels.SkillsOnly, "skills_only", true, "yes", "no", false},
	} {
		for _, from := range []string{"own", "workspace", "set on it"} {
			t.Run(tc.field+" "+from, func(t *testing.T) {
				t.Parallel()
				site, app, fl := levelsOnSite(t)
				if from == "set on it" {
					fl.setWorkspace(tc.set, levels.Entry{Value: tc.workspace})
				} else {
					fl.set(&fl.org, levelsOrg, tc.set, levels.Entry{Value: tc.workspace})
				}
				if from == "own" {
					fl.set(&fl.repo, levelsRepo, tc.set, levels.Entry{Value: tc.workspace})
				}
				app.LevelsChanged()
				shown, code, saved := []string(nil), 0, http.StatusSeeOther
				if id := inPanel[tc.set]; id != "" {
					saved = http.StatusOK // the panel, in place
					shown, code = panelPick(t, site.URL, id, tc.field, tc.pick)
				} else {
					shown, code = formPick(t, site.URL, tc.field, tc.pick)
				}
				if !slices.Contains(shown, tc.shown) {
					t.Errorf("the form shows %q, want the workspace's %s", shown, tc.shown)
				}
				if code != saved {
					t.Fatalf("save: %d", code)
				}
				if got := heldInForce(t, app, tc.set); got != tc.want {
					t.Errorf("in force: %v, want the one picked, %v", got, tc.want)
				}
			})
		}
	}
}

// heldInForce is acme/app's value in force for set.
func heldInForce(t *testing.T, app *Server, set levels.Setting) any {
	t.Helper()
	app.LevelsChanged()
	lr, err := app.readLevels(context.Background(), "acme/app", app.readRepoID(context.Background(), "acme/app"))
	if err != nil {
		t.Fatal(err)
	}
	return lr.eff.Get(set).Value
}

// The numbers of Agents › How much hold over the workspace's likewise.
func TestUsagePickOverTheWorkspaces(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		set             levels.Setting
		field           string
		workspace, want any
		pick            string
	}{
		{levels.Agents, "most", levels.AgentRange{Fewest: 1, Most: 4}, levels.AgentRange{Fewest: 1, Most: 8}, "8"},
		{levels.ReviewParallel, "reviewers", 5, settings.DefaultReviewParallel, strconv.Itoa(settings.DefaultReviewParallel)},
		{levels.StartBudget, "starts", 7, 24, "24"},
	} {
		for _, own := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s own %v", tc.field, own), func(t *testing.T) {
				t.Parallel()
				u := newUsageSite(t, "admin")
				fl := heldLevels(u.app)
				u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
				fl.set(&fl.org, levelsOrg, tc.set, levels.Entry{Value: tc.workspace})
				if own {
					fl.set(&fl.repo, levelsRepo, tc.set, levels.Entry{Value: tc.workspace})
				}
				u.app.LevelsChanged()
				code, _, body := u.post(url.Values{tc.field: {tc.pick}, "v": {u.version()}, "confirm": {"1"}, "back": {"agents"}})
				if code >= 400 {
					t.Fatalf("save: %d\n%s", code, body)
				}
				if got := heldInForce(t, u.app, tc.set); got != tc.want {
					t.Errorf("in force: %v, want the one picked, %v", got, tc.want)
				}
			})
		}
	}
}

// Saving one field gives the repository a value of its own for that field
// only; what the form shows from the workspace keeps following it, and an
// emptied text follows it again.
func TestFormSaveKeepsFollowingTheWorkspace(t *testing.T) {
	t.Parallel()

	site, app, fl := levelsOnSite(t)
	for set, v := range map[levels.Setting]any{levels.AimHours: 7.0, levels.Ideas: config.IdeasDecide, levels.Agents: levels.AgentRange{Fewest: 1, Most: 4},
		levels.Instructions: "Build {task} the workspace's way."} {
		fl.set(&fl.org, levelsOrg, set, levels.Entry{Value: v})
	}
	fl.set(&fl.repo, levelsRepo, levels.Instructions, levels.Entry{Value: "Build {task} here."})
	app.LevelsChanged()
	if _, code := formPick(t, site.URL, "claim_minutes", "90"); code != http.StatusSeeOther {
		t.Fatalf("save: %d", code)
	}
	if got := heldWritten(fl); len(got) != 1 || got[levels.ClaimMinutes] != 90 {
		t.Errorf("the save wrote %v, want claim minutes only", got)
	}
	if _, code := formPick(t, site.URL, "instructions", ""); code != http.StatusSeeOther {
		t.Fatalf("empty the text: %d", code)
	}
	if fl.repo.Level.Settings[levels.Instructions].IsSet() {
		t.Error("the emptied text is still the repository's own")
	}
	if got := heldInForce(t, app, levels.Instructions); got != "Build {task} the workspace's way." {
		t.Errorf("text in force: %v, want the workspace's", got)
	}
}

// The reset goes back to following the workspace, not to the server's own
// values, and asks first when the workspace's are looser.
func TestResetFollowsTheWorkspace(t *testing.T) {
	t.Parallel()

	site, app, fl := levelsOnSite(t)
	fl.set(&fl.org, levelsOrg, levels.ClaimMinutes, levels.Entry{Value: 33})
	fl.set(&fl.org, levelsOrg, levels.Ideas, levels.Entry{Value: config.IdeasDecide})
	fl.set(&fl.repo, levelsRepo, levels.ClaimMinutes, levels.Entry{Value: 44})
	fl.set(&fl.repo, levelsRepo, levels.Ideas, levels.Entry{Value: config.IdeasAsk})
	app.LevelsChanged()
	c := noFollow()
	reset := url.Values{"repo": {"acme/app"}, "action": {"reset"}}
	resp, body := sendForm(t, c, site.URL, reset)
	confirm, _, ok := confirmIn(body)
	if resp.StatusCode != http.StatusOK || !ok || len(fl.savesMade()) != 0 {
		t.Fatalf("a reset to the workspace's looser value didn't ask first: %d, %d saves", resp.StatusCode, len(fl.savesMade()))
	}
	reset.Set("confirm", confirm)
	if resp, body = sendForm(t, c, site.URL, reset); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset: %d\n%s", resp.StatusCode, body)
	}
	for set, want := range map[levels.Setting]any{levels.ClaimMinutes: 33, levels.Ideas: config.IdeasDecide} {
		if fl.repo.Level.Settings[set].IsSet() {
			t.Errorf("%s is still the repository's own after the reset", set)
		}
		if got := heldInForce(t, app, set); got != want {
			t.Errorf("%s in force: %v, want the workspace's, %v", set, got, want)
		}
	}
}

// A read that began before a change made on this copy (LevelsChanged)
// isn't kept: it could bring back what the change replaced.
// (levels.Cache's own tests cover the rest.)
func TestLevelsChangedBeatsOlderRead(t *testing.T) {
	t.Parallel()

	app := &Server{}
	gen := app.levels.cache.Generation()
	(&Server{}).LevelsChanged() // another copy's: no effect here
	app.levels.cache.Put("k", levelsRead{key: "x"}, 1, gen)
	app.LevelsChanged()
	if _, ok := app.levels.cache.Get("k"); ok {
		t.Fatal("LevelsChanged kept an entry")
	}
	app.levels.cache.Put("k", levelsRead{key: "old"}, 1, gen)
	if _, ok := app.levels.cache.Get("k"); ok {
		t.Fatal("a read from before LevelsChanged was kept")
	}
	app.levels.cache.Put("k", levelsRead{key: "new"}, 1, app.levels.cache.Generation())
	if lr, ok := app.levels.cache.Get("k"); !ok || lr.key != "new" {
		t.Fatalf("a read after LevelsChanged = %+v, %v", lr, ok)
	}
}

// The Settings form's reset ("Use the server's settings") removes the
// repository's own values at its level too, keeping the merge rules, agent
// detection and the mode, as it keeps them in the saved row.
func TestLevelsResetRemovesLevelValues(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	fl := heldLevels(app)
	c := noFollow()
	v := openRules(t, c, site.URL)
	v.Set("label", "go")
	v.Set("claim_minutes", "90")
	sendLines(t, app, v) // the page sends none: Customize edits them
	v.Set("default_then", mergerule.Never)
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	reset := url.Values{"repo": {"acme/app"}, "action": {"reset"}}
	resp, body := sendForm(t, c, site.URL, reset)
	if m := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(body); resp.StatusCode == http.StatusOK && m != nil {
		// "Looser:" first: confirm it.
		reset.Set("confirm", html.UnescapeString(m[1]))
		resp, body = sendForm(t, c, site.URL, reset)
	}
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset: %d\n%s", resp.StatusCode, body)
	}
	lvl := fl.repo.Level.Settings
	if lvl[levels.Label].IsSet() || lvl[levels.ClaimMinutes].IsSet() {
		t.Errorf("the level keeps %+v after the reset", lvl)
	}
	if !lvl[levels.Merge].IsSet() {
		t.Error("the reset dropped the merge rules at the level")
	}
}

// ---- Stricter settings waiting for their level outlive a restart (#2837) ----

// A page view (keptIDsOnly) never waits on the code host for a repository's
// owner: one kept longer than levelsOwnerFor is used as it is, and read
// again in the background for the next view; with none kept the ID counts
// as unknown, so the page shows the mode saved under the name (#3404).
func TestLevelsOwnerPageViewNeverWaits(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	var reads atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		<-release // blocks until the test lets the read finish
		fmt.Fprint(w, `{"id":9,"full_name":"acme/app","owner":{"id":6,"login":"acme-new"}}`)
	}))
	defer gh.Close()
	defer close(release)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	app.Now = func() time.Time { return start }
	rid := repoIDRead{byID: true, host: "github.com", id: "9"}
	page := keptIDsOnly(context.Background())

	// No owner kept: unknown at once, and a read starts in the background.
	if _, err := app.levelsRepo(page, "acme/app", rid); !errors.Is(err, settings.ErrRepoIDUnknown) {
		t.Fatalf("with no owner kept: %v, want ErrRepoIDUnknown", err)
	}

	// An owner kept longer than levelsOwnerFor is used as it is.
	old := store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}
	app.levels.mu.Lock()
	app.levels.ownerCache().Put("acme/app", levelsOwner{repo: old, at: start.Add(-2 * levelsOwnerFor)})
	app.levels.mu.Unlock()
	got, err := app.levelsRepo(page, "acme/app", rid)
	if err != nil || got.OwnerLogin != "acme" {
		t.Fatalf("with an old owner kept: %+v, %v; want the kept one", got, err)
	}

	// The background read is blocked on the code host, yet the views above
	// answered. Let it finish: the next view has the new owner.
	release <- struct{}{}
	waitUntil(t, "the background read", func() bool {
		app.levels.mu.Lock()
		defer app.levels.mu.Unlock()
		o, _ := app.levels.ownerCache().Get("acme/app")
		return o.repo.OwnerLogin == "acme-new" && !app.levels.refreshing["acme/app"]
	})
	got, err = app.levelsRepo(page, "acme/app", rid)
	if err != nil || got.OwnerLogin != "acme-new" {
		t.Fatalf("after the background read: %+v, %v; want the new owner", got, err)
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("%d code host reads, want 1 (one at a time per repository)", n)
	}
}

// The server's level carries the file's mode: and lock.mode (#1160): with
// hand_out_work locked stricter, a repository whose level saved Full runs
// Hand out work and one that saved Watch only keeps it; open, one that
// set none gets the server's and one that set its own keeps it.
func TestServerLevelMode(t *testing.T) {
	t.Parallel()
	if e := serverLevelOf(config.Default()).Settings[levels.Mode]; e.Value != settings.ModeFull || e.Lock != "" {
		t.Errorf("unset: %+v, want Full, open", e)
	}
	repo := func(mode string) *levels.Level {
		l := &levels.Level{Ref: levels.Ref{Kind: levels.Repo, ID: "github.com:9", Name: "acme/app"}, Settings: map[levels.Setting]levels.Entry{}}
		if mode != "" {
			l.Settings[levels.Mode] = levels.Entry{Value: mode}
		}
		return l
	}
	for _, tc := range []struct{ lock, own, want string }{
		{config.LockStricter, settings.ModeFull, settings.ModeHandOut},
		{config.LockStricter, settings.ModeWatch, settings.ModeWatch},
		{config.LockStricter, "", settings.ModeHandOut},
		{config.LockOpen, "", settings.ModeHandOut},
		{config.LockOpen, settings.ModeFull, settings.ModeFull},
		{config.LockLocked, settings.ModeFull, settings.ModeHandOut},
	} {
		cfg := config.Default()
		cfg.Mode = config.ModeHandOutWork
		cfg.Lock.Modes = map[string]string{"mode": tc.lock}
		eff, err := levels.Resolve(levels.Chain{Repo: repo(tc.own)}, serverLevelOf(cfg))
		if err != nil {
			t.Fatalf("%s %q: %v", tc.lock, tc.own, err)
		}
		if got := eff.Get(levels.Mode).Value; got != tc.want {
			t.Errorf("%s, repository %q: mode %v, want %s", tc.lock, tc.own, got, tc.want)
		}
	}
}

// A repository whose saved settings were moved to levels before Agent
// starts a day and Reviewers at once joined them (#3700) keeps its own
// saved values: the first read of its levels writes them at its level, as
// the server, once; the dispatcher then decides with them, not the
// server's.
func TestLevelsKeepSavedStartsAfterTheMove(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	app.Settings.Base.Pace.DailyStarts = 24
	app.LevelsChanged()
	st := app.Settings.For("acme/app")
	st.MinAgents, st.MaxAgents = 2, 8
	st.DailyStarts, st.ReviewParallel = 1000, 4
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cfg, err := app.Router.ConfigOf("acme/app")
	if err != nil || cfg.Pace.DailyStarts != 1000 {
		t.Fatalf("dispatcher's start budget = %d, %v; want the saved 1000", cfg.Pace.DailyStarts, err)
	}
	got, _, err := app.settingsChecked(ctx, "acme/app")
	if err != nil || got.Reviewers() != 4 || got.DailyStarts != 1000 {
		t.Fatalf("settings in force = reviewers %d, budget %d, %v; want 4 and 1000", got.Reviewers(), got.DailyStarts, err)
	}
	saves := fl.savesMade()
	if len(saves) != 1 || saves[0].who != store.ServerWho || saves[0].level != levelsRepo {
		t.Fatalf("saves = %+v, want one at the repository's level as the server", saves)
	}
	for _, c := range saves[0].changes {
		if c.Version != 0 || c.Summary != levels.CopySummary {
			t.Errorf("change %+v, want from version 0 with the copy's summary", c)
		}
	}
	// Once: a later read writes nothing, and neither does one after the
	// level was set back to "use the level above's".
	app.LevelsChanged()
	if _, err := app.Router.ConfigOf("acme/app"); err != nil {
		t.Fatal(err)
	}
	fl.mu.Lock()
	v := fl.repo.Version(levels.StartBudget)
	fl.mu.Unlock()
	if _, err := fl.Save(ctx, levelsRepo, store.Who{Login: "admin"}, []store.Change{
		{Setting: levels.StartBudget, Op: store.UseParent, Version: v}}); err != nil {
		t.Fatal(err)
	}
	app.LevelsChanged()
	if cfg, err := app.Router.ConfigOf("acme/app"); err != nil || cfg.Pace.DailyStarts != 24 {
		t.Fatalf("after use the level above's: start budget %d, %v; want the server's 24", cfg.Pace.DailyStarts, err)
	}
	if n := len(fl.savesMade()); n != 2 {
		t.Errorf("saves = %d, want only the copy and the person's", n)
	}
}

// The saved values aren't written where a level above doesn't let the
// repository set them, nor while the repository's settings are still being
// moved, nor without a saved row of its own.
func TestLevelsSavedStartsNotMovedWhenRefused(t *testing.T) {
	t.Parallel()
	t.Run("locked above", func(t *testing.T) {
		t.Parallel()
		_, app, _, fl, _ := levelsSite(t)
		fl.set(&fl.org, levelsOrg, levels.StartBudget, levels.Entry{Value: 24, Lock: levels.Locked})
		st := app.Settings.For("acme/app")
		st.DailyStarts, st.ReviewParallel = 1000, 4
		if err := app.Settings.Set(st); err != nil {
			t.Fatal(err)
		}
		app.LevelsChanged()
		cfg, err := app.Router.ConfigOf("acme/app")
		if err != nil || cfg.Pace.DailyStarts != 24 {
			t.Fatalf("start budget = %d, %v; want the organization's locked 24", cfg.Pace.DailyStarts, err)
		}
		saves := fl.savesMade()
		if len(saves) != 1 || len(saves[0].changes) != 1 || saves[0].changes[0].Setting != levels.ReviewParallel {
			t.Fatalf("saves = %+v, want Reviewers at once alone", saves)
		}
	})
	t.Run("still moving", func(t *testing.T) {
		t.Parallel()
		_, app, _, fl, _ := levelsSite(t)
		app.UseLevelsMoving(func(context.Context, string) (bool, error) { return true, nil })
		st := app.Settings.For("acme/app")
		st.DailyStarts = 1000
		if err := app.Settings.Set(st); err != nil {
			t.Fatal(err)
		}
		app.LevelsChanged()
		if _, err := app.Router.ConfigOf("acme/app"); err != nil {
			t.Fatal(err)
		}
		if saves := fl.savesMade(); len(saves) != 0 {
			t.Fatalf("saves = %+v, want none while moving", saves)
		}
	})
	t.Run("no saved row", func(t *testing.T) {
		t.Parallel()
		_, app, _, fl, _ := levelsSite(t)
		app.Settings.Base.Pace.DailyStarts = 7 // differs from nothing the repository saved
		app.LevelsChanged()
		if _, err := app.Router.ConfigOf("acme/app"); err != nil {
			t.Fatal(err)
		}
		if saves := fl.savesMade(); len(saves) != 0 {
			t.Fatalf("saves = %+v, want none without a saved row", saves)
		}
	})
}

// The repository's own rules for agents and references under a lock from
// above: removing or keeping them passes, adding or changing one is
// refused with the lock's words, under a lock Mergepace doesn't know too;
// another locked setting is still refused.
func TestHeldAllowedRulesBelowLock(t *testing.T) {
	t.Parallel()
	server := serverLevelOf(config.Default())
	a := agentrules.Block{Title: "Tests first", Text: "Every change ships with its tests."}
	b := agentrules.Block{Title: "Small steps", Text: "One change per pull request."}
	style := agentrules.Reference{Source: "web", Address: "https://example.com/style", Title: "Style guide"}
	for _, lock := range []levels.Lock{levels.Locked, "frozen"} {
		org := &store.StoredLevel{Level: levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{
			levels.AgentRules: {Lock: lock},
			levels.References: {Lock: lock},
			levels.Label:      {Value: "ready", Lock: lock},
		}}}
		repo := &store.StoredLevel{Level: levels.Level{Ref: levelsRepo, Settings: map[levels.Setting]levels.Entry{
			levels.AgentRules: {Value: []agentrules.Block{a, b}},
			levels.References: {Value: []agentrules.Reference{style}},
		}}}
		chain := store.StoredChain{Org: org, Repo: repo}
		rules := func(v []agentrules.Block) store.Change {
			return store.Change{Setting: levels.AgentRules, Op: store.SetValue, Value: v}
		}
		for name, tc := range map[string]struct {
			c    store.Change
			want string
		}{
			"remove a rule":     {rules([]agentrules.Block{b}), ""},
			"keep the rules":    {rules([]agentrules.Block{a, b}), ""},
			"add a rule":        {rules([]agentrules.Block{a, b, {Title: "New", Text: "Added."}}), `acme locked rules: you can't add a rule here. Remove Rule 3 ("New")`},
			"change a rule":     {rules([]agentrules.Block{{Title: a.Title, Text: "Changed."}, b}), "acme locked rules: you can remove this block, not change it."},
			"keep references":   {store.Change{Setting: levels.References, Op: store.SetValue, Value: []agentrules.Reference{style}}, ""},
			"add a reference":   {store.Change{Setting: levels.References, Op: store.SetValue, Value: []agentrules.Reference{style, {Source: "web", Address: "https://example.com/new", Title: "New"}}}, "acme locked references: you can't add a reference here."},
			"another is locked": {store.Change{Setting: levels.Label, Op: store.SetValue, Value: "go"}, "Task label is locked by the workspace"},
		} {
			err := heldAllowed(chain, server, []store.Change{tc.c})
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("%s, %s: refused: %v", lock, name, err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("%s, %s: %v, want %q", lock, name, err, tc.want)
			}
		}
	}
}

// #5135: under "only stricter" for the found files turned off, only an
// entry the save newly turns off is checked against the floor: turning one
// back on saves while an entry turned off before the floor stays off;
// turning a new one off that the floor doesn't allow, or a list that
// can't be read, is refused.
func TestHeldAllowedFoundOffUnderFloor(t *testing.T) {
	t.Parallel()
	server := serverLevelOf(config.Default())
	org := &store.StoredLevel{Level: levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{
		levels.RiskyFoundOff: {Value: []string{"Gemfile"}, Lock: levels.Stricter},
	}}}
	repo := &store.StoredLevel{Level: levels.Level{Ref: levelsRepo, Settings: map[levels.Setting]levels.Entry{
		levels.RiskyFoundOff: {Value: []string{"db/migrate/**", "Gemfile.lock"}},
	}}}
	chain := store.StoredChain{Org: org, Repo: repo}
	off := func(v any) store.Change {
		return store.Change{Setting: levels.RiskyFoundOff, Op: store.SetValue, Value: v}
	}
	const refused = "may only make found files not treated as risky stricter (from the workspace)"
	for name, tc := range map[string]struct {
		c    store.Change
		want string
	}{
		"back on, old entry kept": {off([]string{"db/migrate/**"}), ""},
		"unchanged":               {off([]string{"db/migrate/**", "Gemfile.lock"}), ""},
		"allowed one off":         {off([]string{"db/migrate/**", "Gemfile.lock", "gemfile"}), ""},
		"new one off":             {off([]string{"db/migrate/**", "package.json"}), refused},
		"can't be read":           {off([]any{"db/migrate/**", 3}), "Nothing"},
	} {
		err := heldAllowed(chain, server, []store.Change{tc.c})
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", name, err)
		case tc.want != "" && err == nil:
			t.Errorf("%s: allowed, want refused", name)
		case tc.want == refused && !strings.Contains(err.Error(), tc.want):
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// A save that refuses keeps the 409 of every "only stricter" refusal.
	var he *heldSaveError
	if err := heldAllowed(chain, server, []store.Change{off([]string{"package.json"})}); !errors.As(err, &he) || he.code != http.StatusConflict {
		t.Fatalf("new one off: %v, want a 409", err)
	}
}
