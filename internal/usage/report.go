// Package usage holds agents' usage reports: their shape, the checks on
// what they may contain, and the one "usage" number that budgets and
// comparisons use (docs/design/usage/README.md, "2. Measure: usage reports").
//
// The package is pure: nothing here stores or decides anything. It knows no
// vendor: source and plan window names are free strings that only reporters
// give meaning to.
package usage

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/hostconnect"
)

// Limits on what a report may hold.
const (
	// MaxCount is the largest token count (or step, finding or cost count)
	// a report may carry: 10¹⁰.
	MaxCount = 10_000_000_000
	// MaxModels is how many entries "models" may have.
	MaxModels = 8
	// MaxPlan is how many entries "plan" may have.
	MaxPlan = 4
	// MaxReportBytes is the largest report Parse reads. A full report is
	// a few kilobytes.
	MaxReportBytes = 64 << 10

	// FiveHourWindow is the plan window whose resets_at is clamped to 5
	// hours from now; any other window is clamped to MaxWindow.
	FiveHourWindow = "five_hour"
	// MaxWindow is the longest any plan window may run from now.
	MaxWindow = 7 * 24 * time.Hour

	// EndPlanLimit is the end of a run its agent's own plan stopped: it is
	// out of credits.
	EndPlanLimit = "plan_limit"
	// EndCodeHostLimit is the end of a run the code host's API limit
	// stopped (the agent's own calls to it, with its own token); not
	// plan_limit, which is the agent's own plan (launch design, "From 1
	// agent to 1,000 or more").
	EndCodeHostLimit = "code_host_limit"
	// EndEndedFast is the end of a run whose agent stopped within two
	// minutes of starting with its claim still held and nothing pushed:
	// the agent is probably broken on its machine (#6509). Two in a row
	// from one worker key hold that key.
	EndEndedFast = "ended_fast"
	// CodeHostWait is how long starts wait after a code_host_limit report
	// without resets_at; MaxCodeHostWait is the latest its resets_at may
	// be from now.
	CodeHostWait    = time.Hour
	MaxCodeHostWait = 24 * time.Hour
)

// The values role, kind and end may take.
var (
	Roles = []string{"builder", "reviewer", "planner", "other"}
	Kinds = []string{"final", "snapshot"}
	Ends  = []string{"done", "no_work", "run_limit", EndPlanLimit, EndCodeHostLimit, EndEndedFast, "budget", "error", "other"}
)

