package web

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/alreadydone/alreadydonetest"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
)

// asJSON is a tool's answer as JSON.
func asJSON(t *testing.T, out any) string {
	t.Helper()
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// #64: a builder gives a task back as already done through the connector:
// without proof it is refused in plain words and the claim is kept; with
// it the claim ends and the task waits for a reviewer. The reviewer started
// for it reads the builder's words with check_done; the builder's own agent
// can't confirm it, nor can a run started for anything else; a "not done"
// hands the task out again with the reviewer's reason; a "done" where
// Mergepace may not write leaves it for a person.
func TestAlreadyDoneThroughTheConnector(t *testing.T) {
	t.Parallel()
	_, app, db, _ := startInfoApp(t)
	mem := &alreadydonetest.Mem{}
	app.Router.AlreadyDone = mem
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	next, release, check := mcpTool(t, app, "next_task"), mcpTool(t, app, "release_claim"), mcpTool(t, app, "check_done")
	out, err := next(octo, `{"repo":"acme/app","agent":"b1"}`)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Task struct {
			Ref   string
			Paths []string
		}
		Lease struct{ ID string }
	}
	json.Unmarshal([]byte(asJSON(t, out)), &got)
	if got.Lease.ID == "" || got.Task.Ref == "" {
		t.Fatalf("next_task: %s", asJSON(t, out))
	}
	task := got.Task.Ref
	if _, err := release(octo, `{"lease_id":"`+got.Lease.ID+`","reason":"already_done","why":"it is done"}`); !strings.Contains(userErr(err), "needs proof") {
		t.Fatalf("without proof: %v", err)
	}
	if _, ok := app.Router.Leases.Get(got.Lease.ID, time.Now()); !ok {
		t.Fatal("a refused give-back ended the claim")
	}
	out, err = release(octo, `{"lease_id":"`+got.Lease.ID+`","reason":"already_done","why":"login refuses it already","proof":["internal/a_test.go","#12"]}`)
	if err != nil || !strings.Contains(asJSON(t, out), `"task":"checking"`) {
		t.Fatalf("with proof: %v %v", out, err)
	}
	if _, ok := app.Router.Leases.Get(got.Lease.ID, time.Now()); ok {
		t.Fatal("the claim is still held")
	}
	saved, _ := mem.DoneClaims(context.Background(), "acme/app", 10)
	if len(saved) != 1 || saved[0].Agent != "octo/b1" || saved[0].State != alreadydone.Pending || len(saved[0].Proof) != 2 {
		t.Fatalf("saved: %+v", saved)
	}
	// The dispatcher reads the queue first, as RepoFacts does.
	if _, err := app.Router.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if checks, err := app.Router.PendingDoneChecks(context.Background(), "acme/app"); err != nil || len(checks) != 1 || checks[0].Task != task {
		t.Fatalf("the dispatcher's facts: %+v", checks)
	}

	now := time.Now()
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000f1", Repo: "acme/app", Role: launcher.RoleReviewer, Rule: "already_done", Task: task, At: now.Add(-time.Minute), Result: launcher.ResultSent, BoundTo: lease.AccountHolder(1)},
		launcher.Start{ID: "s-00000000f2", Repo: "acme/app", Role: launcher.RoleReviewer, Rule: "review", PR: 7, At: now.Add(-time.Minute), Result: launcher.ResultSent, BoundTo: lease.AccountHolder(1)},
	)
	for name, c := range map[string]struct{ args, msg string }{
		"a builder start":    {`{"start_id":"s-00000000b1","agent":"r1","done":true,"reason":"x"}`, "only a reviewer run"},
		"a review start":     {`{"start_id":"s-00000000f2","agent":"r1","done":true,"reason":"x"}`, "wasn't started to check a task already done"},
		"the builder itself": {`{"start_id":"s-00000000f1","agent":"b1","done":true,"reason":"x"}`, "can't check it"},
		"no reason":          {`{"start_id":"s-00000000f1","agent":"r1","done":true}`, "Send reason as one line"},
	} {
		if _, err := check(octo, c.args); !strings.Contains(userErr(err), c.msg) {
			t.Errorf("%s: %v, want %q", name, err, c.msg)
		}
	}
	if saved, _ := mem.DoneClaims(context.Background(), "acme/app", 10); saved[0].State != alreadydone.Pending {
		t.Fatalf("a refused verdict changed the claim: %+v", saved[0])
	}
	out, err = check(octo, `{"start_id":"s-00000000f1","agent":"r1"}`)
	if b := asJSON(t, out); err != nil || !strings.Contains(b, `"status":"to_check"`) || !strings.Contains(b, "login refuses it already") || !strings.Contains(b, "outside text") {
		t.Fatalf("read the claim: %s %v", b, err)
	}
	out, err = check(octo, `{"start_id":"s-00000000f1","agent":"r1","done":false,"reason":"the error page is missing"}`)
	if b := asJSON(t, out); err != nil || !strings.Contains(b, `"status":"not_done"`) {
		t.Fatalf("not done: %s %v", b, err)
	}
	// Claimed again by the agent that gave it back (a give-back holds the
	// task from others for a short while): the answer carries the reason.
	paths, _ := json.Marshal(got.Task.Paths)
	out, err = mcpTool(t, app, "claim_task")(octo, `{"repo":"acme/app","agent":"b1","task":"`+task+`","paths":`+string(paths)+`}`)
	if b := asJSON(t, out); err != nil || !strings.Contains(b, `"already_done_refused"`) || !strings.Contains(b, "the error page is missing") {
		t.Fatalf("handed out again: %s %v", b, err)
	}

	// Done where Mergepace may not write (handoff.open_pull_request off):
	// the task waits for a person.
	mem.Put(alreadydone.Claim{Repo: "acme/app", Task: task, Agent: "octo/b2", Why: "done", Proof: []string{"#12"}, At: now, State: alreadydone.Pending})
	out, err = check(octo, `{"start_id":"s-00000000f1","agent":"r1","done":true,"reason":"a_test covers it"}`)
	if b := asJSON(t, out); err != nil || !strings.Contains(b, `"status":"done"`) || !strings.Contains(b, "A person closes it on Today") {
		t.Fatalf("done: %s %v", b, err)
	}
}

