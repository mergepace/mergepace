package web

// "Connect with Google" and its like on Settings › Workspace › Documents
// (#1256; docs/design/docsources, "Google Docs: a button first"): the
// press that sends an admin to the source's sign-in and chooser
// (internal/docsignin), the way back's save, through the workspace's
// integrations API so the checks are the same as for any connection, and
// what the row says. Nothing here reads another service.

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// docsSignInAct is the press that starts a sign-in.
const docsSignInAct = "docs-signin"

// docsSignInRoutes is the way back from the sources' sign-ins, when the
// server has any.
func docsSignInRoutes(s *Server, mux *http.ServeMux) {
	h := s.DocSignIns
	if h == nil || s.Auth == nil {
		return
	}
	h.Save = func(ctx context.Context, r *http.Request, p docsignin.Picked) docsignin.Outcome {
		return docsSignInSave(s, ctx, r, p)
	}
	h.Done = func(w http.ResponseWriter, r *http.Request, source, workspace string, o docsignin.Outcome) {
		if workspace == "" {
			text, _ := docsignin.Words(o, "it", "the button")
			http.Error(w, text, http.StatusBadRequest)
			return
		}
		q := url.Values{"signin": {string(o)}, "source": {source}}
		http.Redirect(w, r, orgPageOf(workspace, "")+"/"+workspaceTabPath(orgTabLinked)+"?"+q.Encode()+"#documents", http.StatusSeeOther)
	}
	mux.HandleFunc("GET "+docsignin.BackPath, h.Back)
}

// docsSignInStart is the press of Connect with Google (or Choose documents
// in Google) for spec: for a person who may change the workspace's
// settings, asked fresh (as its integrations API asks), it sends them to
// the sign-in; anyone else is refused, and nothing is sent.
func docsSignInStart(s *Server, w http.ResponseWriter, r *http.Request, c *levelCall, slug string, spec integration.Spec, show func(code int, res orgResult)) {
	edit := s.mayEditLevel(r.Context(), r, c.target)
	switch {
	case edit.Failed:
		show(http.StatusServiceUnavailable, orgResult{docs: &docsPosted{failed: edit.Why}})
		return
	case !edit.OK:
		show(http.StatusForbidden, orgResult{docs: &docsPosted{failed: docsOnlyAdmin}})
		return
	}
	if err := s.DocSignIns.Start(w, r, spec.Name, slug); err != nil {
		show(http.StatusBadRequest, orgResult{docs: &docsPosted{failed: "Nothing was changed. " + err.Error()}})
	}
}

// docsSignInSave saves what a way back brought (docsignin.Handler.Save):
// one call of the workspace's integrations API, which checks again that the
// person may change its connections.
func docsSignInSave(s *Server, ctx context.Context, r *http.Request, p docsignin.Picked) docsignin.Outcome {
	body := signedInBody{Entries: p.Entries, Tokens: p.Tokens.Encode(), Account: p.Account}
	ans := callWorkspaceIntegration(s, r.WithContext(ctx), p.Workspace, p.Source, http.MethodPut+" /signed-in", body, access.Connect, putSignedIn(s))
	switch {
	case ans.Code < 300:
		return docsignin.Saved
	case ans.Code == http.StatusForbidden || ans.Code == http.StatusNotFound:
		return docsignin.NotAllowed
	}
	return docsignin.Failed
}

// signedInBody is what putSignedIn takes: never sent over the network, only
// from docsSignInSave.
type signedInBody struct {
	Entries []string `json:"entries"`
	Tokens  string   `json:"tokens"`
	Account string   `json:"account"`
}

// putSignedIn keeps a sign-in's way back in c's connection to its
// integration: the entries picked added to its scope (each one checked;
// nothing saved is taken away), and the sign-in's tokens sealed, recorded
// as set by the person with the account they read with. It isn't routed:
// only docsSignInSave calls it, through the workspace's integrations API.
func putSignedIn(s *Server) func(w http.ResponseWriter, r *http.Request, c integrationCall) {
	return func(w http.ResponseWriter, r *http.Request, c integrationCall) { saveSignedIn(s, w, r, c) }
}

