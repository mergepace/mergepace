package workspaces

import "context"

// SameWorkspace says which code accounts are in the same workspace as the
// account (host, ownerID), by host and owner ID: itself, and every other
// one connected to it. An account in no workspace holds only itself.
func (s Service) SameWorkspace(ctx context.Context, host, ownerID string) (func(host, ownerID string) bool, error) {
	in := map[Account]bool{{Host: host, OwnerID: ownerID}: true}
	o, linked, err := s.ForRepo(ctx, host, ownerID)
	if err != nil {
		return nil, err
	}
	if linked {
		accounts, err := s.Accounts(ctx, o.ID)
		if err != nil {
			return nil, err
		}
		for _, a := range accounts {
			in[Account{Host: a.Host, OwnerID: a.OwnerID}] = true
		}
	}
	return func(host, ownerID string) bool { return in[Account{Host: host, OwnerID: ownerID}] }, nil
}
