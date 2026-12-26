package integration

import (
	"reflect"
	"strings"
	"sync"
	"testing"
)

type thing struct{ name string }

func (t *thing) Name() string { return t.name }

type named interface{ Name() string }

func mustPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: no panic", what)
		}
	}()
	f()
}

func TestRegistry(t *testing.T) {
	var r Registry[named]
	if got := r.Names(); len(got) != 0 {
		t.Fatalf("empty registry lists %v", got)
	}
	web, cc := &thing{"webhook"}, &thing{"agent_task"}
	r.Register(web)
	r.Register(cc)
	if got, want := r.Names(), []string{"agent_task", "webhook"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Names = %v, want %v", got, want)
	}
	if got := r.All(); len(got) != 2 || got[0] != named(cc) || got[1] != named(web) {
		t.Fatalf("All = %v, want name order", got)
	}
	if v, ok := r.Lookup("webhook"); !ok || v != named(web) {
		t.Fatalf("Lookup(webhook) = %v, %v", v, ok)
	}
	if _, ok := r.Lookup("nope"); ok {
		t.Fatal("Lookup found an unregistered name")
	}

	mustPanic(t, "repeated name", func() { r.Register(&thing{"webhook"}) })
	mustPanic(t, "empty name", func() { r.Register(&thing{""}) })
	mustPanic(t, "upper case and a space", func() { r.Register(&thing{"Web Hook"}) })
	mustPanic(t, "too long", func() { r.Register(&thing{strings.Repeat("a", 41)}) })
	mustPanic(t, "nil", func() { r.Register(nil) })
	if got := r.Names(); len(got) != 2 {
		t.Fatalf("a refused Register changed the list: %v", got)
	}
}

func TestRegistryConcurrent(t *testing.T) {
	var r Registry[named]
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			r.Register(&thing{"n" + strings.Repeat("x", i)})
		}()
		go func() {
			defer wg.Done()
			r.Lookup("n")
			r.All()
		}()
	}
	wg.Wait()
	if n := len(r.Names()); n != 20 {
		t.Fatalf("%d registered, want 20", n)
	}
}

func TestValidName(t *testing.T) {
	for name, want := range map[string]bool{
		"webhook": true, "agent_task": true, "a": true, "0x-1": true, strings.Repeat("a", 40): true,
		"": false, "Webhook": false, "-webhook": false, "_a": false, "web hook": false, "web.hook": false,
		strings.Repeat("a", 41): false, "é": false,
	} {
		if ValidName(name) != want {
			t.Errorf("ValidName(%q) = %v, want %v", name, !want, want)
		}
	}
}

func goodSpec() Spec {
	return Spec{
		Name: "webhook", Title: "Webhook", Area: AreaLauncher, Docs: "docs/launchers/webhook.md",
		Options: []Option{
			{Key: "url", Label: "Address", Kind: OptionURL},
			{Key: "mode", Label: "Mode", Kind: OptionChoice, Choices: []string{"a", "b"}, Default: "a"},
		},
		Secrets: []SecretSpec{
			{Key: "signing_secret", Label: "Signing secret", Made: true},
			{Key: "token", Label: "Token"},
		},
		Steps: []Step{
			{Title: "The connector", Status: StatusConnector, Copy: CopyConnectorAddress},
			{Title: "Make it", Copy: CopyPrompt, CopyLabel: "Copy the prompt", Open: &Link{Label: "Open it", URL: "https://example.com/new"}},
			{Title: "Paste", Fills: []string{"url", "token"}, Picks: []PickKey{PickRoles, PickRunsAs, PickTier}},
			{Title: "The secret", ShowsOnce: "signing_secret"},
			{Title: "Save and test", Test: &TestTexts{Testing: "Testing…", Connected: "Connected", Failed: "Test failed", NoCallBack: "No call-back"}},
		},
	}
}

// HostFolder and InstructionFiles are optional, and accept a folder with a
// trailing slash for an instruction file.
func TestSpecFiles(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.HostFolder = ".host"
	s.InstructionFiles = []string{"AGENT.md", ".tool/rules/"}
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
}