func saveSignedIn(s *Server, w http.ResponseWriter, r *http.Request, c integrationCall) {
	var body signedInBody
	if !readBody(w, r, &body) {
		return
	}
	si := c.spec.SignIn
	tok, ok := integration.DecodeSignedIn(body.Tokens)
	if si == nil || !ok || len(body.Entries) == 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Nothing to save.")
		return
	}
	ctx := r.Context()
	now := s.Now().UTC()
	old, found, err := c.db.LevelConnection(ctx, c.levelKind(), c.levelID, c.spec.Name)
	if err != nil {
		s.dbProblem(w, c, "read", err)
		return
	}
	// More to read widens it: for one in use, as any change of it does,
	// that needs a code host role (docs/design/access).
	if found && (old.InUse() || old.RevokedAt != nil) && !c.may(w, access.ChangeConnection) {
		return
	}
	scope := map[string]string{}
	if found {
		maps.Copy(scope, old.Scope)
	}
	scope[si.ScopeKey] = docsignin.Merge(scope[si.ScopeKey], body.Entries)
	if scope, err = c.spec.CheckScope(scope); err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	conn := old
	if !found {
		conn = store.Connection{ID: newConnectionID(), Level: c.levelKind(), LevelID: c.levelID, Integration: c.spec.Name, Repo: c.repo,
			Options: map[string]string{}, Audience: store.ConnectionAudienceAdmins, AddedBy: c.who, AddedByID: c.whoID, At: now}
	}
	conn.Scope, conn.ChangedBy, conn.Changed = scope, c.who, now
	kept := map[string]string{}
	set := map[string]store.SecretSet{}
	if found {
		got, err := openSecrets(ctx, c.sealer, old)
		switch {
		case err == nil:
			kept = got
			maps.Copy(set, old.SecretsSet)
		case !errors.Is(err, secret.ErrCantOpen):
			s.dbProblem(w, c, "open secrets", err)
			return
		}
	}
	sealed, fresh, err := sealSecrets(ctx, c, conn.ID, map[string]string{si.Secret: tok.Encode()}, kept, now)
	if err != nil {
		s.dbProblem(w, c, "seal", err)
		return
	}
	set[si.Secret] = store.SecretSet{At: fresh[si.Secret].At, By: docsignin.SignedBy(c.who, strings.TrimSpace(body.Account))}
	if !found {
		conn.SealedSecret, conn.SecretsSet = sealed, set
		if err := c.db.AddConnection(ctx, conn); err != nil {
			connectionAddProblem(s, w, c, err)
			return
		}
		s.integrationEvent(c, eventIntegrationAdded, "added by signing in; may serve "+servedWords(conn.MayServe))
		writeJSON(w, http.StatusCreated, viewConnection(c.spec, &conn))
		return
	}
	if ok, err := c.db.UpdateConnection(ctx, conn); err != nil || !ok {
		connectionMoved(s, w, c, err)
		return
	}
	if ok, err := c.setSecret(ctx, conn, sealed, set, now); err != nil || !ok {
		connectionMoved(s, w, c, err)
		return
	}
	conn.SealedSecret, conn.SecretsSet = sealed, set
	s.integrationEvent(c, eventIntegrationChanged, "signed in again; more picked to read")
	writeJSON(w, http.StatusOK, viewConnection(c.spec, &conn))
}

// connectionAddProblem answers an AddConnection that failed, as putIntegration does.
func connectionAddProblem(s *Server, w http.ResponseWriter, c integrationCall, err error) {
	switch {
	case errors.Is(err, store.ErrConnectionTaken):
		writeErr(w, http.StatusConflict, integrationsMoved)
	case errors.Is(err, store.ErrConnectionsFull):
		writeErr(w, http.StatusUnprocessableEntity, c.place()+" already has the most integrations it can have. Remove one first.")
	default:
		s.dbProblem(w, c, "add", err)
	}
}

// connectionMoved answers a save that found the connection changed
// meanwhile (err nil), or couldn't be made.
func connectionMoved(s *Server, w http.ResponseWriter, c integrationCall, err error) {
	if err != nil {
		s.dbProblem(w, c, "update", err)
		return
	}
	writeErr(w, http.StatusConflict, integrationsMoved)
}

// docsSignInRow makes row the row of a source this server signs in to:
// whose account it reads with, and the button (Connect with Google, then
// Choose documents in Google beside Change) for an admin.
func docsSignInRow(row *uiRow, app docsignin.App, conn *store.Connection, post string, admin bool) {
	spec, si := app.Spec, app.Spec.SignIn
	if conn != nil {
		row.Line = docconnect.State(spec, conn, whenText)
		if set, ok := conn.SecretsSet[si.Secret]; ok && conn.SealedSecret != nil {
			if who, account, ok := docsignin.AccountOf(set.By); ok {
				row.Line += " Reads as " + account + ", connected by " + who + ", " + whenText(set.At) + "."
			}
		}
	}
	if !admin {
		return
	}
	label := si.Label
	if conn != nil {
		label = si.More
		row.Also = []*uiAction{{Label: "Change", Href: post + "?connect=" + spec.Name + "#documents", Aria: "Change " + spec.Title}}
	}
	row.Action = &uiAction{Label: label, Post: post,
		Fields: []uiField{{Name: "act", Value: docsSignInAct}, {Name: "integration", Value: spec.Name}}}
}

// docsSignInSaid is what Documents says of the way back the page's address
// names (?signin=…&source=…): only one of docsignin's fixed outcomes, for a
// source this server signs in to; "" for anything else.
func docsSignInSaid(s *Server, r *http.Request) (text string, done bool, source string) {
	q := r.URL.Query()
	app, ok := s.DocSignIns.App(q.Get("source"))
	if !ok || r.Method != http.MethodGet {
		return "", false, ""
	}
	text, done = docsignin.Words(docsignin.Outcome(q.Get("signin")), app.Spec.Title, app.Spec.SignIn.More)
	return text, done, app.Spec.Name
}

// typedSecrets is spec without the secrets a sign-in keeps
// (SecretSpec.SignedIn): those a page may show a field or a line for.
func typedSecrets(spec integration.Spec) integration.Spec {
	out := spec
	out.Secrets = nil
	for _, sec := range spec.Secrets {
		if !sec.SignedIn {
			out.Secrets = append(out.Secrets, sec)
		}
	}
	return out
}
