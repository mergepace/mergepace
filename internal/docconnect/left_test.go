package docconnect_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/store"
)

// googleDocs is the registered Google Docs source, which connects by
// signing in.
func googleDocs(t *testing.T) sources.Through {
	t.Helper()
	src, ok := sources.Default.Lookup("googledocs")
	if !ok {
		t.Fatal("googledocs isn't registered")
	}
	th, ok := sources.ThroughOf(src)
	if !ok || th.Spec().SignIn == nil {
		t.Fatal("googledocs doesn't read through a connection made by signing in")
	}
	return th
}

const (
	docID   = "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	docAddr = "https://docs.google.com/document/d/" + docID + "/edit"
	// ana is the code host account that signed in; bo added the
	// connection.
	ana = int64(77)
)

// signedIn is acme's Google Docs connection, added by bo and signed in by
// ana (by her account ID, as the sign-in saves it).
func signedIn() store.Connection {
	return store.Connection{ID: "c-g", Level: docconnect.Level, LevelID: ws, Integration: "googledocs",
		Scope: map[string]string{sources.GoogleDocsScope: docID}, Audience: store.ConnectionAudienceAdmins,
		MayServe: []string{appRepo}, SealedSecret: []byte("sealed"), AddedBy: "bo", AddedByID: 88,
		SecretsSet: map[string]store.SecretSet{sources.GoogleDocsSignIn: {By: docconnect.SignedBy("ana", "ana@example.com"), ByID: ana}}}
}

// roles answers who has a role in ws: the accounts given a grant, those
// who own it on the code host, and what its group grants say of each
// person (store.NoGroupRoles for anyone not in groups); err fails every
// read.
type roles struct {
	mu      sync.Mutex
	granted map[int64]bool
	owners  map[int64]bool
	groups  map[int64]store.GroupRole
	err     error
	asked   []bool // fresh, for each code host read
}

func (r *roles) CodeHostGrants(_ context.Context, key, host string, userID int64) (bool, store.GroupRole, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return false, store.GroupsUnknown, r.err
	}
	return key == ws && host == "host.example" && r.granted[userID], r.groups[userID], nil
}

func (r *roles) owner(_ context.Context, workspace, org string, s docconnect.Signer, fresh bool) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, fresh)
	if r.err != nil {
		return false, r.err
	}
	return workspace == ws && org == "acme" && r.owners[s.ID], nil
}

// leftStore records the connections stopped, as store.DB's MarkSignerLeft
// does on fakeStore.
type leftStore struct {
	st    *fakeStore
	mu    sync.Mutex
	marks []string
}

func (l *leftStore) MarkSignerLeft(ctx context.Context, id string, before []byte, login string, at time.Time) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.st.conns {
		if c.ID != id || c.SealedSecret == nil || string(c.SealedSecret) != string(before) {
			continue
		}
		c.SealedSecret, c.SecretsSet, c.SignerLeftAt, c.SignerLeft = nil, nil, &at, login
		l.st.put(c)
		l.marks = append(l.marks, id+" "+login)
		return true, nil
	}
	return false, nil
}

func (l *leftStore) LevelConnections(_ context.Context, level, levelID string) ([]store.Connection, error) {
	var out []store.Connection
	for _, c := range l.st.conns {
		if c.Level == level && c.LevelID == levelID {
			out = append(out, c)
		}
	}
	return out, nil
}

var leftAt = time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

func leaver(r *roles, ls *leftStore) *docconnect.Leaver {
	return &docconnect.Leaver{Host: "host.example", Grants: r, Owner: r.owner, Store: ls, Now: func() time.Time { return leftAt }}
}

