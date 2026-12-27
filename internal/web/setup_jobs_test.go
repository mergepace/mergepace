package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

func TestSetupSaysWhenABackgroundJobFailed(t *testing.T) {
	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	resetJobFailures(t)
	safe.Step(context.Background(), "setup test job", func() { panic("boom") })
	body := setupBody(t, f, "admin")
	if !strings.Contains(body, "A background job failed") || !strings.Contains(body, "setup test job") {
		t.Fatalf("no line naming the failed job\n%s", body)
	}
}

func TestSetupHasNoJobLineWithoutFailures(t *testing.T) {
	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	resetJobFailures(t)
	if body := setupBody(t, f, "admin"); strings.Contains(body, "background job") {
		t.Fatalf("line shown with no failures\n%s", body)
	}
}

func TestOverviewNamesFailedJobAndLinksToSetup(t *testing.T) {
	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	resetJobFailures(t)
	safe.Step(context.Background(), "overview test job", func() { panic("boom") })
	bodies := tabBodies(t, f)
	over := bodies[""]
	if !strings.Contains(over, "overview test job") || !strings.Contains(over, `href="/settings?repo=acme/app&amp;open=setup">See Setup</a>`) {
		t.Fatalf("Overview has no notice naming the job with a link to Setup\n%s", over)
	}
	for _, tab := range []string{"/merging", "/agents", "/setup"} {
		if strings.Contains(bodies[tab], "See Setup</a>") {
			t.Errorf("%s shows the Overview notice", tab)
		}
	}
	if !strings.Contains(bodies["/setup"], "overview test job") {
		t.Errorf("Setup doesn't show the line the Overview links to\n%s", bodies["/setup"])
	}
}

func TestOverviewHasNoJobNoticeWithoutFailures(t *testing.T) {
	resetJobFailures(t)
	if over := tabBodies(t, nil)[""]; strings.Contains(over, "background job") {
		t.Fatalf("notice shown with no failures\n%s", over)
	}
}

// Without the GitHub App the Setup page still shows the line, so the
// Overview's link always leads to it.
func TestSetupShowsJobLineWithoutApp(t *testing.T) {
	resetJobFailures(t)
	safe.Step(context.Background(), "no app job", func() { panic("boom") })
	body := tabBodies(t, nil)["/setup"]
	if !strings.Contains(body, "needs the Mergepace GitHub App") || !strings.Contains(body, "no app job") {
		t.Fatalf("no job line on Setup without the app\n%s", body)
	}
}
