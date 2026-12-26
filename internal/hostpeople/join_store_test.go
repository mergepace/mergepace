package hostpeople_test

import (
	"testing"

	"github.com/mergepace/mergepace/internal/hostpeople"
	"github.com/mergepace/mergepace/internal/store"
)

// TestRolesAreGivenRoles: the roles access from a host shows as are the
// names People gives roles by.
func TestRolesAreGivenRoles(t *testing.T) {
	t.Parallel()
	if hostpeople.RoleOwner != store.GrantOwner || hostpeople.RoleMember != store.GrantMember {
		t.Errorf("roles %q, %q; People's are %q, %q", hostpeople.RoleOwner, hostpeople.RoleMember, store.GrantOwner, store.GrantMember)
	}
}
