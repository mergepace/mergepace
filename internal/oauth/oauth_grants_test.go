package oauth

import (
	"context"
	"testing"
	"time"
)

func TestCodesPerPersonAreLimited(t *testing.T) {
	s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
	exp := time.Now().Add(CodeTTL).Unix()
	for i := 0; i < maxCodesPerUser; i++ {
		if _, err := s.spendCode(context.Background(), randomID(), 1, exp, time.Now(), time.Now(), time.Now().Add(GrantTTL), "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.spendCode(context.Background(), randomID(), 1, exp, time.Now(), time.Now(), time.Now().Add(GrantTTL), "", ""); err == nil {
		t.Fatal("one person used unlimited codes")
	}
	if _, err := s.spendCode(context.Background(), randomID(), 2, exp, time.Now(), time.Now(), time.Now().Add(GrantTTL), "", ""); err != nil {
		t.Fatalf("another person was blocked: %v", err)
	}
}

func TestDroppedGrantStaysDropped(t *testing.T) {
	s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
	now := time.Now()
	u := &User{Login: "octo", ID: 1}
	var first map[string]any
	for i := 0; i < maxGrantsPerUser+5; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		gid, _ := s.newGrant(context.Background(), 1, at, at.Add(GrantTTL))
		out, err := s.issue(u, "c", gid, 1, at, at)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = out
		}
	}
	c, _ := s.open("refresh", first["refresh_token"].(string))
	if _, ok := s.rotate(context.Background(), c, "c", now.Add(time.Minute)); ok {
		t.Fatal("a refresh token of a dropped connection still works")
	}
	if n := len(s.grants); n != maxGrantsPerUser {
		t.Fatalf("%d grants, want %d", n, maxGrantsPerUser)
	}
}

func TestTrimmingKeepsTheCap(t *testing.T) {
	s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
	now := time.Now()
	for i := 0; i < maxGrants+3000; i++ {
		put(s, randomID(), &grant{user: int64(i), created: now.Add(time.Duration(i) * time.Millisecond), exp: now.Add(GrantTTL)})
	}
	s.newGrant(context.Background(), -1, now.Add(time.Hour), now.Add(GrantTTL))
	if len(s.grants) != maxGrants {
		t.Fatalf("%d grants, want %d", len(s.grants), maxGrants)
	}
	checkIndex(t, s)
}

// put stores a grant directly (no limits), keeping the per-person index in
// step, to build big states quickly.
func put(s *Server, id string, g *grant) {
	s.grants[id] = g
	if s.userGrants[g.user] == nil {
		s.userGrants[g.user] = map[string]*grant{}
	}
	s.userGrants[g.user][id] = g
}

// checkIndex fails unless the per-person index holds exactly the grants.
func checkIndex(t *testing.T, s *Server) {
	t.Helper()
	n := 0
	for user, mine := range s.userGrants {
		if len(mine) == 0 {
			t.Errorf("person %d has an empty index entry", user)
		}
		for id, g := range mine {
			n++
			if s.grants[id] != g || g.user != user {
				t.Errorf("index entry %s for person %d doesn't match the grants", id, user)
			}
		}
	}
	if n != len(s.grants) {
		t.Errorf("index has %d grants, grants has %d", n, len(s.grants))
	}
}

// TestSignInsAtTheCapDropTheOldest: sign-ins at the cap keep the count at the
// cap by dropping the oldest grants.
func TestSignInsAtTheCapDropTheOldest(t *testing.T) {
	t.Parallel()
	s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	for i := 0; i < maxGrants; i++ {
		put(s, randomID(), &grant{user: int64(i % 1000), created: now.Add(time.Duration(i) * time.Millisecond), exp: now.Add(GrantTTL)})
	}
	const signIns = 50
	for i := 0; i < signIns; i++ {
		s.newGrant(context.Background(), int64(5000+i), now.Add(time.Hour), now.Add(GrantTTL))
	}
	if len(s.grants) != maxGrants {
		t.Fatalf("%d grants, want %d", len(s.grants), maxGrants)
	}
	// The oldest ones went: person 0's first grant (created at now) is gone.
	for _, g := range s.grants {
		if g.created.Equal(now) {
			t.Fatal("the oldest grant was kept at the cap")
		}
	}
	checkIndex(t, s)
}

func TestGrantIndexFollowsExpiryAndLimits(t *testing.T) {
	s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
	now := time.Now()
	s.Now = func() time.Time { return now }
	for i := 0; i < maxGrantsPerUser+3; i++ {
		s.newGrant(context.Background(), 1, now.Add(time.Duration(i)*time.Second), now.Add(time.Minute))
	}
	s.newGrant(context.Background(), 2, now, now.Add(GrantTTL))
	if n := len(s.userGrants[1]); n != maxGrantsPerUser {
		t.Fatalf("person 1 has %d grants in the index, want %d", n, maxGrantsPerUser)
	}
	checkIndex(t, s)
	// Person 1's grants expire; the next sign-in's clean-up drops them.
	later := now.Add(2 * time.Hour)
	s.Now = func() time.Time { return later }
	s.newGrant(context.Background(), 3, later, later.Add(GrantTTL))
	if _, ok := s.userGrants[1]; ok {
		t.Fatal("expired grants stayed in the index")
	}
	if len(s.grants) != 2 {
		t.Fatalf("%d grants, want 2", len(s.grants))
	}
	checkIndex(t, s)
}

func TestGrantsPerPersonAreCapped(t *testing.T) {
	s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
	now := time.Now()
	for i := 0; i < 3*maxGrantsPerUser; i++ {
		s.newGrant(context.Background(), 1, now.Add(time.Duration(i)*time.Second), now.Add(GrantTTL))
	}
	s.newGrant(context.Background(), 2, now, now.Add(GrantTTL))
	if n := len(s.grants); n != maxGrantsPerUser+1 {
		t.Fatalf("%d grants, want %d", n, maxGrantsPerUser+1)
	}
}

func TestRefreshNeverPassesTheGrantLimit(t *testing.T) {
	s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
	auth := time.Now().Add(-GrantTTL + time.Hour)
	out, err := s.issue(&User{Login: "octo", ID: 1}, "c", "g", 1, auth, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r, _ := s.open("refresh", out["refresh_token"].(string))
	if time.Unix(r.Exp, 0).After(auth.Add(GrantTTL)) {
		t.Fatal("refresh token outlives the grant")
	}
	if _, err := s.issue(&User{ID: 1}, "c", "g", 2, time.Now().Add(-GrantTTL-time.Hour), time.Now()); err == nil {
		t.Fatal("issued after the grant ended")
	}
}
