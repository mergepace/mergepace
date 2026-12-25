package launcher

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
)

const (
	testKey  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	otherKey = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

func good() Launcher {
	return Launcher{
		ID: "l-0a1b2c3d4e5f", Repo: "acme/app", Kind: "webhook", Role: RoleBuilder,
		URL: "https://hooks.example.com/start", Secret: "s3cret-token-value",
		Created: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), CreatedBy: "octo",
	}
}

func TestValidate(t *testing.T) {
	if err := good().Validate(); err != nil {
		t.Fatalf("good launcher: %v", err)
	}
	sealed := good()
	sealed.Secret, sealed.Sealed = "", []byte{1, 2, 3}
	if err := sealed.Validate(); err != nil {
		t.Fatalf("launcher with only its sealed secret: %v", err)
	}
	reviewer := good()
	reviewer.Role = RoleReviewer
	if err := reviewer.Validate(); err != nil {
		t.Fatalf("reviewer: %v", err)
	}

	for _, c := range []struct {
		name   string
		change func(*Launcher)
		want   string
	}{
		{"no ID", func(l *Launcher) { l.ID = " " }, "no ID"},
		{"unknown role", func(l *Launcher) { l.Role = "manager" }, `"builder" or "reviewer"`},
		{"empty role", func(l *Launcher) { l.Role = "" }, `"builder" or "reviewer"`},
		{"repo without owner", func(l *Launcher) { l.Repo = "app" }, "owner/name"},
		{"repo with three parts", func(l *Launcher) { l.Repo = "acme/app/x" }, "owner/name"},
		{"repo with ..", func(l *Launcher) { l.Repo = "acme/.." }, "owner/name"},
		{"repo with a space", func(l *Launcher) { l.Repo = "acme/my app" }, "owner/name"},
		{"no kind", func(l *Launcher) { l.Kind = "" }, "kind"},
		{"kind with spaces", func(l *Launcher) { l.Kind = "web hook" }, "kind"},
		{"http URL", func(l *Launcher) { l.URL = "http://hooks.example.com/start" }, "https://"},
		{"URL without host", func(l *Launcher) { l.URL = "https:///start" }, "https://"},
		{"relative URL", func(l *Launcher) { l.URL = "/start" }, "https://"},
		{"URL that doesn't parse", func(l *Launcher) { l.URL = "https://exa mple.com/%zz" }, "https://"},
		{"URL with a password", func(l *Launcher) { l.URL = "https://u:p@hooks.example.com/" }, "https://"},
		{"URL with a line break", func(l *Launcher) { l.URL = "https://hooks.example.com/\n" }, "https://"},
		{"no secret", func(l *Launcher) { l.Secret = "" }, "paste the connection's secret"},
		{"secret too long", func(l *Launcher) { l.Secret = strings.Repeat("a", MaxSecret+1) }, "longer than 4096 bytes"},
		{"secret with a line break", func(l *Launcher) { l.Secret = "abc\ndef" }, "control character"},
		{"secret with a tab", func(l *Launcher) { l.Secret = "abc\tdef" }, "control character"},
		{"secret with a NUL", func(l *Launcher) { l.Secret = "abc\x00def" }, "control character"},
		{"creator with a line break", func(l *Launcher) { l.CreatedBy = "octo\nx" }, "control characters"},
	} {
		l := good()
		c.change(&l)
		err := l.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error saying %q", c.name, err, c.want)
		}
	}

	longest := good()
	longest.Secret = strings.Repeat("a", MaxSecret)
	if err := longest.Validate(); err != nil {
		t.Fatalf("secret of exactly %d bytes: %v", MaxSecret, err)
	}

	// Several problems are all named at once.
	l := good()
	l.Role, l.URL = "x", "http://a"
	err := l.Validate()
	if err == nil || !strings.Contains(err.Error(), "role") || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("two problems: %v", err)
	}
}

