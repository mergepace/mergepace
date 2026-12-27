package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/model"
	_ "github.com/mergepace/mergepace/internal/model/anthropic"    // listed on the page
	_ "github.com/mergepace/mergepace/internal/model/groq"         // listed on the page
	_ "github.com/mergepace/mergepace/internal/model/openai"       // listed on the page
	_ "github.com/mergepace/mergepace/internal/model/openaicompat" // listed on the page
)

// fakeModel is the model adapter these tests use: a key with "refused" in
// it is turned away, any other works. It never calls out.
type fakeModel struct{}

const fakeModelName = "fakemodel"

func init() { model.Registry.Register(fakeModel{}) }

func (fakeModel) Name() string { return fakeModelName }
func (fakeModel) Spec() integration.Spec {
	return integration.Spec{Name: fakeModelName, Title: "Fake provider", Tagline: "for tests", Area: integration.AreaModel,
		Options: []integration.Option{{Key: "url", Label: "API address", Kind: integration.OptionURL, Default: "https://models.example.test"},
			{Key: "model", Label: "Model", Kind: integration.OptionText}},
		Secrets: []integration.SecretSpec{{Key: "key", Label: "API key"}}}
}
func (fakeModel) Ask(context.Context, model.Config, string, string) (model.Answer, error) {
	return model.Answer{Text: "{}"}, nil
}
func (fakeModel) Test(_ context.Context, cfg model.Config) error {
	if strings.Contains(cfg.Key, "refused") {
		// A provider's error may quote what it was sent: it must not
		// reach the page.
		return errors.New("the service answered 401 for " + cfg.Key)
	}
	return nil
}

// fakeModelTwo is a second provider, so a workspace can hold two keys.
type fakeModelTwo struct{ fakeModel }

const fakeModelTwoName = "fakemodel2"

func init() { model.Registry.Register(fakeModelTwo{}) }

func (fakeModelTwo) Name() string { return fakeModelTwoName }
func (f fakeModelTwo) Spec() integration.Spec {
	sp := f.fakeModel.Spec()
	sp.Name, sp.Title = fakeModelTwoName, "Second fake provider"
	return sp
}

const modelKeyForm = "/w/acme/model-key"

func modelKeySite(t *testing.T) (*levelPageSite, *fakeConnections) {
	t.Helper()
	o := newLevelPageSite(t)
	db := &fakeConnections{}
	o.app.Connections = db
	sealer, err := secret.NewSealer("model key test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	o.app.Launch.Sealer = sealer
	o.app.Recovery.Models = o.app.OwnModelKeys()
	return o, db
}

// An admin adds a key: one test call, then it is saved sealed, shown as
// "Key ending …abcd" only, offered as a helper on Rules and never sent
// back by any page.
func TestModelKeyAddAndShow(t *testing.T) {
	t.Parallel()
	o, db := modelKeySite(t)
	code, page := o.get(modelKeyForm)
	wantIn(t, "form", page, "Add a model key", "Fake provider", `type="password"`, "No key yet")
	const key = "sk-secret-value-wxyz"
	code, page = o.post(modelKeyForm, form("provider", fakeModelName, "model", "small-1", "key", key))
	if code != http.StatusOK {
		t.Fatalf("add: %d\n%s", code, page)
	}
	wantIn(t, "added", page, "Saved. The test call worked.", "Key ending …wxyz", "small-1")
	wantNotIn(t, "added", page, key)
	conn := db.only(t)
	if conn.Level != "org" || conn.Options["model"] != "small-1" || conn.Options[modelKeyEndOption] != "wxyz" {
		t.Errorf("saved %+v", conn)
	}
	if strings.Contains(string(conn.SealedSecret), key) || len(conn.SealedSecret) == 0 {
		t.Errorf("the key isn't sealed: %q", conn.SealedSecret)
	}
	plain, err := o.app.Launch.Sealer.Open(conn.ID, conn.SealedSecret)
	if err != nil || !strings.Contains(plain, key) {
		t.Errorf("the sealed key can't be opened for its own connection: %v", err)
	}
	_, page = o.get(modelKeyForm)
	wantIn(t, "again", page, "Key ending …wxyz")
	wantNotIn(t, "again", page, key)
	// The AI helper now offers it, and saves the choice.
	_, page = o.get("/w/acme/defaults?open=helper")
	wantIn(t, "rules", page, "Your own model key: small-1", "Key ending …wxyz")
	wantNotIn(t, "rules", page, key)
	page = o.pickDefault("/w/acme", "helper", "recovery.helper", "model:"+conn.ID, "0")
	if saves := o.fl.savesMade(); len(saves) != 1 || saves[0].changes[0].Value != "model:"+conn.ID {
		t.Errorf("choose it: %+v\n%s", saves, page)
	}
	// A second key for the provider says to remove the first.
	if code, page := o.post(modelKeyForm, form("provider", fakeModelName, "model", "small-2", "key", "another-key-1234")); code != http.StatusConflict || !strings.Contains(page, modelKeyTaken) {
		t.Errorf("second key: %d\n%s", code, page)
	}
	// Remove it.
	if code, page := o.post(modelKeyForm, form("action", "remove", "id", conn.ID)); code != http.StatusOK || !strings.Contains(page, "Removed.") {
		t.Errorf("remove: %d\n%s", code, page)
	}
	if n := len(db.rows); n != 0 {
		t.Errorf("%d connections left", n)
	}
}

// A refused key, a missing field, an address that isn't public and a
// person who isn't an admin save nothing; the key is never in the answer.
func TestModelKeyRefused(t *testing.T) {
	t.Parallel()
	o, db := modelKeySite(t)
	const bad = "sk-refused-key-9999"
	code, page := o.post(modelKeyForm, form("provider", fakeModelName, "model", "small-1", "key", bad))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("refused key: %d\n%s", code, page)
	}
	wantIn(t, "refused", page, modelKeyRefused)
	wantNotIn(t, "refused", page, bad)
	for name, f := range map[string][]string{
		"no model":    {"provider", fakeModelName, "key", "sk-fine-1234"},
		"no key":      {"provider", fakeModelName, "model", "m"},
		"no provider": {"provider", "nosuch", "model", "m", "key", "sk-fine-1234"},
		"private url": {"provider", fakeModelName, "model", "m", "key", "sk-fine-1234", "url", "http://127.0.0.1:9/v1"},
	} {
		if code, page := o.post(modelKeyForm, form(f...)); code != http.StatusUnprocessableEntity || !strings.Contains(page, "Nothing was saved") {
			t.Errorf("%s: %d\n%s", name, code, page)
		}
	}
	o.role(acmeMember, http.StatusOK)
	if code, _ := o.post(modelKeyForm, form("provider", fakeModelName, "model", "m", "key", "sk-fine-1234")); code != http.StatusForbidden {
		t.Errorf("a member: %d, want 403", code)
	}
	if len(db.rows) != 0 {
		t.Errorf("%d connections saved, want none", len(db.rows))
	}
}

