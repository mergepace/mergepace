package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/hostsignin"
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
		"About 30 minutes", "Sign in with GitHub", "Sign in with Forge", "Sign in with your company", `name="password"`, "Sign in to open the page you asked for.",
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
	// A host that can open repositories has no line under it.
	if page := render(signinData{GitHub: true, Hosts: []hostsignin.MarkedButton{{Button: hostsignin.Button{Title: "Forge", Href: "/x"}}}}); strings.Contains(page, "can't open repositories on") {
		t.Errorf("a line under a host that can open repositories:\n%s", page)
	}
}
