package hostpeople

import "testing"

func TestJoin(t *testing.T) {
	t.Parallel()
	from := []Person{
		{Host: "main.example", ID: "1", Login: "ana", Owns: []string{"acme"}},
		{Host: "main.example", ID: "2", Login: "bo", Writes: 2},
		{Host: "forge.example", ID: "1", Login: "cy", Writes: 1, Admins: 1},
		{Host: "", ID: "3", Login: "di", Writes: 1},
	}
	given := []Given{
		{Host: "forge.example", ID: "2"}, // another host: not bo
		{Host: "main.example", ID: "1"},  // ana
		{ID: "3", Group: true},           // a group matches no one
		{Host: "main.example", ID: "3"},  // di, whose record names no host
	}
	main := func(h string) bool { return h == "" || h == "main.example" }
	sameHost := func(a, b string) bool { return a == b || main(a) && main(b) }
	title := func(h string) string { return map[string]string{"forge.example": "Forge"}[h] + "Main" }
	left := func(p Person) bool { return p.Login == "bo" }
	rows := Join(from, given, sameHost, title, left)
	want := []struct {
		given int
		role  string
		why   string
	}{
		{1, RoleOwner, "owner of acme on Main"},
		{-1, RoleMember, "left the company, still can write to 2 repositories on Main"},
		{-1, RoleMember, "admin of 1 repository on ForgeMain"},
		{3, RoleMember, "can write to 1 repository on Main"},
	}
	if len(rows) != len(want) {
		t.Fatalf("%d rows, want %d", len(rows), len(want))
	}
	for i, w := range want {
		r := rows[i]
		if r.Given != w.given || r.Role() != w.role || r.Why != w.why || r.Left != (i == 1) {
			t.Errorf("row %d = given %d, role %s, why %q, left %v; want %d, %s, %q", i, r.Given, r.Role(), r.Why, r.Left, w.given, w.role, w.why)
		}
	}
}
