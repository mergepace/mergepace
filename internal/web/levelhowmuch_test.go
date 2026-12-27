package web

import (
	"context"
	"log/slog"
	"time"

	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/store"
)

// asHX marks a post as an htmx press.
func asHX(r *http.Request) *http.Request {
	r.Header.Set("HX-Request", "true")
	return r
}

// One change shows one "Looser:" line set, in the levels preview's words:
// howMuchLooser's lines are the fallback when the preview has none (#3783).
func TestLooserOnce(t *testing.T) {
	t.Parallel()
	preview := []string{"Looser: Agents at the same time was not set, now Most 20 · fewest 1."}
	card := []string{"Looser: up to 20 agents at once, instead of 6."}
	if got := looserOnce(preview, card); !slices.Equal(got, preview) {
		t.Errorf("both: %q, want only the preview's", got)
	}
	if got := looserOnce(nil, card); !slices.Equal(got, card) {
		t.Errorf("preview empty: %q, want the card's", got)
	}
	if got := looserOnce(nil, nil); len(got) != 0 {
		t.Errorf("nothing looser: %q", got)
	}
}

// How much starts with what was used: the amount, "from N of M runs" and
// how many repositories reported, over two repositories where one has no
// usage reported; and the saying how to fix it with none at all.
func TestLevelUsageText(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	by, ok := (&Server{Now: func() time.Time { return now }, Log: slog.Default()}).orgUsageOf(context.Background(),
		&fakeOrgUsage{days: []store.UsageDay{
			{Repo: "acme/app", Day: now, Usage: ptr(2_000_000.0), RunsReported: 5, RunsNotKnown: 1},
			{Repo: "acme/web", Day: now, RunsNotKnown: 2},
		}}, []string{"acme/app", "acme/web"})
	text, reported := levelUsageText([]string{"acme/app", "acme/web"}, by, ok)
	if !reported || text != "About 2M tokens from 5 of 8 runs, in 1 of 2 repositories." {
		t.Errorf("text = %q, reported %v", text, reported)
	}
	text, reported = levelUsageText([]string{"acme/web"}, by, ok)
	if reported || text != "No agent has reported usage in the last 7 days." {
		t.Errorf("none reported: %q, %v", text, reported)
	}
	if text, _ = levelUsageText([]string{"acme/app"}, nil, false); !strings.Contains(text, "Reload in a minute") {
		t.Errorf("unreadable: %q", text)
	}
}

// A stepper row keeps its label a readable width and lets the controls wrap
// under it, at phone, tablet and desktop widths (#5632): the shared row
// classes carry that.
func TestStepperRowKeepsLabelWidth(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	rule := func(sel string) string {
		i := strings.Index(string(css), "\n"+sel+" {")
		if i < 0 {
			t.Fatalf("app.css has no %s rule", sel)
		}
		j := strings.Index(string(css)[i:], "}")
		return string(css)[i : i+j]
	}
	wantIn(t, ".ui-row", rule(".ui-row"), "flex-wrap: wrap")
	wantIn(t, ".ui-row-main", rule(".ui-row-main"), "min-width: min(14rem, 100%)")
	wantIn(t, ".ui-row-side", rule(".ui-row-side"), "flex-wrap: wrap", "max-width: 100%")
}

// The workspace's How much shows the usage part from the saved usage,
// with Setup's link when none is reported.
func TestOrgHowMuchUsage(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.app.Usage = struct {
		*fakeUsage
		*fakeOrgUsage
	}{&fakeUsage{}, &fakeOrgUsage{}}
	_, page := o.get("/w/acme/defaults?open=d4")
	wantIn(t, "no usage", page, "Used, last 7 days", "No agent has reported usage in the last 7 days.", "/settings?repo=acme/app&open=setup#setup-usage_report")

	day := o.app.Now().UTC().Truncate(24 * time.Hour)
	o.app.Usage = struct {
		*fakeUsage
		*fakeOrgUsage
	}{&fakeUsage{}, &fakeOrgUsage{days: []store.UsageDay{{Repo: "acme/app", Day: day, Usage: ptr(1_500_000.0), RunsReported: 3, RunsNotKnown: 1}}}}
	_, page = o.get("/w/acme/defaults?open=d4")
	wantIn(t, "usage", page, "About 1.5M tokens from 3 of 4 runs, in 1 of 1 repository.")
	wantNotIn(t, "usage", page, "Set up usage reports")
}