// A launcher secret's size limit is the integrations base's
// (internal/integration/secret), which seals it.
func TestMaxSecretIsTheSharedOne(t *testing.T) {
	if MaxSecret != secret.MaxSecret {
		t.Fatalf("MaxSecret %d, shared %d", MaxSecret, secret.MaxSecret)
	}
}

func TestFormattingHidesTheSecret(t *testing.T) {
	s, _ := secret.NewSealer(testKey)
	l := good()
	l.Sealed = s.Seal(l.ID, l.Secret)
	sealedHex := fmt.Sprintf("%x", l.Sealed)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T %v"} {
		for _, v := range []any{l, &l, []Launcher{l}, map[string]Launcher{"a": l}} {
			out := fmt.Sprintf(verb, v)
			if strings.Contains(out, l.Secret) || strings.Contains(out, sealedHex) || strings.Contains(out, fmt.Sprint(l.Sealed[:4])) {
				t.Errorf("Sprintf(%q, %T) shows the secret: %s", verb, v, out)
			}
		}
	}
	if !strings.Contains(fmt.Sprint(l), "l-0a1b2c3d4e5f") || !strings.Contains(fmt.Sprint(l), "acme/app") {
		t.Errorf("String() should still say which launcher it is: %s", l)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("saved", "launcher", l)
	slog.New(slog.NewTextHandler(&buf, nil)).Info("saved", "launcher", &l)
	if strings.Contains(buf.String(), l.Secret) || strings.Contains(buf.String(), "Sealed") {
		t.Errorf("log shows the secret: %s", buf.String())
	}
	b, _ := json.Marshal(l)
	if strings.Contains(string(b), l.Secret) || strings.Contains(string(b), "Sealed") {
		t.Errorf("JSON shows the secret: %s", b)
	}
}

func TestStartIDs(t *testing.T) {
	re := regexp.MustCompile(`^s-[0-9a-f]{10}$`)
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := NewStartID()
		if !re.MatchString(id) {
			t.Fatalf("start ID %q doesn't look like s-xxxxxxxxxx", id)
		}
		if seen[id] {
			t.Fatalf("start ID %q repeated after %d tries", id, i)
		}
		seen[id] = true
	}
	if id := NewID(); !regexp.MustCompile(`^l-[0-9a-f]{12}$`).MatchString(id) {
		t.Fatalf("launcher ID %q", id)
	}
}

func TestResultValid(t *testing.T) {
	for _, r := range []Result{ResultSent, ResultPending, ResultLimited, ResultFailed} {
		if !r.Valid() {
			t.Errorf("%q should be valid", r)
		}
	}
	if Result("done").Valid() || Result("").Valid() {
		t.Error("unknown results should be refused")
	}
}

func TestLauncherIDLimit(t *testing.T) {
	l := good()
	l.ID = "l-" + strings.Repeat("a", MaxID-2)
	if err := l.Validate(); err != nil {
		t.Fatalf("a %d-character ID: %v", MaxID, err)
	}
	l.ID += "a"
	if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "longer than 64 characters") {
		t.Fatalf("a long ID: %v", err)
	}
	l.ID = "l-1\n2"
	if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "control character") || strings.Contains(err.Error(), "has no ID") {
		t.Fatalf("an ID with a line break: %v", err)
	}
	l.ID = " "
	if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "has no ID") {
		t.Fatalf("a blank ID: %v", err)
	}
}

func TestURLNeedsAHost(t *testing.T) {
	l := good()
	for _, u := range []string{"https://:443/start", "https:///start", "https://"} {
		l.URL = u
		if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "https://") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestStartValidate(t *testing.T) {
	ok := Start{ID: NewStartID(), Repo: "acme/app", Role: RoleReviewer, At: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, want string
		edit       func(*Start)
	}{
		{"no ID", "start ID", func(s *Start) { s.ID = "" }},
		{"no prefix", "start ID", func(s *Start) { s.ID = "0123456789" }},
		{"upper-case hex", "start ID", func(s *Start) { s.ID = "s-ABCDEF0123" }},
		{"not hex", "start ID", func(s *Start) { s.ID = "s-xyz" }},
		{"no repository", "owner/name", func(s *Start) { s.Repo = "" }},
		{"bad repository", "owner/name", func(s *Start) { s.Repo = "acme/.." }},
		{"unknown role", "role", func(s *Start) { s.Role = "admin" }},
		{"no time", "no time", func(s *Start) { s.At = time.Time{} }},
	} {
		s := ok
		c.edit(&s)
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it to mention %q", c.name, err, c.want)
		}
	}
}

