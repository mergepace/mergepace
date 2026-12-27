package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// panelAsks says for every question of a repository's panels whether a change
// from the defaults (or from what From sets first) asks "Looser:", and whether
// its Undo does. The answers are the directions of internal/levels and what
// today's forms ask, written down by hand: the panel's own code has no say.
var panelAsks = []struct {
	id, key, value string
	from           url.Values
	asks, undo     bool
	own            string // the address the panel saves at, when not its own: the key's last part is the field
}{
	{id: "issues", key: "label", value: "todo"},
	{id: "issues", key: "sources.github", value: "off"},
	{id: "z_labels", key: "urgent_label", value: "now"},
	{id: "z_labels", key: "strong_label", value: "hard"},
	{id: "z_labels", key: "light_label", value: "easy"},
	{id: "z_labels", key: "question_label", value: "ask-me", asks: true, undo: true},
	{id: "z_labels", key: "plan_label", value: "a-plan"},
	{id: "errors", key: "app_errors.act", value: "ask", asks: true},
	{id: "errors", key: "app_errors.act", value: "fix", asks: true},
	{id: "z_into", key: "app_errors.tasks_in", value: "issues", asks: true},
	{id: "order", key: "focus", value: "bug"},
	{id: "z_one", key: "routing.one_at_a_time", value: "go.mod", undo: true},
	{id: "z_ff", key: "routing.folders_first", value: "off", asks: true},
	{id: "z_prompt", key: "instructions", value: "Work on {task}.", undo: true},
	{id: "reviewers", key: "review_parallel", value: "3", asks: true},
	{id: "reviewers", key: "review_parallel", value: "1", undo: true},
	{id: "planner", key: "planner", value: "questions", asks: true},
	{id: "z_ideas", key: "ideas", value: "decide", asks: true},
	{id: "z_ptasks", key: "tasks.planner_tasks", value: "github", asks: true},
	{id: "z_skip", key: "planner_skip_limit", value: "10", asks: true},
	{id: "z_skip", key: "planner_skip_limit", value: "0", asks: true},
	{id: "z_pday", key: "planner_daily", value: "50", asks: true},
	{id: "z_pday", key: "planner_daily", value: "10", undo: true},
	{id: "z_follow", key: "planner_follow_up_tasks", value: "on", asks: true},
	{id: "security", key: "security", value: "weekly", asks: true},
	{id: "qa", key: "qa", value: "after_deploy", asks: true},
	{id: "qa", key: "qa_url", value: "https://app.example.com", from: url.Values{"qa": {"daily"}}},
	{id: "docs", key: "docs.watch", value: "src/", from: url.Values{"docs_tasks": {"on"}, "docs.watch": {"lib/"}}, asks: true, undo: true},
	{id: "docs", key: "docs.paths", value: "guide/**", from: url.Values{"docs_tasks": {"on"}, "docs.watch": {"lib/"}}},
	{id: "docs", key: "docs.watch", value: "lib/", asks: true}, // the default is on, once there is a folder
	{id: "docs", key: "docs_tasks", value: "off", from: url.Values{"docs.watch": {"lib/"}}, undo: true},
	{id: "z_notes", key: "release_notes", value: "weekly", asks: true},
	{id: "z_notes", key: "release_notes_path", value: "NEWS.md"},
	{id: "sorter", key: "triage", value: "on", asks: true},
	{id: "improver", key: "improver", value: "daily", asks: true},
	{id: "z_iday", key: "improver_daily", value: "10", asks: true},
	{id: "z_iday", key: "improver_daily", value: "1", undo: true},
	{id: "helper", key: "suggestions.apply", value: "ask", undo: true},
	{id: "z_checks", key: "recovery.checks_a_month", value: "1000", asks: true},
	{id: "z_ranges", key: "suggestions.ranges.review_parallel", value: "1 to 4", asks: true},
	{id: "z_ranges", key: "suggestions.ranges.agents", value: "4 to 16", asks: true},
	{id: "z_ranges", key: "suggestions.ranges.max_open_per_folder", value: "1 to 4", asks: true},
	{id: "atonce", key: "agents", value: "20", asks: true},
	{id: "atonce", key: "agents", value: "2", undo: true},
	{id: "z_fewest", key: "agents.fewest", value: "2", asks: true},
	{id: "z_starts", key: "start_budget", value: "200", asks: true},
	{id: "z_starts", key: "start_budget", value: "10", undo: true},
	{id: "z_nostart", key: "starts_paused", value: "on", undo: true},
	{id: "z_aim", key: "aim_hours", value: "8"},
	{id: "z_mot", key: "max_open_tasks", value: "10000", asks: true},
	{id: "z_mot", key: "max_open_tasks", value: "100", undo: true},
	{id: "z_mw", key: "max_waiting", value: "500", asks: true},
	{id: "z_mw", key: "max_waiting", value: "20", undo: true},
	{id: "perfolder", key: "max_open_per_folder", value: "8", asks: true},
	{id: "hours", key: "quiet_hours", value: "workdays", undo: true},
	{id: "budget", key: "usage_budgets", value: "500M", undo: true},
	{id: "budget", key: "usage_budgets", value: "900M", from: url.Values{"usage_budgets": {"500M"}}, asks: true, undo: true},
	{id: "budget", key: "usage_budgets.reached", value: "notify", from: url.Values{"usage_budgets": {"500M"}}, asks: true, undo: true},
	{id: "budget", key: "usage_budgets.each", value: "day", from: url.Values{"usage_budgets": {"500M"}}, asks: true, undo: true},
	{id: "z_plim", key: "plan_limit", value: "100", asks: true},
	{id: "z_plim", key: "plan_limit", value: "80", undo: true},
	{id: "z_left", key: "use_leftover", value: "on", asks: true},
	{id: "limits", key: "claim_minutes", value: "240", asks: true},
	{id: "limits", key: "claim_minutes", value: "60", undo: true},
	{id: "limits", key: "run_minutes", value: "360", asks: true},
	{id: "limits", key: "run_minutes", value: "60", undo: true},
	{id: "limits", key: "review_rounds", value: "5", asks: true},
	{id: "limits", key: "review_rounds", value: "2", undo: true},
	{id: "z_usage", key: "run_usage.builder", value: "2M", asks: true, undo: true},
	{id: "z_usage", key: "run_usage.reviewer", value: "2M", asks: true, undo: true},
	{id: "z_usage", key: "run_usage.planner", value: "2M", asks: true, undo: true},
	{id: "z_usage", key: "run_usage.improver", value: "2M", asks: true, undo: true},
	{id: "z_rruns", key: "run_reviews", value: "10", asks: true},
	{id: "z_rruns", key: "run_reviews", value: "1", undo: true},
	{id: "z_truns", key: "run_tasks", value: "5", asks: true},
	{id: "z_truns", key: "run_tasks", value: "1", undo: true},
	{id: "z_big", key: "biggest_task", value: "5M", undo: true},
	{id: "z_big", key: "biggest_task.hold", value: "on", from: url.Values{"biggest_task": {"5M"}}, undo: true},
	{id: "r2", key: "pr_checklist.tests", value: "0", own: "/settings/merge", asks: true},
	{id: "r2", key: "pr_checklist.docs", value: "0", own: "/settings/merge", asks: true},
	{id: "r2", key: "pr_checklist.change_note", value: "0", own: "/settings/merge", asks: true},
	{id: "z_listfiles", key: "pr_checklist.code_files", value: "**/*.go", own: "/settings/merge"},
	{id: "z_listfiles", key: "pr_checklist.test_files", value: "**/*_test.go", own: "/settings/merge"},
	{id: "z_listfiles", key: "pr_checklist.docs_files", value: "docs/**", own: "/settings/merge"},
	{id: "z_listfiles", key: "pr_checklist.change_note_files", value: "changes/**", own: "/settings/merge"},
	{id: "z_must", key: "must_read.not_received", value: "warn", asks: true},
	{id: "z_must", key: "must_read.not_received", value: "block_merge", undo: true},
	{id: "z_skills", key: "skills_only", value: "on", undo: true},
	{id: "code", key: "prompts.about_code", value: "off", undo: true},
	{id: "files", key: "repo_files", value: "required", undo: true},
	{id: "files", key: "repo_files", value: "off", asks: true, undo: true},
	{id: "z_filekind", key: "repo_files.each", value: "license: off", asks: true, undo: true},
	{id: "level", key: "merge", value: "tests_pass", asks: true},
	{id: "level", key: "merge", value: "people_approve", undo: true},
	{id: "who", key: "mode", value: "watch_only", undo: true},
	{id: "z_merges", key: "mergepace_merges", value: "off", undo: true},
	{id: "z_merges", key: "mergepace_merges", value: "on", from: url.Values{"mergepace_merges": {"off"}}, asks: true},
	{id: "risky", key: "merge.risky", value: "reviewer:1", asks: true},
	{id: "risky", key: "merge.risky", value: "reviewer:2", asks: true, undo: true},
	{id: "risky", key: "risky_files", value: "only/this/**", asks: true, undo: true},
	{id: "approval", key: "merge.other_person", value: "on", undo: true},
	{id: "z_trusted", key: "reviewers", value: "some-bot", asks: true},
	{id: "z_carry", key: "merge.approval_carries_over", value: "on", asks: true},
	{id: "z_reported", key: "merge.agent_checks", value: "on", undo: true},
	{id: "speed", key: "merge.max_per_hour", value: "60", asks: true},
	{id: "speed", key: "merge.max_per_hour", value: "10", undo: true},
	{id: "z_train", key: "merge.train", value: "off", undo: true},
	{id: "z_size", key: "merge.train_size", value: "10"},
	{id: "z_trains", key: "merge.trains_at_once", value: "3", asks: true},
	{id: "z_trains", key: "merge.trains_at_once", value: "1", undo: true},
	{id: "z_fresh", key: "merge.fresh_base", value: "off", asks: true},
	{id: "z_alone", key: "merging.standalone_folders", value: "docs/changes", asks: true},
	{id: "z_linked", key: "merging.linked_folders", value: "backend/migrations + backend/db", undo: true},
	{id: "flaky", key: "ci.rerun_stopped_on_pulls", value: "on", asks: true},
	{id: "flaky", key: "ci.rerun_reported_flaky_on_pulls", value: "on", asks: true},
	{id: "cantopen", key: "handoff.open_pull_request", value: "on", asks: true},
	{id: "broken", key: "merge.stop_after_break", value: "until_person", undo: true},
	{id: "broken", key: "merge.stop_after_break", value: "off", asks: true},
	{id: "broken", key: "merge.auto_revert", value: "on", asks: true},
	{id: "flaky", key: "ci.rerun_failed_on_main", value: "on", asks: true},
	{id: "conflict", key: "conflicts", value: "off"},
	{id: "conflict", key: "branch_updates", value: "on"},
	{id: "stuck", key: "recovery.mode", value: "fix", asks: true},
	{id: "stuck", key: "recovery.mode", value: "off", undo: true},
	{id: "z_after", key: "recovery.after_minutes", value: "60"},
	{id: "z_acts", key: "recovery.actions_a_day", value: "25", asks: true},
	{id: "z_det", key: "agent_detection", value: "other/", from: url.Values{"agent_detection": {"mine/"}}, asks: true, undo: true},
	{id: "z_det", key: "agent_detection.accounts", value: "some-bot", undo: true},
	{id: "z_bn", key: "branch_name", value: "work/{issue}"},
	{id: "z_bt", key: "branch_types", value: "bug: fix", undo: true},
}

