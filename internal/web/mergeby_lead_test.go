package web

import (
	"context"
	"testing"
)

// A check may take minutes. When this server copy lost the repository
// meanwhile, another copy may already decide for it: nothing is merged here,
// and with the lead still held it is.
func TestMergeNeedsTheLeadStillHeld(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	f := &fakeLeads{}
	app.LeadRepos(f.try, func() Handoffs { return f })
	if app.leadOf(t.Context(), "acme/app") != leadHere {
		t.Fatal("not led here")
	}
	ctx := app.withLead(context.Background(), "ACME/app")
	f.locks[0].Unlock() // lost while the check runs
	app.runCheck(ctx, "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v on a copy that lost the repository", got)
	}
	if app.leadOf(t.Context(), "acme/app") != leadHere {
		t.Fatal("not led here again")
	}
	app.runCheck(app.withLead(context.Background(), "acme/app"), "acme/app", 42, 0)
	if got := merges(h); len(got) != 1 {
		t.Fatalf("merges with the lead held: %v, want one", got)
	}
}
