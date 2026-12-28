package hostsource

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// aged is a host that says when its repositories were created and can do what
// only some hosts can. did is what was asked of it.
type aged struct {
	*forge
	created time.Time
	did     []string
}

func (a *aged) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	r, err := a.forge.Repo(ctx, path)
	r.Created = a.created
	return r, err
}

func (a *aged) RevertChange(_ context.Context, id string, _ int, title, _ string) (codehost.Change, error) {
	a.did = append(a.did, "revert in "+id+": "+title)
	return codehost.Change{Number: 51}, nil
}

func (a *aged) AddChangeLabel(_ context.Context, id string, _ int, label string) error {
	a.did = append(a.did, "label in "+id+": "+label)
	return nil
}

func (a *aged) ReadHeadMove(_ context.Context, id, approved, head, base string) (codehost.HeadMove, error) {
	a.did = append(a.did, "move in "+id)
	return codehost.HeadMove{Approved: approved, Head: head, Base: base}, nil
}

func (a *aged) OpenAlerts(_ context.Context, id string) (int, error) { return len(id), nil }

// A repository's history starts when its host says it was created. It isn't
// known before that is read, nor long after: another repository can take the
// path.
func TestHistorySince(t *testing.T) {
	t.Parallel()
	s, f, _ := newForge(t)
	at := now
	s.Now = func() time.Time { return at }
	born := now.Add(-48 * time.Hour)
	s.Hosts["forge.example"] = &aged{forge: f, created: born}
	r := s.Of("forge.example:acme/apps:web")
	r.s.bornReads.Store(r.key(), true) // no read behind this test's back
	if _, known := r.HistorySince(); known {
		t.Error("known before it was read")
	}
	if got, err := r.ReadHistorySince(t.Context()); err != nil || !got.Equal(born) {
		t.Fatalf("read: %v, %v", got, err)
	}
	for age, want := range map[time.Duration]bool{0: true, bornAgain: true, bornFor - 1: true, bornFor: false} {
		at = now.Add(age)
		if got, known := r.HistorySince(); known != want || known && !got.Equal(born) {
			t.Errorf("%v later: %v, %v", age, got, known)
		}
	}
	at = now.Add(bornFor)
	r.s.bornReads.Delete(r.key())
	if _, known := r.HistorySince(); known {
		t.Error("an old answer counts")
	}
	for known := false; !known && t.Context().Err() == nil; _, known = r.HistorySince() { // the read it started
		runtime.Gosched()
	}
	if got, known := r.HistorySince(); !known || !got.Equal(born) {
		t.Errorf("asking didn't read it: %v, %v", got, known)
	}
	if _, err := s.Of("forge.example:gone/web").ReadHistorySince(t.Context()); !errors.Is(err, ErrNotConnected) {
		t.Errorf("a repository nobody connected: %v", err)
	}
}

// The repository's host as an adapter reads and changes this repository only,
// whatever it is asked for, and says so when it can't do a thing.
func TestHostOfARepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, f, _ := newForge(t)
	a := &aged{forge: f}
	s.Hosts["forge.example"] = a
	r := s.Of("forge.example:acme/apps:web")
	h, ok := r.Host()
	if !ok {
		t.Fatal("no host")
	}
	if got, err := h.Repo(ctx, "other/web"); err != nil || got.ID != "r-1" {
		t.Errorf("it read %+v, %v", got, err)
	}
	if c, err := h.(codehost.Reverter).RevertChange(ctx, "r-2", 7, "Revert ~7", ""); err != nil || c.Number != 51 {
		t.Errorf("revert: %+v, %v", c, err)
	}
	if err := h.(codehost.Labeler).AddChangeLabel(ctx, "", 51, "x"); err != nil {
		t.Error(err)
	}
	if m, err := h.(codehost.HeadMover).ReadHeadMove(ctx, "", "a", "b", "main"); err != nil || m.Head != "b" {
		t.Errorf("head move: %+v, %v", m, err)
	}
	if want := []string{"revert in r-1: Revert ~7", "label in r-1: x", "move in r-1"}; len(a.did) != 3 || a.did[0] != want[0] || a.did[1] != want[1] || a.did[2] != want[2] {
		t.Errorf("did %q, want %q", a.did, want)
	}
	if n, err := r.OpenAlerts(ctx); n != len("r-1") || err != nil {
		t.Errorf("alerts: %d, %v", n, err)
	}
	f.AddMerged("r-1", 3, now.Add(-time.Hour), now)
	f.AddRun("r-1", codehost.Run{SHA: "a", Branch: "main", Created: now})
	w := h.(codehost.Windowed)
	if cs, err := w.ChangesBetween(ctx, "r-2", now.Add(-time.Hour), now.Add(time.Hour)); err != nil || len(cs) != 1 {
		t.Errorf("changes: %v, %v", cs, err)
	}
	if rs, err := w.RunsBetween(ctx, "r-2", "", now.Add(-time.Hour), now.Add(time.Hour)); err != nil || len(rs) != 1 {
		t.Errorf("runs: %v, %v", rs, err)
	}
	if fs, err := h.ChangeFiles(ctx, "r-2", 3); err != nil {
		t.Errorf("files: %v, %v", fs, err)
	}
	if _, ok := h.(codehost.Pages).PageLink(codehost.PageRepo, ""); ok {
		t.Error("a host with no pages links to one")
	}

	s.Hosts["forge.example"] = f // one that can't do these
	h, _ = r.Host()
	_, revert := h.(codehost.Reverter).RevertChange(ctx, "", 7, "", "")
	_, move := h.(codehost.HeadMover).ReadHeadMove(ctx, "", "a", "b", "main")
	_, alerts := r.OpenAlerts(ctx)
	for _, err := range []error{revert, move, alerts, h.(codehost.Labeler).AddChangeLabel(ctx, "", 7, "x")} {
		if !errors.Is(err, codehost.ErrUnsupported) {
			t.Errorf("a host that can't: %v", err)
		}
	}
	if _, ok := s.Of("other.example:acme/web").Host(); ok {
		t.Error("a host that isn't listed")
	}
}
