package web

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/savework"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// mainFiles reads the default branch of a fakeChanges (Server.RepoFiles).
type mainFiles struct {
	*fakeChanges
	down bool
}

func (m *mainFiles) DefaultHead(ctx context.Context, owner, name string) (string, string, error) {
	if m.down {
		return "", "", errors.New("down")
	}
	return m.fakeChanges.DefaultHead(ctx, owner, name)
}

func (m *mainFiles) ReadFile(_ context.Context, _, _, _, path string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	text, ok := m.branches["main"][path]
	return []byte(text), ok, nil
}

// saveWorkApp is a Setup page on a server that can save work, for a person
// with perm, files on the default branch and the setting at the repository's
// level ("": not set).
func saveWorkApp(t *testing.T, perm, setting string, files map[string]string) (*httptest.Server, *Server, *http.Client, *mainFiles, *fakeLevels) {
	t.Helper()
	site, app, browser := usageSetupApp(t, perm, nil, "", 20, 20, 20)
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	if setting != "" {
		fl.set(&fl.repo, levelsRepo, levels.SaveWork, levels.Entry{Value: setting})
	}
	f := &mainFiles{fakeChanges: newFakeChanges(files)}
	app.ChangeHost, app.RepoFiles = f, f
	app.BranchPushes, app.RevertHost = &fakeBranchPushes{}, &branchHost{}
	return site, app, browser, f, fl
}

func pressSaveWork(t *testing.T, browser *http.Client, site string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/setup/"+setupSaveWork, nil)
	req.Header.Set("Origin", site)
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, html.UnescapeString(string(b))
}

// wired is a default branch with the script and its hooks.
func wired() map[string]string {
	return map[string]string{saveHookPath: savework.Script, usageSettingsPath: saveSettings().snippet}
}

// #1478: the step is done when the script is on the default branch and the
// setting is on, and says which part is missing otherwise.
func TestSetupSavedWorkSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		setting string
		files   map[string]string
		state   setupcheck.State
		want    string
	}{
		"both":               {config.SaveWorkOn, wired(), setupcheck.Done, "loses about 5 minutes of work at most"},
		"no script":          {config.SaveWorkOn, map[string]string{}, setupcheck.Problem, "the script that saves isn't on the default branch yet"},
		"the script unwired": {config.SaveWorkOn, map[string]string{saveHookPath: savework.Script, usageSettingsPath: "{}"}, setupcheck.Problem, "the script that saves isn't on the default branch yet"},
		"the setting off":    {"", wired(), setupcheck.Problem, "but saving is off, so nothing is saved"},
		"neither":            {"", map[string]string{}, setupcheck.Problem, "loses the work it didn't hand in"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site, app, browser, _, _ := saveWorkApp(t, "admin", c.setting, c.files)
			_, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
			body = html.UnescapeString(body)
			if c.state == setupcheck.Problem { // a step that is done isn't listed
				inOrder(t, body, "<strong>Saved work</strong>", c.want)
			}
			if got := strings.Contains(body, ">Save work as it goes</button>"); got != (c.state == setupcheck.Problem) {
				t.Errorf("the button shows: %v", got)
			}
			row, ok := app.saveWorkRow(context.Background(), "acme/app", false)
			if !ok || row.State != c.state || !strings.Contains(row.Detail, c.want) {
				t.Errorf("another page's row: %+v, %v", row, ok)
			}
		})
	}
	// What can't be read is unknown, never done; a server that can't save
	// work has no step.
	site, app, browser, f, _ := saveWorkApp(t, "admin", config.SaveWorkOn, wired())
	f.down = true
	if row, ok := app.saveWorkRow(context.Background(), "acme/app", true); !ok || row.State != setupcheck.Unknown {
		t.Errorf("unread: %+v, %v", row, ok)
	}
	app.BranchPushes = nil
	if _, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup"); strings.Contains(body, "Saved work") {
		t.Error("a server without a database offers the step")
	}
}

// #1478: one press turns the setting on and opens one pull request with the
// script and its hooks, and every hook already there stays. The page says
// first that side branches are pushed, and who can read them.
func TestSetupSaveWorkButton(t *testing.T) {
	t.Parallel()
	site, app, browser, f, fl := saveWorkApp(t, "admin", "", map[string]string{usageSettingsPath: `{
  "model": "opus",
  "hooks": {
    "Stop": [
      { "hooks": [ { "type": "command", "command": "sh mine.sh" } ] }
    ]
  }
}
`})
	app.RepoPublic = func(context.Context, string) (bool, error) { return true, nil }
	_, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, html.UnescapeString(body), `action="/r/acme/app/setup/save-work"`, ">Save work as it goes</button>",
		"agents push their unfinished edits to side branches of this repository. This repository is public, so anyone can read them there.")
	code, body := pressSaveWork(t, browser, site.URL)
	if code != http.StatusOK || !strings.Contains(body, "Opened pull request #41. Merge it on GitHub: saving is on, and starts with the first run after that.") {
		t.Fatalf("press: %d\n%s", code, body)
	}
	if got := heldWritten(fl)[levels.SaveWork]; got != config.SaveWorkOn {
		t.Errorf("save_work was saved as %v, want on", got)
	}
	settings := f.file("mergepace/save-work", usageSettingsPath)
	if f.file("mergepace/save-work", saveHookPath) != savework.Script || !strings.Contains(settings, `"model": "opus"`) || !strings.Contains(settings, `"sh mine.sh"`) {
		t.Fatalf("the pull request lacks the script, or what was there:\n%s", settings)
	}
	set, err := decodeObject([]byte(settings))
	if err != nil {
		t.Fatal(err)
	}
	hooks, _ := objectAt(set, "hooks")
	for _, event := range saveEvents {
		groups, _ := hooks[event].([]any)
		if !runsHook(groups, "mergepace-save.sh") {
			t.Errorf("%s doesn't run the script:\n%s", event, settings)
		}
	}
	if _, has := set["env"]; has {
		t.Errorf("the script needs no env:\n%s", settings)
	}
	// Pressed again: the same pull request, with nothing added twice.
	if _, body = pressSaveWork(t, browser, site.URL); !strings.Contains(body, "Updated pull request #41.") {
		t.Fatalf("again:\n%s", body)
	}
	if again := f.file("mergepace/save-work", usageSettingsPath); again != settings {
		t.Errorf("pressed again, the settings changed:\n%s", again)
	}
}

