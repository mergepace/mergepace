package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Errors from a team's own app (docs/design/errors/README.md, "Settings";
// #568): app_errors.act, app_errors.helper_sees and app_errors.tasks_in,
// and the server file's app_errors.orgs. The helper's switch for them is
// helper_uses.errors (config_helperuses.go).
//
// Each value is read strictest first: a value Mergepace can't read counts
// as the strictest (off, names, list), never as not set. An organization
// the server's file doesn't offer the choice to acts as off, whatever its
// levels say (AppErrorsInForce).
type AppErrors struct {
	// Act is what happens with errors from the app: off (the default),
	// ask (make tasks, a person starts them) or fix (make tasks and let
	// agents fix them).
	Act string `yaml:"act"`
	// HelperSees is what the helper may see of an error: names (the
	// default: names from the code only) or text (the error's text too,
	// cleaned). Only an organization admin sets text
	// (AppErrorsChangeError).
	HelperSees string `yaml:"helper_sees"`
	// TasksIn is where the tasks go: list (the default, Mergepace's own
	// list) or issues (issues on the code host).
	TasksIn string `yaml:"tasks_in"`
	// Orgs is the server file's app_errors.orgs: the organizations offered
	// the choice, by name. Only the server's own file counts; none by
	// default.
	Orgs []string `yaml:"orgs"`
}

// AppErrorsValues are app_errors's three settings as Mergepace acts on
// them (Config.AppErrorsInForce): each one of its setting's values.
type AppErrorsValues struct {
	Act, HelperSees, TasksIn string
}

// app_errors.act's values, strictest first.
const (
	AppErrorsOff = "off"
	AppErrorsAsk = "ask"
	AppErrorsFix = "fix"
)

// app_errors.helper_sees's values, strictest first.
const (
	AppErrorsNames = "names"
	AppErrorsText  = "text"
)

// app_errors.tasks_in's values, strictest first.
const (
	AppErrorsList   = "list"
	AppErrorsIssues = "issues"
)

// AppErrorsActs, AppErrorsSees and AppErrorsTasksIn list each setting's
// values, strictest first: the first is the default and the one a value
// Mergepace can't read counts as.
var (
	AppErrorsActs    = []string{AppErrorsOff, AppErrorsAsk, AppErrorsFix}
	AppErrorsSees    = []string{AppErrorsNames, AppErrorsText}
	AppErrorsTasksIn = []string{AppErrorsList, AppErrorsIssues}
)

// MaxAppErrorsOrgs bounds the server file's app_errors.orgs, and
// MaxOrgName one name in it.
const (
	MaxAppErrorsOrgs = 1000
	MaxOrgName       = 100
)

// CleanAppErrorsAct, CleanAppErrorsSees and CleanAppErrorsTasksIn read a
// value as one of its setting's values, ignoring case and spaces: the
// strictest for anything else (fail closed).
func CleanAppErrorsAct(v string) string     { return cleanChoice(AppErrorsActs, v) }
func CleanAppErrorsSees(v string) string    { return cleanChoice(AppErrorsSees, v) }
func CleanAppErrorsTasksIn(v string) string { return cleanChoice(AppErrorsTasksIn, v) }

// AppErrorsOffered reports whether the server file c offers the choice to
// the organization named org (case ignored). Nobody is offered it by
// default.
func (c Config) AppErrorsOffered(org string) bool {
	org = strings.ToLower(strings.TrimSpace(org))
	if org == "" {
		return false
	}
	return slices.ContainsFunc(c.AppErrors.Orgs, func(o string) bool {
		return strings.ToLower(strings.TrimSpace(o)) == org
	})
}

// AppErrorsInForce is c's app_errors read as Mergepace acts on them, each
// value cleaned (the strictest for one it can't read). offered is whether
// the server's file offers the choice to c's organization
// (AppErrorsOffered): when it isn't, every value is the strictest, so the
// organization acts as off.
func (c Config) AppErrorsInForce(offered bool) AppErrorsValues {
	if !offered {
		return AppErrorsValues{Act: AppErrorsOff, HelperSees: AppErrorsNames, TasksIn: AppErrorsList}
	}
	return AppErrorsValues{
		Act:        CleanAppErrorsAct(c.AppErrors.Act),
		HelperSees: CleanAppErrorsSees(c.AppErrors.HelperSees),
		TasksIn:    CleanAppErrorsTasksIn(c.AppErrors.TasksIn),
	}
}

