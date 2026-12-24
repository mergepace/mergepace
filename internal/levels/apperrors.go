package levels

import (
	"errors"

	"github.com/mergepace/mergepace/internal/config"
)

// Errors from a team's own app (docs/design/errors/README.md, "Settings";
// #568), as level settings. Each is a ranked choice, strictest first, so a
// stricter level wins and a lock holds; a value Mergepace can't read
// counts as the strictest (off, names, list), never as not set:
//   - AppErrorsAct: off, then ask, then fix;
//   - AppErrorsHelperSees: names, then text. Only an organization admin
//     sets text (AppErrorsChangeError, asked by every save path);
//   - AppErrorsTasksIn: list, then issues.
//
// Who is offered the choice at all is the server file's app_errors.orgs
// (config.Config.AppErrorsOffered), never a level setting.
const (
	AppErrorsAct        Setting = "app_errors.act"
	AppErrorsHelperSees Setting = "app_errors.helper_sees"
	AppErrorsTasksIn    Setting = "app_errors.tasks_in"
)

// appErrorsDefs are the app_errors settings, added to defs after the
// others.
//
// AppErrorsHelperSees is registered together with the check that only an
// organization admin sets it to text (#568's review, #577): once a
// setting is in defs, every level save path (the settings API, the
// Settings pages, an organization's and a project's) takes it, so each of
// them asks AppErrorsChangeError before it saves (the web package's
// saveAt, which every save goes through).
var appErrorsDefs = []Def{
	rankedDef(AppErrorsAct, "Errors from your app", "none: new", "off, ask or fix",
		"off, then ask, then fix: lower levels can only move towards off", config.AppErrorsActs, config.CleanAppErrorsAct),
	rankedDef(AppErrorsHelperSees, "What the helper may see of errors", "none: new", "names or text",
		"names, then text: lower levels can only move towards names", config.AppErrorsSees, config.CleanAppErrorsSees),
	rankedDef(AppErrorsTasksIn, "Where error tasks go", "none: new", "list or issues",
		"list, then issues: lower levels can only move towards list", config.AppErrorsTasksIn, config.CleanAppErrorsTasksIn),
}

// appErrorsOrder is the order of an app_errors setting's values, strictest
// first; nil for another setting.
func appErrorsOrder(s Setting) []string {
	switch s {
	case AppErrorsAct:
		return config.AppErrorsActs
	case AppErrorsHelperSees:
		return config.AppErrorsSees
	case AppErrorsTasksIn:
		return config.AppErrorsTasksIn
	}
	return nil
}

// AppErrorsChangeError says why a person can't set s to v at a level, or
// nil. orgAdmin is whether they are an admin of the repository's
// organization, whatever their role in the repository: setting
// helper_sees to text (as Mergepace reads v) needs one, at every level.
// Turning it back to names, and every other value, follows the usual
// rules for who may change settings.
func AppErrorsChangeError(s Setting, v any, orgAdmin bool) error {
	if s != AppErrorsHelperSees || orgAdmin {
		return nil
	}
	if str, ok := v.(string); ok && config.CleanAppErrorsSees(str) == config.AppErrorsText {
		return errors.New(config.AppErrorsNeedsOrgAdmin)
	}
	return nil
}