// Who can read the saved branches, said as far as it is known.
func TestSaveWorkLine(t *testing.T) {
	t.Parallel()
	for want, public := range map[string]func(context.Context, string) (bool, error){
		"This repository is public, so anyone can read them there.": func(context.Context, string) (bool, error) { return true, nil },
		"Only people who can read this repository see them.":        func(context.Context, string) (bool, error) { return false, nil },
		"On a public repository anyone can read them there.":        func(context.Context, string) (bool, error) { return false, errors.New("down") },
	} {
		if got := (&Server{RepoPublic: public}).saveWorkLine(context.Background(), "acme/app"); !strings.Contains(got, want) || !strings.Contains(got, "side branches") {
			t.Errorf("%q lacks %q", got, want)
		}
	}
}

// Only someone who may change the setup can press it, and a press that can't
// be done changes nothing: neither the setting nor the repository.
func TestSetupSaveWorkRefused(t *testing.T) {
	t.Parallel()
	site, _, browser, f, fl := saveWorkApp(t, "write", "", map[string]string{})
	if _, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup"); !strings.Contains(body, `<button type="button" disabled>Save work as it goes</button> <span class="hint">Ask a repository admin.</span>`) {
		t.Errorf("a writer's button:\n%s", body)
	}
	if code, _ := pressSaveWork(t, browser, site.URL); code != http.StatusForbidden || len(f.written()) != 0 || len(heldWritten(fl)) != 0 {
		t.Errorf("a writer pressed: %d, wrote %q and %v", code, f.written(), heldWritten(fl))
	}

	site, _, browser, f, fl = saveWorkApp(t, "admin", "", map[string]string{})
	fl.set(&fl.org, levelsOrg, levels.SaveWork, levels.Entry{Value: config.SaveWorkOff, Lock: levels.Locked})
	if code, body := pressSaveWork(t, browser, site.URL); code < 400 || !strings.Contains(body, "Nothing was changed") || len(f.written()) != 0 || len(heldWritten(fl)) != 0 {
		t.Errorf("locked off above: %d, wrote %q and %v\n%s", code, f.written(), heldWritten(fl), body)
	}

	site, _, browser, f, fl = saveWorkApp(t, "admin", "", map[string]string{usageSettingsPath: `{"hooks": `})
	if code, body := pressSaveWork(t, browser, site.URL); code != http.StatusUnprocessableEntity || !strings.Contains(body, "isn't valid JSON, so Mergepace can't add to it") || len(f.written()) != 0 || len(heldWritten(fl)) != 0 {
		t.Errorf("settings that aren't JSON: %d, wrote %q and %v\n%s", code, f.written(), heldWritten(fl), body)
	}
}

// The settings the button writes are the ones the docs give to copy.
func TestSaveWorkSettingsAreTheDocs(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("../../docs/saved-work.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "```json\n"+saveSettings().snippet+"```") {
		t.Errorf("docs/saved-work.md doesn't hold these settings:\n%s", saveSettings().snippet)
	}
}

// The step's read of the default branch is kept, so the pages that count the
// steps don't each read the code host.
func TestSaveScriptIsReadOnce(t *testing.T) {
	t.Parallel()
	_, app, _, f, _ := saveWorkApp(t, "admin", config.SaveWorkOn, wired())
	ctx := context.Background()
	if on, known := app.saveScriptOnMain(ctx, "acme/app", false); on || known {
		t.Fatalf("read without being asked: %v %v", on, known)
	}
	if on, known := app.saveScriptOnMain(ctx, "acme/app", true); !on || !known {
		t.Fatalf("read: %v %v", on, known)
	}
	f.down = true
	if on, known := app.saveScriptOnMain(ctx, "acme/app", true); !on || !known {
		t.Fatalf("kept: %v %v", on, known)
	}
	now := app.Now()
	app.Now = func() time.Time { return now.Add(2 * usageMergedFor) }
	if on, known := app.saveScriptOnMain(ctx, "acme/app", true); !on || !known {
		t.Fatalf("a failed read forgot the last answer: %v %v", on, known)
	}
}
