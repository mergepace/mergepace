package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Area is the kind of work an integration does. It is an open string: a
// new area needs no change here.
type Area string

// The areas known today.
const (
	AreaLauncher   Area = "launcher"    // starts agents
	AreaTaskSource Area = "task_source" // hands Mergepace tasks
	AreaNotifier   Area = "notifier"    // tells people something
	AreaUsage      Area = "usage"       // reports what agents used
	AreaCodeHost   Area = "code_host"   // holds the repositories
	AreaCI         Area = "ci"          // runs the tests
	AreaAgent      Area = "agent"       // the coding agent a worker runs
	AreaDocSource  Area = "doc_source"  // where documents agents may read come from
	AreaIdentity   Area = "identity"    // signs people in
	AreaModel      Area = "model"       // a language model recovery asks (docs/design/recovery)
	AreaErrorTool  Area = "error_tool"  // sends the errors a team's app hits (docs/design/errors)
)

// OptionKind is how an option is typed in.
type OptionKind string

// The option kinds.
const (
	OptionText   OptionKind = "text"
	OptionURL    OptionKind = "url"
	OptionList   OptionKind = "list"   // several values, one per line
	OptionChoice OptionKind = "choice" // one of Choices
	OptionNumber OptionKind = "number"
)

// Option is one setting a person gives an integration (an address, a
// project name, a list of labels). Nothing secret: secrets are SecretSpecs.
type Option struct {
	Key   string // stored name, e.g. "url"
	Label string // what the form shows, e.g. "Address"
	Help  string // one line under the field, in plain words
	Kind  OptionKind
	// Choices are the allowed values of an OptionChoice.
	Choices []string
	// Default is the value when the person gives none; "" for none.
	Default string
	// Clean gives a value (one entry, for a list) in the form it is saved in,
	// before Validate sees it; nil saves it as typed.
	Clean func(value string) string
	// Validate checks a value the person gave and says what to fix; nil
	// accepts any value of the right kind.
	Validate func(value string) error
}

// SecretSpec is one secret an integration keeps, sealed with
// secret.Sealer.
type SecretSpec struct {
	Key   string // stored name, e.g. "token"
	Label string // e.g. "Token"
	Help  string // where to find it or what it is for
	// Page is the service's own page where a person makes it, an https://
	// address; "" for none.
	Page string
	// Made is true when Mergepace makes the secret and shows it once (a
	// signing secret), false when the person pastes it (a token).
	Made bool
	// SignedIn is true for the tokens a sign-in with the service gives
	// (SignIn's Secret): never typed and never made, only kept from the
	// sign-in.
	SignedIn bool
	// Way names the way of connecting this secret belongs to ("button",
	// "key"), when an integration has more than one. Secrets of different
	// ways don't mix: saving one replaces the other, after asking.
	Way string
}

// WaysClash lists the keys among kept that belong to another way than the
// secrets in fresh, so saving fresh would replace them. Secrets with no Way
// never clash.
func (s Spec) WaysClash(kept []string, fresh []string) []string {
	way := map[string]string{}
	for _, sec := range s.Secrets {
		way[sec.Key] = sec.Way
	}
	freshWays := map[string]bool{}
	for _, k := range fresh {
		if way[k] != "" {
			freshWays[way[k]] = true
		}
	}
	var out []string
	for _, k := range kept {
		if w := way[k]; w != "" && len(freshWays) > 0 && !freshWays[w] {
			out = append(out, k)
		}
	}
	return out
}

// WayAsk is what to say when a save would replace the connection's way now
// with the other one: nothing changes until the person says yes.
func (s Spec) WayAsk(now string) string {
	button := "the button"
	if s.SignIn != nil {
		button = s.SignIn.Label
	}
	cur, other := "a key", button
	if now != "key" {
		cur, other = button, "a key"
	}
	return s.Title + " is connected with " + cur + " now. Using " + other + " instead replaces it, and it reads nothing until you connect it again. Send it again with \"replace\": true to go on, or leave it as it is."
}

// WayOf is the way a connection with the secrets set was made with, "" when
// none of them has one.
func (s Spec) WayOf(set []string) string {
	for _, sec := range s.Secrets {
		if sec.Way != "" && slices.Contains(set, sec.Key) {
			return sec.Way
		}
	}
	return ""
}