// askedElsewhere are the questions the table can't change on this test site.
var askedElsewhere = map[string]string{
	"sources.builtin": "needs the database's own list", "quiet_hours.start": "part of quiet_hours", "quiet_hours.end": "part of quiet_hours", "quiet_hours.days": "part of quiet_hours",
	"recovery.helper": "one choice here", "app_errors.helper_sees": "TestPanelKeepsTheNarrowRules", "risky_found_off": "TestPanelKeepsTheNarrowRules", "ci.trusted_statuses": "TestPanelTrustedStatusNeedsItsAccount",
}

func TestPanelAsksWhatTodayAsks(t *testing.T) {
	t.Parallel()
	tried := map[string]bool{}
	for _, c := range panelAsks {
		tried[c.key] = true
		t.Run(c.key+"="+c.value, func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			if c.from != nil {
				p.save(c.id, c.from)
			}
			if c.own != "" {
				ownFormAsks(t, p, c.id, c.own, c.key[strings.LastIndex(c.key, ".")+1:], c.value, c.asks, c.undo)
				return
			}
			at := "/r/acme/app/panel/" + c.id
			form := panelForm(p.open(c.id))
			form.Set(c.key, c.value)
			_, _, body := p.hx(http.MethodPost, at, form)
			if got := strings.Contains(body, `class="ui-looser"`); got != c.asks {
				t.Fatalf("asks: %v, want %v\n%s", got, c.asks, panelText(body))
			}
			if c.asks {
				_, _, body = p.hx(http.MethodPost, at, panelUseIt(body))
			}
			undo := panelUndoRe.FindStringSubmatch(body)
			if undo == nil {
				t.Fatalf("not saved with an Undo:\n%s", panelText(body))
			}
			_, _, back := p.hx(http.MethodPost, at, url.Values{"undo": {undo[1]}})
			if got := strings.Contains(back, `class="ui-looser"`); got != c.undo {
				t.Fatalf("Undo asks: %v, want %v\n%s", got, c.undo, panelText(back))
			}
			if !c.undo && !strings.Contains(back, "Saved: back as it was") {
				t.Errorf("Undo didn't save:\n%s", panelText(back))
			}
		})
	}
	names := featurelist.Names{Host: hostName, HostKey: config.SourceGitHub}
	p := newPanelSite(t)
	for _, f := range featurelist.All() {
		if _, ok := (panelSpot{repo: "acme/app"}).feature(t.Context(), p.app, f.ID); !ok {
			continue
		}
		for _, a := range f.For(names).Asks {
			if tried[a.Key] || askedElsewhere[a.Key] != "" || !strings.Contains(p.open(f.ID), `name="v.`+a.Key+`"`) {
				continue // tried, or closed: nothing here saves it
			}
			t.Errorf("%s asks about %s, which this table doesn't try", f.ID, a.Key)
		}
	}
}

