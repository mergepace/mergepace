package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
)

// An approval keeps the kind of reviewer it was given as (#1234): one name
// may approve a commit once as the general reviewer and once for a kind,
// each its own row through Add and AddApprovals, read back with its kind;
// approving again as the same kind keeps the first.
func TestApprovalKind(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	general := approvals.Approval{Repo: "acme/app", PR: 7, SHA: "abc", Agent: "octo/rev", At: now, TokenNonce: "k1", Base: "main"}
	kind := general
	kind.Kind = "Database"
	for _, a := range []approvals.Approval{general, kind} {
		if earlier, clash, err := db.Approvals().Add(ctx, a); err != nil || clash || earlier.Agent != "" {
			t.Fatalf("add %q: earlier %+v, clash %v, %v", a.Kind, earlier, clash, err)
		}
	}
	again := kind
	again.At = now.Add(time.Second)
	if earlier, clash, err := db.Approvals().Add(ctx, again); err != nil || clash || earlier.Kind != "Database" || !earlier.At.Equal(now) {
		t.Fatalf("the kind again: earlier %+v, clash %v, %v", earlier, clash, err)
	}
	got, err := db.Approvals().For(ctx, "acme/app", 7, "abc")
	if err != nil || len(got) != 2 {
		t.Fatalf("for: %+v %v", got, err)
	}
	kinds := map[string]bool{}
	for _, a := range got {
		kinds[a.Kind] = true
	}
	if !kinds[""] || !kinds["Database"] {
		t.Fatalf("kinds read back: %v", kinds)
	}

	other := approvals.Approval{Repo: "acme/app", PR: 8, SHA: "def", Agent: "octo/rev", At: now, TokenNonce: "k1", Base: "main", Kind: "Security"}
	plain := other
	plain.Kind = ""
	if err := db.AddApprovals(ctx, []approvals.Approval{other, plain}, now); err != nil {
		t.Fatal(err)
	}
	all, err := db.LoadApprovals(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range all {
		if a.PR == 8 && (a.Kind == "Security" || a.Kind == "") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("load: %d of pull request 8's two approvals, in %+v", n, all)
	}
}
