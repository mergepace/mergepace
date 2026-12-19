package config

import (
	"strconv"
	"strings"
	"testing"
)

func TestUsageWeights(t *testing.T) {
	c, err := parse(Default(), FileName, []byte(`
usage:
  weights:
    default:
      written: 4
    agent-b:
      reasoning: 0
      cache_read: 0.25
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Usage.Weights[DefaultSource]; got.Written == nil || *got.Written != 4 || got.Read != nil {
		t.Errorf("default row: %+v", got)
	}
	if got := c.Usage.Weights["agent-b"]; got.Reasoning == nil || *got.Reasoning != 0 || *got.CacheRead != 0.25 || got.Written != nil {
		t.Errorf("source row: %+v", got)
	}
	// Without the section, there are no rows: the design's defaults apply.
	if d := Default(); d.Usage.Weights != nil {
		t.Errorf("default config has rows: %+v", d.Usage.Weights)
	}
}
func TestUsageWeightsRefused(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"usage:\n  weights:\n    default:\n      written: 101\n",
			"usage.weights.default.written must be from 0 to 100; it is 101. Set it in that range, or leave it out to use the default."},
		{"usage:\n  weights:\n    agent-b:\n      read: -1\n", "usage.weights.agent-b.read must be from 0 to 100; it is -1."},
		{"usage:\n  weights:\n    agent-b:\n      read: .nan\n", "usage.weights.agent-b.read must be from 0 to 100; it is NaN."},
		{"usage:\n  weights:\n    agent-b:\n      output: 5\n",
			`line 4: "output" isn't a usage weight. Use read, cache_write, cache_read, written, reasoning.`},
		{"usage:\n  weights:\n    Agent B:\n      read: 1\n", `usage.weights: "Agent B" isn't a source name.`},
		{"usage:\n  weight:\n    default:\n      read: 1\n", "field weight not found"},
		{"usage:\n  weights:\n    agent-b:\n      read: lots\n", "cannot unmarshal"},
	} {
		_, err := parse(Default(), FileName, []byte(tc.body))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want %q", tc.body, err, tc.want)
		}
	}
	// The same file always gives the same message (rows checked by name).
	c := Default()
	bad := 200.0
	c.Usage.Weights = map[string]UsageWeights{"b": {Read: &bad}, "a": {Written: &bad}, "c": {Reasoning: &bad}}
	for range 20 {
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "usage.weights.a.written") {
			t.Fatalf("got %v, want the first row by name", err)
		}
	}
}

// org_limits (#1539): values from 1 to 1,000,000; a misspelt name, a 0 or
// a value out of range stops loading with what to fix; unset is nil.
func TestOrgLimits(t *testing.T) {
	t.Parallel()
	load := loadBody(t)
	c, err := load("org_limits:\n  keys: 100\n  orgs:\n    fabrikam: {repositories: 2000}\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.OrgLimits.Keys == nil || *c.OrgLimits.Keys != 100 || c.OrgLimits.Launchers != nil {
		t.Fatalf("read: %+v", c.OrgLimits)
	}
	if o := c.OrgLimits.Orgs["fabrikam"]; o.Repositories == nil || *o.Repositories != 2000 || o.Keys != nil {
		t.Fatalf("override: %+v", o)
	}
	if c, err := load(""); err != nil || c.OrgLimits.Keys != nil || len(c.OrgLimits.Orgs) != 0 {
		t.Fatalf("not set: %v %+v", err, c.OrgLimits)
	}
	bad := map[string]string{
		"org_limits:\n  key: 100\n":                                                "field key not found",
		"org_limits:\n  keys: 0\n":                                                 "org_limits.keys is 0",
		"org_limits:\n  launchers: 1000001\n":                                      "org_limits.launchers is 1000001",
		"org_limits:\n  calls_per_minute: -5\n":                                    "org_limits.calls_per_minute is -5",
		"org_limits:\n  keys: 1.5\n":                                               "must be a whole number",
		"org_limits:\n  orgs:\n    fabrikam: {repo: 3}\n":                          "field repo not found",
		"org_limits:\n  orgs:\n    fabrikam: {waiting_slots: 0}\n":                 "org_limits.orgs.fabrikam.waiting_slots is 0",
		"org_limits:\n  orgs:\n    Fabrikam: {keys: 3}\n    fabrikam: {keys: 4}\n": "same organization",
		"org_limits:\n  orgs:\n    \"a b\": {keys: 3}\n":                           "isn't an organization name",
		"org_limits:\n  keys: \"300\"\n":                                           "must be a whole number",
		"org_limits:\n  keys: [1]\n":                                               "must be a whole number",
		"org_limits: 5\n":                                                          "must be a list of caps",
		"org_limits:\n  orgs:\n    fabrikam: {keys: 2.5}\n":                        "org_limits.orgs.fabrikam.keys must be a whole number",
	}
	for body, want := range bad {
		if _, err := load(body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want it to say %q", body, err, want)
		}
	}
	if _, err := load("org_limits:\n  keys: 1\n  launchers: 1000000\n"); err != nil {
		t.Errorf("the ends of the range: %v", err)
	}
}

