package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// What the old Rules page kept, held by the panels that save it now.

// pressOnce posts id's panel with set over it as the page was opened, saying yes
// to nothing.
func (p *panelSite) pressOnce(id string, form, set url.Values) string {
	p.t.Helper()
	sent := url.Values{}
	for k, v := range form {
		sent[k] = v
	}
	for k, v := range set {
		sent[k] = v
	}
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/"+id, sent)
	return body
}

// Each panel that shows a part of the merge rules saves that part alone: the
// repository's own lines, its last line, its merge queue and every other part
// stay exactly as they were.
func TestPanelSavesOnePartOfTheRules(t *testing.T) {
	t.Parallel()
	own := ownFolderRules(t)
	own.Queue, own.NeedsNoTests = "host", nil
	for id, c := range map[string]struct {
		set    url.Values
		expect func(*mergerule.Policy)
	}{
		"approval":   {url.Values{"merge.other_person": {"on"}}, func(p *mergerule.Policy) { p.Review.OtherPerson = true }},
		"z_reported": {url.Values{"merge.agent_checks": {"off"}}, func(p *mergerule.Policy) { p.AgentChecks = false }},
	} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			p.hl.set(&p.hl.repo, levelsRepo, levels.Merge, levels.Entry{Value: own})
			p.app.LevelsChanged()
			if body := p.save(id, c.set); !strings.Contains(body, "Saved: ") {
				t.Fatalf("not saved:\n%s", panelText(body))
			}
			want := own
			c.expect(&want)
			got, _ := p.saved(levels.Merge).(mergerule.Policy)
			if !reflect.DeepEqual(got.Normalize(), want.Normalize()) {
				t.Errorf("saved\n%+v, want\n%+v", got, want)
			}
		})
	}
	// The brake and the trusted accounts are settings of their own: saving
	// them never writes the rules.
	for id, set := range map[string]url.Values{"speed": {"merge.max_per_hour": {"10"}}, "z_trusted": {"reviewers": {"some-bot"}}, "broken": {"merge.stop_after_break": {"until_person"}}} {
		p := newPanelSite(t)
		p.hl.set(&p.hl.repo, levelsRepo, levels.Merge, levels.Entry{Value: own})
		p.app.LevelsChanged()
		p.save(id, set)
		if got, _ := p.saved(levels.Merge).(mergerule.Policy); !reflect.DeepEqual(got, own) {
			t.Errorf("%s changed the rules: %+v", id, got)
		}
	}
}

// A level above that locks a setting, or allows it only stricter, holds in the
// panel: nothing is saved, whatever a post says, and with the levels unread
// nothing is saved either (fail closed).
func TestPanelsHoldToTheLevelsAbove(t *testing.T) {
	t.Parallel()
	careful, _ := mergerule.Preset("only_docs")
	for _, c := range []struct {
		id  string
		set levels.Setting
		// above is the workspace's value; key and looser what the post sends.
		above       any
		key, looser string
	}{
		{"level", levels.Merge, careful, "merge", "tests_pass"},
		{"speed", levels.MaxPerHour, 10, "merge.max_per_hour", "60"},
		{"broken", levels.StopAfterBreak, mergerule.StopUntilPerson, "merge.stop_after_break", "off"},
		{"z_fresh", levels.FreshBase, true, "merge.fresh_base", "off"},
		{"z_carry", levels.ApprovalCarriesOver, false, "merge.approval_carries_over", "on"},
		{"qa", levels.QA, "off", "qa", "after_deploy"},
		{"z_one", levels.OneAtATime, []string{"go.sum"}, "routing.one_at_a_time", ""},
	} {
		for _, mode := range []string{"locked", "stricter", "unread"} {
			t.Run(c.id+" "+mode, func(t *testing.T) {
				t.Parallel()
				p := newPanelSite(t)
				p.hl.setWorkspace(c.set, levels.Entry{Value: c.above})
				p.app.LevelsChanged()
				form := panelForm(p.open(c.id)) // opened before the level above changed
				switch mode {
				case "locked":
					p.hl.setWorkspace(c.set, levels.Entry{Value: c.above, Lock: levels.Locked})
				case "stricter":
					p.hl.setWorkspace(c.set, levels.Entry{Value: c.above, Lock: levels.Stricter})
				case "unread":
					p.hl.setFail(true)
				}
				p.app.LevelsChanged()
				set := url.Values{c.key: {c.looser}}
				body := p.pressOnce(c.id, form, set)
				if strings.Contains(body, `class="ui-looser"`) { // a yes doesn't help
					_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/"+c.id, panelUseIt(body))
				}
				p.hl.setFail(false)
				if strings.Contains(body, "Saved: ") || p.saved(c.set) != nil {
					t.Errorf("saved %v:\n%s", p.saved(c.set), panelText(body))
				}
				if st, ok := p.app.Settings.Get("acme/app"); ok && st.UpdatedBy != "" {
					t.Errorf("the saved row was written: %+v", st)
				}
			})
		}
	}
}

