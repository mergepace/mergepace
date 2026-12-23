package web

import (
	"context"
	"encoding/json"
	"testing"
)

// trainEvent hands app a delivery about pull request 1 of acme/app.
func trainEvent(t *testing.T, app *Server, event, body string) {
	t.Helper()
	var p webhookPayload
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	app.noteTrainEvent(context.Background(), event, &p)
}

// A pull request that merges, closes, becomes a draft or gets changes asked
// while it waits for the next train isn't ready any more, on any copy, and
// the next train is built without it (#426). Only one in the running train
// was forgotten before.
func TestTrainForgetsAWaitingPull(t *testing.T) {
	t.Parallel()
	pull := `"repository":{"full_name":"acme/app"},"pull_request":{"number":1,"head":{"sha":"` + trainSHA("1") + `"}}`
	for name, ev := range map[string]struct{ event, body string }{
		"merged or closed":   {"pull_request", `{"action":"closed",` + pull + `}`},
		"draft":              {"pull_request", `{"action":"converted_to_draft",` + pull + `}`},
		"changes asked":      {"pull_request_review", `{"action":"submitted","review":{"state":"changes_requested"},` + pull + `}`},
		"a review withdrawn": {"pull_request_review", `{"action":"dismissed","review":{"state":"dismissed"},` + pull + `}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b, _, mem := twoTrainCopies(t)
			ready(a, 1)
			trainEvent(t, b, ev.event, ev.body)
			if got := a.trainReady("acme/app", a.Now()); len(got) != 0 {
				t.Fatalf("still ready: %v", got)
			}
			ready(a, 2, 3)
			r := running(t, mem)
			for _, p := range r.Pulls {
				if p.PR == 1 {
					t.Fatalf("the next train holds #1: %+v", r.Pulls)
				}
			}
			if len(r.Pulls) != 2 {
				t.Fatalf("the next train holds %+v, want #2 and #3", r.Pulls)
			}
		})
	}
}

// An approval, or a comment, leaves a waiting pull request ready.
func TestTrainKeepsAWaitingPull(t *testing.T) {
	t.Parallel()
	a, b, _, _ := twoTrainCopies(t)
	ready(a, 1)
	for _, state := range []string{"approved", "commented"} {
		trainEvent(t, b, "pull_request_review", `{"action":"submitted","review":{"state":"`+state+`"},"repository":{"full_name":"acme/app"},"pull_request":{"number":1,"head":{"sha":"`+trainSHA("1")+`"}}}`)
	}
	if got := a.trainReady("acme/app", a.Now()); len(got) != 1 {
		t.Fatalf("ready after an approval and a comment: %v, want #1", got)
	}
}