// Spec describes an integration: what it is, where its docs page is, and
// what a person gives it. Every adapter has one.
type Spec struct {
	Name  string // the registered name, e.g. "webhook"
	Title string // what pages show, e.g. "Webhook"
	// Tagline is an optional short line for the kind's tile on a page that
	// lists the ways to connect (e.g. "Claude Code in the cloud"). Any
	// adapter may set it; a page shows Title when it is empty.
	Tagline string
	Area    Area
	// Docs is the path of its docs page in this repository, e.g.
	// "docs/launchers/webhook.md".
	Docs    string
	Options []Option
	// Scope are the scope options: what a connection may reach in the
	// service (projects, teams, spaces), set by whoever adds it and
	// stored with the connection (docs/design/access, "Connections").
	// They are typed in like Options; an OptionList holds one entry per
	// line.
	Scope []Option
	// Reaches places one call in the scope (Guard): which scope option
	// and entry it reaches, or Reach{} when it reaches nothing a scope
	// names. ok false is a call it doesn't know, and it is refused. A
	// Spec with Scope options must have it; without them, it may be nil
	// (every call allowed).
	Reaches func(r Request) (reach Reach, ok bool)
	Secrets []SecretSpec
	// HostFolder is the git host's own folder where a repository file
	// (a pull request template, issue templates, CODEOWNERS …) also
	// counts, as a path from the repository root without a leading or
	// trailing "/" (a host adapter sets it; "" for none). Any adapter
	// may set it; nothing outside an adapter names a vendor's folder.
	HostFolder string
	// InstructionFiles are the agent instruction files the agent reads, as
	// paths from the repository root, with a trailing "/" for a folder (a
	// launcher kind sets it; nil for none). Mergepace tells people to
	// point them at AGENTS.md.
	InstructionFiles []string
	// SkillsFolder is the folder, from the repository root, where the
	// agent looks for skills (a launcher or agent adapter sets it; "" when
	// it reads the shared ".agents/skills" folder).
	SkillsFolder string
	// PutsSkills is whether Mergepace runs the agent a launcher starts
	// itself, so it puts the role's skills in place (a launcher kind
	// sets it). False for one that only starts an agent elsewhere (a
	// cloud routine, a webhook): skills are told in the answers only.
	PutsSkills bool
	// CanLimitSkills is whether an agent adapter can start the agent with
	// only the skills in the checkout (the skills_only setting). False
	// for one that can't: the worker then says so and the run goes on.
	CanLimitSkills bool
	// Steps are the setup steps a page shows to connect it, in order
	// (docs/design/ui, "Add an agent"): what to copy, what to paste and
	// into which Option or SecretSpec, and what a test says. A new kind is
	// a new Spec, not a new screen. Nil for an integration set up with
	// the plain fields alone.
	Steps []Step
	// Account, when set, says which of its options and secrets are a
	// sign-in other integrations of the same service can use too (see
	// Account); nil for none.
	Account *Account
	// SignIn, when set, is a sign-in with the service a connection can be
	// made with instead of typing a secret (a button such as "Connect with
	// Google"); nil for none. It is offered only where whoever runs the
	// server set up its app.
	SignIn *SignIn
}

// SignIn is how a person connects an integration by signing in with the
// service (OAuth with PKCE, internal/integration/oauthclient), picking
// there what it may read (docs/design/docsources, "Google Docs: a button
// first"). The adapter says the service's addresses and what it asks for;
// the server's file gives the app's ID and secret. Nothing outside the
// adapter names the service.
type SignIn struct {
	// Label is the button that starts it ("Connect with Google"), and More
	// the one that picks more ("Choose documents in Google").
	Label, More string
	// AuthorizeURL is the service's sign-in page and TokenURL its token
	// address, both https://.
	AuthorizeURL, TokenURL string
	// Scopes are the permissions asked for: the narrowest that reads what
	// is picked.
	Scopes []string
	// Params are more query parameters for the sign-in page (one that
	// shows the service's own chooser).
	Params map[string]string
	// Secret is the key of the SecretSpec (SignedIn) the tokens are kept
	// under, sealed.
	Secret string
	// ScopeKey is the scope option what the person picked is added to.
	ScopeKey string
	// Picked is what the person picked, from the query of their way back:
	// entries of ScopeKey, each checked by its Validate before it is kept.
	Picked func(q url.Values) []string
	// Who is the account the sign-in reads with, in words for the page
	// (an email address), read with its access token through client: a
	// read only.
	Who func(ctx context.Context, client *Client, token string) (string, error)
}

