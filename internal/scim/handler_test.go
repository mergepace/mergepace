package scim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// memStore keeps one workspace's people and groups, for key "good".
type memStore struct {
	people []Person
	groups []Group
	err    error
}

func (m *memStore) SyncWorkspace(_ context.Context, key string, _ time.Time) (string, bool, error) {
	return "w1", key == "good", m.err
}

func (m *memStore) SyncPeople(_ context.Context, _ string, f Find, offset, limit int) ([]Person, int, error) {
	var out []Person
	for _, p := range m.people {
		if f.Attr == "" || f.Attr == ByUserName && p.UserName == f.Value || f.Attr == ByExternalID && p.ExternalID == f.Value {
			out = append(out, p)
		}
	}
	n := len(out)
	out = out[min(offset, n):]
	return out[:min(limit, len(out))], n, nil
}

func (m *memStore) SyncPerson(_ context.Context, _, id string) (Person, error) {
	for _, p := range m.people {
		if p.ID == id {
			return p, nil
		}
	}
	return Person{}, ErrNotFound
}

func (m *memStore) SaveSyncPerson(_ context.Context, _ string, p Person, now time.Time) (Person, error) {
	i := slices.IndexFunc(m.people, func(o Person) bool { return o.ID == p.ID })
	if p.ID == "" {
		if slices.ContainsFunc(m.people, func(o Person) bool { return o.UserName == p.UserName }) {
			return p, ErrTaken
		}
		p.ID, p.Created = fmt.Sprintf("p%d", len(m.people)+1), now
		m.people = append(m.people, p)
		return p, nil
	}
	m.people[i] = p
	return p, nil
}

func (m *memStore) RemoveSyncPerson(ctx context.Context, w, id string, _ time.Time) error {
	if _, err := m.SyncPerson(ctx, w, id); err != nil {
		return err
	}
	m.people = slices.DeleteFunc(m.people, func(p Person) bool { return p.ID == id })
	return nil
}

func (m *memStore) SyncGroups(_ context.Context, _ string, f Find, _, _ int, _ bool) ([]Group, int, error) {
	out := slices.DeleteFunc(slices.Clone(m.groups), func(g Group) bool { return f.Attr == ByName && g.Name != f.Value })
	return out, len(out), nil
}

func (m *memStore) SyncGroup(_ context.Context, _, id string, _ bool) (Group, error) {
	for _, g := range m.groups {
		if g.ID == id {
			return g, nil
		}
	}
	return Group{}, ErrNotFound
}

func (m *memStore) SaveSyncGroup(_ context.Context, _ string, g Group, c Members, _ time.Time) (Group, error) {
	i := slices.IndexFunc(m.groups, func(o Group) bool { return o.ID == g.ID })
	if i < 0 {
		g.ID, i = fmt.Sprintf("g%d", len(m.groups)+1), len(m.groups)
		m.groups = append(m.groups, g)
	}
	members := m.groups[i].Members
	if c.Replace {
		members = nil
	}
	for _, id := range c.Add {
		if !slices.Contains(members, id) {
			members = append(members, id)
		}
	}
	g.Members = slices.DeleteFunc(slices.Clone(members), func(id string) bool { return slices.Contains(c.Remove, id) })
	m.groups[i] = g
	return g, nil
}

func (m *memStore) RemoveSyncGroup(ctx context.Context, w, id string, _ time.Time) error {
	if _, err := m.SyncGroup(ctx, w, id, false); err != nil {
		return err
	}
	m.groups = slices.DeleteFunc(m.groups, func(g Group) bool { return g.ID == id })
	return nil
}

// caller calls a Handler over m as a company's sign-in does.
type caller struct {
	t   *testing.T
	mux *http.ServeMux
	key string
}

func newCaller(t *testing.T, m *memStore) caller {
	mux := http.NewServeMux()
	(&Handler{Store: m, Now: func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Base: "https://mergepace.example"}).Routes(mux)
	return caller{t, mux, "good"}
}

