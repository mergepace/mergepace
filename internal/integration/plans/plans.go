// Package plans is the area of integrations that sell plans on a shared
// server: a plan provider takes a person to its checkout and portal, and
// turns its signed webhooks into the plan an organization is on. The
// public code ships no provider and no prices; with none registered and
// named in the server's settings, nothing about plans appears and the
// server file's org_limits alone decide (docs/guide/how-to/plan-providers.md).
//
// Nothing outside an adapter names a vendor.
package plans

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// AreaPlans is the plan providers' area.
const AreaPlans integration.Area = "plans"

// Plan is what an organization's plan allows.
type Plan struct {
	// Name is what pages show, e.g. "Pro".
	Name string `json:"name"`
	// MergesPerMonth is the cap on merged agent pull requests a calendar
	// month (UTC); 0 is no cap.
	MergesPerMonth int `json:"merges_per_month"`
	// HostedChecks is how many checks with the hosted service's own model
	// the plan includes each month; 0 is none (the organization's own key
	// or the rules only).
	HostedChecks int `json:"hosted_checks"`
	// Paid says the organization pays for this plan: its admins change or
	// cancel it at the provider's portal, never at a second checkout.
	Paid bool `json:"paid"`
	// CompanySignIn says the plan includes setting up a company sign-in
	// (People › company sign-in); AuditLog that it includes the audit log
	// download (what=audit). Both are off unless the provider says so, and
	// a plan saved before they existed has both off (#719).
	CompanySignIn bool `json:"company_sign_in"`
	AuditLog      bool `json:"audit_log"`
}

// Capped says whether p caps merged agent pull requests.
func (p Plan) Capped() bool { return p.MergesPerMonth > 0 }

// Feature is one thing a plan may include or not (#719).
type Feature string

// The features a plan says yes or no to.
const (
	// CompanySignIn is setting up a company sign-in for the first time.
	CompanySignIn Feature = "company_sign_in"
	// AuditLog is the audit log download (GET /api/v1/export?what=audit).
	AuditLog Feature = "audit_log"
)

// Includes says whether p includes f; a feature it doesn't know, never
// (fail closed).
func (p Plan) Includes(f Feature) bool {
	switch f {
	case CompanySignIn:
		return p.CompanySignIn
	case AuditLog:
		return p.AuditLog
	}
	return false
}

// Words is how pages and answers name f, lower case.
func (f Feature) Words() string {
	switch f {
	case CompanySignIn:
		return "company sign-in"
	case AuditLog:
		return "the audit log download"
	}
	return strings.ReplaceAll(string(f), "_", " ")
}

// accountRefPrefix starts an AccountRef. No code host gives a name that
// starts with "-", so a reference is never taken for one.
const accountRefPrefix = "-id:"

// AccountRef names a code account to a provider by its code host and its
// stable ID there, in lower case: never by its name, which can change and
// then be another account's. It is the same text as the database's
// account_ref (migration 0228).
func AccountRef(host, id string) string {
	return accountRefPrefix + strings.ToLower(host+":"+id)
}

// IsAccountRef says whether org is an AccountRef rather than a name.
func IsAccountRef(org string) bool { return strings.HasPrefix(org, accountRefPrefix) }

// Change is one verified webhook event: organization Org (the reference
// Checkout was given) is on Plan from At. EventID is the provider's own event ID, so a replay changes nothing.
type Change struct {
	EventID string
	Org     string
	Plan    Plan
	At      time.Time
	// Ref is the provider's own reference for what the plan comes from
	// (a subscription); "" when it has none.
	Ref string
	// Ends says this change ends Ref (cancelled, unpaid): it applies only
	// when Ref is the plan in force, so ending an old subscription after
	// moving to another changes nothing.
	Ends bool
}

// Provider is one adapter.
type Provider interface {
	Name() string
	Spec() integration.Spec
	// Checkout is the address where a person starts or changes org's plan
	// (plan: the adapter's own plan key; "" for its default). org is the
	// paying account's AccountRef: keep it with the plan as it is.
	Checkout(ctx context.Context, org, plan string) (string, error)
	// Portal is the address where org's paying person manages the plan.
	Portal(ctx context.Context, org string) (string, error)
	// Verify checks r's signature and reads the plan change it carries.
	// An unsigned, badly signed or unknown event is an error: it changes
	// nothing. A verified event that changes no plan is ErrIgnored.
	Verify(r *http.Request) (Change, error)
}

// Choice is one plan and billing period a Chooser sells: Key is the
// provider's own plan key (Checkout's plan), Label what the button says.
type Choice struct {
	Key, Label string
}

// Chooser is a Provider that lists its plans, so Settings › Plan offers
// each of them (every plan and billing period) instead of only the
// default.
type Chooser interface {
	Choices() []Choice
}

// ErrIgnored is Verify's answer for a verified event that changes no plan
// (one the provider sends for other reasons): it is acknowledged and
// nothing changes.
var ErrIgnored = errors.New("plans: a verified event that changes no plan")

// Registry holds the plan providers by name.
var Registry integration.Registry[Provider]
