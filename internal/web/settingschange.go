package web

// ".mergepace.yml changes open a pull request" (#3024, on #2993's base in
// repochange.go): the first run's task label, Setup's status issue and
// Agents › CI's start event each turn one switch on. One button opens the
// pull request (or finds the one already open) and takes the person to it,
// where they merge. The change is merged into the file already there: only
// the missing lines are added, every comment, order and value stays, and a
// setting already set to something else is never changed
// (config.MergeSettings). When Mergepace can't open it, the page says why
// and shows the copy steps, as before.

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
)

// settingsChange is one switch a button turns on.
type settingsChange struct {
	// Name is the form value and the branch: mergepace/<Name>.
	Name    string
	Setting config.Setting
	// Title and Why make the pull request: what it adds, and what that
	// does, in words for the people who merge it.
	Title, Why string
}

// The changes a person can open from a button.
var settingsChanges = map[string]settingsChange{
	"create-label": {Name: "create-label", Setting: config.CreateLabelSetting,
		Title: "Let Mergepace create the task label",
		Why:   "Mergepace then creates the label agents take tasks by, once. It writes nothing to your repository before this is merged."},
	"status-issue": {Name: "status-issue", Setting: config.StatusIssueSetting,
		Title: "Turn on Mergepace's status issue",
		Why:   "Mergepace then keeps one issue up to date with what needs a person, instead of sending alerts."},
	"start-event": {Name: "start-event", Setting: config.StartEventSetting,
		Title: "Let Mergepace start agents from CI",
		Why:   "Mergepace then asks your CI to start agents when there is work for them."},
}

// settingsChangePath is where the buttons post.
func settingsChangePath(repo string) string { return repoPath(repo) + "/settings-change" }

// settingsChangeAction is the button's address for change, which sends the
// person back to back (a page of repo's, or "/") if the pull request
// couldn't be opened.
func settingsChangeAction(repo, change, back string) string {
	return settingsChangePath(repo) + "?change=" + url.QueryEscape(change) + "&back=" + url.QueryEscape(back)
}

// ymlStop is a change that can't be opened because of the file
// itself; Code and Now say it again on the page after the redirect.
type ymlStop struct {
	changeStop
	// Code is "yaml" (the file can't be added to) or "set" (the setting
	// has another value; Now is that value).
	Code, Now string
}

var settingValue = regexp.MustCompile(`^[A-Za-z0-9._-]{1,24}$`)

// settingEdit is the Edit that turns the setting on in .mergepace.yml.
func settingEdit(st config.Setting) func([]byte, bool) ([]byte, error) {
	return func(old []byte, found bool) ([]byte, error) {
		out, already, err := config.MergeSettings(old, found, st)
		if err != nil {
			return nil, &ymlStop{Code: "yaml", changeStop: changeStop{err.Error() + ". Fix the file, or add the lines by hand below."}}
		}
		if len(already) > 0 {
			now := already[0].Now
			if !settingValue.MatchString(now) {
				now = "something else"
			}
			return nil, &ymlStop{Code: "set", Now: now, changeStop: changeStop{settingSetText(st, now)}}
		}
		return out, nil
	}
}

func settingSetText(st config.Setting, now string) string {
	return "Already set to " + now + ": " + st.Dotted() + " in " + config.FileName + ". Mergepace never changes a value you set; change it there if you want it on."
}

// change makes the pull request's content.
func (c settingsChange) change(who string) repoChange {
	why := c.Why
	if who != "" {
		why += " " + who + " asked for it on Mergepace."
	}
	body := openedPullBody(why, "", "", "", "Merge it to turn it on.",
		"Turns on `"+c.Setting.Dotted()+"` in `"+config.FileName+"`. Only that line is added: everything else in the file stays as it is.")
	return repoChange{
		Name:  c.Name,
		Title: c.Title,
		Body:  body,
		Files: []changeFile{{Path: config.FileName, Edit: settingEdit(c.Setting)}},
	}
}

// settingsBack is where to send the person when nothing was opened: only
// the repository's own pages, or the home page.
func settingsBack(repo, back string) string {
	if q := strings.TrimPrefix(back, settingsAt(repo, "")); q != back && !strings.ContainsAny(q, "\\\r\n/?") {
		return back // one of its panels in Settings
	}
	if back == "/" || strings.HasPrefix(back, repoPath(repo)+"/") && !strings.ContainsAny(back, "\\\r\n") && !strings.HasPrefix(back, repoPath(repo)+"//") {
		return back
	}
	return setupAt(repo)
}

// settingsChangePress is the button: it opens the pull request and sends
// the person to it; when nothing was opened, back to the page with why.
func (s *Server) settingsChangePress(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("name")
	c, ok := settingsChanges[r.FormValue("change")]
	if !ok {
		http.Error(w, "Mergepace doesn't know this change. Go back and press the button again.", http.StatusBadRequest)
		return
	}
	back := settingsBack(repo, r.FormValue("back"))
	ok, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		http.Error(w, problem, http.StatusServiceUnavailable)
		return
	case !ok:
		http.Error(w, "Only the repository's admins can do this.", http.StatusForbidden)
		return
	}
	who := s.user(r)
	opened, err := s.openRepoChange(r.Context(), repo, c.change(who), who)
	if err != nil {
		q := url.Values{"change": {c.Name}, "why": {"retry"}}
		var ss *ymlStop
		var stop *changeStop
		switch {
		case errors.As(err, &ss):
			q.Set("why", ss.Code)
			if ss.Now != "" {
				q.Set("now", ss.Now)
			}
		case errors.As(err, &stop):
			switch stop.Why {
			case changeNoWrite:
				q.Set("why", "write")
			case changeBusy:
				q.Set("why", "busy")
			case changeNoApp:
				q.Set("why", "token")
			}
		default:
			s.Log.Warn("setup: opening a settings change", "repo", repo, "change", c.Name, "err", err)
		}
		goTo(w, r, withQuery(back, q))
		return
	}
	if opened.Same || !strings.HasPrefix(opened.URL, "https://") && !strings.HasPrefix(opened.URL, "http://") {
		// Already on the default branch: the step is done on the next read.
		goTo(w, r, back)
		return
	}
	goTo(w, r, opened.URL)
}

// withQuery adds q to path (which may have a query already).
func withQuery(path string, q url.Values) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + q.Encode()
}

// settingsWhy is the line a page shows after a press of change's button
// that opened nothing, from the query the redirect carried; "" when there
// is none for this change.
func settingsWhy(q url.Values, c settingsChange) string {
	if q.Get("change") != c.Name {
		return ""
	}
	switch q.Get("why") {
	case "write":
		return changeNoWrite
	case "busy":
		return changeBusy
	case "token":
		return changeNoApp
	case "yaml":
		return config.FileName + " can't be added to: it isn't a valid list of settings. Fix the file, or add the lines by hand below."
	case "set":
		now := q.Get("now")
		if !settingValue.MatchString(now) {
			now = "something else"
		}
		return settingSetText(c.Setting, now)
	case "retry":
		return changeFailed
	}
	return ""
}
