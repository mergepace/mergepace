package web

import (
	"net/http"
	"strings"
	"testing"
)

// With two new repositories the install's return address goes to a lasting
// step 1 that asks which one comes first; a reload shows it again.
func TestInstalledWithTwoRepositoriesAsksWhichFirst(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	browser, _ := signIn(t, site, "good")
	h.installed.Store(true)
	h.second.Store(true)
	resp, err := browser.Get(site.URL + "/installed?setup_action=install&installation_id=7")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/start?repo=acme%2Fapp&step=repo&new=") {
		t.Fatalf("%d to %q", resp.StatusCode, loc)
	}
	if strings.Contains(loc, "acme") && strings.Contains(loc[len("/start?repo=acme%2Fapp"):], "acme") {
		t.Fatalf("the address names repositories: %q", loc)
	}
	for range 2 { // and again after a reload or Back
		body := pageOK(t, browser, site.URL+loc)
		for _, want := range []string{"Which one first?", "The others only watch until you open them.", `value="acme/app"`, `value="acme/two"`, "Mergepace is installed on your new repositories."} {
			if !strings.Contains(body, want) {
				t.Fatalf("missing %q\n%s", want, body)
			}
		}
	}
}

// A mark that isn't one, or names nothing the person can see, asks nothing.
func TestStartNewMarksAreOnlyMarks(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	h.second.Store(true)
	browser, _ := signIn(t, site, "good")
	for _, q := range []string{"new=acme/two", "new=00000000", "new=" + strings.Repeat("aaaaaaaa,", 300) + "aaaaaaaa"} {
		if body := pageOK(t, browser, site.URL+"/start?repo=acme/app&step=repo&"+q); strings.Contains(body, "Which one first?") {
			t.Fatalf("%s asks which one first", q)
		}
	}
}

// With one new repository nothing is asked: step 2, at an address that
// survives Back and a reload, says it is installed.
func TestInstalledWithOneRepositoryGoesToStepTwo(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	browser, _ := signIn(t, site, "good")
	h.installed.Store(true)
	body := pageOK(t, browser, site.URL+"/installed?setup_action=install&installation_id=7")
	if strings.Contains(body, "Which one first?") || !strings.Contains(body, "How do your agents work today?") {
		t.Fatalf("one repository\n%s", body)
	}
	body = pageOK(t, browser, site.URL+"/start?repo=acme%2Fapp&step=agent&way=tasks")
	if !strings.Contains(body, "Connect your first agent") || strings.Contains(body, "Which one first?") {
		t.Fatalf("reload\n%s", body)
	}
}

// Before Install on GitHub the page says what GitHub will list, why two
// permissions are asked, and to start with one repository.
func TestFirstRunPreparesForGitHubsScreens(t *testing.T) {
	t.Parallel()

	site, _, _, _, _ := firstApp(t)
	browser, _ := signIn(t, site, "good")
	body := pageOK(t, browser, site.URL+"/")
	for _, want := range []string{
		"GitHub lists what Mergepace may do. It reads and writes code and pull requests to merge them.",
		"Administration:", "Workflows:", "Not sure? Pick Only select repositories and start with one.",
	} {
		if !strings.Contains(htmlText(body), want) {
			t.Fatalf("missing %q\n%s", want, body)
		}
	}
}

// Someone who can't change the repository's settings is told first, at
// step 2, to ask an admin, with a link to send; an admin is not.
func TestFirstRunStepTwoSendsNonAdminsToAnAdmin(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	h.perm.Store("read")
	browser, _ := signIn(t, site, "good")
	var body string
	for range 3 { // the first read of the person's access runs behind the page
		body = pageOK(t, browser, site.URL+"/start?repo=acme%2Fapp&step=agent&way=tasks")
		if strings.Contains(body, "Ask an admin of acme/app to connect an agent.") {
			break
		}
	}
	if !strings.Contains(body, "Ask an admin of acme/app to connect an agent.") || !strings.Contains(body, `href="mailto:?`) {
		t.Fatalf("not an admin\n%s", body)
	}
	if strings.Index(body, "Ask an admin of") > strings.Index(body, "Waiting for your agent") {
		t.Fatal("the request comes after the rest of step 2")
	}
}

// An admin is never told to ask one.
func TestFirstRunStepTwoLetsAnAdminConnect(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	admin, _ := signIn(t, site, "good")
	if body := pageOK(t, admin, site.URL+"/start?repo=acme%2Fapp&step=agent&way=tasks"); strings.Contains(body, "Ask an admin of") {
		t.Fatal("an admin is told to ask an admin")
	}
}
