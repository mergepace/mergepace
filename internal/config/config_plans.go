package config

import (
	"fmt"

	"github.com/mergepace/mergepace/internal/integration"
)

// Plans is plans: the plan provider a shared server sells plans through
// (#91; docs/guide/how-to/plan-providers.md). Only the server's own file
// counts: a repository's .mergepace.yml may carry it, but the server never
// reads it from there. Unset is no provider, and nothing about plans
// appears.
type Plans struct {
	// Provider is a registered plan provider's name (plans.Registry).
	// Whether one by that name is registered is checked at start, where
	// the registry is filled.
	Provider string `yaml:"provider"`
}

// PlansError says what's wrong with p, or nil: a provider name must be a
// valid integration name (a short lower-case name such as acme-billing).
func PlansError(p Plans) error {
	if p.Provider != "" && !integration.ValidName(p.Provider) {
		return fmt.Errorf("plans.provider %q isn't a plan provider's name: give the name your adapter registers (lower-case letters, digits, - or _), or leave it out for no plans", p.Provider)
	}
	return nil
}