// Tagline is optional and doesn't make a Spec invalid.
func TestSpecTagline(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.Tagline = "Runs in the cloud"
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestSpecCheck(t *testing.T) {
	if err := goodSpec().Check(); err != nil {
		t.Fatal(err)
	}
	// An area is an open string: a new one needs no change here.
	s := goodSpec()
	s.Area = "chat_relay"
	if err := s.Check(); err != nil {
		t.Fatalf("new area: %v", err)
	}
	for name, c := range map[string]struct {
		change func(*Spec)
		want   string
	}{
		"bad name":           {func(s *Spec) { s.Name = "Web Hook" }, "name"},
		"no title":           {func(s *Spec) { s.Title = " " }, "title"},
		"bad area":           {func(s *Spec) { s.Area = "" }, "area"},
		"docs elsewhere":     {func(s *Spec) { s.Docs = "README.md" }, "docs page"},
		"option no label":    {func(s *Spec) { s.Options[0].Label = "" }, "no label"},
		"unknown kind":       {func(s *Spec) { s.Options[0].Kind = "colour" }, "unknown kind"},
		"choice, none":       {func(s *Spec) { s.Options[1].Choices = nil }, "no choices"},
		"bad key":            {func(s *Spec) { s.Options[0].Key = "URL" }, "key"},
		"key twice":          {func(s *Spec) { s.Secrets[0].Key = "url" }, "used twice"},
		"secret no label":    {func(s *Spec) { s.Secrets[0].Label = "" }, "no label"},
		"host folder up":     {func(s *Spec) { s.HostFolder = "../x" }, "host folder"},
		"host folder slash":  {func(s *Spec) { s.HostFolder = ".host/" }, "host folder"},
		"instruction rooted": {func(s *Spec) { s.InstructionFiles = []string{"/AGENT.md"} }, "instruction file"},
		"instruction dotdot": {func(s *Spec) { s.InstructionFiles = []string{"a/../b.md"} }, "instruction file"},
		"instruction twice":  {func(s *Spec) { s.InstructionFiles = []string{"A.md", "a.md"} }, "given twice"},
		// Steps (docs/design/ui, "Add an agent").
		"step no title":     {func(s *Spec) { s.Steps[2].Title = " " }, "step 3 has no title"},
		"fills unknown key": {func(s *Spec) { s.Steps[2].Fills = []string{"url", "password"} }, `fills "password", which isn't one of its options or secrets`},
		"fills a scope key": {func(s *Spec) {
			s.Scope = []Option{{Key: "team", Label: "Team", Kind: OptionText}}
			s.Steps[2].Fills = []string{"team"}
		}, `fills "team"`},
		"fills twice":           {func(s *Spec) { s.Steps[0].Fills = []string{"url"} }, `fills "url" again`},
		"pastes a made secret":  {func(s *Spec) { s.Steps[2].Fills = []string{"signing_secret"} }, "a secret Mergepace makes"},
		"secret to copy":        {func(s *Spec) { s.Steps[1].Copy = "token" }, `offers the secret "token" to copy`},
		"made secret to copy":   {func(s *Spec) { s.Steps[1].Copy = "signing_secret" }, `offers the secret "signing_secret" to copy`},
		"unknown copy":          {func(s *Spec) { s.Steps[1].Copy = "api_key" }, `unknown text "api_key"`},
		"copy label, no copy":   {func(s *Spec) { s.Steps[1].Copy = "" }, "nothing to copy"},
		"unknown state":         {func(s *Spec) { s.Steps[0].Status = "weather" }, `unknown state "weather"`},
		"unknown pick":          {func(s *Spec) { s.Steps[2].Picks = []PickKey{"colour"} }, `unknown choice "colour"`},
		"shows a pasted secret": {func(s *Spec) { s.Steps[3].ShowsOnce = "token" }, `shows "token" once, which isn't a secret Mergepace makes`},
		"shows unknown secret":  {func(s *Spec) { s.Steps[3].ShowsOnce = "nope" }, `shows "nope" once`},
		"http link":             {func(s *Spec) { s.Steps[1].Open = &Link{Label: "Open", URL: "http://example.com/"} }, "https:// address"},
		"link no label":         {func(s *Spec) { s.Steps[1].Open = &Link{URL: "https://example.com/"} }, "needs a label"},
		"test no failed":        {func(s *Spec) { t := *s.Steps[4].Test; t.Failed = ""; s.Steps[4].Test = &t }, "no failed text"},
		"test no call-back":     {func(s *Spec) { t := *s.Steps[4].Test; t.NoCallBack = " "; s.Steps[4].Test = &t }, "no no call-back text"},
	} {
		s := goodSpec()
		s.Options = append([]Option(nil), s.Options...)
		s.Secrets = append([]SecretSpec(nil), s.Secrets...)
		s.Steps = append([]Step(nil), s.Steps...)
		c.change(&s)
		if err := s.Check(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error about %q", name, err, c.want)
		}
	}
}

// The doc source area is known, and a Spec in it is sound.
func TestSpecDocSourceArea(t *testing.T) {
	t.Parallel()
	if AreaDocSource != "doc_source" {
		t.Fatalf("AreaDocSource = %q, want doc_source", AreaDocSource)
	}
	s := Spec{Name: "web", Title: "Web page", Area: AreaDocSource, Docs: "docs/doc-sources/web.md"}
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
}

// The identity area is known, and a Spec in it is sound.
func TestSpecIdentityArea(t *testing.T) {
	t.Parallel()
	if AreaIdentity != "identity" {
		t.Fatalf("AreaIdentity = %q, want identity", AreaIdentity)
	}
	s := Spec{Name: "oidc", Title: "Company sign-in", Area: AreaIdentity, Docs: "docs/identity/oidc.md"}
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
}

// The model area is known, and a Spec in it is sound (docs/design/recovery).
func TestSpecModelArea(t *testing.T) {
	t.Parallel()
	if AreaModel != "model" {
		t.Fatalf("AreaModel = %q, want model", AreaModel)
	}
	s := Spec{Name: "chat", Title: "A chat model", Area: AreaModel, Docs: "docs/guide/reference/model-connections.md",
		Secrets: []SecretSpec{{Key: "key", Label: "Key"}}}
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
}

// accountSpec is a Spec that shares the "acct" account: its site is the
// "site" option, the "who" option and the "key" secret are the account's.
func accountSpec(name string) Spec {
	return Spec{Name: name, Title: strings.ToUpper(name), Area: AreaDocSource, Docs: "docs/" + name + ".md",
		Options: []Option{{Key: "site", Label: "Site", Kind: OptionURL}, {Key: "who", Label: "Who", Kind: OptionText}},
		Secrets: []SecretSpec{{Key: "key", Label: "Key"}},
		Account: &Account{Group: "acct", Options: []string{"who"}, Secrets: []string{"key"},
			Site:        func(o map[string]string) string { return strings.ToLower(o["site"]) },
			SiteOptions: func(site string) map[string]string { return map[string]string{"site": site + "/" + name} }}}
}

// Two integrations of one account: the new one gets its own options for
// the saved one's site, the account's options and the keys of its secrets;
// anything else (another group, the same integration, no site, no option
// taken over, no Account) shares nothing.
func TestSameAccount(t *testing.T) {
	t.Parallel()
	a, b := accountSpec("one"), accountSpec("two")
	saved := map[string]string{"site": "HTTPS://S.EXAMPLE", "who": " me@example.com "}
	options, secrets, ok := SameAccount(a, saved, b)
	if !ok || !reflect.DeepEqual(options, map[string]string{"site": "https://s.example/two", "who": "me@example.com"}) || !reflect.DeepEqual(secrets, []string{"key"}) {
		t.Fatalf("SameAccount = %v %v %v", options, secrets, ok)
	}
	other := accountSpec("three")
	other.Account.Group = "else"
	none := accountSpec("four")
	none.Account = nil
	for name, c := range map[string]struct {
		from  Spec
		saved map[string]string
		to    Spec
	}{
		"another group":   {a, saved, other},
		"itself":          {a, saved, a},
		"no site":         {a, map[string]string{"who": "me@example.com"}, b},
		"no account here": {a, map[string]string{"site": "https://s.example"}, b},
		"no Account":      {none, saved, b},
		"to no Account":   {a, saved, none},
	} {
		if options, _, ok := SameAccount(c.from, c.saved, c.to); ok {
			t.Errorf("%s: shared, with %v", name, options)
		}
	}
}

// Check refuses an Account it can't use: a group that isn't a short
// name, no Site, no secret, or keys the Spec doesn't have.
func TestSpecCheckAccount(t *testing.T) {
	t.Parallel()
	if err := accountSpec("one").Check(); err != nil {
		t.Fatal(err)
	}
	for want, change := range map[string]func(*Account){
		"account group":                  func(a *Account) { a.Group = "Not A Name" },
		"no Site or SiteOptions":         func(a *Account) { a.Site = nil },
		"takes over no secret":           func(a *Account) { a.Secrets = nil },
		`"nope", which isn't one of its`: func(a *Account) { a.Options = []string{"nope"} },
		`"who", which isn't a secret`:    func(a *Account) { a.Secrets = []string{"who"} },
	} {
		s := accountSpec("one")
		acc := *s.Account
		change(&acc)
		s.Account = &acc
		if err := s.Check(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	made := accountSpec("one")
	made.Secrets[0].Made = true
	if err := made.Check(); err == nil || !strings.Contains(err.Error(), "isn't a secret a person gives it") {
		t.Errorf("a made secret taken over: %v", err)
	}
}
