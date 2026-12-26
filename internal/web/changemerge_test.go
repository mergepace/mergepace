package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// pickChange posts a pick of answer name from Change who may merge
// (page=change) with version v, plus extra fields.
func pickChange(t *testing.T, c *http.Client, site, name, v string, extra ...string) (*http.Response, string) {
	t.Helper()
	f := url.Values{"action": {"answer:" + name}, "v": {v}, "page": {changeMergePage}}
	for i := 0; i+1 < len(extra); i += 2 {
		f.Set(extra[i], extra[i+1])
	}
	return sendMerge(t, c, site, f)
}

// htmlText is s as the page writes it.
func htmlText(s string) string { return html.EscapeString(s) }

// changePreview is the page's "What changes if you pick …" section.
func changePreview(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="change-preview"`)
	if i < 0 {
		t.Fatalf("no preview:\n%s", page)
	}
	j := strings.Index(page[i:], "</section>")
	return page[i : i+j]
}

// Rules' "Change who may merge" opens the page, and Rules has no copy of its
// cards (Rules' own one choice is its three levels, rules_test.go); the page
// shows the choices as one named radio group with the one in force picked.
func TestChangeMergeOpensFromRules(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	rules := getPage(t, srv.URL)
	if !strings.Contains(rules, `href="/r/acme/app/rules/merge">Change who may merge</a>`) || strings.Contains(rules, `value="answer:people_approve"`) ||
		strings.Contains(rules, `class="answer-list"`) {
		t.Fatalf("Rules still has the choice cards, or no link:\n%s", rules)
	}
	code, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if code != http.StatusOK || !strings.Contains(b, `<fieldset class="answer-list">`) || !strings.Contains(b, `<legend class="answer-title">Who may merge agents' pull requests?</legend>`) ||
		strings.Count(b, `type="radio" name="action"`) != len(answerNames) || strings.Count(b, " checked") != 1 ||
		!strings.Contains(b, `id="answer-only_docs" value="answer:only_docs" checked`) || !strings.Contains(b, `href="/r/acme/app/merging?open=level">‹ Back to Merging</a>`) ||
		!strings.Contains(b, `hx-trigger="change" hx-target="#change-merge"`) || strings.Contains(b, "click[") ||
		!strings.Contains(b, `id="pick-selected"`) {
		t.Fatalf("page: %d\n%s", code, b)
	}
}

// A pick that lets more through saves nothing and lists every looser line
// (one, or several: never only the strictest), with Use it and Keep; one
// that only gets stricter saves at once and says "Saved: X → Y".
func TestChangeMergeListsEveryLooserLine(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, from, to string
		several        bool
	}{
		{"one looser line", "small_changes", "tests_pass", false},
		{"several looser lines", "people_approve", "tests_pass", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, app, _ := mergeSite(t)
			from := mustPreset(t, c.from)
			if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &from }); err != nil {
				t.Fatal(err)
			}
			v := rulesVersionOn(t, changePage(t, srv.URL))
			resp, b := pickChange(t, noFollow(), srv.URL, c.to, v)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("pick: %d\n%s", resp.StatusCode, b)
			}
			st, _ := app.Settings.Get("acme/app")
			if !sameRules(*st.Merge, from) {
				t.Fatalf("saved before Use it: %+v", st.Merge)
			}
			// The lines the page must list: every one answerLines gives.
			_, cur, next, a := answerRules(c.to, st, app.Settings.Base, false)
			want, ask, err := answerLines(cur, next, mergerule.Changes(cur, a), false)
			if err != nil || !ask {
				t.Fatalf("lines %v, ask %v, err %v", want, ask, err)
			}
			looser := 0
			for _, l := range want {
				if strings.HasPrefix(l, "Looser:") {
					looser++
				}
			}
			if (c.several && looser < 2) || (!c.several && looser != 1) {
				t.Fatalf("the case doesn't fit: %d looser lines %q", looser, want)
			}
			p := changePreview(t, b)
			if strings.Count(p, "<li>") != len(want) {
				t.Errorf("%d lines shown, want %d:\n%s", strings.Count(p, "<li>"), len(want), p)
			}
			for _, l := range want {
				if !strings.Contains(p, "<li>"+htmlText(strings.TrimPrefix(l, "Looser: "))+"</li>") {
					t.Errorf("missing %q:\n%s", l, p)
				}
			}
			keep := "Keep " + answerTitles[c.from]
			if !strings.Contains(p, "Nothing is saved yet.") || !strings.Contains(p, `value="answer:`+c.to+`">Use it</button>`) ||
				!strings.Contains(p, `name="confirm" value="1"`) || !strings.Contains(p, `name="page" value="change"`) || !strings.Contains(p, ">"+htmlText(keep)+"</a>") {
				t.Errorf("no Use it or Keep:\n%s", p)
			}
			// The pick is shown picked while it asks.
			if !strings.Contains(b, `id="answer-`+c.to+`" value="answer:`+c.to+`" checked`) {
				t.Errorf("the pick isn't shown picked:\n%s", b)
			}
			// Use it saves, and comes back here with the Saved line.
			resp, _ = pickChange(t, noFollow(), srv.URL, c.to, v, "confirm", "1")
			if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != "/r/acme/app/rules/merge?saved=answer&from="+c.from+"&to="+c.to+"#saved-line" {
				t.Fatalf("Use it: %d %s", resp.StatusCode, loc)
			}
			if st, _ := app.Settings.Get("acme/app"); !sameRules(*st.Merge, mustPreset(t, c.to)) {
				t.Fatalf("Use it saved %+v", st.Merge)
			}
		})
	}
}

