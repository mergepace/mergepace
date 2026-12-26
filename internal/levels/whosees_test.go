package levels

import (
	"context"
	"errors"
	"testing"
)

type namesStore map[int64]string

func (n namesStore) AccountNames(_ context.Context, ids []int64) (map[int64]string, error) {
	if n == nil {
		return nil, errors.New("down")
	}
	out := map[int64]string{}
	for _, id := range ids {
		if v, ok := n[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

func TestWhoSees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	names := namesStore{1: "bo", 2: "ana", 3: "cy", 4: "di", 5: "ed", 6: "fi"}
	for _, c := range []struct {
		name      string
		store     NamesStore
		seers     Seers
		connected bool
		want      string
	}{
		{"no roles kept, nothing connected", nil, Seers{}, false, "Gains: you, and anyone you invite to Acme."},
		{"no roles kept, connected", nil, Seers{}, true, "Gains: everyone with a role in Acme."},
		{"nobody given a role, nothing connected", names, Seers{}, false, "Gains: you, and anyone you invite to Acme."},
		{"nobody given a role, connected", names, Seers{}, true, "Gains: the owners of the accounts in Acme."},
		{"names sorted, groups counted", names, Seers{Accounts: []int64{1, 2}, Groups: 2}, false,
			"Gains: ana, bo, everyone in 2 company groups with a role there, the owners of the accounts in Acme."},
		{"at most SeesShown by name", names, Seers{Accounts: []int64{1, 2, 3, 4, 5, 6, 7}}, true,
			"Gains: ana, bo, cy, di, ed, 2 more people with a role in Acme, the owners of the accounts in Acme."},
	} {
		got, err := WhoSees(ctx, c.store, "Acme", c.seers, c.connected, "Gains: ")
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
	if _, err := WhoSees(ctx, namesStore(nil), "Acme", Seers{Accounts: []int64{1}}, true, "Gains: "); err == nil {
		t.Error("a store that fails should fail WhoSees")
	}
}
