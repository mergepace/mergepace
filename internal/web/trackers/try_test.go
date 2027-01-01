package trackers

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route/sources/connected"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// tool is a made-up tracker that remembers which keys it was sent.
type tool struct {
	places []taskhelp.Place
	err    error
	sent   []string
}

func (*tool) Name() string { return "tool" }
func (*tool) Spec() integration.Spec {
	return integration.Spec{Name: "tool", Title: "Tool",
		Options: []integration.Option{{Key: "url", Label: "Site", Kind: integration.OptionURL, Default: "https://tool.example"}, {Key: "team", Label: "Team", Kind: integration.OptionText}},
		Secrets: []integration.SecretSpec{{Key: "key", Label: "API key"}}}
}
func (*tool) Form() connected.Form { return connected.Form{Place: "team", Lists: true} }
func (t *tool) Places(_ context.Context, c integration.Connection) ([]taskhelp.Place, error) {
	t.sent = append(t.sent, c.Secrets["key"])
	return t.places, t.err
}
func (t *tool) Try(_ context.Context, c integration.Connection) (connected.Found, error) {
	t.sent = append(t.sent, c.Secrets["key"])
	return connected.Found{Tool: "Tool", Tasks: 2}, t.err
}
func (*tool) Test(context.Context, integration.Connection) (string, error) { return "", nil }

func TestTry(t *testing.T) {
	t.Parallel()
	web := []taskhelp.Place{{Key: "WEB"}}
	saved := integration.Kept{Options: map[string]string{"url": "https://tool.example"}, Secrets: map[string]string{"key": "old"}}
	for _, c := range []struct {
		name           string
		look           bool
		url, team, key string
		was            integration.Kept
		places         []taskhelp.Place
		err            error
		want           Tried
		sent           string
	}{
		{name: "nothing to look with", look: true, team: "WEB"},
		{name: "a key alone lists the teams", look: true, key: "k", places: web, want: Tried{OK: true, Message: "Pick the team.", Places: web}, sent: "[k]"},
		{name: "a key that sees none", look: true, key: "k", want: Tried{Message: "It can't see any team. Give it access in Tool, or paste another one."}, sent: "[k]"},
		{name: "a wrong key", look: true, key: "k", err: errors.New("no such key"), want: Tried{Message: "No such key."}, sent: "[k]"},
		{name: "a team picked", look: true, team: "WEB", key: "k", places: web, want: Tried{OK: true, Message: "Read 2 open tasks from Tool.", Tasks: 2, Places: web}, sent: "[k k]"},
		{name: "the saved key", team: "WEB", was: saved, want: Tried{OK: true, Message: "Read 2 open tasks from Tool.", Tasks: 2}, sent: "[old]"},
		{name: "a new key wins", team: "WEB", key: "k", was: saved, want: Tried{OK: true, Message: "Read 2 open tasks from Tool.", Tasks: 2}, sent: "[k]"},
		{name: "the same address, written another way", url: "https://Tool.example/", team: "WEB", was: saved, want: Tried{OK: true, Message: "Read 2 open tasks from Tool.", Tasks: 2}, sent: "[old]"},
		{name: "never to a new address", url: "https://other.example", team: "WEB", was: saved,
			want: Tried{Message: "The site changed, so paste the API key too: a saved one is never sent to a new address."}},
		{name: "a saved key that can't be opened", team: "WEB", was: integration.Kept{Options: saved.Options}, want: Tried{Message: "Paste the API key."}},
	} {
		tr := &tool{places: c.places, err: c.err}
		typed := Typed{Options: map[string]string{"url": c.url, "team": c.team}, Secrets: map[string]string{}, Look: c.look}
		if c.key != "" {
			typed.Secrets["key"] = c.key
		}
		got := Try(context.Background(), tr, typed, c.was)
		if sent := fmt.Sprint(tr.sent); !reflect.DeepEqual(got, c.want) || sent != c.sent && !(c.sent == "" && sent == "[]") {
			t.Errorf("%s: %+v, sent %s; want %+v, %s", c.name, got, sent, c.want, c.sent)
		}
	}
}

func TestChoices(t *testing.T) {
	t.Parallel()
	web := []taskhelp.Place{{Key: "WEB", Name: "Website"}}
	for now, want := range map[string][]Choice{
		"":     {{Text: "Pick one", Picked: true}, {Value: "WEB", Text: "Website (WEB)"}},
		" web": {{Value: "WEB", Text: "Website (WEB)", Picked: true}},
		"OPS":  {{Value: "OPS", Text: "OPS (this key can't see it)", Picked: true}, {Value: "WEB", Text: "Website (WEB)"}},
	} {
		if got := Choices(web, now); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v", now, got)
		}
	}
	if Choices(nil, "WEB") != nil || Choices(make([]taskhelp.Place, 100), "WEB") != nil {
		t.Error("nothing to list, or too much, is still listed")
	}
}
