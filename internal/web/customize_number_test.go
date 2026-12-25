package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// A size that isn't a number from 1 to 1000000 shows an error beside the
// field, keeps what was typed and saves nothing; it never turns into "no
// limit". A good number saves.
func TestCustomizeBadSizeNumber(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	_, b := postCustomize(t, c, srv.URL, customizeFields(t, customizePage(t, c, srv.URL)), "add:lines")
	base := customizeFields(t, b)
	n := base.Get("n")
	field := "r" + n + "_lines"
	const msg = "Use a number from 1 to 1000000, or remove this part."
	before := savedMerge(app)

	for _, typed := range []string{"-5", "0", "abc", "", "1000001"} {
		v := customizeFields(t, b)
		v.Set(field, typed)
		for _, action := range []string{"preview", "save"} {
			resp, page := postCustomize(t, c, srv.URL, v, action)
			if action == "save" && resp.StatusCode != http.StatusUnprocessableEntity {
				t.Errorf("%q: save answered %d, want 422", typed, resp.StatusCode)
			}
			if !strings.Contains(page, msg) {
				t.Errorf("%q (%s): no inline error", typed, action)
			}
			if !strings.Contains(page, `name="`+field+`" value="`+typed+`"`) {
				t.Errorf("%q (%s): typed value not kept", typed, action)
			}
		}
		if got := savedMerge(app); (got == nil) != (before == nil) || (got != nil && len(got.Rules) != len(before.Rules)) {
			t.Fatalf("%q saved something: %+v", typed, got)
		}
	}

	// A good value shows no error and saves.
	v := customizeFields(t, b)
	v.Set(field, "120")
	_, page := postCustomize(t, c, srv.URL, v, "preview")
	if strings.Contains(page, msg) {
		t.Error("error shown for a good number")
	}
	resp, _ := postCustomize(t, c, srv.URL, customizeFields(t, page), "save")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save of 120: %d", resp.StatusCode)
	}
	got := savedMerge(app)
	if got == nil || got.Rules[len(got.Rules)-1].When.MaxLines != 120 {
		t.Fatalf("saved %+v", got)
	}
}

// stepperOf is the stepper block drawn for field name on page: from its
// group to its range hint ("" when there is none).
func stepperOf(page, name string) string {
	box := strings.Index(page, `<input type="number" name="`+name+`"`)
	if box < 0 {
		return ""
	}
	start := strings.LastIndex(page[:box], `<div class="stepper" role="group"`)
	end := strings.Index(page[box:], `-range">`)
	if start < 0 || end < 0 {
		return ""
	}
	rest := page[box+end:]
	return page[start : box+end+strings.Index(rest, "</span>")+len("</span>")]
}

// Every number on Customize is the one stepper: − and + around a box that
// takes typing (and arrow keys) with the server's range, the range in the
// hint, and the saved value in the box: the sizes, and how many reviewer
// agents or people a line or "Everything else" needs.
func TestCustomizeSteppers(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	saveLines(t, app, mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: "Big", When: mergerule.Cond{MaxLines: 250, MaxFiles: 12}, Then: mergerule.Outcome{Kind: mergerule.People, People: 3}}},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 4}})
	b := customizePage(t, noFollow(), srv.URL)
	for _, n := range []struct{ name, value, min, max, label string }{
		{"r2_lines", "250", "1", "1000000", "Most lines for rule 2"},
		{"r2_files", "12", "1", "1000000", "Most files for rule 2"},
		{"r2_then_people", "3", "1", "10", "How many people for rule 2"},
		{"default_then_reviewer", "4", "1", "5", "How many reviewer agents for everything else"},
	} {
		st := stepperOf(b, n.name)
		for _, want := range []string{
			`aria-label="One less: ` + n.label + `">−</button>`,
			`<input type="number" name="` + n.name + `" value="` + n.value + `" aria-label="` + n.label + `" min="` + n.min + `" max="` + n.max + `" step="1" inputmode="numeric"`,
			`aria-label="One more: ` + n.label + `">+</button>`,
			`<span class="hint" id="` + n.name + `-range">` + n.min + ` to ` + groupedText(n.max) + `</span>`,
		} {
			if !strings.Contains(st, want) {
				t.Errorf("%s: missing %q in\n%s", n.name, want, st)
			}
		}
	}
	if strings.Contains(b, `<option value="people:`) || strings.Contains(b, `<option value="reviewer:`) {
		t.Error("the outcome picker still lists every count")
	}
	// At the top of its range, + is marked and does nothing; − isn't.
	saveLines(t, app, mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: mergerule.MaxReviewers}})
	st := stepperOf(customizePage(t, noFollow(), srv.URL), "default_then_reviewer")
	if !strings.Contains(st, `data-step="1" aria-disabled="true"`) || strings.Contains(st, `data-step="-1" aria-disabled`) {
		t.Errorf("at the most reviewer agents:\n%s", st)
	}
}

