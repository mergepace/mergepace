package web

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// advancedPart is the "Advanced" section of page, the part a pick swaps in.
func advancedPart(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="advanced"`)
	if i < 0 {
		t.Fatalf("no Advanced:\n%s", page)
	}
	return page[i:]
}

// rulesLines are the rule lines' form fields for p, as the Advanced form
// posts them.
func rulesLines(p mergerule.Policy) url.Values {
	f := url.Values{"n": {strconv.Itoa(len(p.Rules))}}
	set := func(pre string, o mergerule.Outcome) {
		f.Set(pre+"then", o.Kind)
		if o.People > 0 {
			f.Set(pre+"people", strconv.Itoa(o.People))
		}
		if o.Reviewers > 0 {
			f.Set(pre+"reviewers", strconv.Itoa(o.Reviewers))
		}
	}
	for i, r := range p.Rules {
		pre := "r" + strconv.Itoa(i+1) + "_"
		f.Set(pre+"name", r.Name)
		f.Set(pre+"touches", strings.Join(r.When.Touches, "\n"))
		f.Set(pre+"only", strings.Join(r.When.OnlyIn, "\n"))
		f.Set(pre+"labels", strings.Join(r.When.Labels, ", "))
		if r.When.MaxLines > 0 {
			f.Set(pre+"lines", strconv.Itoa(r.When.MaxLines))
		}
		if r.When.MaxFiles > 0 {
			f.Set(pre+"files", strconv.Itoa(r.When.MaxFiles))
		}
		f.Set(pre+"ci", r.When.CI)
		f.Set(pre+"alerts", r.When.Alerts)
		f.Set(pre+"by", r.When.OpenedBy)
		if r.When.OutsidePaths {
			f.Set(pre+"outside", "1")
		}
		set(pre, r.Then)
	}
	set("default_", p.Default)
	return f
}

// changePage is Change who may merge as it is now.
func changePage(t *testing.T, site string) string {
	t.Helper()
	_, b := get(t, noFollow(), site+"/r/acme/app/rules/merge")
	return b
}

// getPlainPage is the Rules page as a plain load answers it: More's contents
// aren't in it until it is opened (#6056).
func getPlainPage(t *testing.T, site string) string {
	t.Helper()
	_, b := get(t, noFollow(), site+"/r/acme/app/rules")
	return b
}

// getPage is the Rules page as it is now.
func getPage(t *testing.T, site string) string {
	t.Helper()
	_, b := get(t, noFollow(), site+"/r/acme/app/rules?open=more")
	return b
}