// #64: a task a reviewer agreed is already done shows in Needs you with
// one button, Close it, for a person with write access; the press writes
// the close comment (the agents' words as code) and closes the issue, and
// the item goes. The page reads saved rows only: the code host never
// answers while it is drawn. An access key can't press it, and a task no
// reviewer confirmed can't be closed this way.
func TestAlreadyDoneCloseButton(t *testing.T) {
	t.Parallel()
	srv, app, c, host, _, hang := flakyCloseSite(t, "write")
	mem := &alreadydonetest.Mem{}
	app.Router.AlreadyDone = mem
	now := time.Now()
	mem.Put(alreadydone.Claim{Repo: "acme/app", Task: "#7", Agent: "octo/b1", Why: "login refuses it", Proof: []string{"a_test.go"}, At: now,
		State: alreadydone.Done, Reviewer: "octo/r1", Verdict: "a_test covers it @someone", DecidedAt: now})
	mem.Put(alreadydone.Claim{Repo: "acme/app", Task: "#8", Agent: "octo/b1", Why: "done", Proof: []string{"#3"}, At: now, State: alreadydone.Pending})
	hang.Store(true)
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	for _, want := range []string{"Close #7: it is already done", "A reviewer agent agreed. Close it?", `action="/r/acme/app/already-done/close"`, `name="task" value="#7"`, "a_test covers it"} {
		if !strings.Contains(body, want) {
			t.Fatalf("Needs you lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "#8 is already done") {
		t.Fatalf("a task no reviewer confirmed shows:\n%s", body)
	}
	hang.Store(false)
	press := func(bearer, task string) int {
		code, _, _ := postAgentsForm(t, c, srv.URL, "/r/acme/app/already-done/close", bearer, url.Values{"task": {task}})
		return code
	}
	if code := press("a-key", "#7"); code != http.StatusForbidden || host.took() != "" {
		t.Fatalf("an access key pressed: %d, wrote %q", code, host.took())
	}
	if code := press("", "#8"); code != http.StatusConflict || host.took() != "" {
		t.Fatalf("an unconfirmed task: %d, wrote %q", code, host.took())
	}
	if code := press("", "#7"); code != http.StatusSeeOther {
		t.Fatalf("press: %d", code)
	}
	if got := host.took(); got != "comment 7,closed 7" || len(host.bodies) != 1 || !strings.Contains(host.bodies[0], "`a_test covers it @\u200bsomeone`") {
		t.Fatalf("wrote %q %q", got, host.bodies)
	}
	if saved, _ := mem.DoneClaims(context.Background(), "acme/app", 10); len(saved) != 1 || saved[0].Task != "#8" {
		t.Fatalf("after the close: %+v", saved)
	}
}
