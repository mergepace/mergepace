package web

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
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

// The Merge safety section draws rows, never fieldsets (#4181).
func TestMergeSafetyPageHasRowsNoFieldsets(t *testing.T) {
	t.Parallel()
	site, _ := settingsSite(t)
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	i := strings.Index(body, `id="safety-rows"`)
	if i < 0 {
		t.Fatalf("no Merge safety rows:\n%s", body)
	}
	section := body[i : i+strings.Index(body[i:], "</ul>")]
	for _, want := range []string{`id="approvers"`, `id="agent-checks"`, `id="merge-brake-choices"`} {
		if !strings.Contains(section, want) {
			t.Errorf("rows lack %s", want)
		}
	}
	if strings.Contains(section, "From server") || strings.Contains(section, "Set here") {
		t.Errorf("rows say where the workspace's values come from")
	}
	if strings.Contains(section, "<fieldset") {
		t.Errorf("fieldset left in Merge safety rows:\n%s", section)
	}
}

// An editable Merge safety section posts its markers (the read-only one is in
// TestLevelsBeingMovedShownBeforeSave): a hidden reviewer_pick or
// brake would empty the reviewers or zero the brake on save (#4181).
func TestMergeSafetyEditablePagePostsMarkers(t *testing.T) {
	t.Parallel()
	site, _ := settingsSite(t)
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	for _, name := range []string{"reviewer_pick", "brake"} {
		m := regexp.MustCompile(`<input type="hidden" name="` + name + `"[^>]*>`).FindString(body)
		if m == "" {
			t.Fatalf("no %s marker on the page", name)
		}
		if strings.Contains(m, "disabled") {
			t.Fatalf("editable page has a disabled %s marker: %s", name, m)
		}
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

// A fold of Merge safety is open where the person is sent to use it: the
// Overview's "Add a reviewer account" (?open=approvers), and the brake
// after a save that asks "Looser:" first (#4181).
func TestMergeSafetyFoldsOpenWhereNeeded(t *testing.T) {
	t.Parallel()
	row := func(body, id string) string {
		i := strings.Index(body, `id="`+id+`"`)
		if i < 0 {
			t.Fatalf("no row %s:\n%s", id, body)
		}
		return body[i : i+strings.Index(body[i:], "</li>")]
	}
	site, _ := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(row(body, "approvers"), "<details>") || strings.Contains(row(body, "approvers"), "<details open>") {
		t.Errorf("approvers fold should be closed by default")
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=approvers")
	if !strings.Contains(row(body, "approvers"), "<details open>") {
		t.Errorf("?open=approvers leaves the fold closed")
	}
	v := openRules(t, c, site.URL)
	v.Set("max_per_hour", "1000")
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, `id="looser"`) {
		t.Fatalf("no looser question (%d)", resp.StatusCode)
	}
	if !strings.Contains(row(body, "merge-brake-choices"), "<details open>") {
		t.Errorf("brake fold closed while it asks Looser:")
	}
}

// "An approval counts after main is merged in" (#5062) and "Undo the merge
// by itself" (#5306) on the Merging page: off by default; turning one on is
// looser, so nothing is saved until its "Looser:" line comes back
// confirmed; left as shown it stays unset (the server's is inherited); off
// again saves at once.
func TestRulesSaveOffSwitches(t *testing.T) {
	t.Parallel()
	for _, sw := range []struct {
		field, title, looser string
		on                   func(mergerule.Policy) bool
		saved                func(mergerule.Policy) *bool
	}{
		{"approval_carries_over", "An approval counts after main is merged in", mergerule.CarryLooserText, mergerule.Policy.CarryOn,
			func(p mergerule.Policy) *bool { return p.ApprovalCarriesOver }},
		{"auto_revert", "Undo the merge by itself", mergerule.AutoRevertLooserText, mergerule.Policy.AutoRevertOn,
			func(p mergerule.Policy) *bool { return p.AutoRevert }},
	} {
		t.Run(sw.field, func(t *testing.T) {
			t.Parallel()
			srv, app, _, c := signedInMergeSite(t)
			if _, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); !strings.Contains(b, `<input type="checkbox" name="`+sw.field+`" value="1" >`) ||
				!strings.Contains(b, sw.title) {
				t.Fatalf("page: not off by default:\n%s", b)
			}
			form := func(on bool) url.Values {
				v := rulesForm()
				v.Set("action", "save")
				v.Set("brake", "1")
				v.Set("max_per_hour", "30")
				v.Set("stop_after_break", mergerule.StopUntilGreen)
				v.Set("fresh_base", "1")
				if on {
					v.Set(sw.field, "1")
				}
				return v
			}
			if resp, b := sendMergeConfirmed(t, c, srv.URL, form(false)); resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("off: %d %s", resp.StatusCode, b)
			}
			if st, _ := app.Settings.Get("acme/app"); st.Merge == nil || sw.saved(*st.Merge) != nil {
				t.Fatalf("off kept as shown: saved %+v, want unset", st.Merge)
			}
			resp, b := sendMerge(t, c, srv.URL, form(true))
			if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Nothing is saved yet. This change is looser:") || !strings.Contains(b, html.EscapeString(sw.looser)) {
				t.Fatalf("on: %d %s", resp.StatusCode, b)
			}
			if sw.on(policyOf(t, app, "acme/app")) {
				t.Fatal("on saved unconfirmed")
			}
			if resp, b := sendMergeConfirmed(t, c, srv.URL, form(true)); resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("on confirmed: %d %s", resp.StatusCode, b)
			}
			if !sw.on(policyOf(t, app, "acme/app")) {
				t.Fatal("on confirmed: still off")
			}
			if _, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); !strings.Contains(b, `<input type="checkbox" name="`+sw.field+`" value="1" checked>`) {
				t.Fatalf("page after on:\n%s", b)
			}
			if resp, b := sendMerge(t, c, srv.URL, form(false)); resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("off again: %d %s", resp.StatusCode, b)
			}
			if sw.on(policyOf(t, app, "acme/app")) {
				t.Fatal("off again: still on")
			}
		})
	}
}

