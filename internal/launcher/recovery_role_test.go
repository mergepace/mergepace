package launcher

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// The recovery role is only ever a start's: no connection serves it, so
// Validate refuses a launcher with it, alone or among its roles, while a
// start in that role can be recorded (#171).
func TestRecoveryRoleIsNotAConnectionRole(t *testing.T) {
	t.Parallel()
	if string(RoleRecovery) != agenttoken.RoleRecovery {
		t.Fatalf("launcher.RoleRecovery %q differs from agenttoken.RoleRecovery %q", RoleRecovery, agenttoken.RoleRecovery)
	}
	if RoleRecovery.Valid() {
		t.Fatal("recovery is a valid connection role")
	}
	if !RoleRecovery.StartRole() {
		t.Fatal("recovery isn't a start role")
	}
	for _, r := range []Role{RoleBuilder, RoleReviewer, RolePlanner, RoleImprover, RoleQA, RoleSecurity, RoleTriage} {
		if !r.StartRole() {
			t.Errorf("%s isn't a start role", r)
		}
	}
	for _, r := range []Role{"", "Recovery", "admin"} {
		if r.StartRole() {
			t.Errorf("%q is a start role", r)
		}
	}

	alone := good()
	alone.Role = RoleRecovery
	if err := alone.Validate(); err == nil || !strings.Contains(err.Error(), "role") {
		t.Fatalf("a launcher with role recovery: %v", err)
	}
	among := good()
	among.Roles = []Role{RoleBuilder, RoleRecovery}
	if err := among.Validate(); err == nil || !strings.Contains(err.Error(), "roles") {
		t.Fatalf("a launcher serving recovery among its roles: %v", err)
	}

	st := Start{ID: "s-0a1b2c3d4e", Repo: "acme/app", Role: RoleRecovery, At: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
	if err := st.Validate(); err != nil {
		t.Fatalf("a recovery start can't be recorded: %v", err)
	}
	st.Role = "nobody"
	if err := st.Validate(); err == nil {
		t.Fatal("a start with an unknown role was accepted")
	}
}
