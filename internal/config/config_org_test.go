package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// org_limits.merges_per_month (#90): a whole number from 1 to 1,000,000 for
// every organization and under orgs, where `unlimited` uncaps one; unset is
// nil (no cap). `unlimited` at the top, 0, a fraction or another word stop
// loading with what to fix.
func TestOrgMergesPerMonth(t *testing.T) {
	t.Parallel()
	load := func(body string) (Config, error) {
		p := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}
	c, err := load("org_limits:\n  merges_per_month: 200\n  orgs:\n    fabrikam: {merges_per_month: 1000}\n    Contoso: {merges_per_month: unlimited, keys: 5}\n")
	if err != nil {
		t.Fatal(err)
	}
	l := c.OrgLimits
	if l.MergesPerMonth == nil || *l.MergesPerMonth != 200 || l.Caps().MergesPerMonth != l.MergesPerMonth {
		t.Fatalf("every organization's: %+v", l)
	}
	if o := l.Orgs["fabrikam"]; o.MergesPerMonth == nil || *o.MergesPerMonth != 1000 || o.MergesUnlimited {
		t.Fatalf("fabrikam: %+v", o)
	}
	if o := l.Orgs["Contoso"]; o.MergesPerMonth != nil || !o.MergesUnlimited || o.Keys == nil || *o.Keys != 5 {
		t.Fatalf("contoso: %+v", o)
	}
	if c, err := load("org_limits:\n  keys: 3\n"); err != nil || c.OrgLimits.MergesPerMonth != nil {
		t.Fatalf("not set: %v %+v", err, c.OrgLimits)
	}
	bad := map[string]string{
		"org_limits:\n  merges_per_month: unlimited\n":                "leave it out for no cap",
		"org_limits:\n  merges_per_month: 0\n":                        "org_limits.merges_per_month is 0",
		"org_limits:\n  merges_per_month: 1000001\n":                  "org_limits.merges_per_month is 1000001",
		"org_limits:\n  merges_per_month: 2.5\n":                      "must be a whole number",
		"org_limits:\n  merges_per_month: lots\n":                     "must be a whole number",
		"org_limits:\n  orgs:\n    acme: {merges_per_month: 0}\n":     "org_limits.orgs.acme.merges_per_month is 0",
		"org_limits:\n  orgs:\n    acme: {merges_per_month: none}\n":  "or unlimited",
		"org_limits:\n  orgs:\n    acme: {merges_per_month: \"9\"}\n": "or unlimited",
		"org_limits:\n  orgs:\n    acme: {merges: 9}\n":               "merges_per_month",
	}
	for body, want := range bad {
		if _, err := load(body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want an error with %q", body, err, want)
		}
	}
	if _, err := load("org_limits:\n  merges_per_month: 1\n  orgs:\n    acme: {merges_per_month: 1000000}\n"); err != nil {
		t.Errorf("the ends of the range: %v", err)
	}
}
