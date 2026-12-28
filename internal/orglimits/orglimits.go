// Package orglimits holds the caps on what one organization may add on a
// shared server (launch design, "Limits per organization on a shared
// server"): repositories, agent keys, launchers, waiting worker slots and
// calls a minute. Only whoever runs the server sets them, in org_limits of
// the server's .mergepace.yml; a cap that isn't set takes its default. A
// cap only refuses adding more: what an organization already has above it
// keeps working.
package orglimits

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
)

// Kind is one cap.
type Kind string

// The caps.
const (
	Repositories   Kind = "repositories"
	Keys           Kind = "keys"
	Launchers      Kind = "launchers"
	WaitingSlots   Kind = "waiting_slots"
	CallsPerMinute Kind = "calls_per_minute"
	// NewOrgsPerDay is the server-wide cap on organizations that start
	// using the server in one UTC day. It isn't per organization, so it
	// isn't in Kinds, Defaults or Cap.
	NewOrgsPerDay Kind = "new_orgs_per_day"
	// OrgsPerAccount is the server-wide cap on organizations one person
	// may make (docs/design/orgs, "On a shared server"). Like
	// NewOrgsPerDay it isn't per organization.
	OrgsPerAccount Kind = "orgs_per_account"
	// MergesPerMonth is the cap on agent pull requests one organization
	// merges in a calendar month (UTC) before its new work waits (#90).
	// It has no default (unset: no cap), so it isn't in Kinds or
	// Defaults; read it with Limits.MergesPerMonth, not Cap.
	MergesPerMonth Kind = "merges_per_month"
)

// HostedNewOrgsPerDay is the cap on new organizations a day on the hosted
// server when org_limits doesn't set one.
const HostedNewOrgsPerDay = 10

// HostedOrgsPerAccount is the cap on organizations one person may make on
// the hosted server when org_limits doesn't set one.
const HostedOrgsPerAccount = 5

// NewOrgsFullText is what a refused new organization is told; with a
// support address, FullError adds where to write.
const NewOrgsFullText = "No more new workspaces today. Try again tomorrow."

// Kinds are the caps, in file order.
var Kinds = []Kind{Repositories, Keys, Launchers, WaitingSlots, CallsPerMinute}

// Defaults are the caps every server gets.
var Defaults = map[Kind]int{
	Repositories:   500,
	Keys:           300,
	Launchers:      50,
	WaitingSlots:   1000,
	CallsPerMinute: 1500,
}

// Limits are a server's caps: one set for every organization, and
// overrides for some (by lower-case name). The zero value is the
// defaults.
type Limits struct {
	all  map[Kind]int
	orgs map[string]map[Kind]int
	// newOrgs is the most new organizations a UTC day; 0 is no cap.
	newOrgs int
	support string // the server's support address, "" for none
	// perAccount is the most organizations one person may make; 0 is no
	// cap.
	perAccount int
	// mergesFree are the organizations (lower case) the server file
	// uncaps from MergesPerMonth (`merges_per_month: unlimited`).
	mergesFree map[string]bool
}

// Default is the defaults alone.
func Default() Limits { return Limits{} }

// From is the caps org_limits sets (config.OrgLimits, already checked by
// config.Config.Validate): a cap that isn't set takes the default for
// everyone, and an organization's own value wins over both, either way.
func From(c config.OrgLimits) Limits {
	l := Limits{all: caps(c.Caps())}
	for name, oc := range c.Orgs {
		if oc.MergesUnlimited {
			if l.mergesFree == nil {
				l.mergesFree = map[string]bool{}
			}
			l.mergesFree[strings.ToLower(name)] = true
		}
		if m := caps(oc); len(m) > 0 {
			if l.orgs == nil {
				l.orgs = map[string]map[Kind]int{}
			}
			l.orgs[strings.ToLower(name)] = m
		}
	}
	return l
}

// ForServer is From, plus the server-wide caps: on new organizations a
// day and on organizations one person may make, each what org_limits
// sets, else HostedNewOrgsPerDay and HostedOrgsPerAccount when hosted,
// else none (a server people run for themselves changes nothing).
func ForServer(c config.OrgLimits, hosted bool) Limits {
	l := From(c)
	switch {
	case c.NewOrgsPerDay != nil:
		l.newOrgs = *c.NewOrgsPerDay
	case hosted:
		l.newOrgs = HostedNewOrgsPerDay
	}
	switch {
	case c.OrgsPerAccount != nil:
		l.perAccount = *c.OrgsPerAccount
	case hosted:
		l.perAccount = HostedOrgsPerAccount
	}
	return l
}

