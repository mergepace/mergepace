package decisions

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

func TestNewForWorkspace(t *testing.T) {
	t.Parallel()
	d, err := NewForWorkspace(" ws-1 ", "  Use Postgres  ", "alex", t0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Workspace != "ws-1" || d.Repo != "" || d.Issue != 0 || d.Text != "Use Postgres" {
		t.Fatalf("got %+v", d)
	}
	if key, ok := d.Place(); !ok || key != "workspace:ws-1" {
		t.Errorf("Place = %q, %v", key, ok)
	}
	if _, err := NewForWorkspace(" ", "Use Postgres", "alex", t0); !errors.Is(err, ErrNoPlace) {
		t.Errorf("no workspace: err = %v", err)
	}
	if _, err := NewForWorkspace("ws-1", " ", "alex", t0); !errors.Is(err, ErrEmpty) {
		t.Errorf("empty: err = %v", err)
	}
	if _, ok := (Decision{Repo: "o/r", Workspace: "ws-1"}).Place(); ok {
		t.Error("a decision of a repository and a workspace has a place")
	}
	if _, ok := (Decision{}).Place(); ok {
		t.Error("a decision of nowhere has a place")
	}
}

// A workspace's decisions are counted on their own: a full repository and
// a full workspace with the same name each lose only their own oldest.
func TestKeepCountsWorkspaceApart(t *testing.T) {
	t.Parallel()
	var list []Decision
	id := int64(0)
	for _, place := range []Decision{{Repo: "o/r"}, {Workspace: "o/r"}} {
		for i := range MaxPerRepo + 1 {
			id++
			d := place
			d.ID, d.When = id, t0.Add(time.Duration(i)*time.Minute)
			list = append(list, d)
		}
	}
	got := Keep(list, t0)
	if len(got) != 2 || got[0] != 1 || got[1] != MaxPerRepo+2 {
		t.Fatalf("Keep = %v, want the oldest of each", got)
	}
}

func TestBlockWithWorkspace(t *testing.T) {
	t.Parallel()
	own := []Decision{{ID: 1, Repo: "o/r", Issue: 3, Text: "repo one", Who: "alex", When: t0}}
	ws := []Decision{
		{ID: 9, Workspace: "w", Text: "everyone", Who: "sam", When: t0.Add(time.Hour)},
		{ID: 8, Workspace: "w", Text: "struck", Who: "sam", When: t0, Struck: &Strike{When: t0}},
		{ID: 1, Workspace: "w", Text: "repo one", Who: "alex", When: t0}, // the same row: given once
	}
	b := BlockWith(own, ws, "workspace Acme")
	if b == nil || b.Note != NoteWithWorkspace || len(b.Decisions) != 2 {
		t.Fatalf("block = %+v", b)
	}
	if d := b.Decisions[0]; d.Text != "repo one" || d.From != "" || d.Issue != 3 {
		t.Errorf("first = %+v, want the repository's own, unmarked", d)
	}
	if d := b.Decisions[1]; d.Text != "everyone" || d.From != "workspace Acme" || d.Issue != 0 {
		t.Errorf("second = %+v, want the workspace's, marked", d)
	}
	// Without workspace decisions the block is Block's, with its note.
	if b := BlockWith(own, nil, "workspace Acme"); b == nil || b.Note != Note || b.Pin() != Block(own).Pin() {
		t.Errorf("own only = %+v", b)
	}
	// Only the workspace's: it is still given.
	if b := BlockWith(nil, ws[:1], "workspace Acme"); b == nil || len(b.Decisions) != 1 || b.Decisions[0].From == "" {
		t.Errorf("workspace only = %+v", b)
	}
	if BlockWith(nil, ws[1:2], "x") != nil {
		t.Error("only struck ones: want no block")
	}
	// The pin moves when a workspace decision is added.
	if BlockWith(own, nil, "").Pin() == BlockWith(own, ws[:1], "workspace Acme").Pin() {
		t.Error("pin unchanged by a workspace decision")
	}
}

// Each list gives its own newest BlockSize, so a busy repository never
// hides its workspace's decisions.
func TestBlockWithEachItsOwnSize(t *testing.T) {
	t.Parallel()
	var own, ws []Decision
	for i := range BlockSize + 5 {
		own = append(own, Decision{ID: int64(i + 1), Repo: "o/r", Text: "r" + strconv.Itoa(i), When: t0.Add(time.Duration(i) * time.Minute)})
		ws = append(ws, Decision{ID: int64(1000 + i), Workspace: "w", Text: "w" + strconv.Itoa(i), When: t0.Add(time.Duration(i) * time.Minute)})
	}
	b := BlockWith(own, ws, "workspace Acme")
	if len(b.Decisions) != 2*BlockSize {
		t.Fatalf("got %d, want %d", len(b.Decisions), 2*BlockSize)
	}
	if b.Decisions[0].Text != "r"+strconv.Itoa(BlockSize+4) || b.Decisions[BlockSize].Text != "w"+strconv.Itoa(BlockSize+4) {
		t.Errorf("not newest first: %q, %q", b.Decisions[0].Text, b.Decisions[BlockSize].Text)
	}
}

// fakeWorkspaceStore keeps one workspace's decisions in memory.
type fakeWorkspaceStore struct {
	saved   []Decision
	struck  map[int64]bool
	failErr error
}

func (f *fakeWorkspaceStore) SaveDecision(_ context.Context, d Decision) (Decision, error) {
	if f.failErr != nil {
		return Decision{}, f.failErr
	}
	d.ID = int64(len(f.saved) + 1)
	f.saved = append(f.saved, d)
	return d, nil
}

func (f *fakeWorkspaceStore) StrikeWorkspaceDecision(_ context.Context, ws string, id int64, _ string, _ time.Time) (bool, error) {
	if f.failErr != nil {
		return false, f.failErr
	}
	for _, d := range f.saved {
		if d.ID == id && d.Workspace == ws && !f.struck[id] {
			f.struck[id] = true
			return true, nil
		}
	}
	return false, nil
}

func TestRecordAndStrikeForWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := &fakeWorkspaceStore{struck: map[int64]bool{}}
	d, err := RecordForWorkspace(ctx, f, "ws-1", " Use Postgres ", "alex", t0)
	if err != nil || d.ID != 1 || d.Workspace != "ws-1" || d.Text != "Use Postgres" {
		t.Fatalf("record: %+v, %v", d, err)
	}
	if _, err := RecordForWorkspace(ctx, f, "ws-1", " ", "alex", t0); !errors.Is(err, ErrEmpty) || len(f.saved) != 1 {
		t.Errorf("empty: err = %v, saved %d", err, len(f.saved))
	}
	for _, bad := range []string{"", "x", "0", "-3"} {
		if err := StrikeForWorkspace(ctx, f, "ws-1", bad, "alex", t0); !errors.Is(err, ErrUnknownID) {
			t.Errorf("strike %q: err = %v, want ErrUnknownID", bad, err)
		}
	}
	if err := StrikeForWorkspace(ctx, f, "ws-2", "1", "alex", t0); !errors.Is(err, ErrGone) {
		t.Errorf("another workspace's: err = %v, want ErrGone", err)
	}
	if err := StrikeForWorkspace(ctx, f, "ws-1", " 1 ", "alex", t0); err != nil {
		t.Errorf("strike: %v", err)
	}
	if err := StrikeForWorkspace(ctx, f, "ws-1", "1", "alex", t0); !errors.Is(err, ErrGone) {
		t.Errorf("strike again: err = %v, want ErrGone", err)
	}
	f.failErr = errors.New("down")
	if err := StrikeForWorkspace(ctx, f, "ws-1", "1", "alex", t0); !errors.Is(err, f.failErr) {
		t.Errorf("store down: err = %v", err)
	}
}

