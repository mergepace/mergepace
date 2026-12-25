package web

import (
	"context"
	"net/http"

	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hostsignin"
)

// signInTeller is a reader that knows a person's sign-ins with its host
// (hostsource.Repo).
type signInTeller interface {
	SignedIn(ctx context.Context, session string) (bool, error)
	Linked(ctx context.Context, user int64) (bool, error)
}

// refusedElsewhere says why the person on r can't open repo, which is on
// another code host, and what they can do. Someone who isn't signed in with that
// host in this browser gets the same words for every name, so they learn nothing
// about which repositories there are.
func refusedElsewhere(s *Server, r *http.Request, repo string) (msg string, do hostsignin.Button) {
	id, _, _ := hostconnect.SplitRepo(repo)
	title := id
	signIns := s.MoreSignIns.Hosts
	if signIns != nil {
		for _, h := range signIns.Hosts {
			if h.ID == id {
				title = h.Title
			}
		}
	}
	msg = "You can't open " + repo + " on " + title + ", or its group isn't connected to Mergepace."
	src, ok := sourceElsewhere(s.Router, repo).(signInTeller)
	if !ok || s.Auth == nil || signIns == nil {
		return msg, do
	}
	in, err := src.SignedIn(r.Context(), s.Auth.SessionHash(r))
	if err != nil {
		s.Log.Warn("a repository on another code host: reading the sign-in", "err", err)
		return "Mergepace couldn't check " + repo + " with " + title + " just now. Try again in a minute.", do
	}
	if in {
		return msg, do
	}
	_, user := s.userID(r)
	if linked, err := src.Linked(r.Context(), user); err != nil || !linked {
		// Signing in with it would open another Mergepace account.
		return "To open repositories on " + title + ", link your " + title + " account first.", hostsignin.Button{Title: "Open your account", Href: "/account"}
	}
	back := repoPath(repo)
	if r.Method == http.MethodGet && !isPartRoute(r) && !isHX(r) {
		back = r.URL.Path // the page they wanted
	}
	return "You aren't signed in with " + title + " in this browser.", hostsignin.Button{Title: "Sign in with " + title, Href: signIns.Page(id, back)}
}
