package setupcheck

import (
	"strings"
	"testing"
)

// #2134: the done reviewers row's words, naming what counted, come from
// here: the same sentence as the row's own detail, with "another
// reviewer" named. Anything else keeps the row's own detail.
func TestReviewersRowNamesWhatCounted(t *testing.T) {
	t.Parallel()
	row, ok := ReviewersRow(Reviewers{Read: true, Most: 3, Other: true})
	if !ok || row.State != Done {
		t.Fatalf("row: %+v %v", row, ok)
	}
	for by, who := range map[string]string{
		ReviewersByTrusted: "a trusted reviewer account",
		ReviewersByKey:     "a second reviewer account",
		"":                 "another reviewer",
		"other":            "another reviewer",
	} {
		want := strings.Replace(row.Detail, "another reviewer", who, 1)
		got, ok := ReviewersRow(Reviewers{Read: true, Most: 3, Other: true, By: by})
		if !ok || got.State != Done || got.Detail != want {
			t.Errorf("By %q: %+v %v, want detail %q", by, got, ok, want)
		}
	}
}

// #3920: one wording for a pull request no tests ran on, and the tests row
// takes it only when such pull requests wait.
func TestNoTestsReasonOnTheTestsRow(t *testing.T) {
	t.Parallel()
	row := Row{Key: KeyTests, State: Problem, Problem: "no_tests", Detail: "None seen."}
	if got := WithNoTestsWaiting(row, 0, true); got != row {
		t.Errorf("no waiting pull requests changed the row: %+v", got)
	}
	got := WithNoTestsWaiting(row, 1, true)
	if !strings.HasSuffix(got.Detail, NoTestsReason(true)) || got.NoTestsWaiting != 1 {
		t.Errorf("row: %+v", got)
	}
	if got := WithNoTestsWaiting(row, 1, false); !strings.HasSuffix(got.Detail, NoTestsReason(false)) || got.NoTestsWaiting != 0 || strings.Contains(got.Detail, "on Merging") {
		t.Errorf("a server that lets no folder go without tests: %+v", got)
	}
	other := Row{Key: KeyEvents, State: Problem, Problem: "no_tests"}
	if WithNoTestsWaiting(other, 3, true) != other {
		t.Error("another row changed")
	}
	done := Row{Key: KeyTests, State: Done}
	if WithNoTestsWaiting(done, 3, true) != done {
		t.Error("a done tests row changed")
	}
}

// Someone who doesn't run the server is told who can turn on the app's
// events; any other row, or a missing CI step, stays as it was.
func TestAskServerAdmin(t *testing.T) {
	t.Parallel()
	f := MergeQueue{Host: "Hub", Queue: "q", Title: "Q", Event: "ev", CI: Yes, OwnCheck: No}
	row, _ := MergeQueueRow(f)
	got := AskServerAdmin(row, f)
	if !strings.HasPrefix(got.Detail, row.Detail) || !strings.Contains(got.Detail, "Ask whoever runs your Mergepace server") {
		t.Errorf("detail %q", got.Detail)
	}
	f.OwnCheck = Yes
	f.CI = No
	row, _ = MergeQueueRow(f)
	if got := AskServerAdmin(row, f); got != row {
		t.Errorf("a CI step changed: %q", got.Detail)
	}
}

// #5513: the CI-not-started text points to the guide page, never to a path
// inside the Mergepace repository.
func TestCINotStartedNamesNoRepositoryPath(t *testing.T) {
	t.Parallel()
	got := say("ci_not_started.detail", "{ago}", "2 hours ago")
	if !strings.Contains(got, "/docs/ci-not-starting") {
		t.Fatalf("text %q doesn't point to the guide page", got)
	}
	for _, bad := range []string{"self-hosted-runners", ".md", " docs/"} {
		if strings.Contains(got, bad) {
			t.Fatalf("text %q names a repository path (%q)", got, bad)
		}
	}
}

// The tested-together row reads right and never says "train" to a person.
func TestTestedTogetherRowWords(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"merge_train.title", "merge_train.detail", "merge_train_ci.title", "merge_train_ci.detail", "merge_train_paused.title", "merge_train_paused.detail", "merge_train_up_to_date.title", "merge_train_up_to_date.detail"} {
		if strings.Contains(strings.ToLower(text[key]), "train") {
			t.Errorf("%s says train: %q", key, text[key])
		}
	}
	if got := text["merge_train.detail"]; !strings.Contains(got, "so several pull requests can be tested together in one run.") {
		t.Errorf("detail: %q", got)
	}
}

// #1905: the proxy row also says the address of a computer waiting for
// approval is missing until the header is set.
func TestProxyRowSaysTheAddressIsMissing(t *testing.T) {
	t.Parallel()
	row, ok := ProxyRow(Facts{ProxyHeader: "X-Real-IP"})
	if !ok || !strings.Contains(row.Detail, "Set MERGEPACE_CLIENT_IP_HEADER to X-Real-IP") ||
		!strings.Contains(row.Detail, "Until then, the address of a computer waiting for approval is missing.") {
		t.Fatalf("row: %+v %v", row, ok)
	}
}
