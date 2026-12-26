package hostsource

import (
	"context"

	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hostsignin"
)

// signInTeller is a reader that knows a person's sign-ins with its host (Repo).
type signInTeller interface {
	SignedIn(ctx context.Context, session string) (bool, error)
	Linked(ctx context.Context, user int64) (bool, error)
}

// Refusal says why a person can't open repo, which src reads from another code
// host, and what they can do. session is their web session's hash, user their ID
// on the main host, and back the page they wanted. Someone who isn't signed in
// with that host in that session gets the same words for every name, so they
// learn nothing about which repositories there are. An error comes with words
// too.
func Refusal(ctx context.Context, src any, signIns *hostsignin.Handler, repo, session string, user int64, back string) (msg string, do hostsignin.Button, err error) {
	id, _, _ := hostconnect.SplitRepo(repo)
	title := id
	if signIns != nil {
		for _, h := range signIns.Hosts {
			if h.ID == id {
				title = h.Title
			}
		}
	}
	msg = "You can't open " + repo + " on " + title + ", or its group isn't connected to Mergepace."
	who, ok := src.(signInTeller)
	if !ok || signIns == nil {
		return msg, do, nil
	}
	in, err := who.SignedIn(ctx, session)
	if err != nil {
		return "Mergepace couldn't check " + repo + " with " + title + " just now. Try again in a minute.", do, err
	}
	if in {
		return msg, do, nil
	}
	linked, err := who.Linked(ctx, user)
	if !linked {
		// Signing in with it would open another Mergepace account.
		return "To open repositories on " + title + ", link your " + title + " account first.", hostsignin.Button{Title: "Open your account", Href: "/settings?open=signin"}, err
	}
	return "You aren't signed in with " + title + " in this browser.", hostsignin.Button{Title: "Sign in with " + title, Href: signIns.Page(id, back)}, nil
}