// ownFormAsks is one line of panelAsks for a panel whose form has an address
// of its own: it asks, saves, and its Undo puts the setting back.
func ownFormAsks(t *testing.T, p *panelSite, id, at, field, value string, asks, undo bool) {
	t.Helper()
	form := p.form(id)
	if _, ok := form[field]; !ok {
		t.Fatalf("%s has no field %s: %v", id, field, form)
	}
	was := form.Get(field)
	form.Set(field, value)
	body := p.raw(http.MethodPost, at, form)
	if got := strings.Contains(body, `class="ui-looser"`); got != asks {
		t.Fatalf("asks: %v, want %v\n%s", got, asks, panelText(body))
	}
	if asks {
		if now := p.form(id).Get(field); now != was {
			t.Fatalf("saved %q before the yes", now)
		}
		body = p.raw(http.MethodPost, at, rawForm(panelUseIt(body)))
	}
	if now := p.form(id).Get(field); now != value {
		t.Fatalf("saved %q, want %q\n%s", now, value, panelText(body))
	}
	at, back := panelButton(t, body, "Undo")
	body = p.raw(http.MethodPost, at, rawForm(back))
	if got := strings.Contains(body, `class="ui-looser"`); got != undo {
		t.Fatalf("Undo asks: %v, want %v\n%s", got, undo, panelText(body))
	}
	if undo {
		p.raw(http.MethodPost, at, rawForm(panelUseIt(body)))
	}
	if now := p.form(id).Get(field); now != was {
		t.Errorf("Undo left %q, want %q", now, was)
	}
}

