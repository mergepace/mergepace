package needslist

import "testing"

func TestCapital(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"may this task also change", "May this task also change"},
		{"“no connection works”", "“No connection works”"},
		{"Already", "Already"},
		{"", ""},
		{"12 waiting", "12 waiting"},
		{"élan", "Élan"},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			t.Parallel()
			if got := Capital(c.in); got != c.want {
				t.Errorf("Capital(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestCodeHTML(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"edit `web/x.sql` now": "edit <code>web/x.sql</code> now",
		"a `<b>` & c":          "a <code>&lt;b&gt;</code> &amp; c",
		"odd ` mark":           "odd ` mark",
		"plain <i>":            "plain &lt;i&gt;",
	} {
		if got := string(CodeHTML(in)); got != want {
			t.Errorf("CodeHTML(%q) = %q, want %q", in, got, want)
		}
	}
	if HasCode("odd ` mark") || !HasCode("a `b` c") {
		t.Error("HasCode wrong")
	}
}

func TestOpenAmong(t *testing.T) {
	t.Parallel()
	pulls, tasks := []int{5}, []string{"#40"}
	for name, c := range map[string]struct {
		refs []string
		open bool
	}{
		"merged pulls":     {[]string{"PR #12", "#13"}, false},
		"one still open":   {[]string{"PR #12", "PR #5"}, true},
		"open task":        {[]string{"#40"}, true},
		"whole repository": {[]string{"PR #12", "acme/app"}, true},
		"nothing named":    {nil, true},
	} {
		if got := OpenAmong(c.refs, pulls, tasks); got != c.open {
			t.Errorf("%s: open = %v, want %v", name, got, c.open)
		}
	}
}
