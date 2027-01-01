package web

import (
	"io/fs"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/docs/guide"
	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/deploy"
)

// The reference pages under /docs/reference are checked against the code,
// so they can't drift: a settings key, an API path or an MCP tool that
// exists in code but not on its page fails here, and so does a page that
// documents one the code doesn't have. The command line's flags are checked
// in cmd/mergepace (reference_docs_test.go).

// refPage reads one reference page's Markdown source.
func refPage(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(guide.Files, "reference/"+name+".md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// settingKeys walks a settings struct the way its YAML decoder reads it and
// records every key path: leaves (the settings themselves) and groups (the
// sections above them). A map's keys show as "<source>" and a list's items
// add no path segment.
func settingKeys(t reflect.Type, prefix string, leaves, all map[string]bool) {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := strings.Split(f.Tag.Get("yaml"), ",")
		name := tag[0]
		if name == "-" {
			continue
		}
		// ",inline" puts a struct's keys beside its parent's, as the YAML
		// decoder reads them: no path segment of its own.
		if slices.Contains(tag[1:], "inline") && f.Type.Kind() == reflect.Struct {
			settingKeys(f.Type, prefix, leaves, all)
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		p := name
		if prefix != "" {
			p = prefix + "." + name
		}
		all[p] = true
		ft := f.Type
		for {
			switch ft.Kind() {
			case reflect.Pointer, reflect.Slice:
				ft = ft.Elem()
				continue
			case reflect.Map:
				all[p] = true
				p += ".<source>"
				all[p] = true
				ft = ft.Elem()
				continue
			}
			break
		}
		if ft.Kind() == reflect.Struct {
			settingKeys(ft, p, leaves, all)
		} else {
			leaves[p] = true
		}
	}
}

// Every setting in the settings file is on the settings page, and the page
// names no setting the file doesn't have.
func TestReferenceSettingsKeys(t *testing.T) {
	t.Parallel()

	leaves, all := map[string]bool{}, map[string]bool{}
	settingKeys(reflect.TypeOf(config.Config{}), "", leaves, all)
	// merge.train and merge.train_size are read on their own (Train is
	// yaml:"-"), so the walk can't see them: add them by name.
	for _, k := range config.TrainKeys {
		leaves[k], all[k] = true, true
	}
	if len(leaves) < 40 {
		t.Fatalf("found only %d settings; the walk is broken", len(leaves))
	}
	page := refPage(t, "settings-file")
	for _, k := range sortedKeys(leaves) {
		if !strings.Contains(page, "`"+k+"`") {
			t.Errorf("settings page doesn't document %s", k)
		}
	}
	// lock: is read by Lock's own UnmarshalYAML, so the walk can't see its
	// keys (all fields are yaml:"-"): add them by hand.
	lockKeys := []string{"lock.merge.mode", "lock.merge.floor", "lock.<setting>.mode"}
	for _, k := range lockKeys {
		all[k] = true
	}
	tops := map[string]bool{}
	for k := range all {
		tops[strings.Split(k, ".")[0]] = true
	}
	// A dotted name in code style whose first part is a setting: it must be
	// a setting (or a section) the file has.
	token := regexp.MustCompile("`([a-z_]+(?:\\.[a-z_<>]+)+)`")
	for _, m := range token.FindAllStringSubmatch(page, -1) {
		if tops[strings.Split(m[1], ".")[0]] && !all[m[1]] {
			t.Errorf("settings page documents %s, which the settings file doesn't have", m[1])
		}
	}
	// lock: has no keys the walk can see (Lock reads its own YAML), so its
	// keys are checked by name: lock.merge.mode, lock.merge.floor and
	// lock.<setting>.mode, with each setting it takes named in its row.
	lock := page[strings.Index(page, "### lock"):]
	for _, k := range lockKeys {
		if !strings.Contains(lock, "`"+k+"`") {
			t.Errorf("settings page doesn't document %s", k)
		}
	}
	for _, s := range config.LockSettings {
		if !strings.Contains(lock, "`"+s.Name+"`") {
			t.Errorf("settings page doesn't say lock: takes %s", s.Name)
		}
	}
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Every API path an agent may call is on the API page, and the page names
// no /api/v1 path the server doesn't have.
func TestReferenceAPIPaths(t *testing.T) {
	t.Parallel()

	known := map[string]bool{
		// Registered apart from apiMethods (api.go apiRoutes).
		"/api/v1/starts/{start_id}":               true,
		"/api/v1/starts/{start_id}/end":           true,
		"/api/v1/references/{id}":                 true,
		"/api/v1/repos/{owner}/{name}/agent-plan": true,
		"/api/v1/notifications":                   true,
		"/api/v1/digest":                          true,
		// The signed task webhook (taskhook.go), without an access key.
		"/api/v1/tasks/hook/{owner}/{name}": true,
		// The signed errors webhook (internal/apperrors), registered
		// apart from apiMethods.
		strings.TrimPrefix(apperrors.Route, "POST "): true,
		// The signed preview webhook (internal/deploy, #1523).
		strings.TrimPrefix(deploy.HookRoute, "POST "): true,
		// The settings API (levels.go): several methods per address.
		"/api/v1/settings":                               true,
		"/api/v1/levels/settings/{setting}":              true,
		"/api/v1/levels/settings/{setting}/lock/preview": true,
		"/api/v1/levels/settings/{setting}/lock":         true,
		"/api/v1/levels/settings/{setting}/restore":      true,
		// The workspaces API (workspacesapi.go): its settings mirror those
		// above, named by the workspace's slug.
		"/api/v1/workspaces":                           true,
		"/api/v1/workspaces/{slug}":                    true,
		"/api/v1/workspaces/{slug}/settings/{setting}": true,
		// Their old addresses (workspace_routes.go): still answering,
		// with a Deprecation header.
		"/api/v1/orgs":                           true,
		"/api/v1/orgs/{slug}":                    true,
		"/api/v1/orgs/{slug}/settings/{setting}": true,
		// The projects API (projects.go projectsRoutes).
		"/api/v1/projects":                   true,
		"/api/v1/projects/preview":           true,
		"/api/v1/projects/{id}":              true,
		"/api/v1/projects/{id}/repos":        true,
		"/api/v1/projects/{id}/undo/preview": true,
		"/api/v1/projects/{id}/undo":         true,
		// The People API (people.go peopleRoutes).
		"/api/v1/levels/people":              true,
		"/api/v1/levels/people/invites":      true,
		"/api/v1/levels/people/invites/{id}": true,
		// The company sign-in's (companysetup.go companySetupRoutes).
		"/api/v1/levels/company-sign-in/groups": true,
		"/api/v1/levels/company-sign-in/sync":   true,
		"/api/v1/invites/preview":               true,
		"/api/v1/invites/accept":                true,
		// The launcher API (launchers.go), the integrations API
		// (integrations.go) and CI sign-in (ciLogin.go).
		"/api/v1/launchers":                                              true,
		"/api/v1/launchers/{id}":                                         true,
		"/api/v1/launchers/{id}/pause":                                   true,
		"/api/v1/launchers/{id}/resume":                                  true,
		"/api/v1/launchers/{id}/tier":                                    true,
		"/api/v1/launchers/{id}/test":                                    true,
		"/api/v1/launchers/{id}/set-up-again":                            true,
		"/api/v1/launchers/pause-all":                                    true,
		"/api/v1/launchers/resume-all":                                   true,
		"/api/v1/launchers/settings":                                     true,
		"/api/v1/ci-login":                                               true,
		"/api/v1/repos/{owner}/{name}/integrations":                      true,
		"/api/v1/repos/{owner}/{name}/integrations/{integration}":        true,
		"/api/v1/repos/{owner}/{name}/integrations/{integration}/secret": true,
		"/api/v1/repos/{owner}/{name}/integrations/{integration}/test":   true,
		// A workspace's own connections (integrations.go integrationRoutes).
		"/api/v1/workspaces/{slug}/integrations":                      true,
		"/api/v1/workspaces/{slug}/integrations/{integration}":        true,
		"/api/v1/workspaces/{slug}/integrations/{integration}/secret": true,
		"/api/v1/workspaces/{slug}/integrations/{integration}/test":   true,
	}
	for p := range apiMethods {
		known[p] = true
	}
	page := refPage(t, "agent-tools-and-api")
	for p := range known {
		if !strings.Contains(page, p) {
			t.Errorf("API page doesn't document %s", p)
		}
	}
	// Every /api/v1 path the page names must be one the server has.
	token := regexp.MustCompile(`/api/v1/[a-z0-9/{}_.-]+`)
	for _, tok := range token.FindAllString(page, -1) {
		tok = strings.TrimSuffix(tok, "/")
		if !known[tok] && !known[strings.TrimSuffix(tok, ".")] {
			t.Errorf("API page documents %s, which the server doesn't have", tok)
		}
	}
}

// Every MCP tool the connector offers is on the tools page, by name.
func TestReferenceMCPTools(t *testing.T) {
	t.Parallel()

	s := &Server{}
	tools := s.mcpToolList(httptest.NewRequest("POST", "/mcp", nil))
	if len(tools) < 10 {
		t.Fatalf("found only %d tools; the list is broken", len(tools))
	}
	page := refPage(t, "agent-tools-and-api")
	known := map[string]bool{}
	for _, tool := range tools {
		known[tool.Name] = true
		if !strings.Contains(page, "`"+tool.Name+"`") {
			t.Errorf("tools page doesn't document the %s tool", tool.Name)
		}
	}
	// And the page names no tool the connector doesn't offer.
	named := pageTools(page)
	if len(named) < len(tools) {
		t.Fatalf("found only %d tools on the page; the parser is broken", len(named))
	}
	for _, name := range named {
		if !known[name] {
			t.Errorf("tools page documents the %s tool, which the connector doesn't offer", name)
		}
	}
}

// pageTools are the tools the tools page documents: the first cell of each
// table row under its "## Tools" heading, in code style.
func pageTools(page string) []string {
	var out []string
	in := false
	cell := regexp.MustCompile("^\\| `([^`]+)` \\|")
	for _, line := range strings.Split(page, "\n") {
		if strings.HasPrefix(line, "## ") {
			in = strings.TrimSpace(line) == "## Tools"
			continue
		}
		if m := cell.FindStringSubmatch(line); in && m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

func TestPageTools(t *testing.T) {
	t.Parallel()

	page := "| `outside` | before |\n## Tools\n| Tool | What |\n|---|---|\n| `one` | x |\n| `two` | y |\nText `three`.\n## API\n| `POST /x` | z |\n"
	if got := pageTools(page); !reflect.DeepEqual(got, []string{"one", "two"}) {
		t.Errorf("pageTools = %v", got)
	}
}
