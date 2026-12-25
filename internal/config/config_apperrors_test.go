package config

import (
	"slices"
	"strings"
	"testing"
)

// #568: each app_errors value, strictest first, with its default; a value
// Mergepace can't read counts as the strictest, for each key.
func TestAppErrorsInForce(t *testing.T) {
	t.Parallel()
	if got := Default().AppErrorsInForce(true); got != (AppErrorsValues{Act: "off", HelperSees: "names", TasksIn: "list"}) {
		t.Fatalf("defaults: %+v", got)
	}
	if !slices.Equal(AppErrorsActs, []string{"off", "ask", "fix"}) || !slices.Equal(AppErrorsSees, []string{"names", "text"}) || !slices.Equal(AppErrorsTasksIn, []string{"list", "issues"}) {
		t.Fatalf("values: %v %v %v", AppErrorsActs, AppErrorsSees, AppErrorsTasksIn)
	}
	for name, tc := range map[string]struct {
		in   AppErrors
		want AppErrorsValues
	}{
		"each value": {AppErrors{Act: "ask", HelperSees: "names", TasksIn: "list"}, AppErrorsValues{Act: "ask", HelperSees: "names", TasksIn: "list"}},
		"loosest":    {AppErrors{Act: " FIX ", HelperSees: "Text", TasksIn: "issues"}, AppErrorsValues{Act: "fix", HelperSees: "text", TasksIn: "issues"}},
		"act unreadable": {AppErrors{Act: "always", HelperSees: "text", TasksIn: "issues"},
			AppErrorsValues{Act: "off", HelperSees: "text", TasksIn: "issues"}},
		"helper_sees unreadable": {AppErrors{Act: "fix", HelperSees: "everything", TasksIn: "issues"},
			AppErrorsValues{Act: "fix", HelperSees: "names", TasksIn: "issues"}},
		"tasks_in unreadable": {AppErrors{Act: "fix", HelperSees: "text", TasksIn: "slack"},
			AppErrorsValues{Act: "fix", HelperSees: "text", TasksIn: "list"}},
	} {
		if got := (Config{AppErrors: tc.in}).AppErrorsInForce(true); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// #568: an organization the server's file doesn't offer the choice to
// acts as off, whatever its settings say; the file names who is offered it.
func TestAppErrorsOffered(t *testing.T) {
	t.Parallel()
	server, err := parse(Default(), ".mergepace.yml", []byte("app_errors:\n  orgs: [Mergepace, acme]\n"))
	if err != nil {
		t.Fatal(err)
	}
	for org, want := range map[string]bool{"mergepace": true, " ACME ": true, "fabrikam": false, "": false, "acme-2": false} {
		if got := server.AppErrorsOffered(org); got != want {
			t.Errorf("offered %q = %v, want %v", org, got, want)
		}
	}
	if Default().AppErrorsOffered("mergepace") {
		t.Error("nobody is offered it by default")
	}
	repo := Config{AppErrors: AppErrors{Act: "fix", HelperSees: "text", TasksIn: "issues"}}
	if got := repo.AppErrorsInForce(server.AppErrorsOffered("fabrikam")); got != (AppErrorsValues{Act: "off", HelperSees: "names", TasksIn: "list"}) {
		t.Errorf("not offered: %+v, want everything off", got)
	}
	if got := repo.AppErrorsInForce(server.AppErrorsOffered("acme")); got.Act != "fix" {
		t.Errorf("offered: %+v", got)
	}
}

// #568: the file is read, and a value that isn't one of the setting's is
// refused with its key and what to write instead.
func TestAppErrorsFromTheFile(t *testing.T) {
	t.Parallel()
	c, err := parse(Default(), ".mergepace.yml", []byte("app_errors:\n  act: ask\n  helper_sees: text\n  tasks_in: issues\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.AppErrorsInForce(true); got != (AppErrorsValues{Act: "ask", HelperSees: "text", TasksIn: "issues"}) {
		t.Fatalf("from the file: %+v", got)
	}
	for want, a := range map[string]AppErrors{
		"app_errors.act":           {Act: "yes"},
		"app_errors.helper_sees":   {HelperSees: "all"},
		"app_errors.tasks_in":      {TasksIn: "jira"},
		"app_errors.orgs: entry 2": {Orgs: []string{"acme", "two words"}},
		"app_errors.orgs: entry 1": {Orgs: []string{" "}},
		"at most":                  {Orgs: make([]string, MaxAppErrorsOrgs+1)},
	} {
		if err := AppErrorsError(a); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
		c := Default()
		c.AppErrors = a
		if err := c.Validate(); err == nil {
			t.Errorf("Validate %s: nil", want)
		}
	}
	if err := AppErrorsError(AppErrors{Act: " Fix ", HelperSees: "NAMES", TasksIn: "list", Orgs: []string{"acme", "my-org.2"}}); err != nil {
		t.Errorf("valid: %v", err)
	}
}

// #568: going to a looser value shows "Looser:" first, one line for each
// setting that gets looser, naming the helper that gets the text; going
// stricter, or a value that reads the same, shows none.
func TestAppErrorsLooser(t *testing.T) {
	t.Parallel()
	with := func(act, sees, in string) Config {
		return Config{AppErrors: AppErrors{Act: act, HelperSees: sees, TasksIn: in}}
	}
	for name, tc := range map[string]struct {
		was, now Config
		want     []string
	}{
		"off to ask":        {with("", "", ""), with("ask", "", ""), []string{"Looser: errors from your app become tasks."}},
		"ask to fix":        {with("ask", "", ""), with("fix", "", ""), []string{"Looser: agents may start fixing"}},
		"off to fix":        {with("off", "", ""), with("fix", "", ""), []string{"Looser: agents may start fixing"}},
		"unreadable to fix": {with("maybe", "", ""), with("fix", "", ""), []string{"Looser: agents may start fixing"}},
		"names to text":     {with("", "names", ""), with("", "text", ""), []string{"Looser: Hosted helper gets the text of errors"}},
		"list to issues":    {with("", "", "list"), with("", "", "issues"), []string{"Looser: tasks for errors from your app become issues"}},
		"all three":         {with("", "", ""), with("fix", "text", "issues"), []string{"Looser: agents", "Looser: Hosted helper", "Looser: tasks"}},
		"stricter":          {with("fix", "text", "issues"), with("off", "names", "list"), nil},
		"to unreadable":     {with("fix", "text", "issues"), with("always", "all", "jira"), nil},
		"the same":          {with("FIX", " text", "issues"), with("fix", "text", "Issues"), nil},
	} {
		got := AppErrorsLooser(tc.was, tc.now, "Hosted helper")
		if len(got) != len(tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
			continue
		}
		for i, w := range tc.want {
			if !strings.HasPrefix(got[i], w) {
				t.Errorf("%s: line %d = %q, want it to start %q", name, i, got[i], w)
			}
		}
	}
	if got := AppErrorsLooser(with("", "", ""), with("", "text", ""), " "); len(got) != 1 || !strings.Contains(got[0], "the helper gets the text") {
		t.Errorf("no helper name: %q", got)
	}
}

// #568: only an organization admin lets the helper see an error's text,
// whatever the person's role in the repository; anyone who may change the
// rules can make it stricter, or change the other settings.
func TestAppErrorsChangeNeedsOrgAdmin(t *testing.T) {
	t.Parallel()
	names, text := Config{AppErrors: AppErrors{HelperSees: "names"}}, Config{AppErrors: AppErrors{HelperSees: "text"}}
	if err := AppErrorsChangeError(names, text, false); err == nil || err.Error() != AppErrorsNeedsOrgAdmin {
		t.Errorf("text by a repository admin: %v", err)
	}
	if err := AppErrorsChangeError(Config{AppErrors: AppErrors{HelperSees: "huh"}}, Config{AppErrors: AppErrors{HelperSees: " TEXT "}}, false); err == nil {
		t.Error("text from a value that can't be read, by a repository admin: allowed")
	}
	if err := AppErrorsChangeError(names, text, true); err != nil {
		t.Errorf("text by an organization admin: %v", err)
	}
	if err := AppErrorsChangeError(text, names, false); err != nil {
		t.Errorf("back to names: %v", err)
	}
	if err := AppErrorsChangeError(text, Config{AppErrors: AppErrors{HelperSees: "text", Act: "fix"}}, false); err != nil {
		t.Errorf("text kept, act changed: %v", err)
	}
}

// #963: app_errors.orgs in a repository's own file is refused, with words
// a person reads on Setup; the rest of app_errors, and other files, aren't.
func TestRepoAppErrorsRefusesOrgs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		file    string
		refused bool
	}{
		"orgs listed":        {"app_errors:\n  act: ask\n  orgs: [acme]\n", true},
		"orgs empty":         {"app_errors:\n  orgs: []\n", true},
		"flow style":         {"app_errors: {orgs: [acme]}\n", true},
		"no orgs":            {"app_errors:\n  act: ask\n  helper_sees: names\n", false},
		"no app_errors":      {"alerts:\n  issue: true\n", false},
		"orgs elsewhere":     {"tasks:\n  orgs: [acme]\n", false},
		"empty file":         {"", false},
		"can't be parsed":    {"app_errors: [\n", false},
		"app_errors a value": {"app_errors: on\n", false},
	} {
		err := RepoAppErrors([]byte(tc.file))
		if (err != nil) != tc.refused {
			t.Errorf("%s: %v, want refused %v", name, err, tc.refused)
		}
		if err != nil && err.Error() != RepoAppErrorsOrgsRefused {
			t.Errorf("%s: %q", name, err)
		}
	}
	if !strings.Contains(RepoAppErrorsOrgsRefused, "Remove it") {
		t.Errorf("no next step: %q", RepoAppErrorsOrgsRefused)
	}
}