func TestRunsAsIsALogin(t *testing.T) {
	for login, ok := range map[string]bool{"": true, "octo": true, "Octo-Cat-1": true, "-octo": false, "octo cat": false, "a/b": false, "x" + strings.Repeat("y", 39): false} {
		l := Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: RoleBuilder, URL: "https://hooks.example.com/x", RunsAs: login}
		err := l.Validate()
		if refused := err != nil && strings.Contains(err.Error(), "runs_as"); refused == ok {
			t.Errorf("runs_as %q: %v", login, err)
		}
	}
}

func TestUsableForChecksTheRepositoryID(t *testing.T) {
	l := good()
	l.Host, l.RepoID = "github.com", "42"
	if err := l.Validate(); err != nil {
		t.Fatalf("launcher with an ID: %v", err)
	}
	for _, c := range []struct {
		name, repo, host, id string
		want                 error
	}{
		{"same repository", "acme/app", "github.com", "42", nil},
		{"any case", "ACME/App", "github.com", "42", nil},
		{"renamed or transferred keeps it", "other/new-name", "github.com", "42", nil},
		{"same name, new repository", "acme/app", "github.com", "43", ErrReplaced},
		{"same ID on another host", "acme/app", "ghe.example.com", "42", ErrReplaced},
		{"another repository", "acme/web", "github.com", "7", ErrOtherRepo},
		{"current ID unknown", "acme/app", "github.com", "", ErrRepoIDUnknown},
		{"host unknown", "acme/app", "", "42", ErrRepoIDUnknown},
	} {
		if err := l.UsableFor(c.repo, c.host, c.id); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}

	old := good() // saved before IDs were kept
	if err := old.UsableFor("acme/app", "github.com", "42"); !errors.Is(err, ErrNoRepoID) {
		t.Errorf("launcher without an ID: %v, want ErrNoRepoID", err)
	}
	if err := old.UsableFor("acme/web", "github.com", "42"); !errors.Is(err, ErrOtherRepo) {
		t.Errorf("launcher without an ID, other name: %v, want ErrOtherRepo", err)
	}
	if ErrReplaced.Error() != "This repository was replaced (different ID); its old settings, connections and access keys are not used." {
		t.Errorf("ErrReplaced's text changed: %q", ErrReplaced)
	}
}

func TestValidateRepoID(t *testing.T) {
	for _, c := range []struct{ host, id string }{
		{"github.com", ""}, {"", "42"}, {"git hub", "42"}, {"github.com", "4/2"},
		{"github.com", "4\n2"}, {strings.Repeat("h", MaxRepoID+1), "42"},
	} {
		l := good()
		l.Host, l.RepoID = c.host, c.id
		if err := l.Validate(); err == nil {
			t.Errorf("host %q, ID %q accepted", c.host, c.id)
		}
	}
}

func TestStartEventNamesAWorkflowFile(t *testing.T) {
	l := good()
	l.Kind, l.URL = KindStartEvent, "mergepace.yml"
	if err := l.Validate(); err != nil {
		t.Fatalf("start event launcher with a file name: %v", err)
	}
	for _, bad := range []string{"", "https://example.com/start", ".github/workflows/mergepace.yml", "..", "a b.yml", strings.Repeat("a", MaxTargetFile+1)} {
		l.URL = bad
		if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "workflow file") {
			t.Errorf("file %q: err %v, want one about the workflow file", bad, err)
		}
	}
}