// says answers yes, or err, about every repository.
func says(yes bool, err error) func(context.Context, string) (bool, error) {
	return func(context.Context, string) (bool, error) { return yes, err }
}

// While a repository's saved settings are being moved to levels, or it can't
// be told, a save of one waits and saves nothing.
func TestPanelsWaitWhileSettingsAreMoved(t *testing.T) {
	t.Parallel()
	for name, moving := range map[string]func(context.Context, string) (bool, error){
		"moving":     says(true, nil),
		"can't tell": says(false, errors.New("database down")),
	} {
		p := newPanelSite(t)
		form := panelForm(p.open("limits"))
		p.app.UseLevelsMoving(moving)
		body := p.pressOnce("limits", form, url.Values{"claim_minutes": {"60"}})
		if p.saved(levels.ClaimMinutes) != nil || strings.Contains(body, "Saved: ") {
			t.Errorf("%s: saved %v:\n%s", name, p.saved(levels.ClaimMinutes), panelText(body))
		}
	}
}

// The repository's own settings count only for the repository with their ID:
// while it can't be read nothing is saved, and what is saved stays.
func TestPanelNeedsTheRepositoryID(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.ReviewParallel = 1 }); err != nil {
		t.Fatal(err)
	}
	withRepoIDs(app, &repoIDHost{}) // no ID can be read
	_, _, body := panelHX(t, noFollow(), site.URL, http.MethodPost, "/r/acme/app/panel/reviewers", url.Values{"review_parallel": {"3"}, "confirm": {"1"}})
	if strings.Contains(body, "Saved: ") {
		t.Errorf("saved while the ID can't be read:\n%s", panelText(body))
	}
	if st := app.Settings.For("acme/app"); st.ReviewParallel != 1 {
		t.Errorf("reviewers %d, want the 1 that was saved", st.ReviewParallel)
	}
}

// Another change saved while a panel's save is under way isn't lost.
func TestPanelKeepsAChangeMadeMeanwhile(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	c := noFollow()
	_, _, open := panelHX(t, c, site.URL, http.MethodGet, "/r/acme/app/panel/reviewers", nil)
	form := panelForm(open)
	form.Set("review_parallel", "1")
	changed := false
	app.Settings.CurrentID = func(context.Context, string) (string, string) {
		if !changed {
			changed = true
			if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
				t.Error(err)
			}
		}
		return "github", "123"
	}
	_, _, body := panelHX(t, c, site.URL, http.MethodPost, "/r/acme/app/panel/reviewers", form)
	if st := app.Settings.For("acme/app"); !changed || st.ReviewParallel != 1 || !st.StartsPaused {
		t.Errorf("reviewers %d, starts paused %v, want 1 and true:\n%s", st.ReviewParallel, st.StartsPaused, panelText(body))
	}
}

// An admin whose right was taken away, or can't be confirmed, saves nothing in
// a panel opened before.
func TestPanelAsksForAccessAgain(t *testing.T) {
	t.Parallel()
	for perm, says := range map[string]string{"write": "admin", "outage": "Try again in a minute"} {
		p := newPanelSite(t)
		form := panelForm(p.open("speed"))
		p.h.mu.Lock()
		p.h.octo = perm // the kept answer still says admin
		p.h.mu.Unlock()
		body := p.pressOnce("speed", form, url.Values{"merge.max_per_hour": {"10"}})
		if p.saved(levels.MaxPerHour) != nil || !strings.Contains(body, "Nothing was saved") || !strings.Contains(body, says) {
			t.Errorf("%s: saved %v:\n%s", perm, p.saved(levels.MaxPerHour), panelText(body))
		}
	}
}

