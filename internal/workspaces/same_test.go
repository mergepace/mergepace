package workspaces_test

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// sameStore is a workspaces.Store with one workspace, "w1", holding accounts.
type sameStore struct {
	workspaces.Store
	accounts []workspaces.Account
	err      error
}

func (s sameStore) WorkspaceOfAccount(_ context.Context, host, ownerID string) (workspaces.Workspace, bool, error) {
	if s.err != nil {
		return workspaces.Workspace{}, false, s.err
	}
	for _, a := range s.accounts {
		if a.Host == host && a.OwnerID == ownerID {
			return workspaces.Workspace{ID: "w1"}, true, nil
		}
	}
	return workspaces.Workspace{}, false, nil
}

func (s sameStore) WorkspaceAccounts(_ context.Context, id string) ([]workspaces.Account, error) {
	if id != "w1" {
		return nil, errors.New("no such workspace")
	}
	return s.accounts, nil
}

func TestSameWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := sameStore{accounts: []workspaces.Account{
		{Host: "main.example", OwnerID: "1", Login: "acme"},
		{Host: "forge.example", OwnerID: "7", Login: "acme-lab"},
	}}
	in, err := workspaces.Service{Store: st}.SameWorkspace(ctx, "main.example", "1")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		host, owner string
		want        bool
	}{
		{"main.example", "1", true},
		{"forge.example", "7", true},
		{"main.example", "7", false},
		{"main.example", "2", false},
	} {
		if got := in(c.host, c.owner); got != c.want {
			t.Errorf("in(%q, %q) = %v, want %v", c.host, c.owner, got, c.want)
		}
	}

	alone, err := workspaces.Service{Store: st}.SameWorkspace(ctx, "main.example", "9")
	if err != nil {
		t.Fatal(err)
	}
	if !alone("main.example", "9") || alone("main.example", "1") {
		t.Error("an account in no workspace should hold only itself")
	}

	if _, err := (workspaces.Service{Store: sameStore{err: errors.New("down")}}).SameWorkspace(ctx, "main.example", "1"); err == nil {
		t.Error("a store that fails should fail SameWorkspace")
	}
	if _, err := (workspaces.Service{Store: st}).SameWorkspace(ctx, "", ""); err == nil {
		t.Error("no account should be refused")
	}
}