// CopyKey names a text Mergepace fills in for a person to copy (an
// address, a prompt). The page resolves it; the Spec never holds the text
// itself, and a key is never a secret.
type CopyKey string

// The texts a step can offer to copy. A new one is added here and to the
// page that resolves it.
const (
	CopyConnectorAddress CopyKey = "connector_address" // Mergepace's MCP connector address
	CopyPrompt           CopyKey = "prompt"            // the setup prompt for this repository
)

// copyKeys are the CopyKeys a page can resolve.
var copyKeys = map[CopyKey]bool{CopyConnectorAddress: true, CopyPrompt: true}

// StatusKey names a state a page shows on a step (is the connector added
// yet). The page resolves it.
type StatusKey string

// The states a step can show.
const (
	StatusConnector StatusKey = "connector" // the person's connector to Mergepace, added or not
)

var statusKeys = map[StatusKey]bool{StatusConnector: true}

// PickKey names a launcher-wide choice a page offers on a step, picked
// from a list rather than typed: these aren't an integration's own
// options, every launcher has them.
type PickKey string

// The choices a step can offer.
const (
	PickRoles  PickKey = "roles"   // which roles it starts (from Who works here)
	PickRunsAs PickKey = "runs_as" // whose account its pull requests come from
	PickTier   PickKey = "tier"    // light, standard or strong
)

var pickKeys = map[PickKey]bool{PickRoles: true, PickRunsAs: true, PickTier: true}

// Step is one setup step.
type Step struct {
	Title string // e.g. "Paste its Fire URL and token"
	Text  string // one or two plain sentences: what to do; "" for none
	// Acts are the acts of this step, one per line, in the order the
	// vendor's own page asks for them. "{repo}" in an act is the
	// repository the page is for.
	Acts []string
	// Status is a state the step shows, e.g. whether the connector is
	// added; "" for none.
	Status StatusKey
	// Copy is a text Mergepace fills in for the person to copy, named by
	// its key (never a secret); "" for none. CopyLabel is its button,
	// e.g. "Copy the prompt"; "" for plain "Copy".
	Copy      CopyKey
	CopyLabel string
	// Open is a page at the vendor the step links to, e.g. where to make
	// the routine: an https:// address with its link text.
	Open *Link
	// Fills are the keys of the Options and SecretSpecs the person pastes
	// or types in this step.
	Fills []string
	// Picks are the launcher-wide choices offered in this step.
	Picks []PickKey
	// ShowsOnce is the key of a secret Mergepace makes (SecretSpec.Made)
	// that this step shows once, when it is made; "" for none.
	ShowsOnce string
	// Test, when set, makes this the step that saves and tests the
	// connection, with what the test says.
	Test *TestTexts
}

// Link is a page outside Mergepace a step links to.
type Link struct {
	Label string // e.g. "Open claude.ai routines"
	URL   string // https:// only
}

// TestTexts are what a step's test shows, one at a time.
type TestTexts struct {
	Testing    string // while it waits, e.g. "Testing…"
	Connected  string // the started run called back
	Failed     string // the service refused the start
	NoCallBack string // started, but nothing called back in time
}