// Entries the repository adds to the agents' branches add to the server's: a
// server's branch still counts, and taking one off asks first (panelAsks).
func TestPanelAgentBranchesAddToTheServers(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	server := p.app.Settings.Base.Agents.BranchPrefixes
	if len(server) == 0 {
		t.Fatal("the server names no agent branches")
	}
	p.save("z_det", url.Values{"agent_detection": {"bot/"}})
	cfg, err := p.app.repoConfigSaved(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{server[0], "bot/"} {
		if !strings.Contains(" "+strings.Join(cfg.Agents.BranchPrefixes, " ")+" ", " "+want+" ") {
			t.Errorf("%q doesn't count: %q", want, cfg.Agents.BranchPrefixes)
		}
	}
}

// panelRefuses are values the old Rules page's forms refused, each with what
// the panel says, posted to the panel that saves them now.
var panelRefuses = []struct{ id, key, value, says string }{
	{"z_det", "agent_detection", "bot/\n/bad", `The branch prefix "/bad" can't be used`},
	{"z_det", "agent_detection.accounts", "not a name", `The account "not a name" can't be used`},
	{"z_bn", "branch_name", "{type}/{slug}", "must have {issue} or {task}"},
	{"z_bn", "branch_name", "{nope}-{issue}", "{nope} is not a placeholder"},
	{"z_bt", "branch_types", "enhancement: Feat!", "must be 1 to 20 characters"},
	{"z_bt", "branch_types", "enhancement", "Write each line as a name, a colon and its value"},
	{"z_size", "merge.train_size.other", "50", "from 2 to 20"},
	{"z_train", "merge.train", "sometimes", "Pick one of the choices"},
	{"planner", "planner", "sometimes", "Pick one of the choices"},
	{"z_ideas", "ideas", "maybe", "Pick one of the choices"},
	{"improver", "improver", "hourly", "Pick one of the choices"},
	{"qa", "qa", "always", "Pick one of the choices"},
	{"qa", "qa_url", "not a url", "Give the app's https:"},
	{"z_labels", "plan_label", "a,b", "without commas"},
	{"speed", "merge.max_per_hour.other", "-5", "from 1 to 1000"},
	{"z_alone", "merging.standalone_folders", "a/[b", "has a wildcard"},
	{"z_found", "risky_found_off", "nothing/found", "isn't one of the files Mergepace found"},
	{"level", "merge", "nope", "Pick one of the choices"},
	{"who", "mode", "fly", "Pick one of the choices"},
}

// A value the old page refused is refused in its panel too, with what is
// wrong: nothing is saved, and no yes to a "Looser:" question saves it.
func TestPanelRefusesWhatTheOldPageRefused(t *testing.T) {
	t.Parallel()
	for _, c := range panelRefuses {
		t.Run(c.key+"="+c.value, func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			form := panelForm(p.open(c.id))
			form.Set(c.key, c.value)
			body := p.pressOnce(c.id, form, nil)
			if strings.Contains(body, `class="ui-looser"`) {
				t.Errorf("asked first instead of refusing:\n%s", panelText(body))
				_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/"+c.id, panelUseIt(body))
			}
			if strings.Contains(body, "Saved: ") || !strings.Contains(body, "Nothing was saved") || !strings.Contains(body, c.says) {
				t.Errorf("want %q refused with %q:\n%s", c.value, c.says, panelText(body))
			}
			if n := len(p.hl.savesMade()); n != 0 {
				t.Errorf("%d saves at levels", n)
			}
		})
	}
}