func (c caller) call(want int, method, path, body string) map[string]any {
	c.t.Helper()
	r := httptest.NewRequest(method, Path+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+c.key)
	w := httptest.NewRecorder()
	c.mux.ServeHTTP(w, r)
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			c.t.Fatalf("%s %s: %v in %s", method, path, err, w.Body)
		}
	}
	if w.Code != want {
		c.t.Fatalf("%s %s: %d %v, want %d", method, path, w.Code, out, want)
	}
	return out
}

// Every call needs the company's key.
func TestKeyNeeded(t *testing.T) {
	t.Parallel()
	m := &memStore{}
	c := newCaller(t, m)
	for _, key := range []string{"", "bad"} {
		c.key = key
		for _, path := range []string{"/Users", "/ServiceProviderConfig", "/Else"} {
			if out := c.call(401, "GET", path, ""); out["status"] != "401" {
				t.Errorf("%q %s: %v", key, path, out)
			}
		}
	}
	c.key, m.err = "good", errors.New("down")
	if out := c.call(503, "GET", "/Users", ""); strings.Contains(fmt.Sprint(out), "down") {
		t.Errorf("the reason is told: %v", out)
	}
}

// Okta's calls: find by user name, add, turn off with no path, push a group.
func TestOkta(t *testing.T) {
	t.Parallel()
	m := &memStore{}
	c := newCaller(t, m)
	if out := c.call(200, "GET", `/Users?filter=userName%20eq%20%22ana@example.com%22&startIndex=1&count=100`, ""); out["totalResults"] != 0.0 {
		t.Errorf("nobody yet: %v", out)
	}
	out := c.call(201, "POST", "/Users", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"ana@example.com","name":{"givenName":"Ana","familyName":"Lima"},
		"emails":[{"primary":true,"value":"ana@example.com","type":"work"}],"displayName":"Ana Lima","locale":"en-US","externalId":"00u1","groups":[],"active":true}`)
	if out["id"] != "p1" || out["externalId"] != "00u1" || out["active"] != true || out["emails"] != nil {
		t.Errorf("added: %v", out)
	}
	if out := c.call(409, "POST", "/Users", `{"userName":"ana@example.com","externalId":"00u2"}`); out["scimType"] != "uniqueness" {
		t.Errorf("twice: %v", out)
	}
	c.call(200, "PATCH", "/Users/p1", `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"active":false}}]}`)
	if p := m.people[0]; p.Active || p.Name != "Ana Lima" || p.ExternalID != "00u1" {
		t.Errorf("turned off: %+v", p)
	}
	c.call(200, "PUT", "/Users/p1", `{"userName":"ana@example.com","externalId":"00u1","displayName":"Ana L"}`)
	if p := m.people[0]; p.Active || p.Name != "Ana L" {
		t.Errorf("a change that says nothing of active turned them on: %+v", p)
	}
	if out := c.call(201, "POST", "/Groups", `{"displayName":"Engineering","members":[{"value":"p1","display":"ana@example.com"}]}`); fmt.Sprint(out["members"]) != "[map[$ref:https://mergepace.example/scim/v2/Users/p1 value:p1]]" {
		t.Errorf("group: %v", out)
	}
	c.call(200, "PATCH", "/Groups/g1", `{"Operations":[{"op":"replace","value":{"id":"g1","displayName":"Builders"}}]}`)
	c.call(200, "PATCH", "/Groups/g1", `{"Operations":[{"op":"remove","path":"members[value eq \"p1\"]"},{"op":"add","path":"members","value":[{"value":"p7"}]}]}`)
	if g := m.groups[0]; g.Name != "Builders" || !slices.Equal(g.Members, []string{"p7"}) {
		t.Errorf("group: %+v", g)
	}
	c.call(204, "DELETE", "/Groups/g1", "")
	c.call(404, "DELETE", "/Groups/g1", "")
}

// Entra's calls: "Replace" with a capital, active as text, members by value.
func TestEntra(t *testing.T) {
	t.Parallel()
	m := &memStore{people: []Person{{ID: "p1", ExternalID: "oid-1", UserName: "ana", Name: "Ana", Active: true}}, groups: []Group{{ID: "g1", ExternalID: "oid-g", Name: "Engineering", Members: []string{"p1", "p2"}}}}
	c := newCaller(t, m)
	c.call(200, "PATCH", "/Users/p1", `{"Operations":[{"op":"Replace","path":"active","value":"False"},{"op":"Add","path":"displayName","value":"Ana Lima"},
		{"op":"Replace","path":"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:department","value":"R&D"},{"op":"Add","path":"emails[type eq \"work\"].value","value":"a@example.com"}]}`)
	if p := m.people[0]; p.Active || p.Name != "Ana Lima" {
		t.Errorf("turned off: %+v", p)
	}
	c.call(204, "PATCH", "/Groups/g1?excludedAttributes=members", `{"Operations":[{"op":"Remove","path":"members","value":[{"value":"p1"}]}]}`)
	if g := m.groups[0]; !slices.Equal(g.Members, []string{"p2"}) {
		t.Errorf("one member out: %+v", g)
	}
	if out := c.call(200, "GET", `/Groups?excludedAttributes=members&filter=displayName%20eq%20%22Engineering%22`, ""); out["totalResults"] != 1.0 || strings.Contains(fmt.Sprint(out), "members") {
		t.Errorf("without members: %v", out)
	}
	c.call(200, "PATCH", "/Groups/g1", `{"Operations":[{"op":"Remove","path":"members"}]}`)
	if g := m.groups[0]; len(g.Members) != 0 {
		t.Errorf("all members out: %+v", g)
	}
	c.call(204, "DELETE", "/Users/p1", "")
	c.call(404, "GET", "/Users/p1", "")
}

// What can't be read or kept is refused in words, and changes nothing.
func TestRefused(t *testing.T) {
	t.Parallel()
	m := &memStore{people: []Person{{ID: "p1", ExternalID: "1", UserName: "ana", Active: true}}, groups: []Group{{ID: "g1", Name: "Engineering"}}}
	c := newCaller(t, m)
	for _, bad := range []struct {
		code               int
		method, path, body string
	}{
		{400, "POST", "/Users", `{`},
		{400, "POST", "/Users", `{"userName":"bob"}`}, // no fixed ID: nobody could be matched
		{400, "POST", "/Users", `{"externalId":"2"}`},
		{400, "POST", "/Users", `{"externalId":"2","userName":"` + strings.Repeat("x", maxText+1) + `"}`},
		{413, "POST", "/Users", `{"externalId":"2","userName":"` + strings.Repeat("x", maxBody) + `"}`},
		{400, "PATCH", "/Users/p1", `{"Operations":[{"op":"replace","path":"active","value":"maybe"}]}`},
		{400, "PATCH", "/Users/p1", `{"Operations":[{"op":"swap","path":"active","value":true}]}`},
		{400, "PATCH", "/Groups/g1", `{"Operations":[{"op":"remove","path":"members[type eq \"x\"]"}]}`},
		{400, "PATCH", "/Groups/g1", `{"Operations":[{"op":"replace","path":"displayName","value":" "}]}`},
		{400, "GET", "/Users?filter=userName%20sw%20%22a%22", ""},
		{400, "GET", "/Users?filter=title%20eq%20%22a%22", ""},
		{400, "GET", "/Users?count=many", ""},
		{404, "GET", "/Bulk", ""},
	} {
		if out := c.call(bad.code, bad.method, bad.path, bad.body); out["detail"] == "" {
			t.Errorf("%s %s: no words: %v", bad.method, bad.path, out)
		}
	}
	if len(m.people) != 1 || !m.people[0].Active || m.groups[0].Name != "Engineering" {
		t.Errorf("something changed: %+v %+v", m.people, m.groups)
	}
	c.call(200, "GET", "/ServiceProviderConfig", "")
	c.call(200, "GET", "/ResourceTypes", "")
}
