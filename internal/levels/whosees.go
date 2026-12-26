package levels

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/wording"
)

// SeesShown is the most people WhoSees names; the rest are counted.
const SeesShown = 5

// NamesStore is what WhoSees reads (store.DB): the names of Mergepace
// accounts, by ID.
type NamesStore interface {
	AccountNames(ctx context.Context, accounts []int64) (map[int64]string, error)
}

// Seers are who has a role given in a workspace: people by their Mergepace
// account ID, and how many of its company groups.
type Seers struct {
	Accounts []int64
	Groups   int
}

// WhoSees says, after lead, who sees a code account's repositories once it is
// in the workspace named name (the connect and move previews' "Sees them from
// now on" and "Gains access" lines): the people with a role given there by
// name, at most SeesShown, the company groups with one, and the owners of its
// accounts. names nil means roles aren't kept here, so seers is not read;
// connected says the workspace already has a code account.
func WhoSees(ctx context.Context, names NamesStore, name string, seers Seers, connected bool, lead string) (string, error) {
	alone := lead + "you, and anyone you invite to " + name + "."
	switch {
	case names == nil && !connected:
		return alone, nil
	case names == nil:
		return lead + "everyone with a role in " + name + ".", nil
	}
	ids := seers.Accounts
	known, err := names.AccountNames(ctx, ids[:min(len(ids), SeesShown)])
	if err != nil {
		return "", err
	}
	var shown []string
	for _, id := range ids {
		if n := known[id]; n != "" {
			shown = append(shown, n)
		}
	}
	slices.Sort(shown)
	if more := len(ids) - len(shown); more > 0 {
		shown = append(shown, wording.Count(more, "more person with a role in ", "more people with a role in ")+name)
	}
	if seers.Groups > 0 {
		shown = append(shown, "everyone in "+wording.Count(seers.Groups, "company group", "company groups")+" with a role there")
	}
	if !connected && len(shown) == 0 {
		return alone, nil
	}
	return lead + strings.Join(append(shown, "the owners of the accounts in "+name), ", ") + ".", nil
}