// Check says what is wrong with s, for tests: every adapter's test calls
// it on its Spec.
func (s Spec) Check() error {
	var problems []string
	if !ValidName(s.Name) {
		problems = append(problems, fmt.Sprintf("the name %q isn't a short lower-case name such as webhook", s.Name))
	}
	if strings.TrimSpace(s.Title) == "" {
		problems = append(problems, "it has no title")
	}
	if !ValidName(string(s.Area)) {
		problems = append(problems, fmt.Sprintf("the area %q isn't a short lower-case name such as launcher", s.Area))
	}
	if !strings.HasPrefix(s.Docs, "docs/") || !strings.HasSuffix(s.Docs, ".md") {
		problems = append(problems, fmt.Sprintf("the docs page %q isn't a docs/….md path", s.Docs))
	}
	keys := map[string]bool{}
	key := func(k string) {
		switch {
		case !ValidName(k):
			problems = append(problems, fmt.Sprintf("the key %q isn't a short lower-case name", k))
		case keys[k]:
			problems = append(problems, fmt.Sprintf("the key %q is used twice", k))
		}
		keys[k] = true
	}
	for _, o := range append(append([]Option(nil), s.Options...), s.Scope...) {
		key(o.Key)
		if strings.TrimSpace(o.Label) == "" {
			problems = append(problems, fmt.Sprintf("the option %q has no label", o.Key))
		}
		switch o.Kind {
		case OptionText, OptionURL, OptionList, OptionNumber:
		case OptionChoice:
			if len(o.Choices) == 0 {
				problems = append(problems, fmt.Sprintf("the choice %q has no choices", o.Key))
			}
		default:
			problems = append(problems, fmt.Sprintf("the option %q has the unknown kind %q", o.Key, o.Kind))
		}
	}
	if len(s.Scope) > 0 && s.Reaches == nil {
		problems = append(problems, "it has scope options but no Reaches to place each call in them")
	}
	for _, sec := range s.Secrets {
		key(sec.Key)
		if strings.TrimSpace(sec.Label) == "" {
			problems = append(problems, fmt.Sprintf("the secret %q has no label", sec.Key))
		}
	}
	problems = append(problems, s.stepProblems()...)
	problems = append(problems, s.fileProblems()...)
	problems = append(problems, s.accountProblems()...)
	problems = append(problems, s.signInProblems()...)
	if len(problems) > 0 {
		return errors.New("integration " + s.Name + ": " + strings.Join(problems, "; "))
	}
	return nil
}

// signInProblems says what is wrong with s's SignIn: an address that isn't
// https://, a missing part, or a Secret or ScopeKey s doesn't have.
func (s Spec) signInProblems() []string {
	si := s.SignIn
	if si == nil {
		return nil
	}
	var problems []string
	for _, a := range []string{si.AuthorizeURL, si.TokenURL} {
		if u, err := url.Parse(a); err != nil || u.Scheme != "https" || u.Host == "" {
			problems = append(problems, fmt.Sprintf("the sign-in address %q isn't https://", a))
		}
	}
	if strings.TrimSpace(si.Label) == "" || strings.TrimSpace(si.More) == "" {
		problems = append(problems, "the sign-in has no button labels")
	}
	if len(si.Scopes) == 0 || si.Picked == nil || si.Who == nil {
		problems = append(problems, "the sign-in needs its scopes, Picked and Who")
	}
	if !slices.ContainsFunc(s.Secrets, func(sec SecretSpec) bool { return sec.Key == si.Secret && sec.SignedIn && !sec.Made }) {
		problems = append(problems, fmt.Sprintf("the sign-in's secret %q isn't one of its secrets marked SignedIn", si.Secret))
	}
	if !slices.ContainsFunc(s.Scope, func(o Option) bool { return o.Key == si.ScopeKey && o.Kind == OptionList }) {
		problems = append(problems, fmt.Sprintf("the sign-in's scope %q isn't one of its list scope options", si.ScopeKey))
	}
	for _, sec := range s.Secrets {
		if sec.SignedIn && sec.Key != si.Secret {
			problems = append(problems, fmt.Sprintf("the secret %q is marked SignedIn but isn't the sign-in's", sec.Key))
		}
	}
	return problems
}

// fileProblems says what is wrong with s's HostFolder and
// InstructionFiles: a path that isn't inside the repository, or one that is
// given twice.
func (s Spec) fileProblems() []string {
	var problems []string
	if f := s.HostFolder; f != "" && (!repoPath(f) || strings.HasPrefix(f, "/") || strings.HasSuffix(f, "/")) {
		problems = append(problems, fmt.Sprintf("the host folder %q isn't a path inside the repository without a leading or trailing /", f))
	}
	seen := map[string]bool{}
	for _, f := range s.InstructionFiles {
		switch {
		case !repoPath(strings.TrimSuffix(f, "/")) || strings.HasPrefix(f, "/"):
			problems = append(problems, fmt.Sprintf("the instruction file %q isn't a path inside the repository", f))
		case seen[strings.ToLower(f)]:
			problems = append(problems, fmt.Sprintf("the instruction file %q is given twice", f))
		}
		seen[strings.ToLower(f)] = true
	}
	return problems
}