// A launcher's roles: Role alone, or every role in Roles, Role among them.
func TestLauncherRoles(t *testing.T) {
	l := Launcher{Role: RoleBuilder}
	if got := l.Serves(); len(got) != 1 || got[0] != RoleBuilder || l.MultiRole() {
		t.Fatalf("one role: %v %v", got, l.MultiRole())
	}
	l.Roles = []Role{RoleBuilder, RoleReviewer}
	if !l.MultiRole() || len(l.Serves()) != 2 {
		t.Fatalf("two roles: %v", l.Serves())
	}
	for _, c := range []struct {
		role  Role
		roles []Role
		want  string
	}{
		{RoleBuilder, nil, ""},
		{RoleBuilder, []Role{RoleBuilder, RoleReviewer}, ""},
		{RoleReviewer, []Role{RoleBuilder}, "one of the roles"},
		{RoleBuilder, []Role{RoleBuilder, RoleBuilder}, "once"},
		{RoleBuilder, []Role{RoleBuilder, "admin"}, `"builder" or "reviewer"`},
	} {
		if got := checkRoles(c.role, c.roles); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s %v: %q, want %q", c.role, c.roles, got, c.want)
		}
	}
}

// A launcher with several roles validates for kinds that can serve
// several (a webhook), never for a worker or start event launcher, and
// prints every role it serves.
func TestLauncherSeveralRoles(t *testing.T) {
	l := good()
	l.Roles = []Role{RoleBuilder, RoleReviewer}
	if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "needs runs_as") {
		t.Fatalf("webhook with two roles and no runs_as: %v, want a refusal", err)
	}
	l.RunsAs = "octo"
	if err := l.Validate(); err != nil {
		t.Fatalf("webhook with two roles: %v", err)
	}
	if !l.ServesRole(RoleReviewer) || !l.ServesRole(RoleBuilder) || l.ServesRole("planner") {
		t.Fatalf("ServesRole: %v", l.Serves())
	}
	if !strings.Contains(l.String(), "builder+reviewer") {
		t.Fatalf("String doesn't name both roles: %s", l.String())
	}
	one := good()
	if one.ServesRole(RoleReviewer) || !one.ServesRole(RoleBuilder) {
		t.Fatalf("a launcher saved with one role serves only it: %v", one.Serves())
	}
	for _, kind := range []string{KindWorker, KindStartEvent} {
		w := good()
		w.Kind, w.URL, w.Roles = kind, "", []Role{RoleBuilder, RoleReviewer}
		if kind == KindStartEvent {
			w.URL = "mergepace.yml"
		}
		if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "one role") {
			t.Errorf("%s with two roles: %v, want a refusal", kind, err)
		}
		w.Roles = []Role{RoleBuilder}
		if err := w.Validate(); err != nil {
			t.Errorf("%s with one role: %v", kind, err)
		}
	}
}

// A launcher may serve the planner role, alone or with others (launch
// design, "Launchers serve several roles"); unknown roles are still
// refused, and a planner start can be recorded.
func TestPlannerRole(t *testing.T) {
	t.Parallel()
	alone := good()
	alone.Role = RolePlanner
	if err := alone.Validate(); err != nil {
		t.Fatalf("a planner launcher: %v", err)
	}
	if !alone.ServesRole(RolePlanner) || alone.ServesRole(RoleBuilder) || alone.MultiRole() {
		t.Fatalf("a planner launcher serves %v", alone.Serves())
	}
	all := good()
	all.Roles, all.RunsAs = []Role{RoleBuilder, RoleReviewer, RolePlanner}, "octo"
	if err := all.Validate(); err != nil {
		t.Fatalf("builder, reviewer and planner: %v", err)
	}
	if !strings.Contains(all.String(), "builder+reviewer+planner") {
		t.Fatalf("String doesn't name the planner: %s", all.String())
	}
	both := good()
	both.Role, both.Roles = RolePlanner, []Role{RolePlanner, RoleReviewer}
	if err := both.Validate(); err == nil || !strings.Contains(err.Error(), "needs runs_as") {
		t.Fatalf("planner and reviewer without runs_as: %v, want a refusal", err)
	}
	w := good()
	w.Kind, w.URL, w.Role = KindWorker, "", RolePlanner
	if err := w.Validate(); err != nil {
		t.Fatalf("a planner worker launcher: %v", err)
	}
	w.Roles = []Role{RolePlanner, RoleBuilder}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "one role") {
		t.Fatalf("a worker launcher with planner and builder: %v, want a refusal", err)
	}
	for _, r := range []Role{"planners", "Planner", "manager", ""} {
		l := good()
		l.Role = r
		if err := l.Validate(); err == nil || !strings.Contains(err.Error(), `"builder" or "reviewer" (or "planner"`) {
			t.Errorf("role %q: %v, want a refusal", r, err)
		}
		l = good()
		l.Roles, l.RunsAs = []Role{RoleBuilder, RolePlanner, r}, "octo"
		if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "each of the roles") {
			t.Errorf("roles with %q: %v, want a refusal", r, err)
		}
	}
	st := Start{ID: NewStartID(), Repo: "acme/app", Role: RolePlanner, At: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
	if err := st.Validate(); err != nil {
		t.Fatalf("a planner start: %v", err)
	}
}

