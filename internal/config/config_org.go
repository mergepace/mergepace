package config

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// OrgLimits is org_limits: the caps for every organization, and
// per-organization overrides (Orgs, by the code host owner's name). A cap
// that isn't set takes its default (internal/orglimits).
type OrgLimits struct {
	Repositories   *int `yaml:"repositories"`
	Keys           *int `yaml:"keys"`
	Launchers      *int `yaml:"launchers"`
	WaitingSlots   *int `yaml:"waiting_slots"`
	CallsPerMinute *int `yaml:"calls_per_minute"`
	// NewOrgsPerDay is the most organizations that may start using the
	// server in one UTC day (server-wide, so not allowed under orgs).
	// Unset: 10 on the hosted server, no cap otherwise.
	NewOrgsPerDay *int `yaml:"new_orgs_per_day"`
	// OrgsPerAccount is the most organizations one person may make
	// (docs/design/orgs, "On a shared server"; server-wide, so not
	// allowed under orgs). Unset: 5 on the hosted server, no cap
	// otherwise.
	OrgsPerAccount *int `yaml:"orgs_per_account"`
	// MergesPerMonth is the most agent pull requests each organization
	// may merge in one calendar month (UTC) before its new work waits
	// (#90). Unset: no cap. An organization's own value under orgs wins,
	// and there `unlimited` uncaps it.
	MergesPerMonth *int               `yaml:"merges_per_month"`
	Orgs           map[string]OrgCaps `yaml:"orgs"`
}

// Caps are the caps l sets for every organization.
func (l OrgLimits) Caps() OrgCaps {
	return OrgCaps{Repositories: l.Repositories, Keys: l.Keys, Launchers: l.Launchers, WaitingSlots: l.WaitingSlots, CallsPerMinute: l.CallsPerMinute,
		MergesPerMonth: l.MergesPerMonth}
}

// OrgCaps are one set of organization caps; nil is not set.
type OrgCaps struct {
	Repositories   *int `yaml:"repositories"`
	Keys           *int `yaml:"keys"`
	Launchers      *int `yaml:"launchers"`
	WaitingSlots   *int `yaml:"waiting_slots"`
	CallsPerMinute *int `yaml:"calls_per_minute"`
	// MergesPerMonth is the organization's own cap on merged agent pull
	// requests a month; MergesUnlimited is true when the file says
	// `unlimited` instead (only under orgs): no cap for it.
	MergesPerMonth  *int `yaml:"merges_per_month"`
	MergesUnlimited bool `yaml:"-"`
}

// mergesKey is the monthly merge cap's key, and mergesUnlimited the word
// that uncaps one organization.
const (
	mergesKey       = "merges_per_month"
	mergesUnlimited = "unlimited"
)

// orgCapNames are OrgCaps' keys, in file order.
var orgCapNames = []string{"repositories", "keys", "launchers", "waiting_slots", "calls_per_minute"}

// UnmarshalYAML reads org_limits: only its caps and orgs, and each cap a
// whole number (yaml would otherwise take 1.5 as 1).
func (l *OrgLimits) UnmarshalYAML(n *yaml.Node) error {
	if err := checkCaps(n, "org_limits", "orgs", "new_orgs_per_day", "orgs_per_account", mergesKey); err != nil {
		return err
	}
	var caps OrgCaps
	if err := decodeCaps(n, &caps); err != nil {
		return err
	}
	if caps.MergesUnlimited {
		return fmt.Errorf("line %d: org_limits.%s can't be %s: leave it out for no cap, or write %s under one organization in orgs", mergesLine(n), mergesKey, mergesUnlimited, mergesUnlimited)
	}
	l.Repositories, l.Keys, l.Launchers, l.WaitingSlots, l.CallsPerMinute = caps.Repositories, caps.Keys, caps.Launchers, caps.WaitingSlots, caps.CallsPerMinute
	l.MergesPerMonth = caps.MergesPerMonth
	for i := 0; i+1 < len(n.Content); i += 2 {
		var dst **int
		switch key := n.Content[i].Value; key {
		case "new_orgs_per_day":
			dst = &l.NewOrgsPerDay
		case "orgs_per_account":
			dst = &l.OrgsPerAccount
		default:
			continue
		}
		var v int
		if err := n.Content[i+1].Decode(&v); err != nil {
			return fmt.Errorf("line %d: org_limits.%s must be a whole number from 1 to 1,000,000", n.Content[i+1].Line, n.Content[i].Value)
		}
		*dst = &v
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != "orgs" {
			continue
		}
		orgs := n.Content[i+1]
		if orgs.Kind != yaml.MappingNode {
			return fmt.Errorf("line %d: org_limits.orgs must list organizations, e.g. acme: {repositories: 2000}", orgs.Line)
		}
		l.Orgs = make(map[string]OrgCaps, len(orgs.Content)/2)
		for j := 0; j+1 < len(orgs.Content); j += 2 {
			name, v := orgs.Content[j].Value, orgs.Content[j+1]
			if err := checkCaps(v, "org_limits.orgs."+name, mergesKey); err != nil {
				return err
			}
			var c OrgCaps
			if err := decodeCaps(v, &c); err != nil {
				return err
			}
			if _, dup := l.Orgs[name]; dup {
				return fmt.Errorf("line %d: org_limits.orgs names %s twice: keep one", orgs.Content[j].Line, name)
			}
			l.Orgs[name] = c
		}
	}
	return nil
}