// repoPath reports whether p is a non-empty relative path with no "." or
// ".." part, no backslash and no control character.
func repoPath(p string) bool {
	if p == "" || strings.ContainsAny(p, "\\") {
		return false
	}
	for _, r := range p {
		if r < ' ' || r == 0x7f {
			return false
		}
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// stepProblems says what is wrong with s's Steps: a step with no title, a
// step that fills a key the Spec doesn't declare, a copy, state or choice
// no page knows, a secret offered to copy, a shown-once secret that
// Mergepace doesn't make, a link that isn't https, or a test missing one
// of its texts.
func (s Spec) stepProblems() []string {
	var problems []string
	options, secrets := map[string]bool{}, map[string]bool{}
	made := map[string]bool{}
	for _, o := range s.Options {
		options[o.Key] = true
	}
	for _, sec := range s.Secrets {
		secrets[sec.Key] = true
		made[sec.Key] = sec.Made
	}
	filled := map[string]bool{}
	for i, st := range s.Steps {
		name := fmt.Sprintf("step %d", i+1)
		if strings.TrimSpace(st.Title) == "" {
			problems = append(problems, name+" has no title")
		} else {
			name = fmt.Sprintf("step %d (%q)", i+1, st.Title)
		}
		for _, a := range st.Acts {
			if strings.TrimSpace(a) == "" {
				problems = append(problems, name+" has an empty act")
			}
		}
		if st.Status != "" && !statusKeys[st.Status] {
			problems = append(problems, fmt.Sprintf("%s shows the unknown state %q", name, st.Status))
		}
		switch {
		case st.Copy == "":
			if st.CopyLabel != "" {
				problems = append(problems, name+" has a copy button but nothing to copy")
			}
		case secrets[string(st.Copy)]:
			problems = append(problems, fmt.Sprintf("%s offers the secret %q to copy: a secret is never copied from a page (a secret Mergepace makes is ShowsOnce)", name, st.Copy))
		case !copyKeys[st.Copy]:
			problems = append(problems, fmt.Sprintf("%s offers the unknown text %q to copy", name, st.Copy))
		}
		if st.Open != nil && (strings.TrimSpace(st.Open.Label) == "" || !strings.HasPrefix(st.Open.URL, "https://") || strings.ContainsAny(st.Open.URL, " \t\r\n")) {
			problems = append(problems, fmt.Sprintf("%s links to %q: a link needs a label and an https:// address", name, st.Open.URL))
		}
		for _, k := range st.Fills {
			switch {
			case !options[k] && !secrets[k]:
				problems = append(problems, fmt.Sprintf("%s fills %q, which isn't one of its options or secrets", name, k))
			case made[k]:
				problems = append(problems, fmt.Sprintf("%s has the person paste %q, a secret Mergepace makes (use ShowsOnce)", name, k))
			case filled[k]:
				problems = append(problems, fmt.Sprintf("%s fills %q again", name, k))
			}
			filled[k] = true
		}
		for _, p := range st.Picks {
			if !pickKeys[p] {
				problems = append(problems, fmt.Sprintf("%s offers the unknown choice %q", name, p))
			}
		}
		if st.ShowsOnce != "" && !made[st.ShowsOnce] {
			problems = append(problems, fmt.Sprintf("%s shows %q once, which isn't a secret Mergepace makes", name, st.ShowsOnce))
		}
		if t := st.Test; t != nil {
			for _, txt := range []struct{ what, v string }{{"testing", t.Testing}, {"connected", t.Connected}, {"failed", t.Failed}, {"no call-back", t.NoCallBack}} {
				if strings.TrimSpace(txt.v) == "" {
					problems = append(problems, fmt.Sprintf("%s tests with no %s text", name, txt.what))
				}
			}
		}
	}
	return problems
}

// Account says that a connection's sign-in (a site, the account on it and
// its token) also works for other integrations of the same service, so a
// person who connected one types it once: the other's form offers "Use
// the same account" (docs/design/docsources, "One Atlassian account, typed
// once"). The adapter says which options and secrets are the account's;
// nothing outside it names the service.
type Account struct {
	// Group names the shared account: integrations whose Account has the
	// same Group can use each other's. A short lower-case name.
	Group string
	// Site is the site a connection's options sign in to, written the same
	// way by every integration of the group (like "https://acme.example");
	// "" when the options don't name one the group shares, and then
	// nothing is offered.
	Site func(options map[string]string) string
	// SiteOptions are the options that put a new connection on site.
	SiteOptions func(site string) map[string]string
	// Options are the keys of the options taken over as they are (an
	// account email). Each integration of the group names them alike.
	Options []string
	// Secrets are the keys of the secrets taken over (a token), named
	// alike by each integration of the group; never one Mergepace makes.
	Secrets []string
}

// SameAccount is what a new connection of to takes over from a saved
// connection of from with the options saved: to's options for from's
// site, with the account's own options copied, and the keys of the
// secrets to copy. ok is false when the two don't share an account (not
// the same group, the same integration, or a saved connection that names
// no shared site, or lacks an option taken over). The caller still checks
// the options against to (CheckOptions) and copies the secrets from the
// saved connection's own sealed copy into a new one.
func SameAccount(from Spec, saved map[string]string, to Spec) (options map[string]string, secrets []string, ok bool) {
	a, b := from.Account, to.Account
	if a == nil || b == nil || a.Group == "" || a.Group != b.Group || from.Name == to.Name || a.Site == nil || b.SiteOptions == nil || len(b.Secrets) == 0 {
		return nil, nil, false
	}
	site := a.Site(saved)
	if site == "" {
		return nil, nil, false
	}
	options = map[string]string{}
	for k, v := range b.SiteOptions(site) {
		options[k] = v
	}
	for _, k := range b.Options {
		v := strings.TrimSpace(saved[k])
		if v == "" || !slices.Contains(a.Options, k) {
			return nil, nil, false
		}
		options[k] = v
	}
	for _, k := range b.Secrets {
		if !slices.Contains(a.Secrets, k) {
			return nil, nil, false
		}
	}
	return options, slices.Clone(b.Secrets), true
}

// accountProblems says what is wrong with s's Account: a group that
// isn't a short name, no Site or SiteOptions, or a key that isn't one of
// its options or of the secrets a person gives.
func (s Spec) accountProblems() []string {
	a := s.Account
	if a == nil {
		return nil
	}
	var problems []string
	if !ValidName(a.Group) {
		problems = append(problems, fmt.Sprintf("the account group %q isn't a short lower-case name", a.Group))
	}
	if a.Site == nil || a.SiteOptions == nil {
		problems = append(problems, "its account has no Site or SiteOptions")
	}
	if len(a.Secrets) == 0 {
		problems = append(problems, "its account takes over no secret")
	}
	for _, k := range a.Options {
		if !slices.ContainsFunc(s.Options, func(o Option) bool { return o.Key == k }) {
			problems = append(problems, fmt.Sprintf("its account takes over %q, which isn't one of its options", k))
		}
	}
	for _, k := range a.Secrets {
		if !slices.ContainsFunc(s.Secrets, func(sec SecretSpec) bool { return sec.Key == k && !sec.Made }) {
			problems = append(problems, fmt.Sprintf("its account takes over %q, which isn't a secret a person gives it", k))
		}
	}
	return problems
}

// SignedInTokens are what a sign-in with a service (SignIn) keeps, sealed
// under its Secret: the access token, the refresh token and when the access
// token ends (zero when the service didn't say). Its String, GoString and
// Format never show the tokens.
type SignedInTokens struct {
	Access, Refresh string
	Expiry          time.Time
}

const hiddenTokens = "integration.SignedInTokens{hidden}"

func (SignedInTokens) String() string               { return hiddenTokens }
func (SignedInTokens) GoString() string             { return hiddenTokens }
func (t SignedInTokens) Format(f fmt.State, _ rune) { fmt.Fprint(f, hiddenTokens) }

// Encode is t as it is kept, to be sealed at once: never log or store it
// unsealed.
func (t SignedInTokens) Encode() string {
	b, _ := json.Marshal(struct {
		Access  string    `json:"a"`
		Refresh string    `json:"r,omitempty"`
		Expiry  time.Time `json:"e,omitzero"`
	}{t.Access, t.Refresh, t.Expiry})
	return string(b)
}

// DecodeSignedIn reads what Encode wrote; ok is false for anything else,
// or one with no access token.
func DecodeSignedIn(s string) (SignedInTokens, bool) {
	var t struct {
		Access  string    `json:"a"`
		Refresh string    `json:"r,omitempty"`
		Expiry  time.Time `json:"e,omitzero"`
	}
	if json.Unmarshal([]byte(s), &t) != nil || t.Access == "" {
		return SignedInTokens{}, false
	}
	return SignedInTokens{t.Access, t.Refresh, t.Expiry}, true
}
