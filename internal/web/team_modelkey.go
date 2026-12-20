package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/model"
	"github.com/mergepace/mergepace/internal/store"
)

// Add a model key (docs/design/recovery/README.md, "Your own keys"; #141):
// an organization's admin gives a provider, a model and a key; Mergepace
// makes one tiny test call and saves the key only when it worked. The key
// is sealed with the organization's own key, shown afterwards as "Key
// ending …abcd" only, and never returned, logged or put in an error.
// It is kept as a connection at the organization's level (area model), so
// it is the same row every other integration has.

const (
	modelKeyFormMax = 8 << 10
	// modelKeyMax is the longest key taken: no provider's key is longer.
	modelKeyMax = 1024
	// modelKeyTestWait bounds the one test call made on save.
	modelKeyTestWait = 30 * time.Second
	modelKeyNoSign   = "Model keys are added by an admin of the organization, signed in with GitHub. Sign-in with GitHub is off on this server, so ask whoever runs it to turn it on."
	modelKeyNoDB     = "Model keys are kept in the database. Set DATABASE_URL and restart Mergepace."
	modelKeyNoSealer = "Model keys are sealed with MERGEPACE_TOKEN_KEY. Set it and restart Mergepace."
	modelKeyRefused  = "Nothing was saved. The key was refused. Copy it again from your provider's page."
	modelKeyTaken    = "This organization already has a key for that provider. Remove it first, then add the new one."
	modelKeyCantDo   = "Nothing was saved. Try again in a minute."
)

// modelAdapter is the model adapter by name.
func modelAdapter(name string) (model.Model, bool) { return model.Registry.Lookup(name) }

// modelKeyView is the page.
type modelKeyView struct {
	Owner string
	Post  string
	Back  string // Rules, where the helper is chosen
	// Providers are the model adapters this server has.
	Providers []modelKeyProvider
	// Keys are the keys saved, shown by their last four characters.
	Keys []modelKeyRow
	// CanEdit: an admin, with the database and the sealing key at hand.
	CanEdit bool
	Note    string
	// Problem is why nothing was saved; Saved says what was.
	Problem, Saved string
	// Provider, Model and URL are what was typed (never the key).
	Provider, Model, URL string
}

type modelKeyProvider struct {
	Name, Title, Tagline string
	// NeedsURL: the provider has no address of its own to default to.
	NeedsURL bool
	On       bool
}

type modelKeyRow struct {
	ID, Provider, Model, Ending string
}

// modelDefaultURL is the adapter's own address, from its Spec ("" when it
// has none and a person gives one).
func modelDefaultURL(m model.Model) string {
	for _, o := range m.Spec().Options {
		if o.Key == "url" {
			return o.Default
		}
	}
	return ""
}

// modelKeyRoutes registers the page (called from the server's routes).
func (s *Server) modelKeyRoutes(mux *http.ServeMux) {
	mux.Handle("GET /o/{owner}/model-key", s.orgUI(s.modelKeyShow))
	mux.Handle("POST /o/{owner}/model-key", s.settingsUI(s.modelKeySave))
}

// modelKeyCall is the organization's level and whether the person may
// change it, read fresh.
func (s *Server) modelKeyCall(w http.ResponseWriter, r *http.Request) (*levelCall, levelEdit, bool) {
	ctx := r.Context()
	owner := s.ownerSeen(r, r.PathValue("owner"))
	if owner == "" {
		s.notFound(w, r)
		return nil, levelEdit{}, false
	}
	c, _, missing := s.readLevelOf(ctx, r, levelSpot{owner: owner})
	if missing || c == nil {
		s.notFound(w, r)
		return nil, levelEdit{}, false
	}
	return c, s.canEditLevel(ctx, r, c.target, true), true
}

