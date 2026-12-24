package web

import (
	"bytes"
	"context"
	"encoding/gob"
	"sync/atomic"
	"testing"
	"time"
)

// savedCardsOfShape saves Today's cards for repo as another version's code
// would have: the same bytes with the shape of other cards.
func savedCardsOfShape(t *testing.T, st *MemoryPageSnaps, repo, shape string, at time.Time) {
	t.Helper()
	var b bytes.Buffer
	if err := gob.NewEncoder(&b).Encode(struct{ Shape string }{shape}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveLiveCards(context.Background(), repo, b.Bytes(), at); err != nil {
		t.Fatal(err)
	}
}

// #725: after an update, a repository opened lately whose saved Today data
// has another shape is read again once, without a visit, and the data it
// saves reads as current; data of the same shape costs no call to the code
// host.
func TestRewarmPagesAfterAnUpdate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	st := &MemoryPageSnaps{}
	savedCardsOfShape(t, st, "acme/app", "an older shape", now.Add(-time.Hour))
	savedCardsOfShape(t, st, "acme/quiet", "an older shape", now.Add(-72*time.Hour))
	var calls atomic.Int64
	app, _ := savedCardsServer(t, nil, now, &calls)
	app.KeepPageSnaps(st)

	RewarmPages(context.Background(), app)
	app.waitBackground()
	if calls.Load() == 0 {
		t.Fatal("the repository opened lately was not read")
	}
	data, at, _, _ := st.LiveCards(context.Background(), "acme/app")
	if _, err := decodeLive(data); err != nil || !at.Equal(now) {
		t.Fatalf("saved data still refused (%v) or not new (%s)", err, at)
	}
	if data, _, _, _ := st.LiveCards(context.Background(), "acme/quiet"); bytes.Equal(data, nil) {
		t.Fatal("lost the data of the quiet repository")
	} else if _, err := decodeLive(data); err == nil {
		t.Fatal("a repository nobody opened in the last day was read")
	}

	// A start with data of the same shape reads nothing.
	calls.Store(0)
	RewarmPages(context.Background(), app)
	app.waitBackground()
	if n := calls.Load(); n != 0 {
		t.Fatalf("%d calls to the code host for data of the same shape", n)
	}
}
