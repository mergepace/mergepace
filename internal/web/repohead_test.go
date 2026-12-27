package web

import (
	"strings"
	"testing"
)

// A page with a subject of its own under a tab shows that subject as its H1,
// with the tab still current; the five tabs keep the tab's name (#5747).
// Setup and Stop using are panels of Settings, with their subject as the
// panel's title (TestSettingsEveryActionReachable).
func TestRepoHeadH1(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	cases := []struct {
		name string
		d    pageData
		want string
	}{
		{"today", pageData{Tab: tabToday}, "Today"},
		{"team", pageData{Tab: "agents"}, "Agents"},
		{"rules", pageData{Tab: tabRules}, "Merging"},
		{"report", pageData{Tab: "report"}, "Report"},
		{"knowledge", pageData{Tab: tabKnowledge}, "Knowledge"},
		{"security", pageData{Tab: tabRules, Security: &securityView{}}, "Security"},
		{"customize", pageData{Tab: tabRules, Customize: &customizeView{}}, "Folders with their own rule"},
		{"change", pageData{Tab: tabRules, ChangeMerge: &changeMergeView{}}, "Change who may merge"},
		{"why", pageData{Tab: tabToday, Why: &whyView{Title: "Why pull request #7"}}, "Why pull request #7"},
		{"undo", pageData{Tab: tabToday, Undo: &undoView{PR: 7}}, "Undo #7"},
	}
	for _, c := range cases {
		c.d.Repo = "acme/app"
		var out strings.Builder
		if err := app.pageTemplates("merging").ExecuteTemplate(&out, "repohead", c.d); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if want := "<h1>" + c.want + "</h1>"; !strings.Contains(out.String(), want) {
			t.Errorf("%s: want %q in %q", c.name, want, out.String())
		}
	}
}
