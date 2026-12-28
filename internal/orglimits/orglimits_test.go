package orglimits

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

func ptr(n int) *int { return &n }

func TestDefaults(t *testing.T) {
	t.Parallel()
	l := Default()
	want := map[Kind]int{Repositories: 500, Keys: 300, Launchers: 50, WaitingSlots: 1000, CallsPerMinute: 1500}
	for k, v := range want {
		if got := l.Cap("acme", k); got != v {
			t.Errorf("%s: %d, want %d", k, got, v)
		}
	}
	if got := From(config.OrgLimits{}).Cap("acme", Keys); got != 300 {
		t.Errorf("nothing set: %d", got)
	}
}

// An organization's own value wins over the server's, both lower and
// higher, and only for that organization; names are compared without case.
func TestOverrideWinsBothWays(t *testing.T) {
	t.Parallel()
	l := From(config.OrgLimits{
		Keys: ptr(100), Launchers: ptr(20),
		Orgs: map[string]config.OrgCaps{
			"Big":   {Keys: ptr(2000)},
			"small": {Keys: ptr(5), Repositories: ptr(3)},
		},
	})
	cases := []struct {
		org  string
		kind Kind
		want int
	}{
		{"acme", Keys, 100},    // the server's
		{"big", Keys, 2000},    // higher
		{"SMALL", Keys, 5},     // lower
		{"big", Launchers, 20}, // not overridden: the server's
		{"small", Repositories, 3},
		{"acme", Repositories, 500}, // not set anywhere: the default
	}
	for _, c := range cases {
		if got := l.Cap(c.org, c.kind); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.org, c.kind, got, c.want)
		}
	}
}

func TestOrgOf(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"Acme/app": "Acme", "acme/app/x": "acme", "noslash": "", "": ""} {
		if got := OrgOf(in); got != want {
			t.Errorf("OrgOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// The refusals use the design's words, name the organization and say what
// to do next.
func TestFullErrorWording(t *testing.T) {
	t.Parallel()
	cases := map[Kind]string{
		Repositories: "fabrikam already has 500 repositories on this server, the most it allows. Turn Mergepace off on one you no longer use, or ask whoever runs this server for more.",
		Keys:         "fabrikam already has 300 agent keys, the most this server allows. Cancel keys you no longer use on Agents, then try again.",
		Launchers:    "fabrikam already has 1,000 launchers, the most this server allows. Remove launchers you no longer use on Agents › Connections, then try again.",
	}
	caps := map[Kind]int{Repositories: 500, Keys: 300, Launchers: 1000}
	for k, want := range cases {
		if got := (&FullError{Org: "fabrikam", Kind: k, Cap: caps[k]}).Error(); got != want {
			t.Errorf("%s:\n got %q\nwant %q", k, got, want)
		}
	}
	if got := (&FullError{Org: "fabrikam", Kind: WaitingSlots, Cap: 1000}).Error(); !strings.Contains(got, "fabrikam") || !strings.Contains(got, "1,000") {
		t.Errorf("other kinds: %q", got)
	}
}

func TestThousands(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{0: "0", 50: "50", 999: "999", 1000: "1,000", 1500: "1,500", 1000000: "1,000,000", -1234: "-1,234"} {
		if got := Thousands(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}

// #1212: the cap on new organizations a day is 10 on the hosted server and
// none elsewhere, unless org_limits sets it.
func TestNewOrgsPerDayDefaults(t *testing.T) {
	t.Parallel()
	if n := ForServer(config.OrgLimits{}, true).NewOrgsPerDay(); n != 10 {
		t.Errorf("hosted default: %d", n)
	}
	if n := ForServer(config.OrgLimits{}, false).NewOrgsPerDay(); n != 0 {
		t.Errorf("self-hosted default: %d, want no cap", n)
	}
	for _, hosted := range []bool{true, false} {
		if n := ForServer(config.OrgLimits{NewOrgsPerDay: ptr(3)}, hosted).NewOrgsPerDay(); n != 3 {
			t.Errorf("set, hosted %v: %d", hosted, n)
		}
	}
	if n := Default().NewOrgsPerDay(); n != 0 {
		t.Errorf("Default: %d", n)
	}
	const refused = "No more new workspaces today. Try again tomorrow."
	for support, want := range map[string]string{
		"":                                  refused,
		"mailto:help@example.com":           refused + " If it can't wait, write to help@example.com.",
		"MAILTO:help@example.com?subject=x": refused + " If it can't wait, write to help@example.com.",
		"https://example.com/help":          refused + " If it can't wait, ask at https://example.com/help",
	} {
		if got := (&FullError{Org: "acme", Kind: NewOrgsPerDay, Cap: 10, Support: support}).Error(); got != want {
			t.Errorf("refusal with support %q: %q", support, got)
		}
	}
}

// #5096: one person may make 5 organizations on the hosted server and any
// number elsewhere, unless org_limits sets it; the refusal says what to do.
func TestOrgsPerAccountDefaults(t *testing.T) {
	t.Parallel()
	if n := ForServer(config.OrgLimits{}, true).OrgsPerAccount(); n != 5 {
		t.Errorf("hosted default: %d", n)
	}
	if n := ForServer(config.OrgLimits{}, false).OrgsPerAccount(); n != 0 {
		t.Errorf("self-hosted default: %d, want no cap", n)
	}
	for _, hosted := range []bool{true, false} {
		if n := ForServer(config.OrgLimits{OrgsPerAccount: ptr(2)}, hosted).OrgsPerAccount(); n != 2 {
			t.Errorf("set, hosted %v: %d", hosted, n)
		}
	}
	if n := Default().OrgsPerAccount(); n != 0 {
		t.Errorf("Default: %d", n)
	}
	if n := Default().WithOrgsPerAccount(4).OrgsPerAccount(); n != 4 {
		t.Errorf("WithOrgsPerAccount: %d", n)
	}
	want := "You have made 5 organizations, the most this server allows each person. Delete one you no longer use, or ask whoever runs this server for more."
	if got := (&FullError{Org: "octo-owner", Kind: OrgsPerAccount, Cap: 5}).Error(); got != want {
		t.Errorf("refusal: %q", got)
	}
}
