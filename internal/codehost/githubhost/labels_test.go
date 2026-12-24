package githubhost

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

type labelsAPI struct {
	API
	got string
}

func (l *labelsAPI) AddIssueLabel(_ context.Context, owner, name string, number int, label string) error {
	l.got = fmt.Sprintf("%s/%s#%d %s", owner, name, number, label)
	return nil
}

func TestAddChangeLabel(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	api := &labelsAPI{}
	a := NewAdapter(api, "github", "", "")
	if err := a.AddChangeLabel(ctx, "1", 7, "undo"); !errors.Is(err, codehost.ErrNotFound) || api.got != "" {
		t.Errorf("a repository it hasn't read: %v, %q", err, api.got)
	}
	a.remember("1", "acme/app")
	if err := a.AddChangeLabel(ctx, "1", 7, "undo"); err != nil || api.got != "acme/app#7 undo" {
		t.Errorf("label: %v, %q", err, api.got)
	}
	plain := NewAdapter(struct{ API }{}, "github", "", "")
	plain.remember("1", "acme/app")
	if err := plain.AddChangeLabel(ctx, "1", 7, "undo"); !errors.Is(err, codehost.ErrUnsupported) {
		t.Errorf("a client without labels: %v", err)
	}
}