// A launcher may serve the improver role, alone or with others (launch
// design, "More roles, started by Mergepace"); unknown roles are still
// refused, and an improver start can be recorded.
func TestImproverRole(t *testing.T) {
	t.Parallel()
	alone := good()
	alone.Role = RoleImprover
	if err := alone.Validate(); err != nil {
		t.Fatalf("an improver launcher: %v", err)
	}
	if !alone.ServesRole(RoleImprover) || alone.ServesRole(RoleBuilder) || alone.ServesRole(RoleReviewer) || alone.MultiRole() {
		t.Fatalf("an improver launcher serves %v", alone.Serves())
	}
	all := good()
	all.Roles, all.RunsAs = []Role{RoleBuilder, RoleReviewer, RolePlanner, RoleImprover}, "octo"
	if err := all.Validate(); err != nil {
		t.Fatalf("builder, reviewer, planner and improver: %v", err)
	}
	if !all.MultiRole() || !strings.Contains(all.String(), "builder+reviewer+planner+improver") {
		t.Fatalf("String doesn't name the improver: %s", all.String())
	}
	two := good()
	two.Role, two.Roles = RoleImprover, []Role{RoleImprover, RoleBuilder}
	if err := two.Validate(); err == nil || !strings.Contains(err.Error(), "needs runs_as") {
		t.Fatalf("improver and builder without runs_as: %v, want a refusal", err)
	}
	dup := good()
	dup.Roles, dup.RunsAs = []Role{RoleImprover, RoleImprover}, "octo"
	if err := dup.Validate(); err == nil || !strings.Contains(err.Error(), "once") {
		t.Fatalf("improver twice: %v, want a refusal", err)
	}
	w := good()
	w.Kind, w.URL, w.Role = KindWorker, "", RoleImprover
	if err := w.Validate(); err != nil {
		t.Fatalf("an improver worker launcher: %v", err)
	}
	w.Roles = []Role{RoleImprover, RoleReviewer}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "one role") {
		t.Fatalf("a worker launcher with improver and reviewer: %v, want a refusal", err)
	}
	for _, r := range []Role{"improvers", "Improver", "QA", "Security", "Triage", "triager"} {
		l := good()
		l.Role = r
		if err := l.Validate(); err == nil || !strings.Contains(err.Error(), `"planner", "improver", "qa", "security" or "triage"`) {
			t.Errorf("role %q: %v, want a refusal", r, err)
		}
		l = good()
		l.Roles, l.RunsAs = []Role{RoleBuilder, RoleImprover, r}, "octo"
		if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "each of the roles") {
			t.Errorf("roles with %q: %v, want a refusal", r, err)
		}
	}
	st := Start{ID: NewStartID(), Repo: "acme/app", Role: RoleImprover, At: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
	if err := st.Validate(); err != nil {
		t.Fatalf("an improver start: %v", err)
	}
}