// Report is one usage report, in the design's JSON shape. Every field but
// Repo, ReportID and one token count is optional.
type Report struct {
	Repo      string `json:"repo"`
	ReportID  string `json:"report_id"`
	StartID   string `json:"start_id,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Run       string `json:"run,omitempty"` // the agent's own run ID; store RunHash(Run), never the text
	Role      string `json:"role,omitempty"`
	Task      string `json:"task,omitempty"`
	PR        int    `json:"pr,omitempty"`
	Kind      string `json:"kind,omitempty"`
	StartedAt string `json:"started_at,omitempty"` // RFC 3339
	EndedAt   string `json:"ended_at,omitempty"`   // RFC 3339
	End       string `json:"end,omitempty"`
	// ResetsAt is when the limit that ended the run resets (RFC 3339): with
	// end code_host_limit the code host's, clamped to MaxCodeHostWait from
	// now; with end plan_limit the agent's own plan's, clamped to MaxWindow.
	// No other end has one.
	ResetsAt string `json:"resets_at,omitempty"`
	// Provider is, with end plan_limit only, the AI provider whose account
	// refused (ValidProvider: a short fixed-form name such as "acme"), for
	// an agent that runs several providers' models: the hold for credits
	// then covers that provider's account of the run's login
	// (docs/design/resume/README.md, section 5; #1736). It is only ever
	// compared, never shown.
	Provider string        `json:"provider,omitempty"`
	Tokens   Tokens        `json:"tokens"`
	Models   []ModelTokens `json:"models,omitempty"`
	Cost     *Cost         `json:"cost,omitempty"`
	Plan     []PlanWindow  `json:"plan,omitempty"`
	Steps    *int64        `json:"steps,omitempty"`
	Review   *Review       `json:"review,omitempty"`
	Source   string        `json:"source,omitempty"`
}

// Tokens are token counts by kind. A nil count is not known, which is not
// the same as 0. Read is fresh input without cache; the four input and
// output kinds never overlap, and Reasoning is kept apart.
type Tokens struct {
	Read       *int64 `json:"read,omitempty"`
	Written    *int64 `json:"written,omitempty"`
	CacheRead  *int64 `json:"cache_read,omitempty"`
	CacheWrite *int64 `json:"cache_write,omitempty"`
	Reasoning  *int64 `json:"reasoning,omitempty"`
}

// ModelTokens are one model's token counts.
type ModelTokens struct {
	Model string `json:"model"`
	Tokens
}

// Cost is the agent's own cost figure, in millionths of the currency.
type Cost struct {
	Micros   *int64 `json:"micros,omitempty"`
	Currency string `json:"currency,omitempty"`
	Estimate bool   `json:"estimate,omitempty"`
}

// PlanWindow is how much of one of the agent's plan windows is used.
type PlanWindow struct {
	Window      string   `json:"window"`
	UsedPercent *float64 `json:"used_percent,omitempty"`
	ResetsAt    string   `json:"resets_at,omitempty"` // RFC 3339, clamped by Parse and Validate
}

// Review holds what a reviewer found, by severity.
type Review struct {
	Findings *Findings `json:"findings,omitempty"`
}

// Findings are review findings counted by severity.
type Findings struct {
	High   int64 `json:"high"`
	Medium int64 `json:"medium"`
	Low    int64 `json:"low"`
}

// Parse reads one report. It refuses anything that isn't a single JSON
// object of the report's shape, naming every field it doesn't know, and
// clamps each plan window's resets_at (see WindowLength). Call Validate on
// the result before using it.
func Parse(data []byte, now time.Time) (Report, error) {
	var r Report
	if len(data) > MaxReportBytes {
		return r, fmt.Errorf("The report is %d bytes, more than the %d allowed. Send only the report's own fields.", len(data), MaxReportBytes)
	}
	if !json.Valid(data) {
		return r, errors.New("The report isn't valid JSON. Send one JSON object.")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil || top == nil {
		return r, errors.New("The report must be one JSON object, like {\"repo\": \"owner/name\", ...}.")
	}
	var unknown []string
	unknownFields(data, reflect.TypeOf(r), "", &unknown)
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return r, fmt.Errorf("The report has fields Mergepace doesn't know: %s. Remove them and send it again.", quoteList(unknown))
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return Report{}, fmt.Errorf("The field %q should be %s. Fix it and send the report again.", fieldPath(te.Field), describeType(te.Type))
		}
		return Report{}, fmt.Errorf("The report couldn't be read (%v). Send one JSON object of the report's shape.", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Report{}, errors.New("The report has more after its JSON object. Send exactly one object.")
	}
	r.clampResets(now)
	return r, nil
}

// fieldPath writes encoding/json's path to a field the way unknown fields
// are named: list items as [n] ("models.0.read" becomes "models[0].read"),
// without the embedded struct's name ("models.Tokens.read").
// Dropping every step named exactly "Tokens" is safe: it is the embedded
// struct's Go name, and no JSON key can match it because the report's keys
// are all lowercase.
func fieldPath(field string) string {
	var b strings.Builder
	for i, step := range strings.Split(field, ".") {
		switch {
		case step == "Tokens":
			continue
		case step != "" && strings.Trim(step, "0123456789") == "":
			b.WriteString("[" + step + "]")
		default:
			if i > 0 && b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(step)
		}
	}
	return b.String()
}

// unknownFields adds to out the path of every key in raw that the struct
// type t (or the structs inside it) has no JSON field for. Keys must match
// exactly: encoding/json would accept "REPO" for "repo", a report may not.
func unknownFields(raw json.RawMessage, t reflect.Type, prefix string, out *[]string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return // a wrong type: Decode names it
		}
		fields := jsonFields(t)
		for key, val := range obj {
			ft, ok := fields[key]
			if !ok {
				*out = append(*out, prefix+key)
				continue
			}
			unknownFields(val, ft, prefix+key+".", out)
		}
	case reflect.Slice:
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return
		}
		name := strings.TrimSuffix(prefix, ".")
		for i, item := range items {
			unknownFields(item, t.Elem(), fmt.Sprintf("%s[%d].", name, i), out)
		}
	}
}

// jsonFields maps a struct's JSON names to their types, including the
// fields of embedded structs without a tag.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			for k, v := range jsonFields(f.Type) {
				fields[k] = v
			}
			continue
		}
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields[name] = f.Type
	}
	return fields
}

func describeType(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int64:
		return fmt.Sprintf("a whole number from 0 to %d", int64(MaxCount))
	case reflect.Float64:
		return "a number"
	case reflect.String:
		return "text in quotes"
	case reflect.Bool:
		return "true or false"
	case reflect.Slice:
		return "a list"
	case reflect.Struct:
		return "an object"
	}
	return "of another type"
}

func quoteList(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(q, ", ")
}

var (
	repoPart   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	reportIDRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)
	startIDRe  = regexp.MustCompile(`^s-[0-9a-f]{1,32}$`)
	agentRe    = regexp.MustCompile(`^[A-Za-z0-9._/@-]{1,60}$`)
	taskRe     = regexp.MustCompile(`^[A-Za-z0-9._:/#-]{1,200}$`)
	modelRe    = regexp.MustCompile(`^[A-Za-z0-9._:/@-]{1,100}$`)
	currencyRe = regexp.MustCompile(`^[A-Z]{3}$`)
)

// maxRun is the longest run ID accepted. It is only ever hashed.
const maxRun = 200

// Validate checks the report and returns one plain sentence per problem,
// each saying what to fix; none means the report may be used. It also
// clamps each plan window's resets_at, as Parse does, so a report built in
// code gets the same treatment.
func (r *Report) Validate(now time.Time) []string {
	var p []string
	add := func(format string, a ...any) { p = append(p, fmt.Sprintf(format, a...)) }

	switch {
	case r.Repo == "":
		add(`"repo" is missing: set it to the repository as owner/name.`)
	case !validRepo(r.Repo):
		add(`"repo" must be a repository as owner/name, like acme/app; it is %q.`, r.Repo)
	}
	switch {
	case r.ReportID == "":
		add(`"report_id" is missing: set it to a random ID, new for each report.`)
	case !reportIDRe.MatchString(r.ReportID):
		add(`"report_id" must be 1 to 100 characters from A-Z, a-z, 0-9, ".", "_", ":" and "-".`)
	}
	if r.StartID != "" && !startIDRe.MatchString(r.StartID) {
		add(`"start_id" must be a start ID like s-7f3c, as the start gave it; leave it out if there is none.`)
	}
	if r.Agent != "" && !agentRe.MatchString(r.Agent) {
		add(`"agent" must be 1 to 60 characters from A-Z, a-z, 0-9, ".", "_", "/", "@" and "-".`)
	}
	if r.Run != "" && (len(r.Run) > maxRun || strings.IndexFunc(r.Run, unicode.IsControl) >= 0) {
		add(`"run" must be at most %d characters, with no line breaks or control characters.`, maxRun)
	}
	if r.Role != "" && !oneOf(r.Role, Roles) {
		add(`"role" must be one of %s; it is %q.`, orList(Roles), r.Role)
	}
	if r.Task != "" && !taskRe.MatchString(r.Task) {
		add(`"task" must be an issue like #12 or a task name of up to 200 characters from A-Z, a-z, 0-9, ".", "_", ":", "/", "#" and "-".`)
	}
	if r.PR < 0 || r.PR > 999_999_999 {
		add(`"pr" must be a pull request number; leave it out if there is none.`)
	}
	if r.Kind != "" && !oneOf(r.Kind, Kinds) {
		add(`"kind" must be one of %s; it is %q.`, orList(Kinds), r.Kind)
	}
	started, okStart := checkTime(&p, "started_at", r.StartedAt)
	ended, okEnd := checkTime(&p, "ended_at", r.EndedAt)
	checkFuture(&p, "started_at", "started", started, okStart, now)
	checkFuture(&p, "ended_at", "ended", ended, okEnd, now)
	if okStart && okEnd && ended.Before(started) {
		add(`"ended_at" is before "started_at": check the two times.`)
	}
	if r.End != "" && !oneOf(r.End, Ends) {
		add(`"end" must be one of %s; it is %q.`, orList(Ends), r.End)
	} else if r.End != "" && r.Kind == "snapshot" {
		add(`"end" goes only on the final report: leave it out of this snapshot and send it with "kind": "final" when the run ends.`)
	} else if r.End != "" && r.Kind != "final" {
		// Only a final report ends a run (#1440): an end on a report with no
		// kind would set or lift a code host hold the run never ended with.
		add(`"end" goes only on the final report: send it with "kind": "final".`)
	}
	if r.Provider != "" && r.End != EndPlanLimit {
		add(`"provider" goes only with "end": %q, for the provider whose account ran out of credits.`, EndPlanLimit)
	} else if r.Provider != "" && !ValidProvider(r.Provider) {
		add(`"provider" must be 1 to 40 characters from a-z, 0-9, "_" and "-", starting with a letter or digit, such as "acme".`)
	}
	if r.ResetsAt != "" && r.End != EndCodeHostLimit && r.End != EndPlanLimit {
		add(`"resets_at" goes only with "end": %q or %q, for when that limit resets; for a plan window, put it in "plan".`, EndCodeHostLimit, EndPlanLimit)
	} else {
		checkTime(&p, "resets_at", r.ResetsAt)
	}

	if !r.Tokens.any() {
		add(`The report has no token count: set at least one of "tokens.read", "tokens.written", "tokens.cache_read", "tokens.cache_write" and "tokens.reasoning".`)
	}
	r.Tokens.check(&p, "tokens.")

	if len(r.Models) > MaxModels {
		add(`"models" has %d entries; at most %d are allowed. Send the %d largest and leave the rest out.`, len(r.Models), MaxModels, MaxModels)
	}
	for i, m := range r.Models {
		if i >= MaxModels {
			break
		}
		at := fmt.Sprintf("models[%d]", i)
		switch {
		case m.Model == "":
			add(`"%s.model" is missing: name the model, or leave the entry out.`, at)
		case !modelRe.MatchString(m.Model):
			add(`"%s.model" must be 1 to 100 characters from A-Z, a-z, 0-9, ".", "_", ":", "/", "@" and "-".`, at)
		}
		m.Tokens.check(&p, at+".")
	}

	if r.Cost != nil {
		if r.Cost.Micros == nil {
			add(`"cost.micros" is missing: give the cost in millionths of the currency, or leave "cost" out.`)
		} else {
			checkCount(&p, "cost.micros", *r.Cost.Micros)
		}
		if r.Cost.Currency != "" && !currencyRe.MatchString(r.Cost.Currency) {
			add(`"cost.currency" must be a three-letter currency code in capitals, like USD.`)
		}
	}

	if len(r.Plan) > MaxPlan {
		add(`"plan" has %d entries; at most %d are allowed.`, len(r.Plan), MaxPlan)
	}
	for i, w := range r.Plan {
		if i >= MaxPlan {
			break
		}
		at := fmt.Sprintf("plan[%d]", i)
		switch {
		case w.Window == "":
			add(`"%s.window" is missing: name the plan window, like five_hour.`, at)
		case !config.ValidSourceName(w.Window):
			add(`"%s.window" must be 1 to 40 characters from a-z, 0-9, ".", "_" and "-".`, at)
		}
		if w.UsedPercent != nil && (*w.UsedPercent < 0 || *w.UsedPercent > 100) {
			add(`"%s.used_percent" must be from 0 to 100.`, at)
		}
		checkTime(&p, at+".resets_at", w.ResetsAt)
	}

	if r.Steps != nil {
		checkCount(&p, "steps", *r.Steps)
	}
	if r.Review != nil && r.Review.Findings != nil {
		f := r.Review.Findings
		checkCount(&p, "review.findings.high", f.High)
		checkCount(&p, "review.findings.medium", f.Medium)
		checkCount(&p, "review.findings.low", f.Low)
	}
	if r.Source != "" && !config.ValidSourceName(r.Source) {
		add(`"source" must be 1 to 40 characters from a-z, 0-9, ".", "_" and "-"; it is %q.`, r.Source)
	}

	r.clampResets(now)
	return p
}

// providerRe is the form of a provider's name (ValidProvider).
var providerRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// ValidProvider says whether name can name an AI provider (Report.Provider):
// 1 to 40 characters from a-z, 0-9, "_" and "-", starting with a letter or
// digit. Anything else never names one.
func ValidProvider(name string) bool { return providerRe.MatchString(name) }

// WindowLength is the longest a plan window may run from now: 5 hours for
// five_hour, MaxWindow for any other name.
func WindowLength(window string) time.Duration {
	if window == FiveHourWindow {
		return 5 * time.Hour
	}
	return MaxWindow
}

// clampResets moves each resets_at that is later than now plus its
// window's length back to that time, and the report's own resets_at to at
// most MaxCodeHostWait from now (MaxWindow with end plan_limit). Times that
// don't parse are left for Validate to report.
func (r *Report) clampResets(now time.Time) {
	if t, err := time.Parse(time.RFC3339, r.ResetsAt); err == nil {
		most := MaxCodeHostWait
		if r.End == EndPlanLimit {
			most = MaxWindow
		}
		if latest := now.Add(most); t.After(latest) {
			r.ResetsAt = latest.UTC().Format(time.RFC3339)
		}
	}
	for i := range r.Plan {
		w := &r.Plan[i]
		if w.ResetsAt == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, w.ResetsAt)
		if err != nil {
			continue
		}
		if latest := now.Add(WindowLength(w.Window)); t.After(latest) {
			w.ResetsAt = latest.UTC().Format(time.RFC3339)
		}
	}
}

