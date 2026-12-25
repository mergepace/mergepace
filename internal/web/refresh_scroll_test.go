package web

import (
	"os"
	"strings"
	"testing"
)

// The refresh measures where the page is once, when it is asked for; back()
// then accounts for a scroll made before the redraw. A second measurement
// right before the swap counted that scroll twice and undid it (#1202).
// TestRefreshKeepsStateBrowser checks it in a real browser; this holds the
// cause where a browser doesn't run.
func TestRefreshMeasuresScrollOnlyOnce(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), `window.addEventListener("htmx:beforeSwap"`) {
		t.Error("app.js measures the scroll again in a window htmx:beforeSwap listener: a scroll during a refresh is counted twice and undone")
	}
}