func (s *Server) modelKeyViewFor(ctx context.Context, c *levelCall, ed levelEdit) *modelKeyView {
	v := &modelKeyView{Owner: c.target.Owner, Post: modelKeyPage(c.target.Owner), Back: "/o/" + c.target.Owner + "/rules#row-recovery-helper"}
	for _, name := range model.Registry.Names() {
		if m, ok := modelAdapter(name); ok {
			sp := m.Spec()
			v.Providers = append(v.Providers, modelKeyProvider{Name: name, Title: sp.Title, Tagline: sp.Tagline, NeedsURL: modelDefaultURL(m) == ""})
		}
	}
	for _, conn := range s.orgModelKeys(ctx, c) {
		title := conn.Integration
		if m, ok := modelAdapter(conn.Integration); ok {
			title = m.Spec().Title
		}
		v.Keys = append(v.Keys, modelKeyRow{ID: conn.ID, Provider: title, Model: conn.Options["model"], Ending: modelKeyEnding(conn)})
	}
	switch {
	case !ed.OK:
		v.Note = ed.Why
		if v.Note == "" {
			v.Note = "Only the admins of " + c.target.Owner + " can add a model key."
		}
	case s.Auth == nil:
		v.Note = modelKeyNoSign
	case s.connectionStore() == nil:
		v.Note = modelKeyNoDB
	case s.Launch.Sealer == nil:
		v.Note = modelKeyNoSealer
	default:
		v.CanEdit = true
	}
	if len(v.Providers) > 0 {
		v.Provider = v.Providers[0].Name
	}
	return v
}

func (s *Server) modelKeyRender(w http.ResponseWriter, r *http.Request, code int, v *modelKeyView) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	s.render(w, "team_modelkey", "layout.html", s.page(r, pageData{Title: "Add a model key", ModelKey: v}))
}

// modelKeyShow is GET: the saved keys and the form. It reads saved data
// only, so it shows at once.
func (s *Server) modelKeyShow(w http.ResponseWriter, r *http.Request) {
	c, ed, ok := s.modelKeyCall(w, r)
	if !ok {
		return
	}
	s.modelKeyRender(w, r, http.StatusOK, s.modelKeyViewFor(r.Context(), c, ed))
}