// org_limits.new_orgs_per_day (#1212) and org_limits.orgs_per_account
// (#5096): server-wide, a whole number from 1 to 1,000,000, never under orgs.
func TestNewOrgsPerDay(t *testing.T) {
	t.Parallel()
	testServerWideOrgLimit(t, "new_orgs_per_day", func(l OrgLimits) *int { return l.NewOrgsPerDay })
}

func TestOrgsPerAccount(t *testing.T) {
	t.Parallel()
	testServerWideOrgLimit(t, "orgs_per_account", func(l OrgLimits) *int { return l.OrgsPerAccount })
}

// testServerWideOrgLimit checks one server-wide org_limits field: read with
// the others, unset when left out, refused out of range, as a fraction or a
// word, and under orgs.
func testServerWideOrgLimit(t *testing.T, key string, get func(OrgLimits) *int) {
	t.Helper()
	load := func(body string) (Config, error) {
		return parse(Default(), "x.yml", []byte(body))
	}
	c, err := load("org_limits:\n  " + key + ": 3\n  keys: 5\n")
	if err != nil || get(c.OrgLimits) == nil || *get(c.OrgLimits) != 3 || *c.OrgLimits.Keys != 5 {
		t.Fatalf("read: %+v, %v", c.OrgLimits, err)
	}
	if c, err := load("org_limits:\n  keys: 5\n"); err != nil || get(c.OrgLimits) != nil {
		t.Fatalf("unset: %+v, %v", c.OrgLimits, err)
	}
	for body, want := range map[string]string{
		"org_limits:\n  " + key + ": 0\n":                        "org_limits." + key + " is 0",
		"org_limits:\n  " + key + ": 1000001\n":                  "org_limits." + key + " is 1000001",
		"org_limits:\n  " + key + ": 1.5\n":                      "org_limits." + key + " must be a whole number",
		"org_limits:\n  " + key + ": ten\n":                      "must be a whole number",
		"org_limits:\n  orgs:\n    fabrikam: {" + key + ": 3}\n": "field " + key + " not found",
	} {
		if _, err := load(body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want it to say %q", body, err, want)
		}
	}
}

// retention.raw_days: 90 to 730, 400 when left out; 89, 731 and 0 are
// refused with a sentence that says what to do.
func TestRetentionRawDays(t *testing.T) {
	t.Parallel()
	load := loadBody(t)
	if c, err := load(""); err != nil || c.Retention.RawDays != 400 {
		t.Fatalf("not set: %v, %d days; want 400", err, c.Retention.RawDays)
	}
	for _, d := range []string{"90", "730"} {
		if c, err := load("retention:\n  raw_days: " + d + "\n"); err != nil || strconv.Itoa(c.Retention.RawDays) != d {
			t.Fatalf("raw_days %s: %v, %d", d, err, c.Retention.RawDays)
		}
	}
	for _, d := range []string{"89", "731", "0", "-1"} {
		if _, err := load("retention:\n  raw_days: " + d + "\n"); err == nil || !strings.Contains(err.Error(), "retention.raw_days is "+d+": give a whole number of days from 90 to 730") {
			t.Fatalf("raw_days %s: %v; want it refused with what to fix", d, err)
		}
	}
}
