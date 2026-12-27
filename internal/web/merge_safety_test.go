package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// #2982: "Resume merging" with script swaps only Merging's body: the answer
// is the body read after the save (no page around it, nothing redirected),
// and the stop is ended; a press with nothing left to end answers the
// same way.
func TestResumeMergingSwapsOnlyTheBody(t *testing.T) {
	t.Parallel()

	srv, app, c := stoppedRulesSite(t, "admin", mergerule.StopUntilPerson)
	_, page := get(t, c, srv.URL+"/r/acme/app/merging")
	if want := `<form method="post" action="/r/acme/app/settings/merge" hx-post="/r/acme/app/settings/merge" hx-target="#merging" hx-swap="outerHTML" hx-sync="this:drop"><button type="submit" name="action" value="resume_merging"`; !strings.Contains(page, want) {
		t.Fatalf("Resume merging isn't swapped in place:\n%s", page)
	}
	for i := 0; i < 2; i++ {
		resp, b := hxBodyPost(t, c, srv.URL, "/r/acme/app/settings/merge", mergingBodyID, url.Values{"action": {"resume_merging"}})
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" || strings.Contains(b, "<html") || !strings.HasPrefix(strings.TrimSpace(b), `<div id="merging"`) {
			t.Fatalf("press %d: %d\n%s", i+1, resp.StatusCode, b)
		}
		if i == 0 && (!strings.Contains(b, "Merging resumed.") || stopped(app)) {
			t.Fatalf("first press: stopped %v\n%s", stopped(app), b)
		}
	}
}

// "Resume merging" ends the stop and leads to Merging, which says so.
func TestResumeMergingLeadsToMerging(t *testing.T) {
	t.Parallel()

	srv, app, c := stoppedRulesSite(t, "admin", mergerule.StopUntilPerson)
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	if want := `<form method="post" action="/r/acme/app/settings/merge" hx-post="/r/acme/app/settings/merge" hx-target="#rules-body" hx-swap="outerHTML" hx-sync="this:drop"><button type="submit" name="action" value="resume_merging"`; !strings.Contains(page, want) {
		t.Fatalf("no Resume merging:\n%s", page)
	}
	// A page still open from before sends it for its body: Merging opens
	// whole then, and says so.
	resp, b := hxRulesPost(t, c, srv.URL, "/r/acme/app/settings/merge", url.Values{"action": {"resume_merging"}})
	to := resp.Header.Get("HX-Redirect")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(to, "/r/acme/app/merging?resumed=") || b != "" || stopped(app) {
		t.Fatalf("%d to %q, stopped %v\n%s", resp.StatusCode, to, stopped(app), b)
	}
	if _, page := get(t, c, srv.URL+to); !strings.Contains(page, "Merging resumed.") {
		t.Fatalf("Merging doesn't say it:\n%s", page)
	}
}

// Merge safety is rows that say what the repository changed, and no fieldsets
// (#4181); the last line is "Everything else".
func TestMergeSafetyRows(t *testing.T) {
	t.Parallel()
	f := mergeForm{Custom: true, Stops: stopChoices}
	f.Policy.AgentChecks = true
	f.Policy.Reviewers = []string{"bot[bot]"}
	rows := f.safetyRows()
	if r := rows["agent-checks"]; r.Value != "On" || r.Pill.Text != "Changed here" {
		t.Errorf("agent checks row = %+v", r)
	}
	if r := rows["approvers"]; r.Value != "bot[bot]" {
		t.Errorf("approvers row = %+v", r)
	}
	f.Custom = false
	if r := f.safetyRows()["brake"]; r.Pill != nil {
		t.Errorf("brake row = %+v", r)
	}
	if got := lineWords(mergerule.Decision{}, mergerule.Policy{}); got != "Everything else" {
		t.Errorf("lineWords = %q", got)
	}
}

// Each Merge safety row says where its own value comes from: "Changed here"
// only when the repository has its own rules and the value differs from the
// server's (#4181).
func TestMergeSafetyRowSourceIsPerSetting(t *testing.T) {
	t.Parallel()
	f := mergeForm{Custom: true, Stops: stopChoices}
	f.Policy.AgentChecks = true
	rows := f.safetyRows()
	if got := rows["agent-checks"].Pill.Text; got != "Changed here" {
		t.Errorf("agent checks (differs) = %q, want Changed here", got)
	}
	for _, k := range []string{"other-person", "approvers", "brake"} {
		if got := rows[k].Pill; got != nil {
			t.Errorf("%s (same as the server's) = %+v, want nothing", k, got)
		}
	}
	f.Custom = false
	if got := f.safetyRows()["agent-checks"].Pill; got != nil {
		t.Errorf("no own rules = %+v, want nothing", got)
	}
}

// The Saved line names the Merge safety choice kept inside the merge rules
// that changed, and only when nothing else did.
func TestMergeSwitchText(t *testing.T) {
	t.Parallel()

	base, _ := mergerule.Preset("people_approve")
	checks := base
	checks.AgentChecks = true
	other := base
	other.Review.OtherPerson = true
	both := checks
	both.Review.OtherPerson = true
	lines := checks
	lines.Rules = append(slices.Clone(lines.Rules), mergerule.Rule{Then: mergerule.Outcome{Kind: mergerule.AgentMerges}})
	for name, tc := range map[string]struct {
		was, now any
		want     string
	}{
		"agent checks on":     {base, checks, "Saved: Agent checks must pass: off → on"},
		"agent checks off":    {checks, base, "Saved: Agent checks must pass: on → off"},
		"another person":      {base, other, "Saved: Only another person's approval counts: off → on"},
		"two choices":         {base, both, ""},
		"lines changed too":   {base, lines, ""},
		"nothing changed":     {base, base, ""},
		"not the merge rules": {true, false, ""},
	} {
		if got := mergeSwitchText(tc.was, tc.now); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
