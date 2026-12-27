package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
)

// The server wires the kinds of work in force into the router and the
// dispatcher's facts (docs/design/kinds/builders.md, "Which agent"): a kind
// that asks for a strong agent makes its task strong, and the connection it
// names is the one the first free task of that tier goes to first. Saved
// settings only: no new read of the code host.
func TestRepoFactsKindsSizeAndConnection(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	h.app.Settings = &settings.Store{Base: h.app.Router.Config}
	if _, err := h.app.Routes(); err != nil {
		t.Fatal(err)
	}
	h.set(func() {
		h.issues = []string{
			`{"number":7,"title":"A page","body":"Paths: internal/web/templates/a.html","html_url":"https://x/7","labels":[{"name":"agent-ready"}]}`,
		}
	})
	if rf := h.facts(t); rf.FreeTaskTier != dispatch.TierStandard || rf.FirstConnection != nil {
		t.Fatalf("before the kind: tier %q, connections %v", rf.FreeTaskTier, rf.FirstConnection)
	}
	if _, _, err := h.app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Kinds = []reviewkinds.Kind{{Name: "Design", Files: []string{"**/templates/**"}, Text: "Words.", Size: reviewkinds.SizeStandard,
			Builders: &reviewkinds.Builders{On: true, Text: "Use the design's words.", Size: reviewkinds.SizeStrong, Connection: "l-browser"}}}
	}); err != nil {
		t.Fatal(err)
	}
	h.app.Router.Invalidate("acme/app")
	rf := h.facts(t)
	if rf.FreeTaskTier != dispatch.TierStrong || rf.FreeTiers[dispatch.TierStrong] != 1 {
		t.Fatalf("the kind asks for a strong agent: tier %q, tiers %v", rf.FreeTaskTier, rf.FreeTiers)
	}
	if got := rf.FirstConnection[dispatch.TierStrong]; got != (dispatch.KindConnection{Kind: "Design", Connection: "l-browser"}) {
		t.Fatalf("first connection: %+v", rf.FirstConnection)
	}
}
