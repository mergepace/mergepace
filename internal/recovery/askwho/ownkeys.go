package askwho

import (
	"context"
	"errors"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/model"
)

// OwnKeys is the Asker for an organization's own model keys
// (docs/design/recovery/README.md, "Your own keys"; #264): the
// connections saved on Add a model key (team_modelkey.go). Each Ask reads
// the connection fresh, only among the repository's own organization's,
// opens its sealed key for that one call and drops it. The key is never
// logged, returned or put in an error; anything missing or unreadable is
// an error, so recovery uses the rules (fail closed).
type OwnKeys struct {
	Host Host
	// Adapter finds the model adapter by name; nil: model.Registry, as the
	// page that saves the keys does.
	Adapter func(name string) (model.Model, bool)
}

// Errors Ask gives, in plain words with no secret or address in them.
var (
	errOwnKeyNoStore = errors.New("model keys need the database and MERGEPACE_TOKEN_KEY; set them and restart Mergepace")
	errOwnKeyGone    = errors.New("the model key chosen isn't one of this organization's saved keys; add one under Agents › AI helper, or pick another helper")
	// errOwnKeyOwnerUnknown: neither the owner kept in memory nor the one
	// recorded from deliveries names the repository's organization.
	errOwnKeyOwnerUnknown = errors.New("Mergepace doesn't know this repository's organization yet; it asks your key next time")
	errOwnKeyOpen         = errors.New("the saved model key can't be opened; remove it and add it again under Agents › AI helper")
)

func (m *OwnKeys) adapter(name string) (model.Model, bool) {
	if m.Adapter != nil {
		return m.Adapter(name)
	}
	return model.Registry.Lookup(name)
}

// SameHost reports whether m and other ask for the same server (the
// wiring's check).
func (m *OwnKeys) SameHost(other *OwnKeys) bool {
	return m != nil && other != nil && m.Host == other.Host
}

// Ask asks repo's organization's model connection conn.
func (m *OwnKeys) Ask(ctx context.Context, repo, conn, system, user string) (string, error) {
	if !m.Host.CanOpenKeys() {
		return "", errOwnKeyNoStore
	}
	_, c, found := (Chooser{Host: m.Host}).repoModelKey(ctx, repo, conn)
	var ad model.Model
	if found == keyFound {
		ad, _ = m.adapter(c.Integration)
	}
	switch {
	case found == keyOwnerUnknown:
		return "", errOwnKeyOwnerUnknown
	case ad == nil:
		return "", errOwnKeyGone
	}
	secrets, err := m.Host.OpenSecrets(ctx, c)
	key := strings.TrimSpace(secrets["key"])
	if err != nil || key == "" {
		return "", errOwnKeyOpen
	}
	secrets["key (trimmed)"] = key
	cfg := model.Config{URL: c.Options["url"], Model: c.Options["model"], Key: key}
	if err := model.Check(cfg, DefaultURL(ad)); err != nil {
		return "", errOwnKeyOpen
	}
	ans, err := ad.Ask(integration.WithCaller(ctx, "recovery"), cfg, system, user)
	if err != nil {
		// The adapter keeps the key out of its errors; hide it again in
		// case a service quoted it back.
		return "", &hiddenError{msg: m.Host.HideSecrets(err.Error(), secrets), cause: err}
	}
	return ans.Text, nil
}

// Name is what people see it called.
func (m *OwnKeys) Name(string) string { return "your model key" }

// DefaultURL is the adapter's own address, from its Spec ("" when it has
// none and a person gives one).
func DefaultURL(m model.Model) string {
	for _, o := range m.Spec().Options {
		if o.Key == "url" {
			return o.Default
		}
	}
	return ""
}

// hiddenError is an adapter's error with its words cleaned of secrets. It
// still says what the call's answer was (errors.As finds the
// *integration.Error), without the cause's own text.
type hiddenError struct {
	msg   string
	cause error
}

func (e *hiddenError) Error() string { return e.msg }

// As gives out the cause's *integration.Error with its message cleaned.
func (e *hiddenError) As(target any) bool {
	t, ok := target.(**integration.Error)
	if !ok {
		return false
	}
	var ie *integration.Error
	if !errors.As(e.cause, &ie) {
		return false
	}
	*t = &integration.Error{Status: ie.Status, RateLimited: ie.RateLimited}
	return true
}