// modelKeySave is POST: add (action=add, the default) or remove
// (action=remove, with id). Admin access is checked again here, fresh.
func (s *Server) modelKeySave(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, modelKeyFormMax)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	c, ed, ok := s.modelKeyCall(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	v := s.modelKeyViewFor(ctx, c, ed)
	v.Provider, v.Model, v.URL = strings.TrimSpace(r.PostFormValue("provider")), strings.TrimSpace(r.PostFormValue("model")), strings.TrimSpace(r.PostFormValue("url"))
	refuse := func(code int, msg string) {
		v.Problem = msg
		s.modelKeyRender(w, r, code, v)
	}
	if !v.CanEdit {
		refuse(http.StatusForbidden, "Nothing was saved. "+v.Note)
		return
	}
	db := s.connectionStore()
	levelID := store.OrgKey(c.orgHost, c.orgOwnerID)
	if c.orgHost == "" || c.orgOwnerID == "" {
		refuse(http.StatusServiceUnavailable, modelKeyCantDo)
		return
	}
	if r.PostFormValue("action") == "remove" {
		id := r.PostFormValue("id")
		for _, k := range s.orgModelKeys(ctx, c) {
			if k.ID != id {
				continue
			}
			if _, _, err := db.DeleteConnection(ctx, string(levels.Org), levelID, k.Integration, false); err != nil {
				s.Log.Warn("model key: remove", "owner", c.target.Owner)
				refuse(http.StatusServiceUnavailable, "Nothing was removed. Try again in a minute.")
				return
			}
			s.Log.Info("model key removed", "owner", c.target.Owner, "by", s.user(r))
			v = s.modelKeyViewFor(ctx, c, ed)
			v.Saved = "Removed. Anything that used it now uses rules only."
			s.modelKeyRender(w, r, http.StatusOK, v)
			return
		}
		refuse(http.StatusNotFound, "Nothing was removed: that key isn't here any more.")
		return
	}
	m, known := modelAdapter(v.Provider)
	key := strings.TrimSpace(r.PostFormValue("key"))
	switch {
	case !known:
		refuse(http.StatusUnprocessableEntity, "Nothing was saved. Pick one of the providers.")
		return
	case utf8.RuneCountInString(key) > modelKeyMax || len(v.Model) > 200 || len(v.URL) > 500:
		refuse(http.StatusUnprocessableEntity, "Nothing was saved. The key, the model or the address is too long. Paste it again.")
		return
	}
	cfg := model.Config{URL: v.URL, Model: v.Model, Key: key}
	if err := model.Check(cfg, modelDefaultURL(m)); err != nil {
		refuse(http.StatusUnprocessableEntity, "Nothing was saved. "+err.Error())
		return
	}
	if v.URL != "" {
		if err := integration.CheckPublicURL(v.URL); err != nil {
			refuse(http.StatusUnprocessableEntity, "Nothing was saved. "+err.Error())
			return
		}
	}
	// One tiny call, before anything is kept.
	tctx, cancel := context.WithTimeout(ctx, modelKeyTestWait)
	defer cancel()
	if err := m.Test(integration.WithCaller(tctx, "page"), cfg); err != nil {
		msg := hideSecrets(err.Error(), map[string]string{"key": key})
		refuse(http.StatusUnprocessableEntity, modelKeyFailure(msg))
		return
	}
	id := newConnectionID()
	sealed, err := c.sealOrgKey(ctx, s, id, key)
	if err != nil {
		s.Log.Warn("model key: seal", "owner", c.target.Owner)
		refuse(http.StatusServiceUnavailable, modelKeyCantDo)
		return
	}
	now := s.Now().UTC()
	opts := map[string]string{"model": v.Model, modelKeyEndOption: keyEnd(key)}
	if v.URL != "" {
		opts["url"] = v.URL
	}
	by := s.user(r)
	conn := store.Connection{ID: id, Level: string(levels.Org), LevelID: levelID, Integration: v.Provider, Options: opts,
		Audience: store.ConnectionAudienceAdmins, SealedSecret: sealed, SecretsSet: map[string]store.SecretSet{"key": {At: now, By: by}},
		AddedBy: by, At: now, ChangedBy: by, Changed: now}
	switch err := db.AddConnection(ctx, conn); {
	case errors.Is(err, store.ErrConnectionTaken):
		refuse(http.StatusConflict, modelKeyTaken)
		return
	case err != nil:
		s.Log.Warn("model key: save", "owner", c.target.Owner)
		refuse(http.StatusServiceUnavailable, modelKeyCantDo)
		return
	}
	s.Log.Info("model key added", "owner", c.target.Owner, "by", by, "provider", v.Provider)
	v = s.modelKeyViewFor(ctx, c, ed)
	v.Saved = "Saved. The test call worked."
	s.modelKeyRender(w, r, http.StatusOK, v)
}

// modelKeyFailure is what a failed test says, in plain words and what to
// do next. A refused key says to copy it again.
func modelKeyFailure(msg string) string {
	low := strings.ToLower(msg)
	if strings.Contains(low, "401") || strings.Contains(low, "403") || strings.Contains(low, "refused") || strings.Contains(low, "unauthor") {
		return modelKeyRefused
	}
	if strings.TrimSpace(msg) == "" {
		return "Nothing was saved. The provider didn't answer. Check the address and the model's name, then try again."
	}
	return "Nothing was saved. " + msg
}

// keyEnd is the last four characters of key, the only part ever kept in
// the clear.
func keyEnd(key string) string {
	r := []rune(key)
	return string(r[max(0, len(r)-4):])
}

// sealOrgKey seals key as the connection's "key" secret, with the
// organization's own key.
func (c *levelCall) sealOrgKey(ctx context.Context, s *Server, id, key string) ([]byte, error) {
	b, _ := json.Marshal(map[string]string{"key": key})
	return s.Launch.Sealer.SealOrg(ctx, c.target.Owner, id, string(b))
}
