package scim

import (
	"io"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"
)

// withLeft is newCaller with a Handler that records what it tells Left.
func withLeft(t *testing.T, m *memStore) (caller, *[][]string) {
	var told [][]string
	mux := http.NewServeMux()
	(&Handler{Store: m, Now: func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Base: "https://mergepace.example", Left: func(workspace string, people []string) {
			if workspace != "w1" {
				t.Errorf("told about workspace %q", workspace)
			}
			told = append(told, slices.Sorted(slices.Values(people)))
		}}).Routes(mux)
	return caller{t, mux, "good"}, &told
}

// A person turned off by PUT or PATCH, removed, or taken out of a group
// (by PATCH, by PUT, or with the group removed) is told to Left once the
// change is saved (#1681); a change that leaves them on, or in the group,
// tells nothing, and neither does a change that failed.
func TestLeftTold(t *testing.T) {
	t.Parallel()
	m := &memStore{}
	c, told := withLeft(t, m)
	expect := func(what string, want ...[]string) {
		t.Helper()
		if !slices.EqualFunc(*told, want, slices.Equal) {
			t.Errorf("%s: told %v, want %v", what, *told, want)
		}
		*told = nil
	}
	for _, name := range []string{"ana", "bo", "cy", "di"} {
		c.call(201, "POST", "/Users", `{"userName":"`+name+`@example.com","externalId":"`+name+`","active":true}`)
	}
	c.call(201, "POST", "/Users", `{"userName":"ed@example.com","externalId":"ed","active":false}`)
	expect("added")

	c.call(200, "PUT", "/Users/p1", `{"userName":"ana@example.com","externalId":"ana","displayName":"Ana"}`)
	c.call(200, "PATCH", "/Users/p1", `{"Operations":[{"op":"replace","path":"displayName","value":"Ana L"}]}`)
	expect("a change that leaves them on")
	c.call(200, "PUT", "/Users/p1", `{"userName":"ana@example.com","externalId":"ana","active":false}`)
	expect("turned off by PUT", []string{"p1"})
	c.call(200, "PUT", "/Users/p1", `{"userName":"ana@example.com","externalId":"ana","active":false}`)
	expect("already off")
	c.call(200, "PATCH", "/Users/p2", `{"Operations":[{"op":"replace","path":"active","value":"False"}]}`)
	expect("turned off by PATCH", []string{"p2"})
	c.call(204, "DELETE", "/Users/p3", "")
	expect("removed", []string{"p3"})
	c.call(404, "DELETE", "/Users/p3", "")
	c.call(400, "PATCH", "/Users/p4", `{"Operations":[{"op":"replace","value":{"active":false,"userName":""}}]}`)
	expect("not saved")

	c.call(201, "POST", "/Groups", `{"displayName":"Engineering","members":[{"value":"p1"},{"value":"p2"},{"value":"p4"}]}`)
	c.call(200, "PATCH", "/Groups/g1", `{"Operations":[{"op":"replace","path":"displayName","value":"Builders"}]}`)
	expect("a group renamed")
	c.call(200, "PATCH", "/Groups/g1", `{"Operations":[{"op":"remove","path":"members[value eq \"p1\"]"}]}`)
	expect("out of a group by PATCH", []string{"p1"})
	c.call(200, "PATCH", "/Groups/g1", `{"Operations":[{"op":"remove","path":"members[value eq \"p1\"]"},{"op":"add","path":"members","value":[{"value":"p1"}]}]}`)
	expect("taken out and put back")
	c.call(200, "PUT", "/Groups/g1", `{"displayName":"Builders","members":[{"value":"p4"},{"value":"p1"}]}`)
	expect("out of a group by PUT", []string{"p2"})
	c.call(204, "DELETE", "/Groups/g1", "")
	expect("the group removed", []string{"p1", "p4"})
}

// Without Left, the company's answers are as before.
func TestLeftUnset(t *testing.T) {
	t.Parallel()
	m := &memStore{}
	c := newCaller(t, m)
	c.call(201, "POST", "/Users", `{"userName":"ana@example.com","externalId":"ana","active":true}`)
	c.call(201, "POST", "/Groups", `{"displayName":"Engineering","members":[{"value":"p1"}]}`)
	c.call(200, "PUT", "/Groups/g1", `{"displayName":"Engineering"}`)
	c.call(204, "DELETE", "/Groups/g1", "")
	c.call(404, "DELETE", "/Groups/g1", "")
	c.call(204, "DELETE", "/Users/p1", "")
}

// A person given another externalId, by PUT or PATCH, is told to Left as
// FormerID of the old one once saved (#1749); turned off at once too, as
// both; a change of only their name or user name tells nothing.
func TestLeftFormerID(t *testing.T) {
	t.Parallel()
	m := &memStore{}
	c, told := withLeft(t, m)
	expect := func(what string, want ...[]string) {
		t.Helper()
		if !slices.EqualFunc(*told, want, slices.Equal) {
			t.Errorf("%s: told %v, want %v", what, *told, want)
		}
		*told = nil
	}
	for _, name := range []string{"ana", "bo"} {
		c.call(201, "POST", "/Users", `{"userName":"`+name+`@example.com","externalId":"`+name+`","active":true}`)
	}
	c.call(200, "PUT", "/Users/p1", `{"userName":"ana.l@example.com","externalId":"ana","displayName":"Ana L"}`)
	c.call(200, "PATCH", "/Users/p1", `{"Operations":[{"op":"replace","path":"userName","value":"ana@example.com"}]}`)
	expect("only the name or user name")
	c.call(200, "PUT", "/Users/p1", `{"userName":"ana@example.com","externalId":"ana-2"}`)
	expect("another externalId by PUT", []string{FormerID("ana")})
	c.call(200, "PATCH", "/Users/p1", `{"Operations":[{"op":"replace","path":"externalId","value":"ana-3"}]}`)
	expect("another externalId by PATCH", []string{FormerID("ana-2")})
	c.call(200, "PATCH", "/Users/p1", `{"Operations":[{"op":"replace","value":{"externalId":"ana-3"}}]}`)
	expect("the same externalId")
	c.call(200, "PATCH", "/Users/p2", `{"Operations":[{"op":"replace","value":{"externalId":"bo-2","active":false}}]}`)
	expect("another externalId and turned off", []string{FormerID("bo"), "p2"})
	c.call(400, "PUT", "/Users/p1", `{"userName":"","externalId":"ana-4"}`)
	expect("not saved")
}

// A FormerID is never a person's ID, and only a FormerID gives one back.
func TestFormerID(t *testing.T) {
	t.Parallel()
	if id, ok := ParseFormerID(FormerID("ana")); !ok || id != "ana" {
		t.Errorf("ParseFormerID(FormerID(ana)) = %q, %v", id, ok)
	}
	for _, s := range []string{"01a2b2ef-86fd-7a0b-aa80-b54fcbc394df", "", FormerID(""), "ana"} {
		if id, ok := ParseFormerID(s); ok {
			t.Errorf("ParseFormerID(%q) = %q, want none", s, id)
		}
	}
}