// No looser line: a stricter pick saves at once and the page says "Saved:
// X → Y"; nothing asks first.
func TestChangeMergeStricterSavesAtOnce(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	resp, b := pickChange(t, noFollow(), srv.URL, "people_approve", rulesVersionOn(t, changePage(t, srv.URL)))
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || loc != "/r/acme/app/rules/merge?saved=answer&from=only_docs&to=people_approve#saved-line" {
		t.Fatalf("stricter pick: %d %s\n%s", resp.StatusCode, loc, b)
	}
	if got := savedMerge(app); got == nil || got.Preset != "people_approve" {
		t.Fatalf("saved %+v", got)
	}
	_, b = get(t, noFollow(), srv.URL+loc)
	want := "Saved: " + answerTitles["only_docs"] + " → " + answerTitles["people_approve"]
	if !strings.Contains(b, htmlText(want)) || !pressed(b, "people_approve") || strings.Contains(b, `id="change-preview"`) {
		t.Fatalf("after the pick, want %q:\n%s", want, b)
	}
	// The choice already in force saves nothing and says so.
	resp, _ = pickChange(t, noFollow(), srv.URL, "people_approve", rulesVersionOn(t, b))
	if loc := resp.Header.Get("Location"); loc != "/r/acme/app/rules/merge?saved=answer&unchanged=1#saved-line" {
		t.Fatalf("again: %d %s", resp.StatusCode, loc)
	}
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge?saved=answer&unchanged=1")
	if !strings.Contains(b, "Nothing changed. This was already the choice.") {
		t.Fatalf("unchanged:\n%s", b)
	}
}

// Rules that are none of the choices (a value the page can't read back as
// one) count as the strictest: leaving them always asks first, even for
// the strictest choice, listing what is removed, and "Keep my rules".
func TestChangeMergeUnknownCountsAsStrictest(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	own := mergerule.Policy{Rules: []mergerule.Rule{{Name: "Tests", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.People, People: 3}}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &own }); err != nil {
		t.Fatal(err)
	}
	page := changePage(t, srv.URL)
	if strings.Contains(page, " checked") || !strings.Contains(page, "Your own rules (2 rules)") {
		t.Fatalf("own rules shown as a choice:\n%s", page)
	}
	resp, b := pickChange(t, noFollow(), srv.URL, "people_approve", rulesVersionOn(t, page))
	p := changePreview(t, b)
	if resp.StatusCode != http.StatusOK || !strings.Contains(p, "Looser:") || !strings.Contains(p, ">Keep my rules</a>") {
		t.Fatalf("leaving own rules: %d\n%s", resp.StatusCode, p)
	}
	if got := savedMerge(app); !sameRules(*got, own) {
		t.Fatalf("saved without Use it: %+v", got)
	}
}