// The same questions while settings at levels are off, where the saved
// settings are compared: each asks as it does with them on.
func TestPanelAsksWithoutLevels(t *testing.T) {
	t.Parallel()
	tried := 0
	for _, c := range panelAsks {
		if len(c.from) > 0 {
			continue
		}
		site, app := settingsSite(t)
		p := &panelSite{t: t, srv: site, app: app, c: noFollow()}
		app.Config.AppErrors.Orgs = []string{"acme"}
		at := "/r/acme/app/panel/" + c.id
		form := panelForm(p.open(c.id))
		if _, open := form[c.key]; !open {
			continue // needs settings at levels, and says so
		}
		tried++
		form.Set(c.key, c.value)
		_, _, body := p.hx(http.MethodPost, at, form)
		if got := strings.Contains(body, `class="ui-looser"`); got != c.asks {
			t.Errorf("%s=%s asks: %v, want %v\n%s", c.key, c.value, got, c.asks, panelText(body))
		}
	}
	if tried < 50 {
		t.Errorf("only %d questions tried", tried)
	}
}

// What a kind of work is shows closed: one line for each, or None.
func TestPanelShowsKinds(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	wantIn(t, "none", panelText(p.open("z_kinds")), "None")
	p.hl.fakeLevels.set(&p.hl.fakeLevels.repo, levelsRepo, levels.Kinds, levels.Entry{Value: []reviewkinds.Kind{
		{Name: "Database", Files: []string{"db/**", "*.sql"}, Text: "Locks", Size: reviewkinds.SizeStrong, Builders: &reviewkinds.Builders{On: true}},
		{Name: "Design", Files: []string{"ui/**"}, Text: "Looks", Size: reviewkinds.SizeStandard, Advice: true},
	}})
	body := p.open("z_kinds")
	wantIn(t, "kinds", panelText(body), "Database: 2 file patterns, needed, builders told", "Design: 1 file pattern, advice only, builders not told")
	form := panelForm(body)
	form.Set("kinds", "Database: gone")
	p.hx(http.MethodPost, "/r/acme/app/panel/z_kinds", form)
	if got, _ := p.saved(levels.Kinds).([]reviewkinds.Kind); len(got) != 2 {
		t.Errorf("a panel wrote kinds: %+v", got)
	}
}

