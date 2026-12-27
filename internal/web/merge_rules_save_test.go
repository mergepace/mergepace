package web

import (
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// Saving the Rules form (trusted reviewers, other-person approval, agent
// checks, the brake) with no rule-line fields keeps every saved line and
// the last line exactly, through the page's Save and the rules form's own
// address alike, whether the lines are the repository's own or followed.
func TestRulesSaveKeepsLines(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		own, all bool
	}{
		{"own lines, Save", true, true},
		{"own lines, rules form", true, false},
		{"followed lines, Save", false, true},
		{"followed lines, rules form", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			site, app := settingsSite(t)
			c := noFollow()
			before := app.Settings.Base.Merge
			if tc.own {
				before = ownLines(t, app)
			}
			v := openRules(t, c, site.URL)
			if v.Has("n") || v.Has("default_then") {
				t.Fatalf("the page sends rule lines: %v", v)
			}
			v.Set("reviewers", "review-bot")
			v.Set("review_other_person", "1")
			v.Set("agent_checks", "1")
			v.Set("max_per_hour", "5")
			send := func(v url.Values) (*http.Response, string) {
				if tc.all {
					return sendForm(t, c, site.URL, v)
				}
				v.Set("action", "save")
				return sendMergeConfirmed(t, c, site.URL, v)
			}
			resp, body := send(v)
			if confirm, action, ok := confirmIn(body); tc.all && resp.StatusCode == http.StatusConflict && ok {
				// The trusted account is looser: "Use it".
				v.Set("confirm", confirm)
				v.Set("action", action)
				resp, body = send(v)
			}
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("save: %d\n%s", resp.StatusCode, body)
			}
			st, _ := app.Settings.Get("acme/app")
			if st.Merge == nil {
				t.Fatal("nothing saved")
			}
			after := *st.Merge
			if !reflect.DeepEqual(after.Rules, before.Rules) || after.Default != before.Default || after.Preset != before.Preset {
				t.Fatalf("the lines changed:\nbefore %+v %+v %q\nafter  %+v %+v %q", before.Rules, before.Default, before.Preset, after.Rules, after.Default, after.Preset)
			}
			if !slices.Equal(after.Reviewers, []string{"review-bot"}) || !after.Review.OtherPerson || !after.AgentChecks || after.MaxPerHour != 5 {
				t.Fatalf("the rest not saved: %+v", after)
			}
		})
	}
}

// A post without rule lines can't change them some other way: Add, Remove,
// Move and a preset are refused with where to change lines, nothing saved.
func TestRulesLineActionsWithoutLinesRefused(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	before := ownLines(t, app)
	for _, action := range []string{"add", "delete:1", "up:2", "down:1", "preset:low_risk"} {
		v := openRules(t, c, site.URL)
		v.Set("action", action)
		resp, body := sendMerge(t, c, site.URL, v)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "rule lines are changed under Folders with their own rule") {
			t.Fatalf("%s: %d\n%s", action, resp.StatusCode, body)
		}
	}
	if st, _ := app.Settings.Get("acme/app"); !reflect.DeepEqual(*st.Merge, before) {
		t.Fatalf("changed: %+v", st.Merge)
	}
}

// A save whose saved lines can't be read is refused with a next step, and
// nothing is saved (fail closed): never read as "no lines".
func TestRulesSaveLinesUnreadableRefused(t *testing.T) {
	t.Parallel()

	for _, all := range []bool{true, false} {
		site, app := settingsSite(t)
		fl := heldLevels(app)
		c := noFollow()
		v := openRules(t, c, site.URL)
		v.Set("review_other_person", "1")
		fl.setFail(true)
		var resp *http.Response
		var body string
		if all {
			resp, body = sendForm(t, c, site.URL, v)
		} else {
			v.Set("action", "save")
			resp, body = sendMerge(t, c, site.URL, v)
		}
		if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Nothing was saved") || !strings.Contains(body, "minute") {
			t.Fatalf("all=%v: %d\n%s", all, resp.StatusCode, body)
		}
		if _, ok := app.Settings.Get("acme/app"); ok || len(fl.savesMade()) != 0 {
			t.Fatalf("all=%v: saved while the lines couldn't be read", all)
		}
	}
}

// "Wait for a fresh base before merging" (#3764) in "Slow merging down":
// turning it off is looser, so nothing is saved until its "Looser:" line
// comes back confirmed, and the save records who made it; turning it on
// again saves at once; left as shown it keeps an unset value unset, so the
// server's is inherited.
func TestRulesSaveFreshBase(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules"); !strings.Contains(b, `<input type="checkbox" name="fresh_base" value="1" checked>`) ||
		!strings.Contains(b, "wait for a fresh base: on") {
		t.Fatalf("page: not on by default:\n%s", b)
	}
	brake := func(fresh bool) url.Values {
		v := rulesForm()
		v.Set("action", "save")
		v.Set("brake", "1")
		v.Set("max_per_hour", "30")
		v.Set("stop_after_break", mergerule.StopUntilGreen)
		if fresh {
			v.Set("fresh_base", "1")
		}
		return v
	}
	// Left on: the rules are saved (their lines' own "Looser:" confirmed),
	// the setting stays unset.
	if resp, b := sendMergeConfirmed(t, c, srv.URL, brake(true)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("on: %d %s", resp.StatusCode, b)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Merge == nil || st.Merge.FreshBase != nil {
		t.Fatalf("on kept as shown: saved %+v, want unset", st.Merge)
	}

	resp, b := sendMerge(t, c, srv.URL, brake(false))
	line := "Looser: Mergepace no longer waits for a fresh base before merging"
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Nothing is saved yet. This change is looser:") || !strings.Contains(b, line) {
		t.Fatalf("off: %d %s", resp.StatusCode, b)
	}
	if !policyOf(t, app, "acme/app").FreshBaseOn() {
		t.Fatal("off saved unconfirmed")
	}
	if resp, b := sendMergeConfirmed(t, c, srv.URL, brake(false)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("off confirmed: %d %s", resp.StatusCode, b)
	}
	st, _ := app.Settings.Get("acme/app")
	if policyOf(t, app, "acme/app").FreshBaseOn() || st.UpdatedBy == "" || st.UpdatedAt.IsZero() {
		t.Fatalf("off confirmed: on %v, by %q at %v", policyOf(t, app, "acme/app").FreshBaseOn(), st.UpdatedBy, st.UpdatedAt)
	}
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules"); !strings.Contains(b, `<input type="checkbox" name="fresh_base" value="1" >`) ||
		!strings.Contains(b, "wait for a fresh base: off") {
		t.Fatalf("page after off:\n%s", b)
	}
	// On again is stricter: saved at once.
	if resp, b := sendMerge(t, c, srv.URL, brake(true)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("on again: %d %s", resp.StatusCode, b)
	}
	if !policyOf(t, app, "acme/app").FreshBaseOn() {
		t.Fatal("on again: still off")
	}
}