// AppErrorsError says what is wrong with a, or nil: each value is one of
// its setting's, or left out, and app_errors.orgs names organizations.
func AppErrorsError(a AppErrors) error {
	for _, f := range []struct {
		key, v string
		order  []string
	}{
		{"act", a.Act, AppErrorsActs},
		{"helper_sees", a.HelperSees, AppErrorsSees},
		{"tasks_in", a.TasksIn, AppErrorsTasksIn},
	} {
		if f.v != "" && !knownChoice(f.order, f.v) {
			return fmt.Errorf("app_errors.%s must be one of %s, not %q. Leave it out for %s", f.key, strings.Join(f.order, ", "), f.v, f.order[0])
		}
	}
	if len(a.Orgs) > MaxAppErrorsOrgs {
		return fmt.Errorf("app_errors.orgs lists %d organizations: list at most %d", len(a.Orgs), MaxAppErrorsOrgs)
	}
	for i, o := range a.Orgs {
		if !orgNameOK(o) {
			return fmt.Errorf("app_errors.orgs: entry %d must be an organization's name (up to %d letters, digits or - _ . with no spaces), not %q", i+1, MaxOrgName, o)
		}
	}
	return nil
}

// orgNameOK reports whether o can name an organization: not empty, at
// most MaxOrgName bytes, with no spaces or control characters.
func orgNameOK(o string) bool {
	o = strings.TrimSpace(o)
	if o == "" || len(o) > MaxOrgName {
		return false
	}
	for _, r := range o {
		if unicode.IsSpace(r) || unicode.IsControl(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// RepoAppErrorsOrgsRefused is the answer when a repository's own
// .mergepace.yml names app_errors.orgs: only the server's file does.
const RepoAppErrorsOrgsRefused = "app_errors.orgs in this repository's " + FileName + " doesn't count: only the server's own settings file says which organizations are offered errors from their app. Remove it from this file."

// RepoAppErrors reads only the app_errors section of a repository's own
// .mergepace.yml (b), as RepoAlerts does, and refuses app_errors.orgs
// there (RepoAppErrorsOrgsRefused): it never counts from a repository's
// file, whatever it says. A file that can't be parsed says nothing here;
// the readers of the keys Mergepace acts on report it.
func RepoAppErrors(b []byte) error {
	if len(b) > maxRepoFile {
		return nil
	}
	var f struct {
		AppErrors yaml.Node `yaml:"app_errors"`
	}
	if err := yaml.NewDecoder(bytes.NewReader(b)).Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	if f.AppErrors.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(f.AppErrors.Content); i += 2 {
		if strings.TrimSpace(f.AppErrors.Content[i].Value) == "orgs" {
			return errors.New(RepoAppErrorsOrgsRefused)
		}
	}
	return nil
}

// AppErrorsLooser says what gets looser when app_errors goes from was to
// now, each line starting "Looser:" (the design's "Going to fix shows
// Looser: first"); nil when nothing does. helper is the name of the helper
// that would get the error's text, as people read it. Both sides are read
// as Mergepace acts on them (AppErrorsInForce with the choice offered), so
// a value it can't read counts as the strictest.
func AppErrorsLooser(was, now Config, helper string) []string {
	w, n := was.AppErrorsInForce(true), now.AppErrorsInForce(true)
	var out []string
	if choiceRank(AppErrorsActs, n.Act) > choiceRank(AppErrorsActs, w.Act) {
		if n.Act == AppErrorsFix {
			out = append(out, "Looser: agents may start fixing errors from your app without you starting them.")
		} else {
			out = append(out, "Looser: errors from your app become tasks.")
		}
	}
	if choiceRank(AppErrorsSees, n.HelperSees) > choiceRank(AppErrorsSees, w.HelperSees) {
		if helper = strings.TrimSpace(helper); helper == "" {
			helper = "the helper"
		}
		out = append(out, fmt.Sprintf("Looser: %s gets the text of errors from your app, cleaned and cut to 500 characters. A name or a detail can still get through.", helper))
	}
	if choiceRank(AppErrorsTasksIn, n.TasksIn) > choiceRank(AppErrorsTasksIn, w.TasksIn) {
		out = append(out, "Looser: tasks for errors from your app become issues on the code host. On a public repository they hold names from the code only.")
	}
	return out
}

// AppErrorsNeedsOrgAdmin is the answer when someone who isn't an
// organization admin lets the helper see an error's text.
const AppErrorsNeedsOrgAdmin = "Only an organization admin can let the helper see the text of errors from your app. Ask an admin of your organization to change it."

// AppErrorsChangeError says why the person can't change app_errors from
// was to now, or nil. orgAdmin is whether they are an admin of the
// repository's organization, whatever their role in the repository:
// turning helper_sees to text needs one.
func AppErrorsChangeError(was, now Config, orgAdmin bool) error {
	if orgAdmin {
		return nil
	}
	if now.AppErrorsInForce(true).HelperSees == AppErrorsText && was.AppErrorsInForce(true).HelperSees != AppErrorsText {
		return errors.New(AppErrorsNeedsOrgAdmin)
	}
	return nil
}

// choiceRank is v's place in order, strictest first; values are cleaned first.
func choiceRank(order []string, v string) int { return slices.Index(order, v) }