// CodeHostLimitUntil is, for a report with end code_host_limit received at
// at, until when starts for its run's launcher wait: its resets_at, or
// CodeHostWait after at without one (or with one already past, or that
// doesn't parse). ok is false for any other end.
func (r Report) CodeHostLimitUntil(at time.Time) (until time.Time, ok bool) {
	if r.End != EndCodeHostLimit {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, r.ResetsAt); err == nil && t.After(at) {
		if latest := at.Add(MaxCodeHostWait); t.After(latest) {
			t = latest
		}
		return t, true
	}
	return at.Add(CodeHostWait), true
}

func (t Tokens) any() bool {
	return t.Read != nil || t.Written != nil || t.CacheRead != nil || t.CacheWrite != nil || t.Reasoning != nil
}

func (t Tokens) check(p *[]string, prefix string) {
	for _, c := range []struct {
		name string
		n    *int64
	}{
		{"read", t.Read}, {"written", t.Written}, {"cache_read", t.CacheRead},
		{"cache_write", t.CacheWrite}, {"reasoning", t.Reasoning},
	} {
		if c.n != nil {
			checkCount(p, prefix+c.name, *c.n)
		}
	}
}

func checkCount(p *[]string, field string, n int64) {
	if n < 0 || n > MaxCount {
		*p = append(*p, fmt.Sprintf(`"%s" must be a whole number from 0 to %d; it is %d.`, field, int64(MaxCount), n))
	}
}

