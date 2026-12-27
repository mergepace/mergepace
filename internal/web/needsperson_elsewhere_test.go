package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
)

var _ interface{ Info() (codehost.Info, bool) } = (*hostsource.Repo)(nil)

// namedRepo is approvedRepo on a host with words of its own.
type namedRepo struct{ approvedRepo }

func (namedRepo) Info() (codehost.Info, bool) {
	return codehost.Info{Title: "Forge", Nouns: codehost.Nouns{Change: "merge request", ChangePrefix: "!"}}, true
}

// What a person is told to do about a change on another host names that host,
// and opens the change there.
func TestNeedsYouElsewhere(t *testing.T) {
	t.Parallel()
	const page = "https://forge.example/acme/web/-/merge_requests/5"
	app, _ := appCountingHost(t)
	app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}
	leases, _ := lease.Open("")
	app.Router = &route.Router{Src: app.GitHub, Leases: leases, Config: app.Config, Now: time.Now, SourceOf: func(repo string) route.Source {
		if repo == awayRepo {
			return namedRepo{approvedRepo{by: "octo"}}
		}
		return nil
	}}
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = app.AgentClaimed
	ctx := context.Background()
	ans, err := app.decideMerge(ctx, awayRepo, 5)
	if err != nil || !strings.HasPrefix(ans.Needs, "1 person must approve this commit on Forge (0 so far)") {
		t.Errorf("the decision asks for %q, %v", ans.Needs, err)
	}
	const title = "Drop GitHub from the pull request page" // a person's words stay
	o := app.overviewOf(ctx, awayRepo, []codehost.Change{{Number: 5, Title: title, WebURL: page}}, false, nil)
	if len(o.ForYou) != 1 || o.ForYou[0].Link != page {
		t.Fatalf("for a person: %+v", o.ForYou)
	}
	d := liveData{Repo: awayRepo, Over: o, host: hostInfo(app.Router, awayRepo)}
	for name, change := range map[string]func(*overviewPull){
		"waits for people":   func(*overviewPull) {},
		"a person merges it": func(p *overviewPull) { p.YouMerge = true },
		"names no task":      func(p *overviewPull) { p.NoTask = true },
		"a task to allow":    func(p *overviewPull) { p.AllowTask = "mp-1" },
		"nobody else can":    func(p *overviewPull) { p.Short = true },
	} {
		p := o.ForYou[0]
		change(&p)
		row := d.pullNeedRow(p)
		said := row.Line + "|" + strings.Join(row.Details, "|")
		for _, a := range append(row.Also, row.Action) {
			if a != nil {
				said += "|" + a.Label
				if strings.Contains(a.Label, "Forge") && a.Href != page {
					t.Errorf("%s: %q opens %s", name, a.Label, a.Href)
				}
			}
		}
		if row.Title != title || !strings.HasPrefix(row.Line, "!5 · ") || row.Href != whyPRPath(awayRepo, 5) || strings.Contains(said, "GitHub") || strings.Contains(said, "pull request") || !strings.Contains(said, "Forge") {
			t.Errorf("%s: %q (%s) says %q", name, row.Title, row.Href, said)
		}
	}
	if hostInfo(app.Router, "acme/app") != nil || inWordsOf(nil, title) != title {
		t.Error("the main host's words changed")
	}
	if got := hostInfo(&route.Router{SourceOf: func(string) route.Source { return approvedRepo{} }}, awayRepo); got == nil || strings.Contains(inWordsOf(got, "Approve on GitHub"), "GitHub") {
		t.Errorf("a host that can't be named: %+v", got)
	}
}