// NewOrgsPerDay is the most organizations that may start in one UTC day;
// 0 is no cap.
func (l Limits) NewOrgsPerDay() int { return l.newOrgs }

// OrgsPerAccount is the most organizations one person may make; 0 is no
// cap.
func (l Limits) OrgsPerAccount() int { return l.perAccount }

// WithOrgsPerAccount is l with the cap on organizations one person may
// make set to n (0: no cap), for tests and servers that set it apart.
func (l Limits) WithOrgsPerAccount(n int) Limits {
	l.perAccount = max(n, 0)
	return l
}

// WithSupport is l with the server's support address, for the refusal of a
// new organization to name.
func (l Limits) WithSupport(address string) Limits {
	l.support = address
	return l
}

// Support is the server's support address; "" for none.
func (l Limits) Support() string { return l.support }

// caps are the values c sets.
func caps(c config.OrgCaps) map[Kind]int {
	m := map[Kind]int{}
	for k, v := range map[Kind]*int{Repositories: c.Repositories, Keys: c.Keys, Launchers: c.Launchers,
		WaitingSlots: c.WaitingSlots, CallsPerMinute: c.CallsPerMinute, MergesPerMonth: c.MergesPerMonth} {
		if v != nil {
			m[k] = *v
		}
	}
	return m
}

// Cap is org's cap of kind: its own override, else the server's value,
// else the default.
func (l Limits) Cap(org string, kind Kind) int {
	if v, ok := l.orgs[strings.ToLower(org)][kind]; ok {
		return v
	}
	if v, ok := l.all[kind]; ok {
		return v
	}
	return Defaults[kind]
}

// OrgOf is the organization of repo ("owner/name"): its owner, as written;
// "" when repo names none. Compare organizations without case.
func OrgOf(repo string) string {
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return ""
	}
	return strings.TrimSpace(owner)
}

// FullError refuses an add: Org already has Cap of Kind, the most this
// server allows it. Its message names Org and says what to do next, and
// never gives another organization's numbers.
type FullError struct {
	Org  string
	Kind Kind
	Cap  int
	// Support is the server's support address (Limits.Support): an https://
	// page or a mailto: address, or "" for none. Only the refusal of a new
	// organization names it.
	Support string
}

func (e *FullError) Error() string {
	n := Thousands(e.Cap)
	switch e.Kind {
	case NewOrgsPerDay:
		return NewOrgsFullText + writeTo(e.Support)
	case OrgsPerAccount:
		return fmt.Sprintf("You have made %s organizations, the most this server allows each person. Delete one you no longer use, or ask whoever runs this server for more.", n)
	case Repositories:
		return fmt.Sprintf("%s already has %s repositories on this server, the most it allows. Turn Mergepace off on one you no longer use, or ask whoever runs this server for more.", e.Org, n)
	case Keys:
		return fmt.Sprintf("%s already has %s agent keys, the most this server allows. Cancel keys you no longer use on Agents, then try again.", e.Org, n)
	case Launchers:
		return fmt.Sprintf("%s already has %s launchers, the most this server allows. Remove launchers you no longer use on Agents › Connections, then try again.", e.Org, n)
	}
	return fmt.Sprintf("%s already has %s %s, the most this server allows. Ask whoever runs this server for more.", e.Org, n, strings.ReplaceAll(string(e.Kind), "_", " "))
}

// writeTo says where to write when it can't wait, with a leading space; ""
// without a support address.
func writeTo(support string) string {
	support = strings.TrimSpace(support)
	switch {
	case support == "":
		return ""
	case len(support) > len("mailto:") && strings.EqualFold(support[:len("mailto:")], "mailto:"):
		to, _, _ := strings.Cut(support[len("mailto:"):], "?")
		return " If it can't wait, write to " + to + "."
	}
	return " If it can't wait, ask at " + support
}

// Thousands writes n with a comma between each group of three digits
// (1000 is "1,000"), as the design's wording shows numbers.
func Thousands(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