// UnmarshalYAML reads one organization's caps under org_limits.orgs, as
// OrgLimits does.
func (c *OrgCaps) UnmarshalYAML(n *yaml.Node) error {
	if err := checkCaps(n, "org_limits.orgs", mergesKey); err != nil {
		return err
	}
	return decodeCaps(n, c)
}

// checkCaps refuses, in n, a key that isn't a cap (or one of others, which
// the caller reads itself; "orgs" isn't checked, the others must be whole
// numbers, but for mergesKey, which may also be mergesUnlimited) and a cap
// that isn't a whole number, saying where.
func checkCaps(n *yaml.Node, where string, others ...string) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: %s must be a list of caps, e.g. keys: 300", n.Line, where)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Value == "orgs" && slices.Contains(others, "orgs") {
			continue
		}
		if !oneOf(k.Value, orgCapNames) && !slices.Contains(others, k.Value) {
			names := append(slices.Clone(orgCapNames), others...)
			return fmt.Errorf("line %d: field %s not found in %s: use %s", k.Line, k.Value, where, strings.Join(names, ", "))
		}
		if k.Value == mergesKey && v.Kind == yaml.ScalarNode && v.ShortTag() == "!!str" && v.Value == mergesUnlimited {
			continue // decodeCaps reads it; the top level refuses it
		}
		if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!int" {
			if k.Value == mergesKey && where != "org_limits" {
				return fmt.Errorf("line %d: %s.%s must be a whole number from 1 to 1,000,000, or %s, not %q", v.Line, where, k.Value, mergesUnlimited, v.Value)
			}
			return fmt.Errorf("line %d: %s.%s must be a whole number from 1 to 1,000,000, not %q", v.Line, where, k.Value, v.Value)
		}
	}
	return nil
}

// decodeCaps reads n's caps (checked by checkCaps) into c.
func decodeCaps(n *yaml.Node, c *OrgCaps) error {
	for i := 0; i+1 < len(n.Content); i += 2 {
		var dst **int
		switch n.Content[i].Value {
		case "repositories":
			dst = &c.Repositories
		case "keys":
			dst = &c.Keys
		case "launchers":
			dst = &c.Launchers
		case "waiting_slots":
			dst = &c.WaitingSlots
		case "calls_per_minute":
			dst = &c.CallsPerMinute
		case mergesKey:
			if n.Content[i+1].Value == mergesUnlimited && n.Content[i+1].ShortTag() == "!!str" {
				c.MergesPerMonth, c.MergesUnlimited = nil, true
				continue
			}
			dst = &c.MergesPerMonth
		default:
			continue
		}
		var v int
		if err := n.Content[i+1].Decode(&v); err != nil {
			return fmt.Errorf("line %d: %s must be a whole number from 1 to 1,000,000", n.Content[i+1].Line, n.Content[i].Value)
		}
		*dst = &v
	}
	return nil
}

// mergesLine is the line of n's mergesKey value (n checked by checkCaps).
func mergesLine(n *yaml.Node) int {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == mergesKey {
			return n.Content[i+1].Line
		}
	}
	return n.Line
}

// MaxOrgLimit is the largest value an organization cap may have; the
// smallest is 1 (there is no "no limit" value).
const MaxOrgLimit = 1_000_000

// validate checks each cap that is set; where says where they are
// ("org_limits" or "org_limits.orgs.<name>").
func (c OrgCaps) validate(where string) error {
	for _, f := range []struct {
		name string
		v    *int
	}{{"repositories", c.Repositories}, {"keys", c.Keys}, {"launchers", c.Launchers}, {"waiting_slots", c.WaitingSlots}, {"calls_per_minute", c.CallsPerMinute},
		{mergesKey, c.MergesPerMonth}} {
		if f.v != nil && (*f.v < 1 || *f.v > MaxOrgLimit) {
			return fmt.Errorf("%s.%s is %d: give a whole number from 1 to 1,000,000, or leave it out for the default", where, f.name, *f.v)
		}
	}
	return nil
}

