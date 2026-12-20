package config

import (
	"strings"
	"testing"
)

// plans.provider (#91): unset is no provider; a valid name is kept as
// written; a name that can't be an integration's stops loading with what
// to fix.
func TestPlansProvider(t *testing.T) {
	t.Parallel()
	load := loadBody(t)
	if c, err := load("org_limits:\n  keys: 3\n"); err != nil || c.Plans.Provider != "" {
		t.Fatalf("not set: %v %+v", err, c.Plans)
	}
	c, err := load("plans:\n  provider: acme-billing\n")
	if err != nil || c.Plans.Provider != "acme-billing" {
		t.Fatalf("set: %v %+v", err, c.Plans)
	}
	for _, body := range []string{"plans:\n  provider: Acme\n", "plans:\n  provider: \" \"\n", "plans:\n  provider: a/b\n"} {
		if _, err := load(body); err == nil || !strings.Contains(err.Error(), "plans.provider") {
			t.Errorf("%q: err %v; want it to name plans.provider", body, err)
		}
	}
	if _, err := load("plans:\n  price: 10\n"); err == nil {
		t.Error("an unknown key under plans was accepted")
	}
}
