package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// orgFullLaunchers is a launcher store whose organization is at its cap of
// launchers (the store's count with the insert, #1539).
type orgFullLaunchers struct{ *fakeLaunchers }

func (orgFullLaunchers) AddLauncher(_ context.Context, l launcher.Launcher) error {
	return &orglimits.FullError{Org: orglimits.OrgOf(l.Repo), Kind: orglimits.Launchers, Cap: 50}
}

// orgFullKeys is a key database whose organization is at its cap of agent
// keys.
type orgFullKeys struct{ *sharedKeys }

func (orgFullKeys) Insert(_ context.Context, t agenttoken.Issued, _ time.Time) error {
	return &orglimits.FullError{Org: orglimits.OrgOf(t.Repo), Kind: orglimits.Keys, Cap: 300}
}

// #1539: adding a launcher through the API past the organization's cap is
// refused in the design's words, naming the organization; nothing is
// saved.
func TestLauncherAddOrgCap(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	app.Launch.Store = orgFullLaunchers{db}
	add := `{"repo":"acme/app","kind":"pasted","role":"builder","url":"` + fakeURL + `","secret":"t"}`
	code, body := call(t, "POST", u, sharedToken, add)
	want := "acme already has 50 launchers, the most this server allows. Remove launchers you no longer use on Agents › Connections, then try again."
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, want) {
		t.Fatalf("at the cap: %d %s", code, body)
	}
	if len(db.saved) != 0 {
		t.Fatalf("saved %d", len(db.saved))
	}
}

// #1539: making an access key on the Agents page past the organization's
// cap is refused in the design's words, and no key is shown.
func TestAccessKeyOrgCap(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	if err := app.Issued.UseBackend(context.Background(), orgFullKeys{&sharedKeys{rows: map[string]agenttoken.Issued{}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	code, body := tokenForm(t, http.DefaultClient, site+"/connect/tokens", "", url.Values{"repo": {"acme/app"}})
	want := "acme already has 300 agent keys, the most this server allows. Cancel keys you no longer use on Agents, then try again."
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, want) {
		t.Fatalf("at the cap: %d %s", code, body)
	}
	if strings.Contains(body, agenttoken.Prefix) {
		t.Fatal("a key was shown")
	}
}
