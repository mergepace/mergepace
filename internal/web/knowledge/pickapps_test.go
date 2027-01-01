package knowledge

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// testPlace is a place whose apps are connected as connected says; it has
// no way to list (Pages nil), so a list that asks the app would panic.
func testPlace(connected bool, connect bool) PagePlace {
	return PagePlace{Offered: func(sources.DocSource) bool { return connected }, Here: "this workspace",
		Ask: func(in, find string, plain bool) string {
			if plain {
				return "/page?in=" + url.QueryEscape(in)
			}
			return "/list?in=" + url.QueryEscape(in) + "&find=" + url.QueryEscape(find)
		},
		Connect: func(label, name string) *ui.Action {
			if !connect {
				return nil
			}
			return &ui.Action{Label: label, Href: "/connect/" + name}
		}}
}

// The list is asked for behind the panel, never by it; an app that isn't
// connected offers Connect to whoever may connect it and asks again on
// coming back; what is ticked stays.
func TestListPages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ticked := []PickRow{{Value: "page confluence ENG:7", On: true}}
	l := ListPages(ctx, testPlace(true, true), url.Values{PickFind: {"run"}}, nil, "confluence", false, ticked)
	if l.Wait != "/list?in=app%3Aconfluence&find=run" || l.Plain == "" || !strings.HasPrefix(l.Say, "Reading the pages of Confluence") || len(l.Rows) != 1 {
		t.Errorf("not read: %+v", l)
	}
	l = ListPages(ctx, testPlace(false, true), url.Values{}, nil, "notion", true, ticked)
	if l.Connect == nil || l.Connect.Href != "/connect/notion" || l.Again == "" || l.Say != "Notion isn't connected for this workspace. Connect it (it opens in a new tab), then come back here: the list reads again." || len(l.Rows) != 1 {
		t.Errorf("not connected: %+v", l)
	}
	if l = ListPages(ctx, testPlace(false, false), url.Values{}, nil, "notion", true, nil); l.Connect != nil || !strings.HasSuffix(l.Say, "Ask an admin of the workspace to connect it.") {
		t.Errorf("not connected, for a member: %+v", l)
	}
	if l = ListPages(ctx, testPlace(true, true), url.Values{}, nil, "nope", true, nil); !strings.Contains(l.Say, "Paste its link instead") {
		t.Errorf("an unknown app: %+v", l)
	}
}