// A launcher may serve the QA tester, security reviewer and triage roles,
// alone or with others (#5348, #5595), and their starts can be recorded;
// new launchers never serve them unless asked.
func TestQAAndSecurityRoles(t *testing.T) {
	t.Parallel()
	for _, role := range []Role{RoleQA, RoleSecurity, RoleTriage} {
		alone := good()
		alone.Role = role
		if err := alone.Validate(); err != nil {
			t.Fatalf("a %s launcher: %v", role, err)
		}
		if !alone.ServesRole(role) || alone.ServesRole(RoleBuilder) || alone.ServesRole(RoleReviewer) || alone.MultiRole() {
			t.Fatalf("a %s launcher serves %v", role, alone.Serves())
		}
		all := good()
		all.Roles, all.RunsAs = []Role{RoleBuilder, RoleReviewer, role}, "octo"
		if err := all.Validate(); err != nil || !strings.Contains(all.String(), "builder+reviewer+"+string(role)) {
			t.Fatalf("builder, reviewer and %s: %v %s", role, err, all.String())
		}
		two := good()
		two.Role, two.Roles = role, []Role{role, RoleBuilder}
		if err := two.Validate(); err == nil || !strings.Contains(err.Error(), "needs runs_as") {
			t.Fatalf("%s and builder without runs_as: %v, want a refusal", role, err)
		}
		w := good()
		w.Kind, w.URL, w.Role = KindWorker, "", role
		if err := w.Validate(); err != nil {
			t.Fatalf("a %s worker launcher: %v", role, err)
		}
		st := Start{ID: NewStartID(), Repo: "acme/app", Role: role, At: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
		if err := st.Validate(); err != nil {
			t.Fatalf("a %s start: %v", role, err)
		}
		for _, kind := range []string{"webhook", "claude_code_task"} {
			if slices.Contains(DefaultRolesFor(kind, true, true), role) {
				t.Errorf("%s: new launchers serve %s", kind, role)
			}
		}
	}
}

// TriageOnly holds only for a launcher that starts triage and nothing
// else (#5595): triage starts go only there.
func TestTriageOnly(t *testing.T) {
	t.Parallel()
	alone := good()
	alone.Role = RoleTriage
	if !alone.TriageOnly() {
		t.Fatal("a triage launcher isn't triage only")
	}
	listed := good()
	listed.Role, listed.Roles = RoleTriage, []Role{RoleTriage}
	if !listed.TriageOnly() {
		t.Fatal("a launcher whose roles are triage alone isn't triage only")
	}
	w := good()
	w.Kind, w.URL, w.Role = KindWorker, "", RoleTriage
	if !w.TriageOnly() {
		t.Fatal("a triage worker launcher isn't triage only")
	}
	for _, roles := range [][]Role{{RoleTriage, RoleBuilder}, {RoleBuilder, RoleTriage}, {RoleReviewer, RoleTriage}, {RoleSecurity, RoleTriage}} {
		l := good()
		l.Role, l.Roles, l.RunsAs = roles[0], roles, "octo"
		if l.TriageOnly() {
			t.Errorf("roles %v: triage only", roles)
		}
	}
	for _, r := range []Role{RoleBuilder, RoleReviewer, RolePlanner, RoleImprover, RoleQA, RoleSecurity, ""} {
		l := good()
		l.Role = r
		if l.TriageOnly() {
			t.Errorf("a %q launcher is triage only", r)
		}
	}
	for _, kind := range []string{"webhook", "claude_code_task", KindWorker, KindStartEvent} {
		for _, p := range []bool{false, true} {
			for _, i := range []bool{false, true} {
				if slices.Contains(DefaultRolesFor(kind, p, i), RoleTriage) {
					t.Errorf("%s (planner %v, improver %v): new launchers serve triage", kind, p, i)
				}
			}
		}
	}
}

// New launchers serve builder and reviewer unless their kind keeps one
// role.
func TestDefaultRoles(t *testing.T) {
	if got := DefaultRoles("webhook"); len(got) != 2 || got[0] != RoleBuilder || got[1] != RoleReviewer {
		t.Fatalf("webhook: %v", got)
	}
	if got := DefaultRoles("claude_code_task"); len(got) != 2 {
		t.Fatalf("claude_code_task: %v", got)
	}
	for _, kind := range []string{"webhook", "claude_code_task"} {
		if slices.Contains(DefaultRoles(kind), RolePlanner) {
			t.Errorf("%s: %v, want no planner while the planner setting is off", kind, DefaultRoles(kind))
		}
		if slices.Contains(DefaultRoles(kind), RoleImprover) {
			t.Errorf("%s: %v, want no improver until the improver setting is on", kind, DefaultRoles(kind))
		}
	}
	for _, kind := range []string{KindWorker, KindStartEvent} {
		if got := DefaultRoles(kind); got != nil {
			t.Errorf("%s: %v, want none (one role, asked for)", kind, got)
		}
	}
	l := good()
	l.Roles, l.RunsAs = DefaultRoles(l.Kind), "octo"
	if err := l.Validate(); err != nil {
		t.Fatalf("a new launcher with the default roles: %v", err)
	}
}

// With the repository's planner setting on, new launchers serve the
// planner too; kinds that keep one role still get none.
func TestDefaultRolesForPlanner(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"webhook", "claude_code_task"} {
		got := DefaultRolesFor(kind, true, false)
		if len(got) != 3 || got[0] != RoleBuilder || got[1] != RoleReviewer || got[2] != RolePlanner {
			t.Errorf("%s, planner on: %v", kind, got)
		}
		if got := DefaultRolesFor(kind, false, false); slices.Contains(got, RolePlanner) || len(got) != 2 {
			t.Errorf("%s, planner off: %v", kind, got)
		}
	}
	for _, kind := range []string{KindWorker, KindStartEvent} {
		if got := DefaultRolesFor(kind, true, false); got != nil {
			t.Errorf("%s: %v, want none (one role, asked for)", kind, got)
		}
	}
	l := good()
	l.Roles, l.RunsAs = DefaultRolesFor(l.Kind, true, false), "octo"
	if err := l.Validate(); err != nil {
		t.Fatalf("a new launcher with the planner: %v", err)
	}
}

