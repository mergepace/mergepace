package hostpeople

import "slices"

// The roles a person's access from a code host shows as on People: the
// names People gives roles by (store.GrantOwner, store.GrantMember).
const (
	RoleOwner  = "owner"
	RoleMember = "member"
)

// Role is the role p's access shows as: owner for an owner of a connected
// account, member otherwise. What they may do in a repository is still what
// the host says there.
func (p Person) Role() string {
	if len(p.Owns) > 0 {
		return RoleOwner
	}
	return RoleMember
}

// Given is one person given a role in Mergepace, by their stable ID on the
// code host they signed in with. A group's grant is Group, and matches no
// one.
type Given struct {
	Host, ID string
	Group    bool
}

// Row is one person with access from a code host, as People lists them.
type Row struct {
	Person
	// Why says where the access comes from: Person.Line, after "left the
	// company, still " when Left.
	Why string
	// Left: their company turned them off, and they still have this access.
	Left bool
	// Given is the index of the role given in Mergepace that is the same
	// person, or -1: People then shows one row with both reasons.
	Given int
}

// Join is from, the people with access from a code host, as rows, each
// matched to the same person in given. sameHost says whether two hosts, as
// records name them, are the same one; title is a host's name as people
// read it; left says whether their company turned p off.
func Join(from []Person, given []Given, sameHost func(a, b string) bool, title func(host string) string, left func(p Person) bool) []Row {
	rows := make([]Row, 0, len(from))
	for _, p := range from {
		row := Row{Person: p, Why: p.Line(title(p.Host)), Left: left(p)}
		if row.Left {
			row.Why = "left the company, still " + row.Why
		}
		row.Given = slices.IndexFunc(given, func(g Given) bool {
			return !g.Group && g.ID == p.ID && sameHost(g.Host, p.Host)
		})
		rows = append(rows, row)
	}
	return rows
}