// The signer is who signed in, by the account ID saved with the sign-in,
// never who added the connection. One saved before the ID was is matched
// only under the login that added it; a key, or no secret, has none.
func TestSignerOf(t *testing.T) {
	t.Parallel()
	spec := googleDocs(t).Spec()
	c := signedIn()
	if s, ok := docconnect.SignerOf(spec, c); !ok || s.ID != ana || s.Login != "ana" {
		t.Errorf("saved ID: %+v %v", s, ok)
	}
	old := signedIn()
	old.SecretsSet = map[string]store.SecretSet{sources.GoogleDocsSignIn: {By: docconnect.SignedBy("Bo", "bo@example.com")}}
	if s, ok := docconnect.SignerOf(spec, old); !ok || s.ID != 88 || s.Login != "Bo" {
		t.Errorf("saved before, by who added it: %+v %v", s, ok)
	}
	old.SecretsSet = map[string]store.SecretSet{sources.GoogleDocsSignIn: {By: docconnect.SignedBy("ana", "ana@example.com")}}
	if s, ok := docconnect.SignerOf(spec, old); ok {
		t.Errorf("saved before, by someone else: matched %+v", s)
	}
	old.AddedBy, old.AddedByID = "ana", 0
	if s, ok := docconnect.SignerOf(spec, old); ok {
		t.Errorf("saved before, adder's ID not known: matched %+v", s)
	}
	key := signedIn()
	key.SecretsSet = map[string]store.SecretSet{sources.GoogleDocsKey: {By: "ana", ByID: ana}}
	if s, ok := docconnect.SignerOf(spec, key); ok {
		t.Errorf("a key: %+v", s)
	}
	gone := signedIn()
	gone.SealedSecret = nil
	if _, ok := docconnect.SignerOf(spec, gone); ok {
		t.Error("no secret: a signer")
	}
	if _, ok := docconnect.SignerOf(confluence(t).Spec(), c); ok {
		t.Error("a source with no sign-in: a signer")
	}
}

// Still in: their own account, any role given there (a role that only
// changed keeps it), owning it on the code host, or a group with a role
// among their kept groups (#1639). Groups kept that have none of them is
// "left"; nothing kept for them is "can't tell", which stays. A role that
// can't be read is an error, never "left".
func TestStillIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := docconnect.Signer{ID: ana, Login: "ana"}
	cases := []struct {
		name    string
		r       *roles
		in      bool
		wantErr bool
	}{
		{name: "a role given", r: &roles{granted: map[int64]bool{ana: true}}, in: true},
		{name: "owner on the code host", r: &roles{owners: map[int64]bool{ana: true}}, in: true},
		{name: "in a group with a role", r: &roles{groups: map[int64]store.GroupRole{ana: store.InRoleGroup}}, in: true},
		{name: "in no group with a role", r: &roles{groups: map[int64]store.GroupRole{ana: store.NotInRoleGroup}}, in: false},
		{name: "no groups kept for them", r: &roles{groups: map[int64]store.GroupRole{ana: store.GroupsUnknown}}, in: true},
		{name: "in no group, but the owner", r: &roles{groups: map[int64]store.GroupRole{ana: store.NotInRoleGroup}, owners: map[int64]bool{ana: true}}, in: true},
		{name: "no role, no group roles", r: &roles{}, in: false},
		{name: "can't be read", r: &roles{err: errors.New("down")}, wantErr: true},
	}
	for _, c := range cases {
		l := leaver(c.r, nil)
		in, err := l.StillIn(ctx, ws, "acme", s, false)
		if in != c.in || (err != nil) != c.wantErr {
			t.Errorf("%s: in %v, err %v", c.name, in, err)
		}
	}
	l := leaver(&roles{}, nil)
	if in, err := l.StillIn(ctx, "host.example:77", "ana", s, false); !in || err != nil {
		t.Errorf("their own account: %v %v", in, err)
	}
	l.Owner = nil
	if in, err := l.StillIn(ctx, ws, "acme", s, false); in || err == nil {
		t.Errorf("no code host to ask: %v %v", in, err)
	}
}

// Before a read: one whose signer left stops, deletes the sign-in and
// reads nothing, saying so (text read before is still served); one whose
// role can't be read reads nothing and deletes nothing; one still in
// reads as before. The read check uses kept answers (not fresh).
func TestReaderStopsWhenTheSignerLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := googleDocs(t)
	for _, c := range []struct {
		name   string
		r      *roles
		opened bool
		left   bool
		msg    string
	}{
		{name: "still in", r: &roles{granted: map[int64]bool{ana: true}}, opened: true},
		{name: "can't tell", r: &roles{err: errors.New("down")}, msg: "can't check just now"},
		{name: "left", r: &roles{}, left: true, msg: "has no role in it any more"},
	} {
		st := &fakeStore{}
		st.put(signedIn())
		ls := &leftStore{st: st}
		opened := false
		rd := &docconnect.Reader{Store: st, Leaver: leaver(c.r, ls),
			Open: func(context.Context, store.Connection) (map[string]string, error) {
				opened = true
				return nil, errors.New("not opened in this test")
			}}
		got := rd.Read(ctx, src, store.RefLevelOrganization, wsAt, docAddr)
		if opened != c.opened || got.Stop || (c.msg != "" && (got.Err == nil || !strings.Contains(got.Err.Error(), c.msg))) {
			t.Errorf("%s: opened %v, read %+v", c.name, opened, got)
		}
		now, _, _ := st.LevelConnection(ctx, docconnect.Level, ws, "googledocs")
		if now.Left() != c.left || (now.SealedSecret == nil) != c.left || got.Refused != c.left {
			t.Errorf("%s: left %v, secret %v, refused %v", c.name, now.Left(), now.SealedSecret != nil, got.Refused)
		}
		if c.left && (len(ls.marks) != 1 || ls.marks[0] != "c-g ana" || !now.SignerLeftAt.Equal(leftAt)) {
			t.Errorf("%s: marks %v at %v", c.name, ls.marks, now.SignerLeftAt)
		}
		for _, fresh := range c.r.asked {
			if fresh {
				t.Errorf("%s: a read asked the code host fresh", c.name)
			}
		}
		// The next read reads nothing either, and asks no one.
		if c.left {
			c.r.asked = nil
			again := rd.Read(ctx, src, store.RefLevelOrganization, wsAt, docAddr)
			if opened || again.Stop || !again.Refused || len(c.r.asked) != 0 {
				t.Errorf("%s: again %+v, asked %v", c.name, again, c.r.asked)
			}
		}
	}
}