// #2489: with the repository's improver setting on, new launchers serve
// the improver too, after the planner when that is on; with it off they
// don't, and kinds that keep one role still get none.
func TestDefaultRolesForImprover(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"webhook", "claude_code_task"} {
		if got := DefaultRolesFor(kind, false, true); !slices.Equal(got, []Role{RoleBuilder, RoleReviewer, RoleImprover}) {
			t.Errorf("%s, improver on: %v", kind, got)
		}
		if got := DefaultRolesFor(kind, true, true); !slices.Equal(got, []Role{RoleBuilder, RoleReviewer, RolePlanner, RoleImprover}) {
			t.Errorf("%s, planner and improver on: %v", kind, got)
		}
		if got := DefaultRolesFor(kind, true, false); slices.Contains(got, RoleImprover) {
			t.Errorf("%s, improver off: %v", kind, got)
		}
	}
	for _, kind := range []string{KindWorker, KindStartEvent} {
		if got := DefaultRolesFor(kind, true, true); got != nil {
			t.Errorf("%s: %v, want none (one role, asked for)", kind, got)
		}
	}
	l := good()
	l.Roles, l.RunsAs = DefaultRolesFor(l.Kind, true, true), "octo"
	if err := l.Validate(); err != nil {
		t.Fatalf("a new launcher with the planner and the improver: %v", err)
	}
	l.RunsAs = ""
	if err := l.Validate(); err == nil {
		t.Fatal("several roles with no runs_as: want refused")
	}
}

// A start is open to start_info while sent or pending, up to
// StartInfoWindow after it was made.
func TestStartOpen(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		result Result
		age    time.Duration
		want   bool
	}{
		{ResultSent, time.Minute, true},
		{ResultPending, StartInfoWindow, true},
		{ResultSent, StartInfoWindow + time.Second, false},
		{ResultFailed, time.Minute, false},
		{ResultLimited, time.Minute, false},
		{ResultSent, -time.Hour, false}, // made in the future: a wrong clock
	} {
		if got := (Start{Result: c.result, At: now.Add(-c.age)}).Open(now); got != c.want {
			t.Errorf("%s, %s old: %v, want %v", c.result, c.age, got, c.want)
		}
	}
}

