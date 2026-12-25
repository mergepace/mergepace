package setupcheck

import "testing"

func TestPendingLinksRow(t *testing.T) {
	t.Parallel()
	if _, ok := PendingLinksRow("GitHub", nil, false); ok {
		t.Error("a row with no pending link")
	}
	r, ok := PendingLinksRow("GitHub", []PendingLink{{Account: "acme", Org: "FABRIKAM"}}, false)
	if !ok || r.Key != KeyPendingLinks || r.State != Problem || r.Problem != ProblemPendingLink ||
		r.Title != "Waiting for GitHub to confirm acme" ||
		r.Detail != "The server's file adds acme to the workspace FABRIKAM. Install Mergepace on acme on GitHub: it joins FABRIKAM as soon as GitHub confirms." {
		t.Fatalf("one: %+v, %v", r, ok)
	}
	r, _ = PendingLinksRow("GitHub", []PendingLink{{Account: "acme", Org: "FABRIKAM"}, {Account: "beta", Org: "Ops"}}, false)
	if r.Title != "Waiting for GitHub to confirm 2 accounts" ||
		r.Detail != "The server's file adds acme to FABRIKAM, beta to Ops. Install Mergepace on each of them on GitHub: each joins its workspace as soon as GitHub confirms." {
		t.Fatalf("two: %+v", r)
	}
	var many []PendingLink
	for _, a := range []string{"a", "b", "c", "d", "e", "f"} {
		many = append(many, PendingLink{Account: a, Org: "FABRIKAM"})
	}
	r, _ = PendingLinksRow("GitHub", many, true)
	if r.Title != "Waiting for GitHub to confirm 6+ accounts" ||
		r.Detail != "The server's file adds a to FABRIKAM, b to FABRIKAM, c to FABRIKAM, d to FABRIKAM, e to FABRIKAM and others. Install Mergepace on each of them on GitHub: each joins its workspace as soon as GitHub confirms." {
		t.Fatalf("many: %+v", r)
	}
}