// How many reviewer agents or people: the picker and its stepper save
// that count; a pick switched to people starts at 1 (not the reviewer
// count); posts from older pages ("reviewer:2") still work; a count that
// isn't a number in range shows an error beside the box, keeps what was
// typed and saves nothing.
func TestCustomizeCountStepper(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	saveLines(t, app, mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}})
	base := customizeFields(t, customizePage(t, c, srv.URL))
	if base.Get("default_then") != "reviewer" || base.Get("default_then_reviewer") != "2" {
		t.Fatalf("fields: %v", base)
	}
	save := func(set map[string]string, del ...string) (int, string) {
		t.Helper()
		v := customizeFields(t, customizePage(t, c, srv.URL))
		for k, x := range set {
			v.Set(k, x)
		}
		for _, k := range del {
			v.Del(k)
		}
		resp, b := postCustomize(t, c, srv.URL, v, "save")
		return resp.StatusCode, b
	}
	if code, _ := save(map[string]string{"default_then_reviewer": "4"}); code != http.StatusSeeOther {
		t.Fatalf("4 reviewer agents: %d", code)
	}
	if got := savedMerge(app).Default; got.Kind != mergerule.ReviewerAgent || got.Reviewers != 4 {
		t.Fatalf("saved %+v, want 4 reviewer agents", got)
	}
	// Switched to people, with the reviewer count still sent: 1 person,
	// which needs less than 4 reviewer agents, so it asks first.
	_, b := save(map[string]string{"default_then": "people"})
	if !strings.Contains(b, "Looser:") || !strings.Contains(b, `name="default_then_people" value="1"`) {
		t.Fatalf("switch to people:\n%s", b)
	}
	if got := savedMerge(app).Default; got.Reviewers != 4 {
		t.Fatalf("a looser switch saved without asking: %+v", got)
	}
	// An older page's pick still saves.
	if code, _ := save(map[string]string{"default_then": "reviewer:5"}, "default_then_reviewer"); code != http.StatusSeeOther {
		t.Fatalf("reviewer:5: %d", code)
	}
	if got := savedMerge(app).Default; got.Reviewers != 5 {
		t.Fatalf("saved %+v, want 5 reviewer agents", got)
	}
	// Refused counts: nothing saved, the error beside the box, the typed
	// value kept, preview and save alike.
	for _, typed := range []string{"0", "6", "-1", "abc", ""} {
		for _, action := range []string{"preview", "save"} {
			v := customizeFields(t, customizePage(t, c, srv.URL))
			v.Set("default_then_reviewer", typed)
			resp, page := postCustomize(t, c, srv.URL, v, action)
			if action == "save" && (resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(page, `&#34;Everything else&#34;: the number of reviewer agents must be from 1 to 5.`)) {
				t.Errorf("%q: save answered %d", typed, resp.StatusCode)
			}
			for _, want := range []string{`name="default_then_reviewer" value="` + typed + `"`, `aria-invalid="true" aria-describedby="err-default_then_reviewer default_then_reviewer-range"`,
				`<span class="error" id="err-default_then_reviewer" role="alert">Use a number from 1 to 5.</span>`, `<option value="reviewer" selected>`} {
				if !strings.Contains(page, want) {
					t.Errorf("%q (%s): missing %q", typed, action, want)
				}
			}
		}
		if got := savedMerge(app).Default; got.Kind != mergerule.ReviewerAgent || got.Reviewers != 5 {
			t.Fatalf("%q saved %+v", typed, got)
		}
	}
	// A line's count is refused the same way, naming the line.
	saveLines(t, app, mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: "Big", When: mergerule.Cond{MaxLines: 250}, Then: mergerule.Outcome{Kind: mergerule.People, People: 2}}},
		Default: mergerule.Outcome{Kind: mergerule.Never}})
	code, page := save(map[string]string{"r2_then_people": "11"})
	if code != http.StatusUnprocessableEntity || !strings.Contains(page, "Line 2: the number of people must be from 1 to 10.") || !strings.Contains(page, `name="r2_then_people" value="11"`) {
		t.Fatalf("11 people: %d", code)
	}
	if code, _ := save(map[string]string{"r2_then_people": "3"}); code != http.StatusSeeOther || savedMerge(app).Rules[1].Then.People != 3 {
		t.Fatalf("3 people: %d %+v", code, savedMerge(app).Rules[1].Then)
	}
}
