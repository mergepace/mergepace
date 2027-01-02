package proposals

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/designdraft"
	"github.com/mergepace/mergepace/internal/store"
)

func designInput() Input {
	return Input{Repo: "acme/app", Title: "Export to CSV", Change: Change{
		Kind: KindDesign, Issue: 12, Path: "docs/design/export/README.md", Text: "# Design\n",
		Questions: []designdraft.Question{{Text: "Which?", Choices: []designdraft.Choice{{Text: "A"}, {Text: "B"}}}},
	}}
}

func TestCheckDesignShape(t *testing.T) {
	t.Parallel()
	if err := Check(designInput()); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		edit func(c *Change)
		want string
	}{
		"no issue":      {func(c *Change) { c.Issue = 0 }, "Name the issue"},
		"no path":       {func(c *Change) { c.Path = "" }, "Name the file's path"},
		"no text":       {func(c *Change) { c.Text = " " }, "Add a design"},
		"a setting":     {func(c *Change) { c.Setting = "claim_minutes" }, "holds only its issue"},
		"an issue":      {func(c *Change) { c.IssueTitle = "x" }, "holds only its issue"},
		"a split":       {func(c *Change) { c.Task = "#4" }, "holds only its issue"},
		"a long head":   {func(c *Change) { c.BranchHead = strings.Repeat("a", 65) }, "branch_head"},
		"a NUL in text": {func(c *Change) { c.Text = "a\x00b" }, "can't keep"},
	} {
		in := designInput()
		tc.edit(&in.Change)
		if err := Check(in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// A design's fields go with no other kind.
func TestDesignFieldsWithOtherKindsAreRefused(t *testing.T) {
	t.Parallel()
	in := Input{Repo: "acme/app", Title: "t", Change: Change{Kind: KindIssue, IssueTitle: "a", IssueBody: "b", Path: "docs/design/x.md"}}
	if err := Check(in); err == nil || !strings.Contains(err.Error(), "only with kind design") {
		t.Fatalf("got %v", err)
	}
}

// A design is never kept to wait for a decision: it opens as a pull request.
func TestProposeNeverKeepsADesign(t *testing.T) {
	t.Parallel()
	k := &Keeper{Store: noSaveStore{t}}
	if _, err := k.Propose(context.Background(), designInput(), nil); !errors.Is(err, ErrDesignNotKept) {
		t.Fatalf("got %v", err)
	}
}

// noSaveStore fails the test when anything is saved.
type noSaveStore struct{ t *testing.T }

func (f noSaveStore) SaveProposal(context.Context, store.Proposal, store.ProposalSave, time.Time) (store.Proposal, error) {
	f.t.Error("a design was kept")
	return store.Proposal{}, nil
}
func (f noSaveStore) NewProposals(context.Context, string, int) ([]store.Proposal, error) {
	return nil, nil
}
func (f noSaveStore) DecideProposal(context.Context, string, int64, string, string, bool, time.Time) (store.Proposal, error) {
	return store.Proposal{}, nil
}

func TestDraftCarriesTheChange(t *testing.T) {
	t.Parallel()
	d := designInput().Change.Draft()
	if d.Issue != 12 || d.Path != "docs/design/export/README.md" || d.Text != "# Design\n" || len(d.Questions) != 1 {
		t.Fatalf("%+v", d)
	}
}
