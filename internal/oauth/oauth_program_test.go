package oauth

import (
	"testing"
	"time"
)

// namedCodeFlow is newCodeFlow for a client that registered as name.
func namedCodeFlow(t *testing.T, s *Server, name string, now time.Time) codeFlow {
	t.Helper()
	f := newCodeFlow(t, s, now)
	client, err := s.open("client", f.client)
	if err != nil {
		t.Fatal(err)
	}
	client.Name = name
	code, err := s.open("code", f.code)
	if err != nil {
		t.Fatal(err)
	}
	if f.client, err = s.seal(client); err != nil {
		t.Fatal(err)
	}
	code.Client = f.client
	if f.code, err = s.seal(code); err != nil {
		t.Fatal(err)
	}
	return f
}

// The name an app registered with comes back with its person from Verify
// (User.App, #1800), also after a refresh, with a database and without; a
// token made before it was kept has none, and still works.
func TestVerifyGivesTheAppsName(t *testing.T) {
	t.Parallel()
	for _, withDB := range []bool{false, true} {
		now := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
		s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
		s.Now = func() time.Time { return now }
		if withDB {
			db := newMemBackend()
			s.UseDatabase(func() Backend { return db }, plainSealer{})
		}
		f := namedCodeFlow(t, s, "Codex", now)
		access, refresh := tokens(t, f.exchange())
		u, err := s.Verify(access)
		if err != nil || u.App != "Codex" || u.ID != 1 {
			t.Fatalf("database %v: Verify = %+v, %v; want octo with Codex", withDB, u, err)
		}
		now = now.Add(time.Minute)
		access2, _ := tokens(t, f.refresh(refresh))
		if u, err := s.Verify(access2); err != nil || u.App != "Codex" {
			t.Errorf("database %v: after a refresh Verify = %+v, %v; want Codex kept", withDB, u, err)
		}
		// A token from before the name was kept: an access token with
		// no name, of the same sign-in.
		v, err := s.open("access", access)
		if err != nil {
			t.Fatal(err)
		}
		v.Name = ""
		old, err := s.seal(v)
		if err != nil {
			t.Fatal(err)
		}
		if u, err := s.Verify(old); err != nil || u.App != "" || u.ID != 1 {
			t.Errorf("database %v: an old token: %+v, %v; want the person, no app", withDB, u, err)
		}
	}
}
