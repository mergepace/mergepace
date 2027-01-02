package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
)

// The cards of the signed webhooks a team's own tool posts to: the error
// tool, in Work's panel Errors from your app (docs/design/errors, "What a
// person sees"), and the preview webhook, in the panel of Try the app
// (docs/design/kinds/tryit.md, #1734). One part draws both, with their own
// words (webhookTool): Connect, Test and Remove for the repository's
// connection, the address to post to and the signing secret, shown once.
// Every press goes through the integrations API's own handler, so the
// checks are the same as for any connection. Drawn from saved data only:
// opening a card asks no other service for anything.

// webhookTool is what one card says and where it is.
type webhookTool struct {
	// ID is the card's id on the page and its address's last part.
	ID string
	// Integration is the connection's integration, SecretKey its secret.
	Integration, SecretKey string
	Title                  string
	// About is the card's first line.
	About string
	// Closed, when set, says this server doesn't offer the tool for repo:
	// one connected before can only be removed. ClosedText says so, and
	// ClosedBefore what to do with the one still connected.
	Closed                   func(s *Server, repo string) bool
	ClosedText, ClosedBefore string
	// Posts introduces the address; Hook is its path after the server's
	// address.
	Posts string
	Hook  func(repo string) string
	// Counted, when set, is a line on what has arrived.
	Counted func(ctx context.Context, s *Server, repo string) string
	// Home is the page the card is on, for a request without script; Where
	// names it in words.
	Home  func(repo string) string
	Where string
	// NoSignIn is what the card says while sign-in is off.
	NoSignIn string
	// Connected and Removed are what a press says.
	Connected, Removed string
	// Docs and DocsText are the card's link.
	Docs, DocsText string
}

// errorTool is the card of the tool that sends a team's app's errors.
var errorTool = webhookTool{
	ID: "error-tool", Integration: apperrors.WebhookName, SecretKey: apperrors.SecretKey,
	Title:        "Error tool",
	About:        "Send the errors your app hits in production here. Mergepace counts them, and what you picked for Errors from your app says what happens next.",
	Closed:       func(s *Server, repo string) bool { return !errorsOffered(s, panelSpot{repo: repo}) },
	ClosedText:   "This server doesn't take errors from your app.",
	ClosedBefore: "This tool was connected before. Remove it to delete its signing secret.",
	Posts:        "Your tool posts each error to this address, signed with the secret:",
	Hook:         func(repo string) string { return "/api/v1/errors/" + apperrors.WebhookName + "/" + repo },
	Counted:      errorsCounted,
	Home:         func(repo string) string { return repoPath(repo) + "/tasks?open=errors" },
	Where:        "Work › Errors from your app",
	NoSignIn:     "The error tool is set by an admin of the repository, signed in with GitHub. Sign-in with GitHub is off on this server; whoever runs the server can turn it on.",
	Connected:    "Errors are counted and change nothing until you answer the question on Work.",
	Removed:      "The error tool is disconnected, and its signing secret is deleted. Errors it sends are refused.",
	Docs:         "/docs/errors", DocsText: "How to send errors",
}

// previewWebhook is the card of the deploy tool that reports previews
// through the signed webhook, for Try the app.
var previewWebhook = webhookTool{
	ID: "preview-webhook", Integration: deploy.WebhookName, SecretKey: deploy.WebhookSecret,
	Title: "Preview webhook",
	About: "A deploy tool that reports its deploys to GitHub needs none of this: Try the app finds those previews itself. Connect here only if your tool can't, and have it post each preview, signed with the secret.",
	Posts: "Your deploy tool posts each preview to this address, signed with the secret:",
	Hook:  func(repo string) string { return "/api/v1/previews/" + repo },
	Home: func(repo string) string {
		return repoPath(repo) + "/agents?open=" + reviewkindsui.ID(reviewkinds.TryItName)
	},
	Where:     "Agents › Who does what › Reviewers › Try the app",
	NoSignIn:  "The preview webhook is set by an admin of the repository, signed in with GitHub. Sign-in with GitHub is off on this server; whoever runs the server can turn it on.",
	Connected: "Try the app opens the previews it sends for a pull request's exact commit.",
	Removed:   "The preview webhook is disconnected, and its signing secret is deleted. Previews it sends are refused.",
	Docs:      "/docs/qa#previews", DocsText: "How to send previews",
}

// webhookCard is one card as it is drawn.
type webhookCard struct {
	Tool      *webhookTool
	Repo      string
	Connected bool
	CanEdit   bool
	// Closed: this server doesn't offer the tool here, so it can only be
	// removed.
	Closed bool
	// Off says why nothing can be changed here, when it can't.
	Off string
	// Address is where the tool posts, Counted what has arrived.
	Address, Counted string
	// Made is the signing secret, shown this once; Notice and Problem
	// say how the last press went.
	Made, Notice, Problem string
}

// webhookCardRoutes adds each card's two addresses.
func webhookCardRoutes(s *Server, mux *http.ServeMux) {
	for _, t := range []*webhookTool{&errorTool, &previewWebhook} {
		at := "/r/{owner}/{name}/" + t.ID
		mux.Handle("GET "+at, s.ui(func(w http.ResponseWriter, r *http.Request) { webhookCardPart(s, t, w, r) }))
		mux.Handle("POST "+at, s.ui(func(w http.ResponseWriter, r *http.Request) { webhookCardPress(s, t, w, r) }))
	}
}

// webhookCardLoading is t's frame for repo: it shows at once, and the card
// loads behind it.
func webhookCardLoading(s *Server, t *webhookTool, repo string) template.HTML {
	h, err := s.partial("agents", "webhook-card-loading", webhookCard{Tool: t, Repo: repo})
	if err != nil {
		s.Log.Error("drawing a webhook card's frame", "card", t.ID, "err", err)
	}
	return h
}

