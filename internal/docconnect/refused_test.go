package docconnect_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// A source that refuses the sign-in makes a read Refused: not a stop, so
// the text read before is still served, and the 401 reaches the log. A
// source that is only down isn't refused, and a revoked connection stops
// with no call, as before.
func TestReaderTellsARefusedSignIn(t *testing.T) {
	t.Parallel()
	fc := newFakeConfluence(t)
	st := &fakeStore{}
	st.put(connection(fc))
	rd, uses := reader(fc, st, private)
	rd.Open = func(context.Context, store.Connection) (map[string]string, error) {
		return map[string]string{"token": "ran-out"}, nil
	}
	got := rd.Read(context.Background(), confluence(t), store.RefLevelOrganization, wsAt, "ENG:7")
	if !got.Refused || got.Stop || got.Err == nil || !strings.Contains(got.Err.Error(), "refused Mergepace's sign-in") {
		t.Fatalf("refused: %+v", got)
	}
	if !strings.Contains(got.Err.Error(), "under the workspace's Knowledge › Documents") {
		t.Errorf("it doesn't say where to sign in again: %v", got.Err)
	}
	if strings.Contains(got.Err.Error(), "ran-out") {
		t.Fatalf("the error holds the token: %v", got.Err)
	}
	if last := (*uses)[len(*uses)-1]; last.Status != http.StatusUnauthorized || last.Outcome != integration.UseFailed {
		t.Errorf("logged %+v", last)
	}

	down := newFakeConfluence(t)
	down.f.Serve(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	down.f.Client.Retries = -1
	st2 := &fakeStore{}
	st2.put(connection(down))
	rd2, _ := reader(down, st2, private)
	if got := rd2.Read(context.Background(), confluence(t), store.RefLevelOrganization, wsAt, "ENG:7"); got.Refused || got.Stop || got.Err == nil {
		t.Fatalf("down: %+v", got)
	}

	revoked := connection(fc)
	revoked.SealedSecret = nil
	st.put(revoked)
	before := fc.count()
	if got := rd.Read(context.Background(), confluence(t), store.RefLevelOrganization, wsAt, "ENG:7"); got.Refused || !got.Stop {
		t.Fatalf("revoked: %+v", got)
	}
	if fc.count() != before {
		t.Error("a revoked connection made a call")
	}
}

// refusedUses is fakeUses that also keeps refusals (docconnect.RefusedStore),
// for a log called in turn (no lock).
type refusedUses struct {
	fakeUses
	refused []time.Time
}

func (f *refusedUses) MarkConnectionRefused(_ context.Context, _ string, at time.Time) error {
	f.refused = append(f.refused, at)
	return nil
}

// A 401 marks the connection refused when made for use, never by a
// person's test or for another status.
func TestUsesLogMarksRefused(t *testing.T) {
	t.Parallel()
	conn := store.Connection{ID: "c-9", Integration: "confluence"}
	at := time.Date(2026, 12, 25, 9, 12, 0, 0, time.UTC)
	for _, inUse := range []bool{true, false} {
		f := &refusedUses{}
		log := docconnect.Uses{Store: f}.Log(conn, "acme", "", "", inUse)
		for _, status := range []int{401, 403, 503, 0} {
			log(context.Background(), integration.Use{At: at, Method: "GET", Outcome: integration.UseFailed, Status: status})
		}
		if want := map[bool]int{true: 1, false: 0}[inUse]; len(f.refused) != want || (want == 1 && !f.refused[0].Equal(at)) {
			t.Errorf("in use %v: refused %v", inUse, f.refused)
		}
		if len(f.rows) != 4 || len(f.marked) != 0 {
			t.Errorf("in use %v: logged %d, marked %v", inUse, len(f.rows), f.marked)
		}
	}
}

// lister lists fixed connections, or fails.
type lister struct {
	conns []store.Connection
	err   error
}

func (l lister) LevelConnections(context.Context, string, string) ([]store.Connection, error) {
	return l.conns, l.err
}

// One item for each refused connection, whatever number of documents it
// reads; none for a revoked one or one that works; none when the list
// can't be read.
func TestRefusedFor(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 25, 9, 12, 0, 0, time.UTC)
	refused := store.Connection{Integration: "confluence", SealedSecret: []byte("sealed"), RefusedAt: &since}
	revoked := store.Connection{Integration: "notion", RefusedAt: &since}
	fine := store.Connection{Integration: "googledocs", SealedSecret: []byte("sealed")}
	got := docconnect.RefusedFor(context.Background(), lister{conns: []store.Connection{fine, revoked, refused}}, ws)
	if len(got) != 1 || got[0].Name != "confluence" || got[0].Title != "Confluence" || !got[0].Since.Equal(since) {
		t.Fatalf("refused: %+v", got)
	}
	if got[0].Text() != "Confluence refused Mergepace's sign-in" || got[0].Line() == "" {
		t.Errorf("words: %q %q", got[0].Text(), got[0].Line())
	}
	if got := docconnect.RefusedFor(context.Background(), lister{err: errors.New("down")}, ws); got != nil {
		t.Errorf("unreadable: %+v", got)
	}
	if got := docconnect.RefusedFor(context.Background(), lister{conns: []store.Connection{refused}}, ""); got != nil {
		t.Errorf("no workspace: %+v", got)
	}
}

