package web

import (
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// An issue opened, reopened, edited or labelled is saved as a change a
// waiting planner starts again for (#100): the action only, once per
// delivery; closing and other actions are not changes.
func TestWebhookRecordsIssueChanged(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	for i, action := range []string{"opened", "labeled", "reopened", "edited", "unlabeled", "assigned"} {
		deliverOK(t, srv.URL, "issues", issueHook(action, "", "", "", `"label":{"name":"bug"},`, now.Add(time.Duration(i)*time.Second)))
	}
	deliverOK(t, srv.URL, "issues", issueHook("opened", "", "", "", "", now)) // redelivered
	want := []string{"#12/0 opened", "#12/0 labeled", "#12/0 reopened", "#12/0 edited", "#12/0 unlabeled"}
	if got := eventDetails(statsEvents(app, events.IssueChanged)); !slices.Equal(got, want) {
		t.Errorf("issue_changed = %q, want %q", got, want)
	}
}