// A connection made with a key is never stopped by this, whoever saved
// the key.
func TestReaderKeepsAKeyConnection(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	c := signedIn()
	c.SecretsSet = map[string]store.SecretSet{sources.GoogleDocsKey: {By: "ana"}}
	st.put(c)
	ls := &leftStore{st: st}
	r := &roles{}
	opened := false
	rd := &docconnect.Reader{Store: st, Leaver: leaver(r, ls), Open: func(context.Context, store.Connection) (map[string]string, error) {
		opened = true
		return nil, errors.New("not opened in this test")
	}}
	rd.Read(context.Background(), googleDocs(t), store.RefLevelOrganization, wsAt, docAddr)
	if !opened || len(ls.marks) != 0 || len(r.asked) != 0 {
		t.Errorf("a key: opened %v, marks %v, asked %v", opened, ls.marks, r.asked)
	}
}

// What was read before is still served for a connection whose signer
// left, marked with the day it was read, never naming the person; the
// Documents row and Needs you name them, once for the connection.
func TestLeftConnectionServesMarked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &fakeStore{}
	c := signedIn()
	c.SealedSecret, c.SecretsSet, c.SignerLeftAt, c.SignerLeft = nil, nil, &leftAt, "ana"
	st.put(c)
	src := googleDocs(t)
	g := docconnect.Gate{Store: st}
	if !g.Serves(ctx, src, ws, appRepo, docAddr) {
		t.Fatal("the text read before isn't served")
	}
	good := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	got, ok := g.ReadOn(ctx, src, ws, good)
	if !ok || got.ReadOn != "2026-12-24" || strings.Contains(got.Note, "ana") ||
		got.Note != "Read on 24 December 2026: Google Docs stopped on 26 December, as the person who connected it left the workspace, so this may be out of date." {
		t.Fatalf("read on: %+v %v", got, ok)
	}
	if g.Serves(ctx, src, ws, "acme/other", docAddr) {
		t.Error("served to a repository it doesn't serve")
	}
	revoked := c
	revoked.SignerLeftAt = nil
	st.put(revoked)
	if (&docconnect.Gate{Store: st}).Serves(ctx, src, ws, appRepo, docAddr) {
		t.Error("a revoked connection is served")
	}

	all := []sources.DocSource{src}
	needs := docconnect.RefusedOf(all, []store.Connection{c})
	if len(needs) != 1 || needs[0].Text() != "Google Docs stopped: ana left the workspace" || needs[0].Action() != "Connect again" ||
		needs[0].Detail(when) != "Stopped Dec 26 09:00." || !strings.Contains(needs[0].Line(), "An admin connects it again") {
		t.Fatalf("needs: %+v", needs)
	}
	if line := docconnect.State(src.Spec(), &c, when); !strings.HasSuffix(line,
		" Stopped Dec 26 09:00: ana, who signed in for it, has no role in the workspace any more. Connect it again to read new text.") {
		t.Errorf("row: %q", line)
	}
}

