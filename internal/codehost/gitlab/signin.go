package gitlab

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

// signInScope is all a person's sign-in asks GitLab for: read_api, so
// their own role in groups and repositories can be read with their own
// identity. Connecting a group asks for more, separately; the sign-in
// token is never used for that (docs/design/hosts, "Connecting a host").
const signInScope = "read_api"

// connectScope is what connecting a group asks for: reading its
// repositories, adding their webhooks, posting the merge check and merging.
const connectScope = "api"

// SignInApp is Mergepace's OAuth application on the configured GitLab
// server, as the server's operator set it up.
type SignInApp struct {
	// ClientID is the application's ID.
	ClientID string
	// ClientSecret answers the application's secret, read only for the
	// call that sends it; nil for an application with no secret.
	ClientSecret func(ctx context.Context) (string, error)
	// RedirectURL is Mergepace's own address GitLab sends the person back
	// to.
	RedirectURL string
}

// SignIn is the sign-in with GitLab for app: the configured server's own
// authorize and token addresses, only the sign-in scope, and refresh
// tokens that GitLab replaces on every use. Its calls go through the
// adapter's own client, so they reach only the configured server. Storing
// the tokens and the lock that keeps a refresh to one at a time are the
// caller's (docs/design/hosts, "One refresh at a time").
func (a *Adapter) SignIn(app SignInApp) oauthclient.Config {
	return oauthclient.Config{
		AuthorizeURL:   a.base + "/oauth/authorize",
		TokenURL:       a.base + "/oauth/token",
		ClientID:       app.ClientID,
		ClientSecret:   app.ClientSecret,
		Scopes:         []string{signInScope},
		RedirectURL:    app.RedirectURL,
		RotatesRefresh: true,
		Client:         a.http,
	}
}

// Connect is the second authorization, that a person gives to connect a
// group (docs/design/hosts, "Connecting a host"): SignIn's, with the wider
// scope Mergepace acts there with. Its tokens are the connection's, never
// anyone's sign-in.
func (a *Adapter) Connect(app SignInApp) oauthclient.Config {
	c := a.SignIn(app)
	c.Scopes = []string{connectScope}
	return c
}

// signInError is an Identity failure in plain words; it never holds the
// token or GitLab's own text.
type signInError struct {
	msg string
	err error
}

func (e *signInError) Error() string { return e.msg }
func (e *signInError) Unwrap() error { return e.err }

var (
	errNoSignIn = &signInError{msg: "There is no GitLab sign-in to read; sign in with GitLab again.", err: oauthclient.ErrSignInAgain}
	errRefused  = &signInError{msg: "GitLab didn't accept the sign-in; sign in with GitLab again.", err: oauthclient.ErrSignInAgain}
	errNoUser   = &signInError{msg: "GitLab didn't say which account signed in; sign in with GitLab again."}
	errInactive = &signInError{msg: "The GitLab account that signed in isn't active (blocked or not yet approved); ask the GitLab server's admin, then sign in again."}
)

// signedIn is GitLab's GET /user answer: the fields Identity reads.
type signedIn struct {
	ID       json64 `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
	State    string `json:"state"`
}

// json64 is a numeric ID, kept as its digits; "" when the answer had
// none or something that isn't a positive whole number.
type json64 string

func (n *json64) UnmarshalJSON(b []byte) error {
	v, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil || v <= 0 {
		*n = ""
		return nil
	}
	*n = json64(strconv.FormatInt(v, 10))
	return nil
}

// Identity reads who signed in with accessToken (a sign-in token from
// SignIn): GitLab's stable account ID, the login and the display name.
// Anything it can't read, an account GitLab says isn't active, or a token
// GitLab refuses is an error (fail closed); a refused token wraps
// oauthclient.ErrSignInAgain. The token is sent only to the configured
// server and never put in an error.
func (a *Adapter) Identity(ctx context.Context, accessToken string) (oauthclient.Identity, error) {
	if accessToken == "" {
		return oauthclient.Identity{}, errNoSignIn
	}
	var u signedIn
	_, err := a.http.JSON(ctx, integration.Request{
		Method: http.MethodGet,
		URL:    a.api + "/user",
		Header: http.Header{"Authorization": {"Bearer " + accessToken}},
	}, nil, &u)
	if err != nil {
		var e *integration.Error
		if errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden) {
			return oauthclient.Identity{}, errRefused
		}
		return oauthclient.Identity{}, err // the client's errors hold no secret
	}
	login := strings.TrimSpace(u.Username)
	if u.ID == "" || login == "" {
		return oauthclient.Identity{}, errNoUser
	}
	if u.State != "active" {
		return oauthclient.Identity{}, errInactive
	}
	id := oauthclient.Identity{ID: string(u.ID), Login: login, Name: strings.TrimSpace(u.Name)}
	if err := id.Check(); err != nil {
		return oauthclient.Identity{}, err
	}
	return id, nil
}
