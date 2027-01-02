package taskhelp

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestParseAfterRefs(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body string
		want []string
	}{
		"github refs":          {"After: #12, #3", []string{"#12", "#3"}},
		"tracker ref colon":    {"After: ENG-4, #12", []string{"ENG-4", "#12"}},
		"tracker ref no colon": {"After ENG-4", nil},
		"sentence":             {"After UTF-8 decoding", nil},
		"note skipped":         {"After: #1 (see #99)", []string{"#1"}},
		"depends on":           {"- Depends on: #7", []string{"#7"}},
	}
	for name, c := range cases {
		if got := ParseAfterRefs(c.body); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func TestParseAfterRefsCap(t *testing.T) {
	t.Parallel()
	var refs []string
	for i := 1; i <= MaxAfter+2; i++ {
		refs = append(refs, "#"+strconv.Itoa(100+i))
	}
	body := "After: " + strings.Join(refs, ", ")
	if got := ParseAfterRefs(body); len(got) != MaxAfter {
		t.Errorf("got %d refs, want %d", len(got), MaxAfter)
	}
	if !TooManyAfterRefs(body) || TooManyAfterRefs("After: #1") {
		t.Error("TooManyAfterRefs does not tell more than the cap from fewer")
	}
}

func TestParseAfterRefsAsPeopleWriteThem(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/app/issues/8"
	cases := map[string]struct {
		body string
		want []string
	}{
		"pasted link":         {"After: " + link, []string{"#8"}},
		"markdown link":       {"After: [#8](" + link + ")", []string{"#8"}},
		"gitlab link":         {"After: https://gitlab.example/g/p/-/issues/8", []string{"#8"}},
		"angle link":          {"After: <" + link + ">", []string{"#8"}},
		"two links":           {"After: [#8](" + link + "), [#9](https://github.com/acme/app/issues/9)", []string{"#8", "#9"}},
		"word before":         {"After: issue #8", []string{"#8"}},
		"task and ticket":     {"After: task #8, ticket #9", []string{"#8", "#9"}},
		"list under":          {"After:\n- #8\n- [#9](https://github.com/a/b/issues/9)\n\nText", []string{"#8", "#9"}},
		"star list":           {"**After:**\n* #8\n* #9", []string{"#8", "#9"}},
		"task list line":      {"- [ ] After: #8", []string{"#8"}},
		"checked task line":   {"- [x] Depends on: #8", []string{"#8"}},
		"other repo ref":      {"After: acme/app#8", []string{"acme/app#8"}},
		"word only":           {"After:", nil},
		"word only then text": {"After:\n\nSome text", nil},
		"none":                {"After: none", nil},
		"link in note":        {"After: #8 (see " + link + ")", []string{"#8"}},
		"no colon sentence":   {"After the fix lands, tell me", nil},
	}
	for name, c := range cases {
		got, bad := ParseAfterChecked(c.body)
		if !slices.Equal(got, c.want) || bad != "" {
			t.Errorf("%s: got %v (unread %q), want %v", name, got, bad, c.want)
		}
	}
}

func TestParseAfterCheckedSaysWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ body, want string }{
		"words only":       {"After: the migration lands", "the migration lands"},
		"bad list item":    {"After:\n- soon", "soon"},
		"first is bad":     {"After: soon, #8", "soon, #8"},
		"noise word alone": {"Depends on: issue", ""},
		"later word":       {"After: #8, soon", ""},
		"no colon":         {"After the migration lands", ""},
	} {
		if _, bad := ParseAfterChecked(c.body); bad != c.want {
			t.Errorf("%s: unread %q, want %q", name, bad, c.want)
		}
	}
	if u := AfterUnread("x"); !u.IsAfter() || u.Dropped() || u.Entry() != "x" || AfterUnread("") != "" {
		t.Errorf("AfterUnread marks wrongly: %q", u)
	}
}

func FuzzParseAfterChecked(f *testing.F) {
	for _, s := range []string{"After: #1", "After:\n- #2\n- [x](http://a/issues/3)", "- [ ] After: <https://a/pull/4>", "After: [", "After: ((((", "After: [a](http://", "**After:**"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		refs, bad := ParseAfterChecked(body)
		seen := map[string]bool{}
		for _, r := range refs {
			if r == "" || len(r) > maxExtRef || seen[r] {
				t.Fatalf("ref %q is empty, too long or repeated", r)
			}
			seen[r] = true
		}
		if len(bad) > maxExtRef {
			t.Fatalf("unread text too long: %d", len(bad))
		}
		ParseAfterRefs(body)
	})
}

func TestAlsoAfterUnreadNamesBothLines(t *testing.T) {
	t.Parallel()
	u := AlsoAfterUnread("and files", "soon")
	if !u.Both() || u.IsAfter() || u.Dropped() || u.Line() != "Paths line and After: line" || u.Entry() != "and files; After: soon" {
		t.Errorf("both: %q line %q entry %q", u, u.Line(), u.Entry())
	}
	if !strings.Contains(u.Fix(), "Paths line, ") || !strings.Contains(u.Fix(), "After: line, write each task as #12") {
		t.Errorf("fix: %q", u.Fix())
	}
	if AlsoAfterUnread("and files", "") != "and files" || AlsoAfterUnread("", "soon") != "" || AlsoAfterUnread(AfterUnread("x"), "y").Both() {
		t.Error("nothing to add must change nothing")
	}
}