// errorToolConnected reports whether repo has an error tool, from saved data;
// false when that can't be read.
func errorToolConnected(ctx context.Context, s *Server, repo string) bool {
	if repo == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(taskSourcesReadWait))
	defer cancel()
	conn, err := repoConnection(s, ctx, repo, apperrors.WebhookName)
	return err == nil && conn != nil
}

// errorsCounted says how many kinds of error have arrived for repo.
func errorsCounted(ctx context.Context, s *Server, repo string) string {
	kinds := 0
	if rd, ok := s.TaskHooks.(appErrorReader); ok {
		if ks, err := rd.AppErrorKinds(ctx, repo, apperrors.MaxKinds); err == nil {
			kinds = len(ks)
		}
	}
	return apperrors.CountedText(kinds)
}

// repoConnection is repo's saved connection to the integration named
// name, nil when it has none; err when it can't be read.
func repoConnection(s *Server, ctx context.Context, repo, name string) (*store.Connection, error) {
	db := s.connectionStore()
	if db == nil {
		return nil, nil
	}
	ref, ok := s.repoRef(ctx, repo)
	if !ok {
		return nil, errors.New(errRepoIDNow)
	}
	conn, found, err := db.LevelConnection(ctx, string(levels.Repo), repoLevelID(ref.Name, ref.Host, ref.ID), name)
	if err != nil || !found {
		return nil, err
	}
	return &conn, nil
}

// closed is whether t isn't offered for repo.
func (t *webhookTool) closed(s *Server, repo string) bool {
	return t.Closed != nil && t.Closed(s, repo)
}

// webhookCardView builds t's card; n is what a press just left (nil when
// the card is only shown).
func webhookCardView(s *Server, r *http.Request, t *webhookTool, repo string, n *webhookCard) *webhookCard {
	v := &webhookCard{Tool: t, Repo: repo, Closed: t.closed(s, repo)}
	if n != nil {
		v.Made, v.Notice, v.Problem = n.Made, n.Notice, n.Problem
	}
	conn, err := repoConnection(s, r.Context(), repo, t.Integration)
	switch {
	case s.connectionStore() == nil:
		v.Off = integrationsNoDB
	case s.Launch.Sealer == nil:
		v.Off = integrationsNoKey
	case s.Auth == nil:
		v.Off = t.NoSignIn
	case err != nil:
		v.Off = integrationsNoDBNow
	default:
		v.CanEdit, _ = s.mayEdit(r.Context(), r, repo)
	}
	v.Connected = conn != nil
	if !v.Connected {
		return v
	}
	v.Address = s.publicBase() + t.Hook(repo)
	if t.Counted != nil {
		v.Counted = t.Counted(r.Context(), s, repo)
	}
	return v
}

// webhookCardPart is GET /r/{owner}/{name}/<t.ID>: the card, loaded
// behind the frame of the panel it is in.
func webhookCardPart(s *Server, t *webhookTool, w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, t.Home(repo), http.StatusSeeOther)
		return
	}
	s.renderHX(w, r, "agents", "webhook-card", webhookCardView(s, r, t, repo, nil))
}

// webhookCardPress is POST /r/{owner}/{name}/<t.ID>: Connect (the
// connection and its signing secret, made and shown once), Test or Remove.
// The answer is the card alone and is never kept, as it may show the
// secret.
func webhookCardPress(s *Server, t *webhookTool, w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		// The secret is shown once, in the card; a whole-page answer would
		// lose it, so nothing is made without the card to show it in.
		http.Error(w, "Nothing was changed: this press needs the page's script to show the signing secret. Turn script on, open "+t.Where+", and press it there.", http.StatusBadRequest)
		return
	}
	var method, suffix string
	var body any
	adds := true
	var h func(http.ResponseWriter, *http.Request, integrationCall)
	switch r.PostFormValue("action") {
	case "connect":
		body = map[string]any{"options": map[string]string{}}
		method, h = http.MethodPut, s.putIntegration
	case "test":
		method, suffix, h = http.MethodPost, "/test", s.testIntegration
	case "remove":
		method, h, adds = http.MethodDelete, s.deleteIntegration, false
	default:
		http.Error(w, "Press Connect, Test or Remove on "+t.Where+".", http.StatusBadRequest)
		return
	}
	if adds && t.closed(s, repo) {
		s.renderHX(w, r, "agents", "webhook-card", webhookCardView(s, r, t, repo, &webhookCard{Problem: "Nothing was changed: " + lowerFirst(t.ClosedText) + " You can only remove a tool that is connected."}))
		return
	}
	ans := callIntegration(s, r, repo, t.Integration, method+" "+suffix, body, adds, access.Connect, h)
	n := &webhookCard{}
	switch {
	case ans.Error != "":
		n.Problem = ans.Error
	case ans.OK != nil && !*ans.OK:
		n.Problem = ans.Message
	case ans.OK != nil:
		n.Notice = ans.Message
	case method == http.MethodDelete:
		n.Notice = t.Removed
	default:
		n.Notice = "Connected. " + t.Connected
		if made := ans.Made[t.SecretKey]; made != "" {
			n.Made = made
			n.Notice = "Connected. Copy the signing secret now: Mergepace shows it only this once. " + t.Connected
		}
	}
	w.Header().Set("Cache-Control", "no-store") // the secret, shown once; never compressed or kept
	// 200 whatever the outcome, as htmx drops any other answer and the
	// card says why.
	s.renderHX(w, r, "agents", "webhook-card", webhookCardView(s, r, t, repo, n))
}
