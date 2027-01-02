package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

// namedCodeFlow is newCodeFlow for a client that registered as name.
func namedCodeFlow(t *testing.T, s *Server, name string, now time.Time) codeFlow {
	t.Helper()
	client, err := s.seal(sealed{Kind: "client", ID: randomID(), Name: name, URIs: []string{"https://app.example/cb"}})
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	code, err := s.seal(sealed{Kind: "code", ID: randomID(), Exp: now.Add(CodeTTL).Unix(), User: &User{Login: "octo", ID: 1},
		Client: client, URIs: []string{"https://app.example/cb"}, PKCE: base64.RawURLEncoding.EncodeToString(sum[:]), Auth: now.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return codeFlow{s: s, client: client, code: code, verifier: verifier}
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