// checkTime reports a set field that isn't an RFC 3339 time, and returns
// the time when it is one.
func checkTime(p *[]string, field, value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		*p = append(*p, fmt.Sprintf(`"%s" must be an RFC 3339 time, like 2026-11-01T14:20:00Z.`, field))
		return time.Time{}, false
	}
	return t, true
}

// FutureSlack is how far ahead of the server's clock a report's started_at
// or ended_at may be (clocks differ a little).
const FutureSlack = 5 * time.Minute

// checkFuture refuses a time more than FutureSlack ahead of now, so a wrong
// clock on a worker can't put usage in the wrong week.
func checkFuture(p *[]string, field, verb string, t time.Time, ok bool, now time.Time) {
	if ok && t.After(now.Add(FutureSlack)) {
		*p = append(*p, fmt.Sprintf(`"%s" is in the future. Send the time the run really %s, or leave it out; it is now %s.`, field, verb, now.UTC().Format(time.RFC3339)))
	}
}

func validRepo(repo string) bool {
	if hostconnect.ValidRepo(repo) {
		return true
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !repoPart.MatchString(owner) || !repoPart.MatchString(name) {
		return false
	}
	for _, part := range []string{owner, name} {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func oneOf(s string, values []string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}

func orList(values []string) string {
	return strings.Join(values[:len(values)-1], ", ") + " or " + values[len(values)-1]
}

// Weights turn token counts into one usage number. Raw counts are always
// kept, so weights can change and sums be recomputed.
type Weights struct {
	Read       float64
	CacheWrite float64
	CacheRead  float64
	Written    float64
	Reasoning  float64
}

// DefaultWeights are the design's defaults: read 1, saved to cache 1.25,
// re-read from cache 0.1, written 5, reasoning 5. A source that already
// counts reasoning inside "written" uses Reasoning 0.
func DefaultWeights() Weights {
	return Weights{Read: 1, CacheWrite: 1.25, CacheRead: 0.1, Written: 5, Reasoning: 5}
}

// Usage is the report's one usage number: read × w.Read + saved to cache ×
// w.CacheWrite + re-read × w.CacheRead + written × w.Written + reasoning ×
// w.Reasoning, from the report's "tokens". A count that isn't known adds
// nothing; whether the run is known at all is the caller's to track.
func Usage(r Report, w Weights) float64 {
	t := r.Tokens
	return float64(val(t.Read))*w.Read +
		float64(val(t.CacheWrite))*w.CacheWrite +
		float64(val(t.CacheRead))*w.CacheRead +
		float64(val(t.Written))*w.Written +
		float64(val(t.Reasoning))*w.Reasoning
}

func val(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

// RunHash is the first 16 bytes of the SHA-256 of the agent's own run ID,
// so the run ID itself is never stored as text.
func RunHash(run string) [16]byte {
	sum := sha256.Sum256([]byte(run))
	var h [16]byte
	copy(h[:], sum[:16])
	return h
}
