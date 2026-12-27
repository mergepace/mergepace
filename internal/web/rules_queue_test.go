package web

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// queueSaves are the saves from a page that rebuild a repository's merge
// rules (the panels keep it too: TestSmallPanelsKeepWhatTheyDontShow).
// merge.queue is on none of their forms, so each must keep it as
// saved (#4719). Each makes a change that is saved (stricter, or confirmed
// with "Use it"), so a save that rebuilds the rules really happens.
var queueSaves = []struct {
	name string
	save func(t *testing.T, site string, app *Server)
}{
	{"Customize", func(t *testing.T, site string, app *Server) {
		c := noFollow()
		v := customizeFields(t, customizePage(t, c, site))
		v.Set("default_then", mergerule.Never)
		if resp, b := postCustomize(t, c, site, v, "save"); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("save: %d\n%s", resp.StatusCode, b)
		}
	}},
}

// queueSite is mergeSite with the server's merge.queue set to server and
// the repository's own rules (the server's, as a copy) saved with queue.
func queueSite(t *testing.T, server, queue string) (string, *Server) {
	t.Helper()
	srv, app, _ := mergeSite(t)
	app.Config.Merge.Queue = server
	app.Settings.Base = app.Config
	p := app.Settings.Base.Merge
	p.Queue = queue
	saveLines(t, app, p)
	return srv.URL, app
}

// With merge.queue saved, each save keeps it, and changes nothing else
// than the same save does on a repository without it: the whole saved
// rules are compared.
func TestRulesSavesKeepSavedQueue(t *testing.T) {
	t.Parallel()
	for _, c := range queueSaves {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			site, app := queueSite(t, "", "github")
			c.save(t, site, app)
			got := savedMerge(app)
			if got == nil || got.Queue != "github" {
				t.Fatalf("merge.queue not kept: %+v", got)
			}

			site, plain := queueSite(t, "", "")
			c.save(t, site, plain)
			want := savedMerge(plain)
			if want == nil {
				t.Fatal("the same save without a queue saved nothing")
			}
			g := *got
			g.Queue = ""
			if !reflect.DeepEqual(g, *want) {
				t.Fatalf("the save changed more than without a queue:\n%+v\nwant %+v", g, *want)
			}
		})
	}
}

// merge.queue not set on the repository stays not set: each save keeps it
// following the server's, never saving the server's value as its own.
func TestRulesSavesKeepInheritedQueue(t *testing.T) {
	t.Parallel()
	for _, c := range queueSaves {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			site, app := queueSite(t, "github", "")
			c.save(t, site, app)
			got := savedMerge(app)
			if got == nil {
				t.Fatal("nothing saved")
			}
			if got.Queue != "" {
				t.Fatalf("the server's merge.queue saved as the repository's own: %q", got.Queue)
			}
		})
	}
}

// An answer picked with no rules of the repository's own (nil saved)
// leaves merge.queue not set, whatever the rules in force say.
func TestAnswerPolicyQueue(t *testing.T) {
	t.Parallel()
	cur := mergerule.Default()
	cur.Queue = "github"
	if p, _ := answerPolicy("people_approve", cur, nil, false); p.Queue != "" {
		t.Errorf("no saved rules: queue %q, want not set", p.Queue)
	}
	saved := cur
	if p, _ := answerPolicy("people_approve", cur, &saved, false); p.Queue != "github" {
		t.Errorf("saved queue: %q, want github", p.Queue)
	}
}