// The panels TestPanelsHoldToTheLevelsAbove doesn't name, each the home now of
// a part the old page held under a lock from above (TestRulesStandaloneFoldersLocked,
// TestNoTestsUnderOnlyStricterRefused, TestHeldRulesSaveLocked): a lock, or
// levels that can't be read, save nothing, with or without a yes.
func TestPanelsHoldToTheLevelsAboveToo(t *testing.T) {
	t.Parallel()
	careful, _ := mergerule.Preset("only_docs")
	for _, c := range []struct {
		id      string
		set     levels.Setting
		above   any
		key, to string
		// stricter: the change is looser than the level above, so a
		// "stricter" lock refuses it too.
		stricter bool
	}{
		{"notests", levels.Merge, careful, "merge.needs_no_tests", "notes", true},
		{"approval", levels.Merge, careful, "merge.other_person", "on", false},
		{"risky", levels.RiskyFiles, []string{"auth/**"}, "risky_files", "only/this/**", true},
		{"z_det", levels.AgentDetection, levels.Detection{BranchPrefixes: []string{"bot/"}}, "agent_detection", "other/", false},
		{"z_trusted", levels.Reviewers, []string{"trusted-bot"}, "reviewers", "some-bot", true},
		{"z_size", levels.TrainSize, 6, "merge.train_size", "10", false},
		{"flaky", levels.RerunFailedOnMain, false, "ci.rerun_failed_on_main", "on", true},
		{"stuck", levels.RecoveryMode, "tell", "recovery.mode", "fix", true},
		{"z_bn", levels.BranchName, "{type}/{issue}-{slug}", "branch_name", "work/{issue}", false},
	} {
		modes := []string{"locked", "unread"}
		if c.stricter {
			modes = append(modes, "stricter")
		}
		for _, mode := range modes {
			t.Run(c.id+" "+mode, func(t *testing.T) {
				t.Parallel()
				p := newPanelSite(t)
				p.app.Config.Lock.Merge = config.MergeLock{Mode: config.LockOpen} // Needs no tests is offered
				p.hl.setWorkspace(c.set, levels.Entry{Value: c.above})
				p.app.LevelsChanged()
				form := panelForm(p.open(c.id)) // opened before the lock
				switch mode {
				case "locked":
					p.hl.setWorkspace(c.set, levels.Entry{Value: c.above, Lock: levels.Locked})
				case "stricter":
					p.hl.setWorkspace(c.set, levels.Entry{Value: c.above, Lock: levels.Stricter})
				default:
					p.hl.setFail(true)
				}
				p.app.LevelsChanged()
				body := p.pressOnce(c.id, form, url.Values{c.key: {c.to}})
				if strings.Contains(body, `class="ui-looser"`) {
					_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/"+c.id, panelUseIt(body))
				}
				p.hl.setFail(false)
				if strings.Contains(body, "Saved: ") || p.saved(c.set) != nil || !strings.Contains(body, "Nothing was saved") {
					t.Errorf("saved %v:\n%s", p.saved(c.set), panelText(body))
				}
				if st, ok := p.app.Settings.Get("acme/app"); ok && st.UpdatedBy != "" {
					t.Errorf("the saved row was written: %+v", st)
				}
			})
		}
	}
}

// panelTwice are panels with two values each, the first saved and the second
// sent later from the panel as it was opened before: the homes now of the old
// page's forms that checked the version they were shown at (TestAgentPRsStale,
// TestBranchNamesStale, TestNoTestsStaleVersion, TestAnswersStaleVersion,
// TestSetForYouControls, TestRulesSaveStale, TestRulesMergeTrain).
var panelTwice = []struct {
	id, key, first, late string
	set                  levels.Setting
}{
	{"z_det", "agent_detection", "bot/", "other/", levels.AgentDetection},
	{"z_bn", "branch_name", "work/{issue}", "x/{issue}", levels.BranchName},
	{"z_bt", "branch_types", "bug: fix", "bug: hotfix", levels.BranchTypes},
	{"notests", "merge.needs_no_tests", "notes", "other", levels.Merge},
	{"level", "merge", "people_approve", "small_changes", levels.Merge},
	{"atonce", "agents", "2", "3", levels.Agents},
	{"broken", "merge.stop_after_break", "until_person", "off", levels.StopAfterBreak},
	{"z_trusted", "reviewers", "one-bot", "two-bot", levels.Reviewers},
	{"qa", "qa", "daily", "after_deploy", levels.QA},
	{"errors", "app_errors.act", "ask", "fix", levels.AppErrorsAct},
	{"who", "mode", "watch_only", "hand_out_work", levels.Mode},
	{"z_size", "merge.train_size", "10", "20", levels.TrainSize},
	{"stuck", "recovery.mode", "off", "fix", levels.RecoveryMode},
}

