package web

import (
	"net/http/httptest"
	"testing"

	"github.com/mergepace/mergepace/internal/groupconnect"
)

// Leaving is never as loud as connecting: Disconnect and Sign out are plain
// links, and who is signed in stands next to Sign out.
func TestConnectGroupKeepsLeavingQuiet(t *testing.T) {
	t.Parallel()
	_, _, app := signinAppWith(t, fakeOAuth(t), nil)
	w := httptest.NewRecorder()
	renderPlain(app, w, "connectgroup", 200, struct {
		uiMsg
		groupconnect.View
	}{View: groupconnect.View{Host: "Codehost", Action: "/x", Login: "ana", Groups: []groupconnect.Row{{Path: "acme", ID: "1", Repos: 1, By: "ana"}}}})
	wantIn(t, "connect a group", w.Body.String(),
		`<button type="submit" class="link" aria-label="Disconnect acme">Disconnect</button>`,
		`Signed in to Codehost as ana <button type="submit" class="link">Sign out</button>`,
		`<span class="connected">Connected</span> by ana`)
}