// A page served while its source refuses the sign-in is marked with the
// day of its own last good read, not the connection's last call that
// worked; one whose day isn't known says only that it was read before the
// refusal. None while it works.
func TestGateReadOn(t *testing.T) {
	t.Parallel()
	fc := newFakeConfluence(t)
	st := &fakeStore{}
	c := connection(fc)
	st.put(c)
	src := confluence(t)
	g := docconnect.Gate{Store: st}
	good := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	if _, ok := g.ReadOn(context.Background(), src, ws, good); ok {
		t.Fatal("marked while it works")
	}
	used := time.Date(2026, 12, 24, 22, 0, 0, 0, time.UTC)
	since := time.Date(2026, 12, 25, 9, 12, 0, 0, time.UTC)
	c.LastUsed, c.RefusedAt = &used, &since
	st.put(c)
	g = docconnect.Gate{Store: st}
	if !g.Serves(context.Background(), src, ws, appRepo, "ENG:7") {
		t.Fatal("a refused connection's text isn't served")
	}
	got, ok := g.ReadOn(context.Background(), src, ws, good)
	if !ok || got.ReadOn != "2026-12-21" || got.Note != "Read on 21 December 2026: Confluence refuses Mergepace's sign-in since 25 December, so this may be out of date." {
		t.Fatalf("read on: %+v %v", got, ok)
	}
	if got, ok := g.ReadOn(context.Background(), src, ws, time.Time{}); !ok || got.ReadOn != "" ||
		got.Note != "Read before 25 December 2026: Confluence refuses Mergepace's sign-in since 25 December, so this may be out of date." {
		t.Fatalf("day not known: %+v", got)
	}
	if _, ok := g.ReadOn(context.Background(), src, "host.example:6", good); ok {
		t.Error("another workspace's is marked")
	}
}

// The Documents row says since when a source refuses the sign-in.
func TestStateRefused(t *testing.T) {
	t.Parallel()
	spec := (&sources.Confluence{}).Spec()
	since := time.Date(2026, 12, 25, 9, 12, 0, 0, time.UTC)
	c := &store.Connection{SealedSecret: []byte("sealed"), RefusedAt: &since}
	if got := docconnect.State(spec, c, when); !strings.HasSuffix(got, " Refused since Dec 25 09:12. Change it to sign in again.") {
		t.Errorf("refused: %q", got)
	}
	c.SealedSecret = nil
	if got := docconnect.State(spec, c, when); strings.Contains(got, "Refused") {
		t.Errorf("revoked: %q", got)
	}
}
