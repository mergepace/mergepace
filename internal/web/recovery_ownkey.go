package web

import (
	"context"
	"errors"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/model"
	"github.com/mergepace/mergepace/internal/store"
)

// OwnModelKeys is the RecoveryAsker for an organization's own model keys
// (docs/design/recovery/README.md, "Your own keys"; #264): the
// connections saved on Add a model key (team_modelkey.go). Each Ask reads
// the connection fresh, only among the repository's own organization's,
// opens its sealed key for that one call and drops it. The key is never
// logged, returned or put in an error; anything missing or unreadable is
// an error, so recovery uses the rules (fail closed).
type OwnModelKeys struct {
	s *Server
	// Adapter finds the model adapter by name; nil: model.Registry.
	Adapter func(name string) (model.Model, bool)
}

// OwnModelKeys is the asker for organizations' own model keys on s.
func (s *Server) OwnModelKeys() *OwnModelKeys { return &OwnModelKeys{s: s} }

// Errors Ask gives, in plain words with no secret or address in them.
var (
	errOwnKeyNoStore = errors.New("model keys need the database and MERGEPACE_TOKEN_KEY; set them and restart Mergepace")
	errOwnKeyGone    = errors.New("the model key chosen on Rules isn't saved any more, or couldn't be read just now; add one again on Rules, or pick another helper")
	errOwnKeyOpen    = errors.New("the saved model key can't be opened; remove it and add it again on Rules")
)

func (m *OwnModelKeys) adapter(name string) (model.Model, bool) {
	if m.Adapter != nil {
		return m.Adapter(name)
	}
	return model.Registry.Lookup(name)
}

// Ask asks repo's organization's model connection conn.
func (m *OwnModelKeys) Ask(ctx context.Context, repo, conn, system, user string) (string, error) {
	s := m.s
	db := s.connectionStore()
	if db == nil || s.Launch.Sealer == nil {
		return "", errOwnKeyNoStore
	}
	var c store.Connection
	var ad model.Model
	// Only among the repository's own organization's keys, from the owner
	// kept for its levels (no code host read): a connection of another
	// organization, or one that is gone, is never asked.
	for _, x := range s.repoModelKeys(ctx, repo) {
		if x.ID != conn {
			continue
		}
		if a, ok := m.adapter(x.Integration); ok {
			c, ad = x, a
		}
	}
	if ad == nil {
		return "", errOwnKeyGone
	}
	secrets, err := openSecrets(ctx, s.Launch.Sealer, c)
	key := strings.TrimSpace(secrets["key"])
	if err != nil || key == "" {
		return "", errOwnKeyOpen
	}
	cfg := model.Config{URL: c.Options["url"], Model: c.Options["model"], Key: key}
	if err := model.Check(cfg, modelDefaultURL(ad)); err != nil {
		return "", errOwnKeyOpen
	}
	ans, err := ad.Ask(integration.WithCaller(ctx, "recovery"), cfg, system, user)
	if err != nil {
		// The adapter keeps the key out of its errors; hide it again in
		// case a service quoted it back.
		return "", errors.New(hideSecrets(err.Error(), map[string]string{"key": key}))
	}
	return ans.Text, nil
}

// Name is what people see it called.
func (m *OwnModelKeys) Name(string) string { return "your model key" }