// The refusals are shown to people as they are, so each is a full
// sentence.
func TestRepoIDErrorsAreSentences(t *testing.T) {
	for _, err := range []error{ErrReplaced, ErrNoRepoID, ErrRepoIDUnknown, ErrOtherRepo} {
		msg := err.Error()
		if msg == "" || msg[0] < 'A' || msg[0] > 'Z' || !strings.HasSuffix(msg, ".") {
			t.Errorf("%q: want a capital letter first and a full stop last", msg)
		}
	}
}

// Launcher IDs, URLs, secrets and repository IDs refuse invisible
// characters as well as control ones (route.PlainText's rule, #1964);
// accents and emoji still pass where the field allows them.
func TestValidateRefusesInvisibleCharacters(t *testing.T) {
	t.Parallel()
	hidden := map[string]string{
		"hangul filler":       "\u3164",
		"braille blank":       "\u2800",
		"zero width space":    "\u200b",
		"line separator":      "\u2028",
		"right-to-left":       "\u202e",
		"zero width joiner":   "\u200d",
		"halfwidth filler":    "\uffa0",
		"byte order mark":     string(rune(0xFEFF)),
		"paragraph separator": "\u2029",
	}
	for name, h := range hidden {
		for _, c := range []struct {
			field  string
			change func(*Launcher)
			want   string
		}{
			{"ID", func(l *Launcher) { l.ID = "l-0a1b" + h + "2c3d" }, "the launcher ID contains"},
			{"URL", func(l *Launcher) { l.URL = "https://hooks.example.com/st" + h + "art" }, "the URL contains"},
			{"secret", func(l *Launcher) { l.Secret = "s3cret" + h + "token" }, "the secret contains"},
			{"repository ID", func(l *Launcher) { l.Host, l.RepoID = "github.com", "4"+h+"2" }, "invisible or control characters"},
		} {
			l := good()
			c.change(&l)
			err := l.Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "invisible") {
				t.Errorf("%s in the %s: %v, want an error saying %q", name, c.field, err, c.want)
			}
		}
	}
	// The secret's error says what to do, and never shows the secret.
	l := good()
	l.Secret = "s3cret\u3164token"
	if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "paste only the secret") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("secret with a filler: %v", err)
	}

	ok := good()
	ok.URL = "https://hooks.example.com/café/🚀"
	ok.Secret = "sécret-🚀-token"
	if err := ok.Validate(); err != nil {
		t.Errorf("accents and emoji in the URL and secret: %v", err)
	}
}

// A launcher saved before the stricter check (#1964), holding a hidden
// character in its ID or URL, still loads and is used as before: only
// adding one runs Validate, and nothing that reads a loaded launcher
// refuses it (#1992).
func TestOldLauncherWithHiddenCharacterStillLoads(t *testing.T) {
	t.Parallel()
	old := good()
	old.ID = "l-0a1b\u31642c3d"
	old.URL = "https://hooks.example.com/st\u2028art"
	old.Secret, old.Sealed = "", []byte{1, 2, 3} // as storage gives it
	old.Host, old.RepoID = "github.com", "42"
	if err := old.UsableFor("acme/app", "github.com", "42"); err != nil {
		t.Fatalf("old launcher not usable: %v", err)
	}
	if !old.ServesRole(RoleBuilder) || TierOf(old) == "" {
		t.Fatalf("old launcher: serves %v, tier %q", old.Serves(), TierOf(old))
	}
	if s := old.String(); s == "" || strings.Contains(s, "s3cret") {
		t.Fatalf("old launcher described as %q", s)
	}
	// Adding it again is refused, saying what to fix.
	if err := old.Validate(); err == nil || !strings.Contains(err.Error(), "invisible") {
		t.Fatalf("adding it again: %v", err)
	}
}
