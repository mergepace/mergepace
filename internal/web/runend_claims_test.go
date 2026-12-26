package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/usage"
)

// A start's final usage report releases the claims made under its start ID
// at once (#6499); a snapshot, another start's claim and a claim without a
// start ID are left alone. The page and the report never read the git host.
func TestFinalUsageReportReleasesItsClaims(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	app.Usage = &fakeUsage{ids: map[string]bool{}}
	app.Router.Now = app.Now
	ctx := context.Background()
	grant := func(agent, task string) {
		t.Helper()
		if _, err := app.Router.Leases.Grant("acme/app", agent, task, []string{"x/" + task}, 2*time.Hour, *now); err != nil {
			t.Fatal(err)
		}
	}
	grant("octo/builder-s-00000000a1", "#12")
	grant("octo/builder-s-00000000b2", "#13")
	grant("octo/builder-x", "#14")
	held := func() int { return len(app.Router.Leases.Active("acme/app", *now)) }
	report := func(id, kind string) {
		t.Helper()
		rep := usage.Report{Repo: "acme/app", ReportID: id, Kind: kind, StartID: "s-00000000a1"}
		if code, out := app.takeUsage(ctx, rep, usageFrom{login: "octo", start: "s-00000000a1"}, *now); code >= 400 {
			t.Fatalf("report %s: %d %s", id, code, out)
		}
	}
	report("r1", "snapshot")
	if n := held(); n != 3 {
		t.Fatalf("after a snapshot %d claims, want 3", n)
	}
	report("r2", "final")
	if n := held(); n != 2 {
		t.Fatalf("after the final report %d claims, want the other start's and the unnamed one", n)
	}
}

// #1369: a final report through the connector is not the end of its run: a
// session stops a turn to wait for a test. Its claim and its start stay;
// after route.SilentStartAfter without a call they end; a call after the
// report keeps the claim for its normal length.
func TestConnectorFinalReportEndsRunOnlyAfterSilence(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		callAfter bool
		wantHeld  bool
	}{{"silent", false, false}, {"called again", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, now := handoutApp(t)
			app.Usage = &fakeUsage{ids: map[string]bool{}}
			app.Router.Now = app.Now
			fake := app.Launch.Store.(*fakeLaunchers)
			fake.starts[2].MCPLogin = "octo"
			ctx := context.Background()
			l, err := app.Router.Leases.Grant("acme/app", "octo/builder-s-00000000b1", "#12", []string{"x/12"}, 2*time.Hour, *now)
			if err != nil {
				t.Fatal(err)
			}
			*now = now.Add(time.Minute)
			rep := usage.Report{Repo: "acme/app", ReportID: "c1", Kind: "final", Agent: "builder-s-00000000b1"}
			if code, out := app.takeUsage(ctx, rep, usageFrom{login: "octo", mcp: true}, *now); code >= 400 {
				t.Fatalf("report: %d %s", code, out)
			}
			held := func() int { return len(app.Router.Leases.Active("acme/app", *now)) }
			if held() != 1 || !fake.starts[2].Ended.IsZero() {
				t.Fatalf("the report ended the run at once: %d claims, start ended %v", held(), fake.starts[2].Ended)
			}
			if tc.callAfter {
				*now = now.Add(5 * time.Minute)
				if _, err := app.Router.Leases.Renew(l.ID, 2*time.Hour, *now); err != nil {
					t.Fatal(err)
				}
			}
			*now = now.Add(route.SilentStartAfter - time.Minute)
			endQuietReportedRuns(app, ctx, "acme/app")
			if held() != 1 {
				t.Fatalf("ended before %v of silence", route.SilentStartAfter)
			}
			*now = now.Add(2 * time.Minute)
			if tc.callAfter {
				*now = now.Add(route.SilentStartAfter)
			}
			endQuietReportedRuns(app, ctx, "acme/app")
			if got := held() == 1; got != tc.wantHeld {
				t.Fatalf("claim held %v, want %v", got, tc.wantHeld)
			}
			if ended := !fake.starts[2].Ended.IsZero(); ended == tc.wantHeld {
				t.Fatalf("start ended %v, want %v", ended, !tc.wantHeld)
			}
		})
	}
}