// A server that has merging off refuses to turn it on, as today's switch does.
func TestPanelMergesStaysOffWhereTheServerSaysSo(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Settings.Base.Merging.Enabled = false
	form := panelForm(p.open("z_merges"))
	form.Set("mergepace_merges", "on")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/z_merges", form)
	wantIn(t, "on", body, "this server has Mergepace merging off")
	wantNotIn(t, "on", body, "Saved: ", `class="ui-looser"`)
}

// Who merges goes through what a change of mode always did: refused while the
// server's file or the required check stands in the way, and told as a change
// of mode.
func TestPanelModeIsAChangeOfMode(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.save("who", url.Values{"mode": {"hand_out_work"}})
	told := func() (n int) {
		for _, e := range p.app.Events.Recent("acme/app", 100) {
			if e.Kind == events.ModeChanged {
				n++
			}
		}
		return n
	}
	if n := told(); n != 1 {
		t.Errorf("%d changes of mode told, want 1", n)
	}
	p.save("who", url.Values{"mode": {"full"}})
	if n := told(); n != 2 {
		t.Errorf("%d changes of mode told, want 2", n)
	}
	// While the code host requires the check, people couldn't merge under
	// "only watch".
	p.h.mu.Lock()
	p.h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `","integration_id":99}]}}]`
	p.h.mu.Unlock()
	form := panelForm(p.open("who"))
	form.Set("mode", "watch_only")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/who", form)
	wantIn(t, "watch only", body, "Turn off the required check first")
	if p.saved(levels.Mode) != "full" || told() != 2 {
		t.Errorf("mode is %v", p.saved(levels.Mode))
	}
	// Its file may hold the mode too.
	p.h.mu.Lock()
	p.h.rules = "[]"
	p.h.mu.Unlock()
	settleBackground(t, p.app) // the page's own reads end before the server changes
	p.app.Config.Lock.Modes = map[string]string{"mode": config.LockLocked}
	form.Set("mode", "hand_out_work")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/who", form)
	wantIn(t, "file", body, "Locked by this server's settings")
}