// An event that someone lost access checks, fresh, only the connections
// they signed in for in that workspace; a person whose role only changed
// keeps theirs.
func TestLeaverAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &fakeStore{}
	st.put(signedIn())
	bos := signedIn()
	bos.ID, bos.Integration = "c-c", "confluence"
	st.put(bos)
	ls := &leftStore{st: st}
	all := sources.Default.All()

	r := &roles{granted: map[int64]bool{ana: true}} // a role changed, not removed
	if n, err := leaver(r, ls).Account(ctx, ls, all, ws, "acme", ana); n != 0 || err != nil || len(ls.marks) != 0 {
		t.Fatalf("still in: %d %v %v", n, err, ls.marks)
	}
	r = &roles{}
	if n, err := leaver(r, ls).Account(ctx, ls, all, ws, "acme", 99); n != 0 || err != nil || len(r.asked) != 0 {
		t.Fatalf("someone who signed in for none: %d %v, asked %v", n, err, r.asked)
	}
	r = &roles{err: errors.New("down")}
	if n, err := leaver(r, ls).Account(ctx, ls, all, ws, "acme", ana); n != 0 || err == nil || len(ls.marks) != 0 {
		t.Fatalf("can't tell: %d %v %v", n, err, ls.marks)
	}
	r = &roles{}
	n, err := leaver(r, ls).Account(ctx, ls, all, ws, "acme", ana)
	if n != 1 || err != nil || len(ls.marks) != 1 || ls.marks[0] != "c-g ana" || len(r.asked) != 1 || !r.asked[0] {
		t.Fatalf("left: %d %v, marks %v, asked %v", n, err, ls.marks, r.asked)
	}
	if n, err := leaver(r, ls).Account(ctx, ls, all, "host.example:6", "other", ana); n != 0 || err != nil {
		t.Errorf("another workspace: %d %v", n, err)
	}
}

// In a workspace with group roles (#1639): a sign-in that no longer
// carries the group, or a company that turned the person off, stops the
// connection as a lost role does (the sign-in deleted, the text read
// before kept, admins told once); one in a group with a role reads; with
// no groups kept for the signer it stays and reads, and the log says why,
// naming no group; one whose roles can't be read reads nothing and the log
// says why.
func TestReaderGroupRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := googleDocs(t)
	for _, c := range []struct {
		name   string
		r      *roles
		opened bool
		left   bool
		log    string
	}{
		{name: "in a group with a role", r: &roles{groups: map[int64]store.GroupRole{ana: store.InRoleGroup}}, opened: true},
		{name: "no longer in one", r: &roles{groups: map[int64]store.GroupRole{ana: store.NotInRoleGroup}}, left: true},
		{name: "nothing kept", r: &roles{groups: map[int64]store.GroupRole{ana: store.GroupsUnknown}}, opened: true,
			log: "no groups are kept for the person who signed in"},
		{name: "can't be read", r: &roles{err: errors.New("down")}, log: "can't be read now"},
	} {
		st := &fakeStore{}
		st.put(signedIn())
		ls := &leftStore{st: st}
		var logged bytes.Buffer
		l := leaver(c.r, ls)
		l.Log = slog.New(slog.NewTextHandler(&logged, nil))
		opened := false
		rd := &docconnect.Reader{Store: st, Leaver: l, Open: func(context.Context, store.Connection) (map[string]string, error) {
			opened = true
			return nil, errors.New("not opened in this test")
		}}
		got := rd.Read(ctx, src, store.RefLevelOrganization, wsAt, docAddr)
		now, _, _ := st.LevelConnection(ctx, docconnect.Level, ws, "googledocs")
		if opened != c.opened || now.Left() != c.left || (now.SealedSecret == nil) != c.left || got.Refused != c.left {
			t.Errorf("%s: opened %v, left %v, secret %v, read %+v", c.name, opened, now.Left(), now.SealedSecret != nil, got)
		}
		if c.left && (len(ls.marks) != 1 || ls.marks[0] != "c-g ana") {
			t.Errorf("%s: marks %v", c.name, ls.marks)
		}
		if c.left {
			if needs := docconnect.RefusedOf([]sources.DocSource{src}, []store.Connection{now}); len(needs) != 1 {
				t.Errorf("%s: admins told %d times, want once", c.name, len(needs))
			}
		}
		if got := logged.String(); (c.log == "") != (got == "") || !strings.Contains(got, c.log) || strings.Contains(got, "g-") {
			t.Errorf("%s: log %q, want %q", c.name, got, c.log)
		}
	}
}

// The message names the workspace's Knowledge › Documents, in the words of
// RefusedError (#1653).
func TestLeftErrorNamesKnowledgeDocuments(t *testing.T) {
	t.Parallel()
	for _, e := range []error{docconnect.LeftError("Notion"), docconnect.RefusedError("Notion")} {
		if !strings.Contains(e.Error(), "the workspace's Knowledge › Documents") {
			t.Errorf("error = %q", e)
		}
	}
	if strings.Contains(docconnect.LeftError("Notion").Error(), "Defaults") {
		t.Error("still names Defaults")
	}
}