func TestFromAndStanding(t *testing.T) {
	t.Parallel()
	if got := From(" Acme "); got != "workspace Acme" {
		t.Errorf("From = %q", got)
	}
	if got := From(" "); got != "your workspace" {
		t.Errorf("From unnamed = %q", got)
	}
	list := []Decision{{ID: 1}, {ID: 2, Struck: &Strike{Who: "a", When: t0}}, {ID: 3}}
	if n := Standing(list); n != 2 {
		t.Errorf("Standing = %d, want 2", n)
	}
}

// moverFunc is a Mover from a function.
type moverFunc func(context.Context, Move) (Decision, error)

func (f moverFunc) MoveDecision(ctx context.Context, m Move) (Decision, error) { return f(ctx, m) }

// #1752: MoveForWorkspace moves the decision the press names, between the
// two places it is given, at now; an ID that isn't one, or a place missing,
// reaches no store.
func TestMoveForWorkspace(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var got []Move
	st := moverFunc(func(_ context.Context, m Move) (Decision, error) {
		got = append(got, m)
		return Decision{ID: m.ID}, nil
	})
	if _, err := MoveForWorkspace(context.Background(), st, " acme/app ", " ws-1 ", " 7 ", true, now); err != nil {
		t.Fatal(err)
	}
	if want := (Move{ID: 7, Repo: "acme/app", Workspace: "ws-1", Back: true, When: now}); len(got) != 1 || got[0] != want {
		t.Fatalf("moved %+v, want %+v", got, want)
	}
	for name, c := range map[string]struct {
		repo, ws, id string
		want         error
	}{
		"no id":        {"acme/app", "ws-1", "x", ErrUnknownID},
		"zero id":      {"acme/app", "ws-1", "0", ErrUnknownID},
		"no repo":      {" ", "ws-1", "7", ErrNoPlace},
		"no workspace": {"acme/app", "", "7", ErrNoPlace},
	} {
		if _, err := MoveForWorkspace(context.Background(), st, c.repo, c.ws, c.id, false, now); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if len(got) != 1 {
		t.Fatalf("a refused move reached the store: %+v", got)
	}
}
