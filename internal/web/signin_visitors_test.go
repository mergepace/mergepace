package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/integration/secret"
)

// Someone coming from the website sees what follows sign-in, beside the
// buttons; a code host whose repositories can't be opened yet says so under
// its own button only; every other way to sign in stays.
func TestSignInSaysWhatHappensNext(t *testing.T) {
	t.Parallel()
	_, _, app := signinApp(t)
	render := func(d signinData) string {
		var b strings.Builder
		if err := app.pageTemplates("signin").ExecuteTemplate(&b, "signin", d); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	page := render(signinData{GitHub: true, Password: true, Company: true, Next: "/x",
		Hosts: []hostsignin.MarkedButton{
			{Button: hostsignin.Button{Title: "Forge", Href: "/login/host/forge"}, NoRepos: true},
			{Button: hostsignin.Button{Title: "Other", Href: "/login/host/other"}},
		}})
	for _, want := range []string{"What happens next", "Pick a repository.", "Connect an agent.", "Choose how careful it is.", "Write a first task.",
		"Skip connecting an agent and writing a first task", `href="/docs/new-to-this"`, `<a class="brand" href="https://mergepace.com/">`, "Sign in with GitHub", "Sign in with Forge", "Sign in with your company", `name="password"`, "Sign in to open the page you asked for.",
		"Mergepace can't open repositories on Forge yet."} {
		if !strings.Contains(page, want) {
			t.Errorf("the Sign in page lacks %q:\n%s", want, page)
		}
	}
	if n := strings.Count(page, "can't open repositories on"); n != 1 {
		t.Errorf("the line about repositories shows %d times, want once (Forge only):\n%s", n, page)
	}
	// The steps come after the buttons, so a phone shows them below.
	if strings.Index(page, "What happens next") < strings.Index(page, "Sign in with GitHub") {
		t.Error("the steps come before the sign-in buttons")
	}
	// Each button says which account it uses, under it.
	for _, title := range []string{"GitHub", "Forge", "Other"} {
		_, under, ok := strings.Cut(page, ">Sign in with "+title+"</a>")
		line := strings.Index(under, "Uses your "+title+" account.")
		if !ok || line < 0 || strings.Contains(under[:line], "Sign in with") {
			t.Errorf("no line of its own under Sign in with %s:\n%s", title, page)
		}
	}
	// A host that can open repositories says nothing about them.
	if page := render(signinData{GitHub: true, Hosts: []hostsignin.MarkedButton{{Button: hostsignin.Button{Title: "Forge", Href: "/x"}}}}); strings.Contains(page, "can't open repositories on") {
		t.Errorf("a line under a host that can open repositories:\n%s", page)
	}
}

// A host the server's file marks early has no button: only a link under the
// buttons, for people who signed in with it before.
func TestSignInHidesAHostThatIsNotOpenYet(t *testing.T) {
	t.Parallel()
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, early := range []bool{false, true} {
		site, _, _ := signinAppWith(t, fakeOAuth(t), func(app *Server, a *auth.Sessions) {
			a.UseDatabase(func() auth.Backend { return sharedDB(t) }, sealer)
			in := forgeSignIn(t, a)
			in.Hosts[0].Early = early
			app.MoreSignIns.Hosts = in
		})
		c := noFollowT(t)
		_, page := get(t, c, site.URL+"/login?next=%2Fconnect")
		button := strings.Contains(page, `class="button host"`)
		link := strings.Contains(page, `Signed in with Forge before? <a href="/login/host/forge.example?next=%2Fconnect">Sign in with Forge</a>`)
		if button == early || link != early || strings.Contains(page, "Uses your Forge account.") == early {
			t.Errorf("early %v: button %v, link %v:\n%s", early, button, link, page)
		}
		if early && strings.Index(page, "Signed in with Forge before?") < strings.Index(page, "Sign in with GitHub</a>") {
			t.Error("the link comes before the buttons")
		}
		// The link starts the sign-in as the button does.
		resp, err := c.Get(site.URL + "/login/host/forge.example?next=%2Fconnect")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if !strings.HasPrefix(resp.Header.Get("Location"), "https://forge.example/authorize") {
			t.Errorf("early %v: the sign-in goes to %q", early, resp.Header.Get("Location"))
		}
	}
}
