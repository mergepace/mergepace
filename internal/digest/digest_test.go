package digest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/integration/sign"
	"github.com/mergepace/mergepace/internal/stats"
)

var since = time.Date(2026, 11, 16, 20, 30, 0, 0, time.UTC)

func facts() Facts {
	return Facts{
		Repo: "acme/app", Since: since, Until: since.Add(24 * time.Hour),
		Merged: []Pull{
			{Number: 12, Title: "fix: login\n<!channel> @everyone", MergedAt: since.Add(time.Hour)},
			{Number: 14, Title: "feat: export", MergedAt: since.Add(2 * time.Hour)},
		},
		Stuck:      []Line{{Text: "PR #20: review not started", Link: "https://mp.example/r/acme/app"}},
		NeedsYou:   []Line{{Text: "#21 waits for your approval."}},
		TasksReady: 4,
		Agents:     []string{"octo/builder-1", "octo/reviewer\u202e-1"},
		Running:    "0123456789abcdef",
		Link:       "https://mp.example/r/acme/app/digest",
	}
}

// The digest is built from fixed facts: counts, lists, titles cleaned.
func TestBuild(t *testing.T) {
	t.Parallel()
	d := Build(facts())
	if d.Merged.Count != 2 || len(d.Merged.Pulls) != 2 || d.Merged.Pulls[0].Title != "Login <!channel> @everyone" {
		t.Errorf("merged: %+v", d.Merged)
	}
	if len(d.Stuck) != 1 || len(d.NeedsYou) != 1 || d.TasksReady != 4 || d.Agents.Count != 2 || d.Agents.Names[1] != "octo/reviewer-1" {
		t.Errorf("digest: %+v", d)
	}
	if d.Version != "0123456789abcdef" || d.Main.TestsFailing || d.Quiet() {
		t.Errorf("version %q, main %+v, quiet %v", d.Version, d.Main, d.Quiet())
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"repo":"acme/app"`, `"merged":{"count":2`, `"tasks_ready":4`, `"needs_you":[`, `"agents_seen":{"count":2`, `"version":"0123456789abcdef"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("JSON lacks %s: %s", want, b)
		}
	}
	if empty := Build(Facts{Repo: "acme/app"}); empty.Version != "unknown" || empty.Merged.Pulls == nil || empty.Stuck == nil || empty.Agents.Names == nil {
		t.Errorf("empty digest: %+v", empty)
	}
}

// Lists are capped; counts stay whole.
func TestBuildCaps(t *testing.T) {
	t.Parallel()
	f := facts()
	f.Merged, f.Stuck, f.Agents = nil, nil, nil
	for i := range MaxPulls + 5 {
		f.Merged = append(f.Merged, Pull{Number: i + 1, Title: strings.Repeat("x", 500)})
	}
	for range MaxLines + 5 {
		f.Stuck = append(f.Stuck, Line{Text: "stuck"})
	}
	for range MaxAgents + 5 {
		f.Agents = append(f.Agents, "a")
	}
	d := Build(f)
	if d.Merged.Count != MaxPulls+5 || len(d.Merged.Pulls) != MaxPulls || len(d.Stuck) != MaxLines || d.Agents.Count != MaxAgents+5 || len(d.Agents.Names) != MaxAgents {
		t.Errorf("caps: merged %d/%d, stuck %d, agents %d/%d", d.Merged.Count, len(d.Merged.Pulls), len(d.Stuck), d.Agents.Count, len(d.Agents.Names))
	}
	if n := len([]rune(d.Merged.Pulls[0].Title)); n != MaxTitle {
		t.Errorf("title is %d characters, want %d", n, MaxTitle)
	}
}

// The text shows counts, numbers and Mergepace's own words, never a
// title or an agent name (outside text).
func TestText(t *testing.T) {
	t.Parallel()
	text := Build(facts()).Text()
	for _, want := range []string{"acme/app", "Mon 16 Nov, 20:30 UTC", "acme/app: 2 merged, 1 needs you, 1 stuck, tests pass on main.", "- Merged: #12, #14", "Stuck now: 1", "PR #20: review not started", "Needs you: 1", "Tasks ready: 4", "Agents seen: 2", "Mergepace version: 0123456", "Open: https://mp.example/r/acme/app/digest"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	for _, never := range []string{"login", "<!channel>", "@everyone", "export", "octo"} {
		if strings.Contains(text, never) {
			t.Errorf("text holds outside text %q:\n%s", never, text)
		}
	}
	f := facts()
	f.Unread = []string{"merged"}
	if text := Build(f).Text(); !strings.Contains(text, "Couldn't read: the merged pull requests") {
		t.Errorf("unread not said:\n%s", text)
	}
}

// Nothing is sent when nothing happened and nothing is stuck; anything
// that happened, waits or couldn't be read is worth sending.
func TestQuiet(t *testing.T) {
	t.Parallel()
	quiet := Facts{Repo: "acme/app", Since: since, Until: since.Add(24 * time.Hour), TasksReady: 3}
	if !Build(quiet).Quiet() {
		t.Error("a day with nothing but tasks ready isn't quiet")
	}
	for name, change := range map[string]func(*Facts){
		"merged":    func(f *Facts) { f.Merged = []Pull{{Number: 1}} },
		"stuck":     func(f *Facts) { f.Stuck = []Line{{Text: "x"}} },
		"needs you": func(f *Facts) { f.NeedsYou = []Line{{Text: "x"}} },
		"applied":   func(f *Facts) { f.Applied = []Line{{Text: "Mergepace did x."}} },
		"agents":    func(f *Facts) { f.Agents = []string{"a"} },
		"main red":  func(f *Facts) { f.MainRed = true },
		"unread":    func(f *Facts) { f.Unread = []string{"stuck"} },
	} {
		f := quiet
		change(&f)
		if Build(f).Quiet() {
			t.Errorf("%s: quiet, want sent", name)
		}
	}
}

func TestClean(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"a\nb\tc":            "a b c",
		"x\u200by\u202ez":    "xyz",
		"\xff ok":            "� ok",
		"  spaced   words  ": "spaced words",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

// The send time is in the repository's time zone, by name, so 20:30 stays
// 20:30 across daylight saving; each repository is put off by its own
// fixed offset within Spread.
func TestSchedule(t *testing.T) {
	t.Parallel()
	s, err := ParseSchedule("20:30", "America/Toronto")
	if err != nil {
		t.Fatal(err)
	}
	toronto, _ := time.LoadLocation("America/Toronto")
	off := Offset("acme/app")
	if off < 0 || off >= Spread || off != Offset("ACME/app") {
		t.Fatalf("offset %s", off)
	}
	// Summer (UTC-4) and winter (UTC-5): the same local time.
	for _, day := range []time.Time{time.Date(2026, 7, 1, 0, 0, 0, 0, toronto), time.Date(2026, 12, 1, 0, 0, 0, 0, toronto)} {
		at := time.Date(day.Year(), day.Month(), day.Day(), 20, 30, 0, 0, toronto).Add(off)
		if _, _, ok := s.Due("acme/app", at.Add(-time.Second)); ok {
			t.Errorf("%s: due a second early", at)
		}
		due, from, ok := s.Due("acme/app", at)
		if !ok || !due.Equal(at.Add(-off)) || s.Day(due) != day.Format(time.DateOnly) {
			t.Errorf("%s: due %s (%s), ok %v", at, due, s.Day(due), ok)
		}
		if h, m, _ := from.In(toronto).Clock(); h != 20 || m != 30 || from.In(toronto).Day() != day.AddDate(0, 0, -1).Day() {
			t.Errorf("%s: covers from %s", at, from.In(toronto))
		}
		if _, _, ok := s.Due("acme/app", at.Add(LateLimit+time.Minute)); ok {
			t.Errorf("%s: still due after the late limit", at)
		}
	}
	// The day daylight saving ends (Nov 1, 2026 in Toronto) is 25 hours
	// long: the digest after it covers all of it.
	at := time.Date(2026, 11, 1, 20, 30, 0, 0, toronto).Add(off)
	due, from, ok := s.Due("acme/app", at)
	if !ok || due.Sub(from) != 25*time.Hour {
		t.Errorf("DST end: covers %s, ok %v", due.Sub(from), ok)
	}
	// Defaults: 20:30 UTC.
	d, err := ParseSchedule("", "")
	if err != nil || d.At != "20:30" || d.Zone != "UTC" {
		t.Errorf("defaults: %+v, %v", d, err)
	}
	for _, bad := range [][2]string{{"20:31", "UTC"}, {"8pm", "UTC"}, {"20:30", "Mars/Olympus"}, {"20:30", "Local"}} {
		if _, err := ParseSchedule(bad[0], bad[1]); err == nil {
			t.Errorf("ParseSchedule(%q, %q) accepted", bad[0], bad[1])
		}
	}
	for _, z := range Zones {
		if _, err := ParseSchedule("", z); err != nil {
			t.Errorf("zone %s: %v", z, err)
		}
	}
}

func TestSpec(t *testing.T) {
	t.Parallel()
	w := &Webhook{}
	spec := w.Spec()
	if err := spec.Check(); err != nil {
		t.Fatal(err)
	}
	if spec.Name != w.Name() || spec.Area != integration.AreaNotifier {
		t.Errorf("spec: %+v", spec)
	}
	got, err := spec.CheckOptions(map[string]string{OptionURL: "https://example.com/digest"})
	if err != nil || got[OptionAt] != "20:30" || got[OptionZone] != "UTC" {
		t.Errorf("defaults: %v, %v", got, err)
	}
	for _, bad := range []map[string]string{
		{OptionURL: "http://example.com/digest"},
		{OptionURL: "https://10.0.0.1/digest"},
		{OptionURL: "https://example.com/digest#x"},
		{OptionURL: "https://example.com/d", OptionAt: "20:31"},
		{OptionURL: "https://example.com/d", OptionZone: "Mars/Olympus"},
	} {
		if _, err := spec.CheckOptions(bad); err == nil {
			t.Errorf("CheckOptions(%v) accepted", bad)
		}
	}
}

type resolver struct{ addr netip.Addr }

func (r resolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

// serve starts a TLS server answering with code, and a Webhook that
// reaches it as https://example.com:<port>/digest.
func serve(t *testing.T, code int) (*Webhook, string, func() (body []byte, h http.Header, n int)) {
	t.Helper()
	var mu sync.Mutex
	var body []byte
	var header http.Header
	n := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		body, header = b, r.Header.Clone()
		n++
		mu.Unlock()
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	w := &Webhook{
		Client: &integration.Client{Name: Name, Retries: -1, HTTP: &safehttp.Client{
			TLS:       &tls.Config{RootCAs: pool},
			Resolver:  resolver{ap.Addr()},
			AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() },
		}},
		Now: func() time.Time { return since.Add(24 * time.Hour) },
	}
	return w, "https://example.com:" + u.Port() + "/digest", func() ([]byte, http.Header, int) {
		mu.Lock()
		defer mu.Unlock()
		return body, header, n
	}
}

// What is sent is signed like the webhook launcher's starts: the HMAC of
// the exact body, keyed with the signing secret.
func TestSendSigned(t *testing.T) {
	t.Parallel()
	w, addr, got := serve(t, http.StatusOK)
	c := integration.Connection{Options: map[string]string{OptionURL: addr}, Secrets: map[string]string{SecretKey: "s3cret"}}
	if err := w.Send(context.Background(), c, Build(facts())); err != nil {
		t.Fatal(err)
	}
	body, h, n := got()
	if n != 1 || !sign.Verify([]byte("s3cret"), body, h.Get(SignatureHeader)) || h.Get("Content-Type") != "application/json" {
		t.Fatalf("sent %d, signature %q, header %v", n, h.Get(SignatureHeader), h)
	}
	if sign.Verify([]byte("other"), body, h.Get(SignatureHeader)) {
		t.Error("the signature checks with another secret")
	}
	var m struct {
		Kind   string `json:"kind"`
		Text   string `json:"text"`
		SentAt string `json:"sent_at"`
		Digest Digest `json:"digest"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if m.Kind != "digest" || !strings.Contains(m.Text, "2 merged") || m.SentAt != "2026-11-17T20:30:00Z" || m.Digest.Merged.Count != 2 {
		t.Errorf("message: %+v", m)
	}
	shown, err := w.Test(context.Background(), c)
	if err != nil || shown != "Sent a test message; the address answered 200." {
		t.Errorf("test: %q, %v", shown, err)
	}
}

// A send without a secret, to an address that isn't allowed, or answered
// with a refusal fails, in plain words, without the secret.
func TestSendRefused(t *testing.T) {
	t.Parallel()
	w, addr, got := serve(t, http.StatusForbidden)
	c := integration.Connection{Options: map[string]string{OptionURL: addr}, Secrets: map[string]string{SecretKey: "s3cret"}}
	err := w.Send(context.Background(), c, Build(facts()))
	if err == nil || !strings.Contains(err.Error(), "answered 403") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("403: %v", err)
	}
	if err := w.Send(context.Background(), integration.Connection{Options: c.Options}, Build(facts())); err == nil || !strings.Contains(err.Error(), "no signing secret") {
		t.Errorf("no secret: %v", err)
	}
	private := integration.Connection{Options: map[string]string{OptionURL: "https://127.0.0.1/digest"}, Secrets: c.Secrets}
	if err := w.Send(context.Background(), private, Build(facts())); err == nil {
		t.Error("sent to a local address")
	} else if !strings.Contains(err.Error(), "to allow it. Change it under What reaches you in Settings.") || strings.Contains(err.Error(), "..") {
		t.Errorf("local address: %q, want one full stop before \"Change it\"", err)
	}
	if _, _, n := got(); n != 1 {
		t.Errorf("%d sends reached the server, want 1", n)
	}
}

// The digest webhook passes the integrations conformance kit.
func TestConformance(t *testing.T) {
	integrationtest.Run(t, (&Webhook{}).Spec(), func(t *testing.T, f *integrationtest.Fake) integrationtest.Call {
		w := &Webhook{Client: f.Client}
		c := integration.Connection{Options: map[string]string{OptionURL: f.URL + "/digest?m=" + f.Marker}, Secrets: map[string]string{SecretKey: f.Secret}}
		return func(ctx context.Context) (string, error) {
			return w.Test(ctx, c)
		}
	})
}

func weekFacts() Facts {
	f := facts()
	f.Week = &Week{
		Numbers: []stats.WeekRow{{Label: "Pull requests merged", This: "6", Last: "4", Change: "up 2"}},
		Suggestions: []WeekSuggestion{
			{Sentence: "Add a reviewer.\n@everyone", Numbers: "Waited: 3.0 h", Action: "Open Agents", Link: "https://mp.example/r/acme/app/agents#start-builder"},
			{Sentence: "Two"}, {Sentence: "Three"}, {Sentence: "Four"},
		},
	}
	return f
}

func TestWeekSection(t *testing.T) {
	t.Parallel()
	d := Build(weekFacts())
	if d.Week == nil || len(d.Week.Suggestions) != MaxWeekSuggestions {
		t.Fatalf("week = %+v, want the top %d suggestions", d.Week, MaxWeekSuggestions)
	}
	if got := d.Week.Suggestions[0].Sentence; got != "Add a reviewer. @everyone" {
		t.Errorf("sentence = %q, want one clean line", got)
	}
	text := d.Text()
	for _, want := range []string{"This week, against last week:", "Pull requests merged: 6 (last week 4, up 2)", "To change: Add a reviewer.", "Open Agents: https://mp.example/r/acme/app/agents#start-builder"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	if Build(facts()).Week != nil {
		t.Error("a digest without the week has a Week")
	}
	if strings.Contains(Build(facts()).Text(), "This week") {
		t.Error("the text names This week without it")
	}
	b, _ := json.Marshal(Build(facts()))
	if strings.Contains(string(b), `"week"`) {
		t.Errorf("JSON has a week when it is off: %s", b)
	}
}

func TestWeekKeepsAQuietDayWorthSending(t *testing.T) {
	t.Parallel()
	quiet := Build(Facts{Repo: "acme/app", Since: since, Until: since.Add(time.Hour)})
	if !quiet.Quiet() {
		t.Fatal("an empty digest should be quiet")
	}
	quiet.Week = &Week{Numbers: []stats.WeekRow{{Label: "Pull requests merged", This: "1", Last: "0"}}}
	if quiet.Quiet() {
		t.Error("a Monday digest with numbers is not worth skipping")
	}
	quiet.Week = &Week{Note: "No numbers yet"}
	if !quiet.Quiet() {
		t.Error("a week with no numbers makes a quiet day worth sending")
	}
}

func TestWeeklyDayAndOption(t *testing.T) {
	t.Parallel()
	sch, err := ParseSchedule("08:00", "Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	// Mon 2026-11-16 08:00 in Auckland is Sun 19:00 UTC.
	mon := time.Date(2026, 11, 15, 19, 0, 0, 0, time.UTC)
	if !sch.Weekly(mon) || sch.Weekly(mon.Add(24*time.Hour)) {
		t.Error("Weekly should follow Monday in the schedule's time zone")
	}
	if !WeeklyOn(nil) || !WeeklyOn(map[string]string{OptionWeekly: "on"}) || WeeklyOn(map[string]string{OptionWeekly: "off"}) {
		t.Error("the weekly summary is on unless set to off")
	}
}

// #2745: a notifier at a private IP address the server's operator allows
// (outbound.allow) can be saved, as its calls would reach it; any other is
// refused with the same words. Not parallel: it sets the server's outbound
// rules.
func TestCheckURLFollowsTheServersAllowList(t *testing.T) {
	t.Cleanup(func() { safehttp.SetOutbound(safehttp.Outbound{}) })
	const refused = "give a public one, or ask whoever runs this Mergepace server to allow it"

	// Nothing set: refused as before.
	safehttp.SetOutbound(safehttp.Outbound{})
	if err := CheckURL("https://10.20.3.4/digest"); err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("CheckURL(10.20.3.4) = %v, want refused with no allow list", err)
	}

	o, err := safehttp.ParseOutbound([]string{"10.20.0.0/16", "fd00::5"}, "")
	if err != nil {
		t.Fatal(err)
	}
	safehttp.SetOutbound(o)
	for _, u := range []string{"https://10.20.3.4/digest", "https://[fd00::5]:8443/digest", "https://[::ffff:10.20.0.1]/x"} {
		if err := CheckURL(u); err != nil {
			t.Errorf("CheckURL(%q) = %v, want ok: the operator allows it", u, err)
		}
	}
	for u, a := range map[string]string{
		"https://10.21.0.1/digest":       "10.21.0.1",
		"https://127.0.0.1/digest":       "127.0.0.1",
		"https://[fd00::6]/digest":       "fd00::6",
		"https://169.254.169.254/latest": "169.254.169.254",
	} {
		want := "the address points to a private or local address (" + a + "); " + refused
		if err := CheckURL(u); err == nil || err.Error() != want {
			t.Errorf("CheckURL(%q) = %v, want %q", u, err, want)
		}
	}
}

// Improvements, Deploy, questions waiting, new findings and the usage
// guard each show as a line; the last two and Deploy are left out when
// they aren't known, and titles never reach the text.
func TestAdditionsText(t *testing.T) {
	t.Parallel()
	f := facts()
	f.QuestionsWaiting = 2
	f.Improvements = &Improvements{Ideas: 5, Accepted: 2, NotTaken: 1, Best: []Idea{
		{Number: 31, Title: "speed up <!channel>\nstart"}, {Number: 30, Title: "b"}, {Number: 29, Title: "c"}}}
	f.Deploy = &Deploy{Minutes: 125}
	three := 3
	f.NewFindings, f.UsageGuard = &three, "at 80% of the budget"
	d := Build(f)
	text := d.Text()
	for _, want := range []string{"Questions waiting: 2", "Deploy: not deployed for 2 h", "Improvements: 5 ideas, 2 accepted, 1 not taken (last accepted: #31, #30)",
		"New security findings: 3", "Usage guard: at 80% of the budget"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "speed up") || strings.Contains(text, "#29") {
		t.Errorf("text holds a title or a third idea:\n%s", text)
	}
	if len(d.Improvements.Best) != MaxBest || strings.ContainsAny(d.Improvements.Best[0].Title, "\n") {
		t.Errorf("best = %+v", d.Improvements.Best)
	}
	f.Deploy = &Deploy{Live: true, Minutes: 9}
	if text := Build(f).Text(); !strings.Contains(text, "Deploy: main is live") {
		t.Errorf("live not said:\n%s", text)
	}
}

// A fact that isn't known leaves its line out, not "0" or "live".
func TestAdditionsLeftOut(t *testing.T) {
	t.Parallel()
	text := Build(facts()).Text()
	for _, never := range []string{"Deploy:", "Improvements:", "security findings", "Usage guard"} {
		if strings.Contains(text, never) {
			t.Errorf("text has %q with nothing known:\n%s", never, text)
		}
	}
	for _, never := range []string{"Questions waiting"} {
		if strings.Contains(text, never) {
			t.Errorf("a line with nothing to say: %q\n%s", never, text)
		}
	}
	raw, _ := json.Marshal(Build(facts()))
	for _, never := range []string{"improvements", "deploy", "new_findings", "usage_guard"} {
		if strings.Contains(string(raw), `"`+never+`"`) {
			t.Errorf("json has %q with nothing known: %s", never, raw)
		}
	}
	f := facts()
	f.Unread = []string{"improvements", "questions"}
	if text := Build(f).Text(); !strings.Contains(text, "the improvements, the questions waiting") {
		t.Errorf("unread not said:\n%s", text)
	}
}

// Questions waiting, a deploy that is missing, ideas decided and new
// findings make a day worth sending; a live deploy and no decisions don't.
func TestAdditionsQuiet(t *testing.T) {
	t.Parallel()
	quiet := Facts{Repo: "acme/app", Since: since, Until: since.Add(24 * time.Hour),
		Deploy: &Deploy{Live: true}, Improvements: &Improvements{Ideas: 3}}
	if !Build(quiet).Quiet() {
		t.Error("a live deploy and undecided ideas aren't quiet")
	}
	one := 1
	for name, change := range map[string]func(*Facts){
		"questions": func(f *Facts) { f.QuestionsWaiting = 1 },
		"deploy":    func(f *Facts) { f.Deploy = &Deploy{Minutes: 90} },
		"accepted":  func(f *Facts) { f.Improvements = &Improvements{Accepted: 1} },
		"not taken": func(f *Facts) { f.Improvements = &Improvements{NotTaken: 1} },
		"findings":  func(f *Facts) { f.NewFindings = &one },
	} {
		f := quiet
		change(&f)
		if Build(f).Quiet() {
			t.Errorf("%s: quiet, want sent", name)
		}
	}
}

func TestDeployWords(t *testing.T) {
	t.Parallel()
	for in, want := range map[Deploy]string{
		{Live: true}: "main is live", {Minutes: 0}: "not deployed for 1 min", {Minutes: 45}: "not deployed for 45 min",
		{Minutes: 60}: "not deployed for 1 h", {Minutes: 200}: "not deployed for 3 h"} {
		if got := in.Words(); got != want {
			t.Errorf("%+v: %q, want %q", in, got, want)
		}
	}
}

func TestUsageLineCarriesTokensPerMerged(t *testing.T) {
	t.Parallel()
	f := weekFacts()
	f.Week.Numbers = append(f.Week.Numbers, stats.WeekRow{Label: stats.WeekTokensLabel, This: "about 210k (from 52 of 60 runs)", Last: "–"})
	d := Build(f)
	if d.TokensPerMerged != "about 210k (from 52 of 60 runs)" {
		t.Errorf("TokensPerMerged = %q", d.TokensPerMerged)
	}
	if want := "- Usage: Tokens per merged pull request about 210k (from 52 of 60 runs) (last week –)\n"; !strings.Contains(d.Text(), want) {
		t.Errorf("text lacks %q:\n%s", want, d.Text())
	}
	// #3105: said once, not again among the week's rows, which still show.
	if n := strings.Count(d.Text(), "about 210k"); n != 1 {
		t.Errorf("the figure shows %d times:\n%s", n, d.Text())
	}
	if !strings.Contains(d.Text(), "This week, against last week:\n- ") {
		t.Errorf("the week's other rows are gone:\n%s", d.Text())
	}
	f.Week.Numbers[len(f.Week.Numbers)-1].This = "not known"
	if want := "Tokens per merged pull request not known"; !strings.Contains(Build(f).Text(), want) {
		t.Errorf("text lacks %q", want)
	}
	if strings.Contains(Build(weekFacts()).Text(), "- Usage:") {
		t.Error("the usage line shows without the row")
	}
}

// The "New agents" line (#4168): up to 3 names, cleaned; "and N more"; left
// out when nothing is new or waiting; waiting agents make the digest worth
// sending; names stay out of Text.
func TestNewAgentsLine(t *testing.T) {
	t.Parallel()
	if d := Build(Facts{Repo: "acme/app"}); d.NewAgents != nil || strings.Contains(d.Text(), "New agents") {
		t.Fatalf("none: %+v", d.NewAgents)
	}
	d := Build(Facts{Repo: "acme/app", NewAgents: []string{"a‮1", "a2", "a3", "a4", "a5"}})
	n := d.NewAgents
	if n == nil || n.Count != 5 || len(n.Names) != 3 || n.Names[0] != "a1" || n.More != 2 || n.Waiting != 0 || n.Link != "" {
		t.Fatalf("new: %+v", n)
	}
	if got := n.Words(); got != "5 new agents: a1, a2, a3 and 2 more" {
		t.Errorf("words: %q", got)
	}
	if strings.Contains(d.Text(), "a1") || !strings.Contains(d.Text(), "- New agents: 5\n") {
		t.Errorf("text: %s", d.Text())
	}
	w := Build(Facts{Repo: "acme/app", WaitingAgents: 1, AgentsLink: "https://mp.example/r/acme/app/agents"})
	if w.NewAgents == nil || w.NewAgents.Words() != "1 waits to be accepted" || w.Quiet() ||
		!strings.Contains(w.Text(), "- New agents: 0, 1 waiting to be accepted (accept them: https://mp.example/r/acme/app/agents)") {
		t.Errorf("waiting: %+v / %s", w.NewAgents, w.Text())
	}
}

// A line of Stuck now or Needs you is a sentence: it is kept whole (up to
// MaxLine), and the counts are the whole lists' even when the lists stop
// at MaxLines.
func TestBuildKeepsLinesWhole(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("word ", 40) // 200 characters, over MaxTitle
	f := Facts{Stuck: []Line{{Text: long}}}
	for range MaxLines + 3 {
		f.NeedsYou = append(f.NeedsYou, Line{Text: "x"})
	}
	d := Build(f)
	if got := d.Stuck[0].Text; strings.Contains(got, "…") || got != strings.TrimSpace(long) {
		t.Errorf("line was cut: %q", got)
	}
	if d.StuckCount != 1 || d.NeedsYouCount != MaxLines+3 || len(d.NeedsYou) != MaxLines {
		t.Errorf("counts %d and %d, lists %d", d.StuckCount, d.NeedsYouCount, len(d.NeedsYou))
	}
}

// The digest opens with the answer, and a line with nothing to say is left
// out; the server's version goes last.
func TestTextOpensWithTheAnswer(t *testing.T) {
	t.Parallel()
	quiet := Build(Facts{Repo: "acme/app", Running: "0123456789"})
	text := quiet.Text()
	if first, _, _ := strings.Cut(text, "\n"); first != "acme/app: Nothing merged, nothing needs you, tests pass on main." {
		t.Errorf("first line %q:\n%s", first, text)
	}
	for _, never := range []string{"Stuck now", "Tasks ready", "Agents seen", "Questions waiting", "- "} {
		if strings.Contains(text, never) {
			t.Errorf("text has %q with nothing to say:\n%s", never, text)
		}
	}
	if !strings.HasSuffix(text, "Mergepace version: 0123456\n") {
		t.Errorf("the version isn't last:\n%s", text)
	}
	d := Build(facts())
	d.Main.TestsFailing = true
	d.Merged.Count = 12
	d.NeedsYouCount, d.NeedsYou = 2, d.NeedsYou[:1]
	if h := d.Headline(); h != "12 merged, 2 need you, 1 stuck, tests are failing on main." {
		t.Errorf("headline %q", h)
	}
	// A fact that couldn't be read is never said as "nothing".
	d.Unread = []string{"merged", "needs_you"}
	if h := d.Headline(); strings.Contains(h, "nothing") || strings.Contains(h, "merged") {
		t.Errorf("headline says what it couldn't read: %q", h)
	}
}

// One idea is "1 idea", an action with nowhere to go isn't said, and the
// version is the short commit the page footer shows (#542).
func TestDigestLinesLeadSomewhere(t *testing.T) {
	t.Parallel()
	f := weekFacts()
	f.Running = "0123456789abcdef0123456789abcdef01234567"
	f.Week.Suggestions = []WeekSuggestion{{Sentence: "Turn on routing.", Action: stats.NotAvailable}}
	f.Improvements = &Improvements{Ideas: 1, Accepted: 1}
	d := Build(f)
	if sg := d.Week.Suggestions[0]; sg.Action != "" || sg.Link != "" {
		t.Errorf("suggestion = %+v, want no action without a link", sg)
	}
	if got := d.VersionShort(); got != "0123456" {
		t.Errorf("VersionShort = %q", got)
	}
	if got := (Improvements{Ideas: 2}).Words(); got != "2 ideas, 0 accepted, 0 not taken" {
		t.Errorf("two ideas: %q", got)
	}
	text := d.Text()
	if !strings.Contains(text, "- Improvements: 1 idea, 1 accepted, 0 not taken") || strings.Contains(text, "1 ideas") {
		t.Errorf("text should say 1 idea:\n%s", text)
	}
	if strings.Contains(text, stats.NotAvailable) || !strings.Contains(text, "- To change: Turn on routing.\n") {
		t.Errorf("text has a line that leads nowhere:\n%s", text)
	}
}

// The first line never says tests pass on main when none has run, or when
// main couldn't be read (#1646).
func TestFirstLineSaysWhenMainIsNotKnown(t *testing.T) {
	t.Parallel()
	for want, f := range map[string]Facts{
		"no tests have run on main yet.": {Repo: "acme/app", MainUntested: true},
		"couldn't check main.":           {Repo: "acme/app", Unread: []string{"main"}},
	} {
		first, _, _ := strings.Cut(Build(f).Text(), "\n")
		if !strings.HasSuffix(first, want) || strings.Contains(first, "tests pass") {
			t.Errorf("first line %q, want it to end %q", first, want)
		}
	}
}

func TestBuildShowsPlainTitles(t *testing.T) {
	t.Parallel()
	d := Build(Facts{Merged: []Pull{{Number: 1, Title: "fix(web): stop it"}}})
	if got := d.Merged.Pulls[0].Title; got != "Stop it" {
		t.Errorf("title = %q", got)
	}
}