// A panel opened before somebody else saved its value saves nothing over it,
// and says so.
func TestPanelsRefuseAValueChangedMeanwhile(t *testing.T) {
	t.Parallel()
	for _, c := range panelTwice {
		t.Run(c.id, func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			p.app.Config.Lock.Merge = config.MergeLock{Mode: config.LockOpen} // Needs no tests is offered
			late := panelForm(p.open(c.id))
			if body := p.save(c.id, url.Values{c.key: {c.first}}); !strings.Contains(body, "Saved: ") {
				t.Fatalf("the first save:\n%s", panelText(body))
			}
			first := p.saved(c.set)
			late.Set(c.key, c.late)
			body := p.pressOnce(c.id, late, nil)
			if strings.Contains(body, `class="ui-looser"`) {
				_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/"+c.id, panelUseIt(body))
			}
			if strings.Contains(body, "Saved: ") || !strings.Contains(body, "Nothing was saved") || !reflect.DeepEqual(p.saved(c.set), first) {
				t.Errorf("saved %v over %v:\n%s", p.saved(c.set), first, panelText(body))
			}
		})
	}
}

// Somebody who isn't an admin, or whose access can't be checked, saves
// nothing in any of these panels (TestAgentPRsReadOnlyAndAdminCheck,
// TestBranchNamesNotAdmin, TestNoTestsAdminsOnly, TestAnswersReadOnly,
// TestSetForYouOnlyAdmins, TestRulesSaveOnlyAdmins, TestErrorsQuestionReadOnly).
func TestPanelsOnlyAdminsSave(t *testing.T) {
	t.Parallel()
	for _, c := range panelTwice {
		for _, perm := range []string{"write", "none", "outage"} {
			t.Run(c.id+" "+perm, func(t *testing.T) {
				t.Parallel()
				p := newPanelSite(t)
				p.app.Config.Lock.Merge = config.MergeLock{Mode: config.LockOpen}
				form := panelForm(p.open(c.id))
				p.setPerm(perm)
				form.Set(c.key, c.first)
				body := p.pressOnce(c.id, form, nil)
				if strings.Contains(body, `class="ui-looser"`) {
					_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/"+c.id, panelUseIt(body))
				}
				if strings.Contains(body, "Saved: ") || !strings.Contains(body, "Nothing was saved") || p.saved(c.set) != nil {
					t.Errorf("saved %v:\n%s", p.saved(c.set), panelText(body))
				}
			})
		}
	}
}

// A panel that shows one part of the merge rules keeps the parts it doesn't
// show: the folders that need no tests and the code host's queue too
// (TestNoTestsKeptBySaves), and a ready-made level keeps the trusted accounts
// and the brake, which are no part of it (TestPresetKeepsTrustedReviewers,
// TestAnswersKeepServerBrake).
func TestSmallPanelsKeepWhatTheyDontShow(t *testing.T) {
	t.Parallel()
	own := ownFolderRules(t)
	own.Queue, own.NeedsNoTests = "host", []string{"notes/**"}
	for id, set := range map[string]url.Values{
		"approval":   {"merge.other_person": {"on"}},
		"z_reported": {"merge.agent_checks": {"off"}},
		"notests":    {"merge.needs_no_tests": {"notes\nother"}},
	} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			p.app.Config.Lock.Merge = config.MergeLock{Mode: config.LockOpen}
			p.hl.set(&p.hl.repo, levelsRepo, levels.Merge, levels.Entry{Value: own})
			p.app.LevelsChanged()
			if body := p.save(id, set); !strings.Contains(body, "Saved: ") {
				t.Fatalf("not saved:\n%s", panelText(body))
			}
			got, _ := p.saved(levels.Merge).(mergerule.Policy)
			if got.Queue != "host" || !slices.Contains(got.NeedsNoTests, "notes/**") {
				t.Errorf("queue %q, needs no tests %q: want host and notes/** kept", got.Queue, got.NeedsNoTests)
			}
			if !slices.ContainsFunc(got.Rules, func(r mergerule.Rule) bool { return r.Name == "Billing" }) {
				t.Errorf("the folder's own line went: %+v", got.Rules)
			}
		})
	}
	t.Run("level", func(t *testing.T) {
		t.Parallel()
		p := newPanelSite(t)
		p.save("z_trusted", url.Values{"reviewers": {"some-bot"}})
		p.save("broken", url.Values{"merge.stop_after_break": {"until_person"}})
		p.save("speed", url.Values{"merge.max_per_hour": {"10"}})
		if body := p.save("level", url.Values{"merge": {"people_approve"}}); !strings.Contains(body, "Saved: ") {
			t.Fatalf("not saved:\n%s", panelText(body))
		}
		if got := p.saved(levels.Reviewers); !reflect.DeepEqual(got, []string{"some-bot"}) {
			t.Errorf("trusted accounts %v", got)
		}
		if got := p.saved(levels.StopAfterBreak); got != mergerule.StopUntilPerson {
			t.Errorf("brake %v", got)
		}
		if got := p.saved(levels.MaxPerHour); got != 10 {
			t.Errorf("merges an hour %v", got)
		}
	})
}