// "Undo the merge by itself" (#5306) sits inside "When a merge breaks
// main" (the brake fold, merge-brake-choices), with its hint, and is
// disabled for people who can't change the rules.
func TestRulesAutoRevertInBrakeFold(t *testing.T) {
	t.Parallel()

	brakeFold := func(page string) string {
		i := strings.Index(page, `id="merge-brake-choices"`)
		if i < 0 {
			t.Fatalf("no brake fold:\n%s", page)
		}
		return page[i : i+strings.Index(page[i:], "</li>")]
	}
	srv, _, _, c := signedInMergeSite(t)
	_, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	fold := brakeFold(b)
	for _, want := range []string{`<input type="checkbox" name="auto_revert" value="1" >`, "Undo the merge by itself",
		"On: when main's tests fail on a merge Mergepace made, Mergepace opens a pull request that takes that merge back out. Off by default."} {
		if !strings.Contains(fold, want) {
			t.Errorf("brake fold has no %q:\n%s", want, fold)
		}
	}
	if strings.Count(b, `name="auto_revert"`) != 1 {
		t.Errorf("auto_revert shown %d times, want once (one home)", strings.Count(b, `name="auto_revert"`))
	}
	site, _ := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")
	_, b = get(t, browser, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(brakeFold(b), `<input type="checkbox" name="auto_revert" value="1"  disabled>`) {
		t.Errorf("auto_revert not disabled without admin access:\n%s", brakeFold(b))
	}
}

// Merge safety saves each choice as the page says (#5510): the rules form
// posts action=save on change and swaps in the page's body. A stricter
// choice (Agent checks must pass) saves at once with "Saved: …" and Undo;
// a looser one (An approval counts after main is merged in, no Wait for a
// fresh base) shows its "Looser:" lines first and saves only with Use it.
// None of it goes through the off-screen Save, which only answers Enter.
func TestMergeSafetySavesOnChange(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	at := strings.Index(page, `id="rules-form"`)
	if at < 0 {
		t.Fatalf("no rules form:\n%s", page)
	}
	if form := page[strings.LastIndex(page[:at], "<form"):at]; !strings.Contains(page[at:at+strings.Index(page[at:], ">")], `hx-vals='{"action":"save"}'`) ||
		!strings.Contains(page[at:at+strings.Index(page[at:], ">")], `hx-target="#rules-body"`) || strings.Contains(page, `"action":"preview"`) {
		t.Fatalf("the rules form doesn't save on change: %s%s", form, page[at:at+strings.Index(page[at:], ">")])
	}
	if !strings.Contains(page, `hx-sync="#rules-form:drop" class="sr-only"`) {
		t.Error("Enter's off-screen Save doesn't wait for a choice's own save")
	}

	// send posts the rules form as the page has it now, with change made
	// to it, as htmx does on change (or with Use it's action).
	send := func(page, action string, change func(url.Values)) string {
		t.Helper()
		v := pageForm(t, page)
		v.Set("action", action)
		change(v)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/settings/merge", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", rulesBodyID)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d\n%s", action, resp.StatusCode, b)
		}
		return string(b)
	}
	reload := func() string {
		t.Helper()
		_, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
		return b
	}
	const (
		checks = `name="agent_checks" value="1" checked`
		carry  = `name="approval_carries_over" value="1" checked`
		fresh  = `name="fresh_base" value="1" checked`
	)

	// Stricter: saved at once, with the Saved line and Undo.
	body := send(page, "save", func(v url.Values) { v.Set("agent_checks", "1") })
	if !strings.Contains(body, "Saved: Agent checks must pass: off → on") || !strings.Contains(body, ">Undo</button>") || !strings.Contains(body, checks) {
		t.Fatalf("agent checks not saved at once:\n%s", body)
	}
	if strings.Contains(body, "Saved. The next question") {
		t.Error("two Saved lines")
	}
	if f := undoFields(body); f.Get("setting") != "merge" {
		t.Errorf("Undo form: %v", f)
	}
	if !strings.Contains(reload(), checks) {
		t.Fatal("agent checks gone after a reload")
	}

	// Looser: asked first, nothing saved; Use it saves it.
	for _, tc := range []struct {
		name, box, line string
		change          func(url.Values)
		on              bool
	}{
		{"approval carries over", carry, "An approval counts for a new commit", func(v url.Values) { v.Set("approval_carries_over", "1") }, true},
		{"no fresh base", fresh, "no longer waits for a fresh base", func(v url.Values) { v.Del("fresh_base") }, false},
	} {
		page := reload()
		if strings.Contains(page, tc.box) == tc.on {
			t.Fatalf("%s: already as wanted", tc.name)
		}
		saves := len(hl.savesMade())
		body := send(page, "save", tc.change)
		if !strings.Contains(body, "Looser:") || !strings.Contains(body, tc.line) || !strings.Contains(body, `value="confirm_looser"`) || !strings.Contains(body, `hx-vals='{"action":"confirm_looser"}'`) {
			t.Fatalf("%s: no Looser question:\n%s", tc.name, body)
		}
		if n := len(hl.savesMade()); n != saves || strings.Contains(reload(), tc.box) != !tc.on {
			t.Fatalf("%s: saved before Use it", tc.name)
		}
		// Use it posts the form as it came back (the confirm it shows).
		body = send(body, "confirm_looser", func(url.Values) {})
		if !strings.Contains(body, "Saved: ") || strings.Contains(body, `id="brake-looser"`) {
			t.Fatalf("%s: Use it didn't save:\n%s", tc.name, body)
		}
		if strings.Contains(reload(), tc.box) != tc.on {
			t.Fatalf("%s: not kept after a reload", tc.name)
		}
	}
	if page := reload(); !strings.Contains(page, checks) || !strings.Contains(page, carry) || strings.Contains(page, fresh) {
		t.Errorf("the three choices aren't all kept")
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

// Folders whose new files stand alone (#498), in "Slow merging down": none
// by default; a folder added is looser, so nothing is saved until its
// "Looser:" line is confirmed; a folder removed saves at once; another
// choice saved, also from a page opened before the list changed, leaves it
// alone; a list that can't be used, or an old page's, is refused.
func TestRulesStandaloneFolders(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	page := func() string { _, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); return b }
	form := func(from, folders string) url.Values {
		v := pageForm(t, from)
		v.Set("action", "save")
		v.Set("standalone_folders", folders)
		return v
	}
	saved := func() []string { return app.Settings.Config("acme/app").Merging.StandaloneFolders }

	empty := page()
	if !strings.Contains(empty, "Folders whose new files stand alone") || !strings.Contains(empty, `name="standalone_folders"`) || pageForm(t, empty).Get("standalone_folders") != "" {
		t.Fatalf("not on the page, or not empty by default:\n%s", empty)
	}
	resp, b := sendMerge(t, c, srv.URL, form(empty, "docs/changes/\r\n"))
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Nothing is saved yet. This change is looser:") || !strings.Contains(b, "Looser: pull requests that only add files in docs/changes ") {
		t.Fatalf("a folder added: %d\n%s", resp.StatusCode, b)
	}
	if got := saved(); len(got) != 0 {
		t.Fatalf("saved unconfirmed: %q", got)
	}
	if resp, b := sendMergeConfirmed(t, c, srv.URL, form(empty, "docs/changes/\r\n")); resp.StatusCode != http.StatusSeeOther || strings.Contains(resp.Header.Get("Location"), "unchanged=1") {
		t.Fatalf("confirmed: %d %s\n%s", resp.StatusCode, resp.Header.Get("Location"), b)
	}
	if got := saved(); !slices.Equal(got, []string{"docs/changes"}) {
		t.Fatalf("saved %q, want docs/changes", got)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Merge != nil {
		t.Errorf("only the folders changed, but the server's rules were saved as the repository's own")
	}
	shown := page()
	if got := strings.TrimSpace(pageForm(t, shown).Get("standalone_folders")); got != "docs/changes" {
		t.Fatalf("shown %q, want docs/changes", got)
	}

	// Another choice, from the page as it was before the folder was added,
	// and from one without the field at all.
	old := pageForm(t, empty)
	old.Set("action", "save")
	old.Set("agent_checks", "1")
	if resp, b := sendMerge(t, c, srv.URL, old); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("agent checks from an old page: %d\n%s", resp.StatusCode, b)
	}
	without := pageForm(t, page())
	without.Set("action", "save")
	without.Del("standalone_folders")
	without.Del("standalone_shown")
	if resp, b := sendMerge(t, c, srv.URL, without); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("a page without the field: %d\n%s", resp.StatusCode, b)
	}
	if got := saved(); !slices.Equal(got, []string{"docs/changes"}) {
		t.Fatalf("another choice changed the folders to %q", got)
	}

	// Refused: an edit on an old page, and a list that can't be used.
	now := form(page(), "docs/**")
	stale := pageForm(t, page())
	stale.Set("action", "save")
	stale.Set("standalone_shown", "")
	stale.Set("standalone_folders", "notes")
	for name, v := range map[string]url.Values{"a wildcard": now, "an old page": stale} {
		if resp, b := sendMerge(t, c, srv.URL, v); resp.StatusCode < 400 || !strings.Contains(b, "Nothing was saved") {
			t.Errorf("%s: %d\n%s", name, resp.StatusCode, b)
		}
		if got := saved(); !slices.Equal(got, []string{"docs/changes"}) {
			t.Fatalf("%s saved %q", name, got)
		}
	}

	if resp, b := sendMerge(t, c, srv.URL, form(page(), "")); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("a folder removed: %d\n%s", resp.StatusCode, b)
	}
	if got := saved(); len(got) != 0 {
		t.Fatalf("removed, still %q", got)
	}
}

