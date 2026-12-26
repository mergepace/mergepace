package codehosttest

import (
	"context"

	"github.com/mergepace/mergepace/internal/codehost"
)

// Makers is who opened the change.
func (f *Fake) Makers(_ context.Context, id string, number int) ([]codehost.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.change(id, number)
	if err != nil {
		return nil, err
	}
	return []codehost.Account{{ID: c.AuthorID, Login: c.AuthorLogin}}, nil
}

// AccountLogin: an account of the made-up host is named by its ID.
func (f *Fake) AccountLogin(_ context.Context, id string) (string, error) { return "login-" + id, nil }
