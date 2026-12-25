package web

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// pressOf is the press on page's button named aria, with all a browser sends
// for it.
func pressOf(t *testing.T, name, page, aria string) appButton {
	t.Helper()
	for _, f := range formsOf(name, page) {
		if f.aria == aria {
			return f
		}
	}
	t.Fatalf("no button %q on %s", aria, name)
	return appButton{}
}

// − and + change the number they stand beside. The browser sends the box's
// number with the press, so a press that shared its name did nothing: "Nothing
// changed: it was already set that way".
func TestStepperPressChangesTheNumber(t *testing.T) {
	t.Parallel()

	u := newUsageSite(t, "admin")
	st := u.app.Settings.For("acme/app")
	st.MinAgents, st.MaxAgents = 1, 5
	if err := u.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	less := pressOf(t, "Team", u.page(), "One less: Most agents at once")
	if got := less.fields[settings.UsageMost]; len(got) != 1 || got[0] != "5" {
		t.Fatalf("the box sends %v, want its 5", got)
	}
	if code, _, body := u.post(less.fields); code != http.StatusSeeOther {
		t.Fatalf("−: %d\n%s", code, body)
	}
	if _, most, _, _ := u.numbers(); most != 4 {
		t.Fatalf("− left Most at %d, want 4", most)
	}
	// + lets more agents work: it asks first, and Use it saves it.
	_, _, body := u.post(pressOf(t, "Team", u.page(), "One more: Most agents at once").fields)
	has(t, body, "Looser: up to 5 agents at once, instead of 4.")

	// The same numbers of a workspace.
	o := newLevelPageSite(t)
	_, page := o.get("/w/acme/team?change=agents")
	_, page = o.post("/w/acme/rules", pressOf(t, "Workspace", page, "One less: Most agents at once").fields)
	wantIn(t, "workspace −", page, "Saved: Agents at once: Most 8 · fewest 1 → Most 7 · fewest 1")
	_, page = o.get("/w/acme/team?change=" + string(levels.ClaimMinutes))
	_, page = o.post("/w/acme/rules", pressOf(t, "Workspace", page, "One less: How long a task is held").fields)
	wantIn(t, "workspace number −", page, "Saved: How long a task is held: 120 minutes without news → 119 minutes without news")
}

// A press wins over the box beside it, and only over that one.
func TestPressedSteps(t *testing.T) {
	t.Parallel()

	form := url.Values{"most": {"5"}, "most.step": {"6"}, "fewest": {"2"}, "v": {"1"}}
	pressedSteps(form)
	if form.Get("most") != "6" || form.Get("fewest") != "2" || form.Get("v") != "1" {
		t.Errorf("form %v", form)
	}
	typed := url.Values{"most": {"7"}}
	pressedSteps(typed)
	if typed.Get("most") != "7" {
		t.Errorf("a typed number: %v", typed)
	}
}

// The fold under Most opens for the numbers in it only: − on Most moves
// nothing else on the page. A visit shows the numbers no size says.
func TestUsageFoldOpensForItsOwnNumbers(t *testing.T) {
	t.Parallel()

	const open = `id="usage-more" open`
	u := newUsageSite(t, "admin")
	after := func(field, value string) string {
		t.Helper()
		code, loc, body := u.post(url.Values{field: {value}, "v": {u.version()}, "back": {"agents"}})
		if code != http.StatusSeeOther {
			t.Fatalf("%s: %d\n%s", field, code, body)
		}
		_, page := get(t, u.c, u.srv.URL+onTeam(loc))
		has(t, page, "Saved:")
		return page
	}
	lacks(t, u.page(), open)
	lacks(t, after(settings.UsageMost, "7"), open)
	lacks(t, u.page(), open)
	has(t, after(settings.UsageReviewers, "1"), open)
	has(t, u.page(), open) // a number of its own shows on the next visit too
	// A size changes the numbers in the fold too: its question opens it.
	_, _, body := u.post(url.Values{"preset": {settings.UsageLarge}, "v": {u.version()}, "back": {"agents"}})
	has(t, body, "Looser:", open)
	_, _, body = u.post(url.Values{settings.UsageMost: {"9"}, "v": {u.version()}, "back": {"agents"}})
	has(t, body, "Looser:")
	lacks(t, body, open)
}