// validate checks org_limits: every value set is from 1 to MaxOrgLimit,
// and each organization is named once (names are compared without case).
func (l OrgLimits) validate() error {
	if err := l.Caps().validate("org_limits"); err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		v    *int
	}{{"new_orgs_per_day", l.NewOrgsPerDay}, {"orgs_per_account", l.OrgsPerAccount}} {
		if f.v != nil && (*f.v < 1 || *f.v > MaxOrgLimit) {
			return fmt.Errorf("org_limits.%s is %d: give a whole number from 1 to 1,000,000, or leave it out for the default", f.name, *f.v)
		}
	}
	names := make([]string, 0, len(l.Orgs))
	for n := range l.Orgs {
		names = append(names, n)
	}
	sort.Strings(names)
	seen := map[string]string{}
	for _, n := range names {
		if !orgName.MatchString(n) {
			return fmt.Errorf("org_limits.orgs: %q isn't an organization name: give the name as in the repository's address (owner/name), e.g. acme", n)
		}
		if other, dup := seen[strings.ToLower(n)]; dup {
			return fmt.Errorf("org_limits.orgs names %q and %q: they are the same organization, keep one", other, n)
		}
		seen[strings.ToLower(n)] = n
		if err := l.Orgs[n].validate("org_limits.orgs." + n); err != nil {
			return err
		}
	}
	return nil
}

// orgName is a code host owner's name.
var orgName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// DefaultSource names the usage weights row for sources without their own.
const DefaultSource = "default"

// MaxUsageWeight is the largest weight a usage row may give one token.
const MaxUsageWeight = 100

// UsageWeights is one row of usage weights: what one token of each kind
// counts for. A nil weight isn't set in this row.
type UsageWeights struct {
	Read       *float64 `yaml:"read"`
	CacheWrite *float64 `yaml:"cache_write"`
	CacheRead  *float64 `yaml:"cache_read"`
	Written    *float64 `yaml:"written"`
	Reasoning  *float64 `yaml:"reasoning"`
}

// usageWeightNames are the keys of a usage weights row, in file order.
var usageWeightNames = []string{"read", "cache_write", "cache_read", "written", "reasoning"}

// UnmarshalYAML reads a row and refuses an unknown key with what to use
// instead, as KnownFields does for the rest of the file.
func (w *UsageWeights) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i]; !oneOf(k.Value, usageWeightNames) {
				return fmt.Errorf("line %d: %q isn't a usage weight. Use %s.", k.Line, k.Value, strings.Join(usageWeightNames, ", "))
			}
		}
	}
	type plain UsageWeights // without this method, so Decode doesn't call it again
	return n.Decode((*plain)(w))
}

func (w UsageWeights) named() []struct {
	name string
	v    *float64
} {
	return []struct {
		name string
		v    *float64
	}{{"read", w.Read}, {"cache_write", w.CacheWrite}, {"cache_read", w.CacheRead}, {"written", w.Written}, {"reasoning", w.Reasoning}}
}

// sourceName is the one rule for usage source names (and plan window names):
// .mergepace.yml and the usage reports both use it through ValidSourceName.
var sourceName = regexp.MustCompile(`^[a-z0-9_.-]{1,40}$`)

// ValidSourceName reports whether s is a valid usage source name: 1 to 40
// lower-case letters, digits, "_", "." or "-". Plan window names follow the
// same rule.
func ValidSourceName(s string) bool { return sourceName.MatchString(s) }

func oneOf(s string, set []string) bool {
	for _, x := range set {
		if s == x {
			return true
		}
	}
	return false
}

// validateUsageWeights checks each row's source name and weights, in name
// order so the same file always gives the same message.
func validateUsageWeights(rows map[string]UsageWeights) error {
	sources := make([]string, 0, len(rows))
	for s := range rows {
		sources = append(sources, s)
	}
	sort.Strings(sources)
	for _, s := range sources {
		if !ValidSourceName(s) {
			return fmt.Errorf("usage.weights: %q isn't a source name. Use the name your reporter sends (1 to 40 characters from a-z, 0-9, \".\", \"_\" and \"-\"), or %q.", s, DefaultSource)
		}
		for _, w := range rows[s].named() {
			if w.v != nil && !(*w.v >= 0 && *w.v <= MaxUsageWeight) { // also catches NaN
				return fmt.Errorf("usage.weights.%s.%s must be from 0 to %d; it is %g. Set it in that range, or leave it out to use the default.", s, w.name, MaxUsageWeight, *w.v)
			}
		}
	}
	return nil
}

// MaxDailyStarts is the most agents Mergepace may start for one repository
// in any 24 hours (pace.daily_starts and the "Starts a day" setting).
const MaxDailyStarts = 100000

// The most open agent pull requests plus claims one folder may have
// (pace.max_open_per_folder): Mergepace merges one pull request per folder
// per CI run, so more only queue (#6451).
const (
	DefaultMaxOpenPerFolder = 2
	MinMaxOpenPerFolder     = 1
	MaxMaxOpenPerFolder     = 100
)