// Without the sealing key nothing is saved, and the page says so.
func TestModelKeyNoSealer(t *testing.T) {
	t.Parallel()
	o, db := modelKeySite(t)
	o.app.Launch.Sealer = nil
	code, page := o.post(modelKeyForm, form("provider", fakeModelName, "model", "m", "key", "sk-fine-1234"))
	if code != http.StatusForbidden || !strings.Contains(page, modelKeyNoSealer) || len(db.rows) != 0 {
		t.Errorf("%d, %d saved\n%s", code, len(db.rows), page)
	}
}

// The list is made from the registry: the named providers first, in their
// own order, and the generic one last, with its address asked in plain
// sight (not folded away) and marked required for it only.
func TestModelKeyProvidersByNameAndOtherAsksAnAddress(t *testing.T) {
	t.Parallel()
	o, db := modelKeySite(t)
	_, page := o.get(modelKeyForm)
	last := -1
	for _, title := range []string{">Anthropic<", ">OpenAI<", ">Groq<", ">Other (chat-completions API)<"} {
		i := strings.Index(page, title)
		if i < 0 || i < last {
			t.Fatalf("%s missing or out of order in the provider list\n%s", title, page)
		}
		last = i
	}
	wantIn(t, "address", page, `id="mk-url"`, "required for “Other (chat-completions API)”")
	wantNotIn(t, "address", page, "<details", "only if your provider isn")
	// "Other" with no address saves nothing and says what to do; no call is made.
	code, page := o.post(modelKeyForm, form("provider", "openai_compatible", "model", "m", "key", "sk-fine-1234"))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("no address: %d\n%s", code, page)
	}
	wantIn(t, "no address", page, "Nothing was saved", "address")
	if len(db.rows) != 0 {
		t.Errorf("%d connections saved, want none", len(db.rows))
	}
}

// Two providers' keys can be saved at once, and either is offered for the
// AI helper.
func TestModelKeyTwoProvidersAtOnce(t *testing.T) {
	t.Parallel()
	o, db := modelKeySite(t)
	for _, p := range []string{fakeModelName, fakeModelTwoName} {
		if code, page := o.post(modelKeyForm, form("provider", p, "model", "m-"+p, "key", "sk-key-for-"+p)); code != http.StatusOK {
			t.Fatalf("%s: %d\n%s", p, code, page)
		}
	}
	if n := len(db.rows); n != 2 {
		t.Fatalf("%d connections, want 2", n)
	}
	_, page := o.get("/w/acme/defaults?open=helper")
	wantIn(t, "rules", page, "Your own model key: m-"+fakeModelName, "Your own model key: m-"+fakeModelTwoName)
}