// With a sign-in that is too old, Sign out everywhere and Delete my account go
// to a new sign-in: nothing is said to be done.
func TestPanelFollowsANewSignIn(t *testing.T) {
	t.Parallel()
	site, _, ahead := linkSite(t)
	c, _ := signIn(t, site, "good")
	ahead.Store(int64(auth.FreshSignIn + time.Minute))
	for path, form := range map[string]url.Values{
		"/account/delete":     {"confirm": {"octo"}, "panel": {"/settings/panel/delme"}},
		signOutEverywherePath: {"panel": {"/settings/panel/signin"}},
	} {
		code, h, body := panelHX(t, c, site.URL, http.MethodPost, path, form)
		if code != http.StatusOK || !strings.HasPrefix(h.Get("HX-Redirect"), "/login/github?next=") || strings.Contains(body, "Saved") {
			t.Errorf("%s: %d, on to %q\n%s", path, code, h.Get("HX-Redirect"), body)
		}
	}
}

// Undo goes through the same rules as a save: a workspace's lock, an account's
// ID, and a token can't name a setting the levels keep.
func TestPanelUndoKeepsTheRules(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	body := p.save("z_alone", url.Values{"merging.standalone_folders": {"docs/changes"}})
	undo := panelUndoRe.FindStringSubmatch(body)[1]
	p.hl.fakeLevels.set(&p.hl.fakeLevels.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsNever, Lock: levels.Locked})
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/z_alone", url.Values{"undo": {undo}})
	wantIn(t, "locked above", body, "locked above this repository")
	if st, _ := p.app.Settings.Get("acme/app"); st.StandaloneFolders == nil || len(*st.StandaloneFolders) != 1 {
		t.Errorf("folders are %v after an Undo under a lock", st.StandaloneFolders)
	}
	token := url.Values{"k.merge.max_per_hour": {"900", "30"}}.Encode()
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/speed", url.Values{"undo": {token}})
	if p.saved(levels.MaxPerHour) != nil || strings.Contains(body, `class="ui-looser"`) || !strings.Contains(body, "Nothing was saved") {
		t.Errorf("a made-up Undo: saved %v\n%s", p.saved(levels.MaxPerHour), panelText(body))
	}
}

// A trusted status is saved with its account's ID or not at all.
func TestPanelTrustedStatusNeedsItsAccount(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := panelForm(p.open("z_ts"))
	form.Set("ci.trusted_statuses", "lint: nobody-by-this-name")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/z_ts", form)
	if got := p.saved(levels.TrustedStatuses); got != nil || !strings.Contains(body, "Nothing was saved") {
		t.Errorf("saved %v:\n%s", got, panelText(body))
	}
}

// Picking a ready-made level over the repository's own rules asks first and
// says what goes, also when nothing gets looser.
func TestPanelLevelOverOwnRulesAsks(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	rules, _ := mergerule.Preset("tests_pass")
	rules.Preset = ""
	rules.Rules = append(slices.Clone(rules.Rules), mergerule.Rule{Name: "Billing", When: mergerule.Cond{Touches: []string{"billing/**"}}, Then: rules.Rules[len(rules.Rules)-1].Then})
	p.hl.fakeLevels.set(&p.hl.fakeLevels.repo, levelsRepo, levels.Merge, levels.Entry{Value: rules})
	form := panelForm(p.open("level"))
	if form.Get("merge") != "own" {
		t.Fatalf("own rules show as %q", form.Get("merge"))
	}
	form.Set("merge", "people_approve")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/level", form)
	wantIn(t, "own rules", body, `class="ui-looser"`, "Billing")
	if got, _ := p.saved(levels.Merge).(mergerule.Policy); len(got.Rules) != len(rules.Rules) {
		t.Error("the repository's own rules went without a question")
	}
}