// The preview says which open pull requests could merge under the pick and
// which would wait, from the facts Mergepace holds: no pull request is read
// from the code host, one without facts is never counted as able to merge,
// and those whose outcome doesn't change are counted, not listed.
func TestChangeMergeOpenPullRequests(t *testing.T) {
	t.Parallel()

	src := &pullSource{}
	src.pulls = append(src.pulls, openPull(42, "abc123", 100), openPull(1, "h1", 1), openPull(2, "h2", 2), openPull(3, "h3", 3))
	app, _, now, reads, _, send := rulesSite(t, src)
	small := mergerule.Facts{Files: []string{"web/a.ts"}, Lines: 10, CI: mergerule.Passing}
	failing := small
	failing.CI = mergerule.NotPassing
	keepFacts(app, 1, "h1", small, now.Now())
	keepFacts(app, 2, "h2", mergerule.Facts{Files: []string{"db/migrations/1.sql"}, Lines: 3, CI: mergerule.Passing}, now.Now())
	keepFacts(app, 3, "h3", failing, now.Now())

	web := onEnterprise(t, app)
	v := rulesVersion(app.Settings.For("acme/app").Apply(app.Settings.Base).Merge, false)
	b := send(url.Values{"action": {"answer:tests_pass"}, "v": {v}, "page": {changeMergePage}})
	if *reads != 0 {
		t.Fatalf("the page read #42 from the code host %d times", *reads)
	}
	p := changePreview(t, b)
	if !strings.Contains(p, "Your 4 open pull requests") || !strings.Contains(p, "1 could merge, 2 would wait, 1 not checked yet") ||
		!strings.Contains(p, "2 more: no change.") {
		t.Fatalf("counts:\n%s", p)
	}
	// #1 changes: it could merge now, where it waited for a reviewer agent.
	r := prRow(t, p, 1)
	if !strings.Contains(r, `ui-pill ok">Could merge`) || !strings.Contains(r, "Now: Merges after a reviewer agent approves") {
		t.Errorf("#1: %s", r)
	}
	if web == "https://github.com" || !strings.Contains(p, `href="`+web+`/acme/app/pull/1" rel=`) || strings.Contains(p, "https://github.com/") {
		t.Errorf("#1's link isn't the code host's (%s): %s", web, p)
	}
	for _, n := range []string{">#2<", ">#3<", ">#42<"} {
		if strings.Contains(p, n) {
			t.Errorf("%s listed, though it doesn't change or can't be told:\n%s", n, p)
		}
	}
}

// Enter in a Rules field saves through htmx, as the Save button does, not
// with a whole page reload (#3072).
func TestRulesEnterSavesWithoutReload(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	_, b := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	want := `value="save_all" hx-post="/r/acme/app/settings" hx-include="#rules-form" hx-target="#rules-body" hx-swap="outerHTML" hx-sync="#rules-form:drop" class="sr-only"`
	if !strings.Contains(b, want) {
		t.Fatalf("the default Save button posts with a reload:\n%s", b)
	}
}

// #5765: "only you can approve" is one text: the Rules page and Change who
// may merge both say it in the same plain words.
func TestNoApproversTextIsOneText(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }
	want := htmlText("Only you can approve pull requests here, and agents open theirs under your account, so you can't approve those.")
	for _, p := range []string{"/r/acme/app/rules/merge", "/r/acme/app/rules"} {
		_, b := get(t, noFollow(), srv.URL+p)
		if !strings.Contains(b, want) || strings.Contains(b, "Nobody but you can approve") {
			t.Errorf("%s: not the one text:\n%s", p, b)
		}
	}
}