// The page's own Save (action save_all) saves the folders the same way.
func TestRulesSaveAllStandaloneFolders(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	c := noFollow()
	v := openRules(t, c, site.URL)
	v.Set("standalone_folders", "docs/changes")
	resp, b := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Looser: pull requests that only add files in docs/changes ") {
		t.Fatalf("a folder added: %d\n%s", resp.StatusCode, b)
	}
	if got := app.Settings.Config("acme/app").Merging.StandaloneFolders; len(got) != 0 {
		t.Fatalf("saved unconfirmed: %q", got)
	}
	v.Set("confirm", html.UnescapeString(regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(b)[1]))
	if resp, b := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther || strings.Contains(resp.Header.Get("Location"), "unchanged=1") {
		t.Fatalf("confirmed: %d %s\n%s", resp.StatusCode, resp.Header.Get("Location"), b)
	}
	if got := app.Settings.Config("acme/app").Merging.StandaloneFolders; !slices.Equal(got, []string{"docs/changes"}) {
		t.Fatalf("saved %q, want docs/changes", got)
	}
}

// Under a lock on the merge rules the folders in force are shown and can't
// be changed, on the page or by a post (#498).
func TestRulesStandaloneFoldersLocked(t *testing.T) {
	t.Parallel()
	srv, app, _, fl, _ := levelsSite(t)
	app.Settings.Base.Merging.StandaloneFolders = []string{"docs/changes"}
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges, Lock: levels.Locked})
	app.LevelsChanged()
	page := getPage(t, srv.URL)
	if !regexp.MustCompile(`<textarea[^>]*name="standalone_folders"[^>]* disabled>docs/changes</textarea>`).MatchString(page) {
		t.Fatalf("not shown as locked:\n%s", page)
	}
	v := pageForm(t, page)
	v.Set("action", "save")
	v.Set("standalone_shown", "docs/changes")
	v.Set("standalone_folders", "docs/changes\nnotes")
	if resp, b := sendMergeConfirmed(t, noFollow(), srv.URL, v); resp.StatusCode < 400 || !strings.Contains(b, "Nothing was saved") {
		t.Fatalf("under the lock: %d\n%s", resp.StatusCode, b)
	}
	if st, _ := app.Settings.Get("acme/app"); st.StandaloneFolders != nil {
		t.Fatalf("saved %q under the lock", *st.StandaloneFolders)
	}
}