// An admin held for too many refused changes saves nothing in a panel, and is
// told until when (TestSettingsSaveRefusedTooOften).
func TestPanelHoldsWhoWasRefusedTooOften(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := panelForm(p.open("speed"))
	holdForRefusals(p.app, "octo", 1)
	body := p.pressOnce("speed", form, url.Values{"merge.max_per_hour": {"10"}})
	if p.saved(levels.MaxPerHour) != nil || !strings.Contains(body, "Nothing was saved: Too many changes were refused") || !strings.Contains(body, "Try again after") {
		t.Errorf("saved %v:\n%s", p.saved(levels.MaxPerHour), panelText(body))
	}
}

// A panel with several questions saves only the one changed: one left as
// shown keeps following the workspace's value
// (TestRulesRerunUnchangedSaveFollowsLevels, TestFormSaveKeepsFollowingTheWorkspace).
func TestPanelLeavesAnUntouchedQuestionToTheWorkspace(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.hl.setWorkspace(levels.RerunFailedOnMain, levels.Entry{Value: true})
	p.app.LevelsChanged()
	if body := p.save("flaky", url.Values{"ci.rerun_stopped_on_pulls": {"on"}}); !strings.Contains(body, "Saved: ") {
		t.Fatalf("not saved:\n%s", panelText(body))
	}
	if got := p.saved(levels.RerunFailedOnMain); got != nil {
		t.Errorf("the repository saved %v of its own: it no longer follows the workspace", got)
	}
}

// A save while the repository's saved settings are given up (the copy to
// levels failed) saves nothing and says why (TestLevelsGivenUpRowReadOnly).
func TestPanelRefusesWhileSettingsAreGivenUp(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	fl := heldLevels(app)
	kl := &keptLevels{fakeLevels: fl}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return kl })
	kl.setKept(givenUpRow(app))
	c := noFollow()
	_, _, open := panelHX(t, c, site.URL, http.MethodGet, "/r/acme/app/panel/issues", nil)
	form := panelForm(open)
	form.Set("label", "go")
	_, _, body := panelHX(t, c, site.URL, http.MethodPost, "/r/acme/app/panel/issues", form)
	if st, _ := app.Settings.Get("acme/app"); st.Label == "go" || len(fl.savesMade()) != 0 || !strings.Contains(body, "Nothing was saved") || !strings.Contains(body, "can't be changed yet") {
		t.Errorf("label %q, %d saves:\n%s", st.Label, len(fl.savesMade()), panelText(body))
	}
}

// A post that leaves out the versions its values were shown at saves nothing,
// as a page from before would (TestRulesSaveMissingVersion).
func TestPanelRefusesAPostWithoutItsVersions(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := panelForm(p.open("speed"))
	dropped := 0
	for k := range form {
		if strings.HasPrefix(k, "v.") {
			form.Del(k)
			dropped++
		}
	}
	if dropped == 0 {
		t.Fatalf("the panel sends no versions: %v", form)
	}
	body := p.pressOnce("speed", form, url.Values{"merge.max_per_hour": {"10"}})
	if p.saved(levels.MaxPerHour) != nil || !strings.Contains(body, "Nothing was saved") {
		t.Errorf("saved %v:\n%s", p.saved(levels.MaxPerHour), panelText(body))
	}
}
