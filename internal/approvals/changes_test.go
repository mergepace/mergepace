package approvals

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// A needed kind's request for changes stands until a later approval of
// the same kind; a person's approval lifts it; it names its own commit on
// the check, and holds as a waiting kind does (#1514).
func TestKindLinesAsked(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	r := ChangeRequest{ID: "r1", SHA: "4f2a91c" + strings.Repeat("0", 33), Kind: "Database", At: at}
	if !r.Stands(time.Time{}) || !r.Stands(at.Add(-time.Minute)) || !r.Stands(at) || r.Stands(at.Add(time.Second)) {
		t.Fatal("Stands: only a later approval lifts a request")
	}
	called := []NeededKind{{Name: "Database", Files: []string{"**/*.sql"}}, {Name: "Security", Files: []string{"auth/**"}}}
	asked := func(k string) (ChangeRequest, bool) { return r, k == "Database" }
	lines := KindLinesAsked(called, []string{"db/1.sql"}, true, false, func(string) (bool, string) { return true, "" }, asked)
	if lines[0].State != KindAsked || lines[0].Text() != "Database: asked for changes on 4f2a91c" || lines[0].Mark() != '✗' || lines[0].Approved() {
		t.Fatalf("asked line: %+v %q", lines[0], lines[0].Text())
	}
	if lines[1].State != KindApproved {
		t.Fatalf("another kind's line: %+v", lines[1])
	}
	if got := Waiting(lines); !slices.Equal(got, []string{"Database"}) {
		t.Fatalf("waiting: %v", got)
	}
	if got := Asked(lines); !slices.Equal(got, []string{"Database"}) {
		t.Fatalf("asked: %v", got)
	}
	if person := KindLinesAsked(called, nil, true, true, nil, asked); person[0].State != KindPerson {
		t.Fatalf("a person's approval: %+v", person[0])
	}
}

// The newest request of a kind is the one that counts; review IDs name a
// request; findings are kept whole or refused (#1514).
func TestChangeRequestParts(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	list := []ChangeRequest{{ID: "a", Kind: "Database", At: at}, {ID: "b", Kind: " database ", At: at.Add(time.Minute)}, {ID: "c", Kind: "Security", At: at.Add(time.Hour)}}
	if r, ok := NewestAsk(list, "DATABASE"); !ok || r.ID != "b" {
		t.Fatalf("newest: %+v %v", r, ok)
	}
	if _, ok := NewestAsk(list, "Tests"); ok {
		t.Fatal("a kind that never asked")
	}
	if id, ok := RequestOf(list[0].ReviewID()); !ok || id != "a" {
		t.Fatalf("review id: %q %v", id, ok)
	}
	for _, not := range []string{"", "kind:", "principles:x", "abc"} {
		if _, ok := RequestOf(not); ok {
			t.Errorf("%q names a request", not)
		}
	}
	if got, err := CleanFindings(" a.sql:3 locks\x00 it\n\tfix it "); err != nil || got != "a.sql:3 locks  it\n\tfix it" {
		t.Fatalf("clean: %q %v", got, err)
	}
	if _, err := CleanFindings(strings.Repeat("é", MaxFindings)); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	if a, b := NewRequestID(), NewRequestID(); len(a) != 16 || a == b {
		t.Fatalf("ids %q %q", a, b)
	}
}

// Without a database, requests are kept in memory, newest first and at
// most MaxRequestsPerPR for one pull request (#1514).
func TestRequestsInMemory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := &Store{}
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for i := range MaxRequestsPerPR + 5 {
		if err := s.AskChanges(ctx, ChangeRequest{ID: NewRequestID(), Repo: "acme/app", PR: 1, Kind: "Database", At: at.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.Requests(ctx, "ACME/app", 1)
	if err != nil || len(list) != MaxRequestsPerPR || !list[0].At.Equal(at.Add(time.Duration(MaxRequestsPerPR+4)*time.Minute)) {
		t.Fatalf("kept %d, newest %v, %v", len(list), list[0].At, err)
	}
	if r, ok, err := s.RequestByID(ctx, "acme/app", list[3].ID); err != nil || !ok || r.ID != list[3].ID {
		t.Fatalf("by id: %v %v", ok, err)
	}
	var nilStore *Store
	if err := nilStore.AskChanges(ctx, ChangeRequest{}); err == nil {
		t.Fatal("a nil store saved a request")
	}
}

// onlyApprovals is a database that keeps approvals but no change requests.
type onlyApprovals struct{}

func (onlyApprovals) Add(context.Context, Approval) (Approval, bool, error) {
	return Approval{}, false, nil
}

func (onlyApprovals) For(context.Context, string, int, string) ([]Approval, error) { return nil, nil }

// A database that can't keep change requests refuses to save one, so it
// holds none (#1514).
func TestRequestsWithoutTheirStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := &Store{}
	if err := s.UseBackend(ctx, onlyApprovals{}); err != nil {
		t.Fatal(err)
	}
	if err := s.AskChanges(ctx, ChangeRequest{ID: "x", Repo: "acme/app", PR: 1}); err == nil {
		t.Fatal("saved where it can't be kept")
	}
	if list, err := s.Requests(ctx, "acme/app", 1); err != nil || len(list) != 0 {
		t.Fatalf("requests: %v %v", list, err)
	}
}

// "Couldn't try it" asks for nothing (#1524): NewestAsk leaves it out, so a
// kind's request for changes before it still counts, and NewestCouldntTry
// finds it.
func TestCouldntTryIsNoAsk(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	list := []ChangeRequest{{ID: "ask", Kind: "Try the app", At: at}, {ID: "couldnt", Kind: "try the app", CouldntTry: true, At: at.Add(time.Minute)}}
	if r, ok := NewestAsk(list, "Try the app"); !ok || r.ID != "ask" {
		t.Fatalf("newest ask: %+v %v", r, ok)
	}
	if r, ok := NewestCouldntTry(list, "TRY THE APP"); !ok || r.ID != "couldnt" {
		t.Fatalf("newest couldn't try: %+v %v", r, ok)
	}
	if _, ok := NewestAsk(list[1:], "Try the app"); ok {
		t.Fatal("couldn't try counted as a request for changes")
	}
	if _, ok := NewestCouldntTry(list[:1], "Try the app"); ok {
		t.Fatal("a request for changes counted as couldn't try")
	}
}

// The check shows an advice only kind's "couldn't try it" on the head, and
// a needed kind's only while its line waits; one on another commit shows
// nothing (#1524).
func TestCouldntTryShown(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	asks := []ChangeRequest{{ID: "a", Kind: "Try the app", SHA: "head", CouldntTry: true, At: at}, {ID: "b", Kind: "Smoke", SHA: "old", CouldntTry: true, At: at}}
	if got := CouldntTryShown(asks, []string{"Try the app", "Smoke"}, nil, "HEAD"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("advice only: %+v", got)
	}
	waiting := []KindLine{{Kind: "Try the app", State: KindWaiting}}
	if got := CouldntTryShown(asks, nil, waiting, "head"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("needed, waiting: %+v", got)
	}
	if got := CouldntTryShown(asks, nil, []KindLine{{Kind: "Try the app", State: KindPerson}}, "head"); len(got) != 0 {
		t.Fatalf("needed, a person approved: %+v", got)
	}
	if r, ok := CouldntTryOf(asks, "smoke"); !ok || r.ID != "b" {
		t.Fatalf("of: %+v %v", r, ok)
	}
}
