package trackers

import (
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route/sources/connected"
	"github.com/mergepace/mergepace/internal/store"
)

var spec = integration.Spec{Name: "acmetrack", Title: "AcmeTrack",
	Options: []integration.Option{{Key: "team", Label: "Team"}, {Key: "label", Label: "Label", Default: "agent-ready"}},
	Secrets: []integration.SecretSpec{{Key: "key", Label: "API key"}}}

func TestStatus(t *testing.T) {
	t.Parallel()
	set := map[string]store.SecretSet{"key": {}}
	since, at := time.Unix(100, 0), time.Unix(200, 0)
	for _, c := range []struct {
		name  string
		set   map[string]store.SecretSet
		state *connected.State
		want  string
		bad   bool
	}{
		{"no key", nil, nil, "Its API key is missing, so its tasks can't be read. Paste it under Settings.", true},
		{"not read yet", set, nil, "Connected. Its tasks are read the next time an agent asks for work.", false},
		{"one", set, &connected.State{At: at, Tasks: 1}, "Connected. 1 open task, read t200.", false},
		{"many", set, &connected.State{At: at, Tasks: 7}, "Connected. 7 open tasks, read t200.", false},
		{"failing", set, &connected.State{At: at, Since: since, Problem: "it answered 500"}, "Its tasks wait since t100: It answered 500. Tasks from other places go on.", true},
	} {
		rows := Rows(Page{Repo: "acme/app", Kinds: []integration.Spec{spec}, Connections: []store.Connection{{Integration: "other"}, {Integration: "acmetrack", SecretsSet: c.set}},
			State: func(string) (connected.State, bool) {
				if c.state == nil {
					return connected.State{}, false
				}
				return *c.state, true
			},
			Fields: func(integration.Spec, *store.Connection) any { return nil },
			When:   func(at time.Time) string { return "t" + map[int64]string{100: "100", 200: "200"}[at.Unix()] }})
		if len(rows) != 1 || rows[0].Status != c.want || rows[0].Bad != c.bad || !slices.Equal(On(rows), []string{"AcmeTrack"}) {
			t.Errorf("%s: %+v, want %q", c.name, rows, c.want)
		}
	}
}

func TestMissing(t *testing.T) {
	t.Parallel()
	key := map[string]string{"key": "k"}
	for _, c := range []struct {
		connected     bool
		opts, secrets map[string]string
		want          string
	}{
		{false, nil, key, "Team"},
		{false, map[string]string{"team": "WEB"}, nil, "API key"},
		{true, map[string]string{"team": "WEB"}, nil, ""},
		{false, map[string]string{"team": "WEB"}, key, ""},
	} {
		if got := Missing(spec, c.connected, c.opts, c.secrets); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}