// Yes to a question is yes to the values it was asked about.
func TestPanelYesIsForTheValuesShown(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := panelForm(p.open("risky"))
	form.Set("risky_files", "a/**")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/risky", form)
	yes := panelUseIt(body)
	yes.Set("risky_files", "b/**")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/risky", yes)
	if p.saved(levels.RiskyFiles) != nil || !strings.Contains(body, `class="ui-looser"`) {
		t.Errorf("a yes for other files saved %v", p.saved(levels.RiskyFiles))
	}
}

// Runs a day are from 1 up.
func TestPanelDailyRunsHaveALeast(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	for id, key := range map[string]string{"z_pday": "planner_daily", "z_iday": "improver_daily"} {
		form := panelForm(p.open(id))
		form.Set(key+".other", "0")
		_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/"+id, form)
		if !strings.Contains(body, "Nothing was saved") || strings.Contains(body, "Saved: ") {
			t.Errorf("%s = 0:\n%s", key, panelText(body))
		}
	}
}

// Without script the page after a save says so, with Undo; another browser's
// address, or a made-up one, says nothing.
func TestPanelSavedWithoutScript(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := panelForm(p.open("speed"))
	form.Set("merge.max_per_hour", "10")
	req, _ := http.NewRequest(http.MethodPost, p.srv.URL+"/r/acme/app/panel/speed", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", p.srv.URL)
	resp, err := p.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, page := get(t, p.c, p.srv.URL+resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(page, "Saved: ") || !panelUndoRe.MatchString(page) {
		t.Errorf("%d, no Saved with Undo on the page", resp.StatusCode)
	}
	if _, page = get(t, p.c, p.srv.URL+"/r/acme/app/merging?open=z_train"); strings.Contains(page[strings.Index(page, `data-panel="z_train"`):], "Saved: ") {
		t.Error("another panel says it was saved")
	}
}

// A whole page a handler answers a panel's post with keeps its code.
func TestPanelWholePageKeepsItsCode(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /r/acme/app/x", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte("<!doctype html><body>Asked first"))
	})
	p := newPanelSite(t)
	h := panelAnswers(p.app, mux)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	code, head, body := panelHX(t, srv.Client(), srv.URL, http.MethodPost, "/r/acme/app/x", url.Values{"panel": {"/r/acme/app/panel/speed"}})
	if code != http.StatusConflict || head.Get("HX-Retarget") != "body" || !strings.Contains(body, "Asked first") {
		t.Errorf("%d %v %s", code, head, body)
	}
}

// A workspace's panel lists only values that open there, and a repository
// says that a key of its workspace answers, not which.
func TestPanelLinksOpenAndKeysStayUnnamed(t *testing.T) {
	t.Parallel()
	o, _ := newOrgPageSite(t, "1", nil, nil)
	n := 0
	for _, f := range featurelist.All() {
		if len(f.Settings) == 0 && f.Page != featurelist.Defaults {
			continue
		}
		_, page := o.get("/w/fabrikam/defaults?open=" + f.ID)
		for _, part := range strings.Split(page, `hx-get="/w/fabrikam/panel/`)[1:] {
			id, _, _ := strings.Cut(part, `"`)
			n++
			if code, _ := o.get("/w/fabrikam/panel/" + id); code != http.StatusSeeOther { // to its page
				t.Errorf("%s links to %s: %d", f.ID, id, code)
			}
		}
	}
	if n < 20 {
		t.Errorf("only %d links seen", n)
	}
	p := newPanelSite(t)
	p.hl.fakeLevels.setWorkspace(levels.RecoveryHelper, levels.Entry{Value: "model:conn-1234"})
	body := p.open("helper")
	wantIn(t, "helper", body, "A key of the workspace")
	wantNotIn(t, "helper", panelText(body), "1234", "Another one")
}
