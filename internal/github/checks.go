package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Writing check runs: the only thing Mergepace writes to a repository on
// its own (the merge rules check).

// send makes a write request with in as its JSON body (none when in is
// nil) and decodes the JSON answer into out (when not nil). Writes aren't
// retried.
func (c *Client) send(ctx context.Context, method, path string, in, out any) error {
	if err := c.before(ctx, path); err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			c.unsent(ctx, path)
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := c.newRequest(ctx, method, path, body)
	if err != nil {
		return err
	}
	release, err := c.acquire(ctx, path)
	if err != nil {
		return err
	}
	defer release()
	c.noteWrite(path)
	resp, err := c.roundTrip(ctx, c.infoFor(path), req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		buf, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		if lerr := c.after(ctx, path, resp, buf); lerr != nil {
			return lerr
		}
		return &Error{Status: resp.StatusCode, Path: path, Body: strings.TrimSpace(string(buf))}
	}
	c.after(ctx, path, resp, nil)
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// CheckRun is what Mergepace posts.
type CheckRun struct {
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha,omitempty"`
	Status     string `json:"status"`               // "in_progress" or "completed"
	Conclusion string `json:"conclusion,omitempty"` // when completed: "success", "failure"
	DetailsURL string `json:"details_url,omitempty"`
	Output     struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

// PutCheckRun creates the check run named run.Name on run.HeadSHA, or
// updates the one this app already made there. It returns the status and
// conclusion that run had before the update (both empty when it made a new
// one), read from the same lookup, so callers can tell a real change from
// posting the same verdict again.
func (c *Client) PutCheckRun(ctx context.Context, owner, name string, appID int64, run CheckRun) (oldStatus, oldConclusion string, err error) {
	oldStatus, oldConclusion, _, err = c.PutCheckRunID(ctx, owner, name, appID, run)
	return oldStatus, oldConclusion, err
}

// PutCheckRunID is PutCheckRun that also returns the ID of the run it
// updated or made (0 when the code host didn't say), so the next post on
// the commit can update it with UpdateCheckRun, nothing read first.
func (c *Client) PutCheckRunID(ctx context.Context, owner, name string, appID int64, run CheckRun) (oldStatus, oldConclusion string, id int64, err error) {
	var found struct {
		CheckRuns []struct {
			ID         int64  `json:"id"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			App        struct {
				ID int64 `json:"id"`
			} `json:"app"`
		} `json:"check_runs"`
	}
	q := url.Values{"check_name": {run.Name}, "filter": {"latest"}, "per_page": {"20"}}
	if appID != 0 {
		q.Set("app_id", fmt.Sprint(appID))
	}
	if err := c.get(ctx, fmt.Sprintf("%s/commits/%s/check-runs?%s", repoPath(owner, name), run.HeadSHA, q.Encode()), &found); err != nil {
		return "", "", 0, err
	}
	for _, r := range found.CheckRuns {
		// App ID 0 means no App is set: then the check of that name is
		// taken as ours whoever posted it (the query above has no app_id).
		if appID == 0 || r.App.ID == appID {
			if err := c.UpdateCheckRun(ctx, owner, name, r.ID, run); err != nil {
				return "", "", 0, err
			}
			return r.Status, r.Conclusion, r.ID, nil
		}
	}
	id, err = c.CreateCheckRunID(ctx, owner, name, run)
	return "", "", id, err
}

// UpdateCheckRun updates check run id with run: one write, nothing read
// first. A run that is gone answers an *Error with Status 404.
func (c *Client) UpdateCheckRun(ctx context.Context, owner, name string, id int64, run CheckRun) error {
	run.HeadSHA = "" // can't be changed
	return c.send(ctx, http.MethodPatch, fmt.Sprintf("%s/check-runs/%d", repoPath(owner, name), id), run, nil)
}

// CreateCheckRun posts run as a new check run on its head commit: one
// write, nothing read first. The code host shows the newest run of a name,
// so it replaces what an earlier run of that name said (a required check
// included) without finding that run.
func (c *Client) CreateCheckRun(ctx context.Context, owner, name string, run CheckRun) error {
	_, err := c.CreateCheckRunID(ctx, owner, name, run)
	return err
}

// CreateCheckRunID is CreateCheckRun that also returns the new run's ID (0
// when the answer didn't carry one: the run was still made).
func (c *Client) CreateCheckRunID(ctx context.Context, owner, name string, run CheckRun) (int64, error) {
	var made struct {
		ID int64 `json:"id"`
	}
	if err := c.send(ctx, http.MethodPost, repoPath(owner, name)+"/check-runs", run, &made); err != nil {
		var syn *json.SyntaxError
		var typ *json.UnmarshalTypeError
		if errors.As(err, &syn) || errors.As(err, &typ) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return 0, nil // posted; only its answer couldn't be read
		}
		return 0, err
	}
	return made.ID, nil
}

// PullsForCommit lists the open pull requests whose head is sha.
func (c *Client) PullsForCommit(ctx context.Context, owner, name, sha string) ([]int, error) {
	var prs []struct {
		Number int    `json:"number"`
		State  string `json:"state"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := c.get(ctx, fmt.Sprintf("%s/commits/%s/pulls?per_page=20", repoPath(owner, name), sha), &prs); err != nil {
		return nil, err
	}
	var out []int
	for _, p := range prs {
		if p.State == "open" && p.Head.SHA == sha {
			out = append(out, p.Number)
		}
	}
	return out, nil
}

// ErrPlan means GitHub's plan for the repository doesn't offer required
// checks (private repositories on the free plan).
var ErrPlan = errors.New("plan doesn't allow it")

// planErr turns GitHub's "upgrade your plan" refusal into ErrPlan.
func planErr(err error) error {
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusForbidden && strings.Contains(strings.ToLower(ge.Body), "upgrade to github") {
		return ErrPlan
	}
	return err
}

// Requirement states for CheckRequired.
const (
	NotRequired = "no"
	Required    = "yes"       // required, and only appID's check counts
	Unpinned    = "unpinned"  // required, but a check of that name from any source counts
	OtherApp    = "other_app" // required from another app: appID's check can't satisfy it
)

// CheckRequired says whether check is required on branch, by a ruleset or
// by classic branch protection, and whether it is tied to the app appID.
// appID 0 means no App is set: nothing is then tied to it, so a pinned
// app is OtherApp (pinned by TestAppIDZeroMeansNoApp). When it can't read
// all the branch's rules, or the branch's protection isn't shown, it
// returns errRequiredUnknown: the check may be required. It reads what
// requiredCheckApps reads (requiredRules, then requiredSummary), with its
// rules for what counts, but never a kept answer: Setup shows the
// requirement as it is now.
func (c *Client) CheckRequired(ctx context.Context, owner, name, branch, check string, appID int64) (string, error) {
	state := NotRequired
	add := func(ctxName string, id int64) {
		if ctxName != check {
			return
		}
		switch {
		case id == appID && appID != 0:
			state = Required
		case state == Required:
		case id > 0:
			state = OtherApp
		case state != OtherApp:
			state = Unpinned
		}
	}
	// A page of rules that already shows the check as Required ends the
	// read: nothing read later can make it less than required. Past
	// requiredRulePages full pages it may be required by a rule not read
	// (fail closed).
	if err := c.requiredRules(ctx, owner, name, branch, add, func() bool { return state == Required }); err != nil {
		return "", err
	}
	if state == Required {
		return Required, nil
	}
	// Classic protection as the branch's protection summary shows it: any
	// app that can read the repository may read it (the protection
	// settings need Administration), and a protected branch whose
	// protection isn't shown is errRequiredUnknown.
	if err := c.requiredSummary(ctx, owner, name, branch, false, add); err != nil {
		return "", planErr(err)
	}
	return state, nil
}

// protectedCheck is one check classic branch protection requires.
type protectedCheck struct {
	Context string `json:"context"`
	AppID   int64  `json:"app_id"`
}

// RequireCheck makes check, from the GitHub App appID only, required on
// the default branch: it updates the repository's ruleset of that name if
// there is one (fixing its source and turning it on), or adds one. The
// ruleset has no bypass: nobody, admins included, merges without the check.
func (c *Client) RequireCheck(ctx context.Context, owner, name, check string, appID int64) error {
	type status struct {
		Context       string `json:"context"`
		IntegrationID int64  `json:"integration_id,omitempty"`
	}
	body := map[string]any{
		"name":        check,
		"target":      "branch",
		"enforcement": "active",
		"conditions":  map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}}},
		"rules": []any{map[string]any{
			"type": "required_status_checks",
			"parameters": map[string]any{
				"strict_required_status_checks_policy": false,
				"required_status_checks":               []status{{Context: check, IntegrationID: appID}},
			},
		}},
	}
	id, err := c.ownRuleset(ctx, owner, name, check)
	if err != nil {
		return planErr(err)
	}
	if id != 0 {
		return planErr(c.fixRuleset(ctx, owner, name, id, check, appID))
	}
	return planErr(c.send(ctx, http.MethodPost, repoPath(owner, name)+"/rulesets", body, nil))
}

// ownRuleset returns the ID of the repository's own ruleset named check, or
// 0 when there is none. Rulesets the repository gets from its organization
// or enterprise (listed too, by default) are skipped, so Mergepace never
// writes to them. It reads at most 5 pages of rulesets.
func (c *Client) ownRuleset(ctx context.Context, owner, name, check string) (int64, error) {
	type ruleset struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		SourceType string `json:"source_type"`
	}
	for page := 1; page <= 5; page++ {
		var batch []ruleset
		if err := c.get(ctx, fmt.Sprintf("%s/rulesets?per_page=100&page=%d", repoPath(owner, name), page), &batch); err != nil {
			return 0, err
		}
		for _, rs := range batch {
			if rs.Name == check && rs.SourceType == "Repository" {
				return rs.ID, nil
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return 0, nil
}

// RulesetRefusedError means GitHub refused to let Mergepace read or change
// its ruleset (it lacks Administration: read and write). Its message says
// what a person can do instead.
type RulesetRefusedError struct {
	Ruleset string // the ruleset's name
	// Whole is true when the ruleset holds nothing but Mergepace's check, so
	// a person may delete it. Otherwise (it holds other rules or checks, or
	// Mergepace couldn't read it) the message says to remove only the check,
	// so protection Mergepace doesn't own stays.
	Whole bool
	Err   error // GitHub's answer
}

func (e *RulesetRefusedError) Error() string {
	const why = "Mergepace may not change rulesets here (it needs Administration: read and write). "
	if e.Whole {
		return fmt.Sprintf(why+"Delete the %q ruleset on GitHub: Settings → Rules → Rulesets.", e.Ruleset)
	}
	return fmt.Sprintf(why+"On GitHub, open Settings → Rules → Rulesets → %q and remove only the %q check.", e.Ruleset, e.Ruleset)
}

func (e *RulesetRefusedError) Unwrap() error { return e.Err }

// UnrequireCheck undoes RequireCheck: check stops being required by the
// repository's own ruleset of that name. A ruleset holding nothing but
// Mergepace's check is deleted; one holding other rules or other checks
// loses only Mergepace's check (and the rule, when no check is left in it),
// and keeps everything else. Mergepace's check is check from appID, or
// check from any source (as RequireCheck makes it when appID is 0; see
// isOurCheck). A ruleset from the organization or enterprise is never
// touched. No such ruleset, or none of Mergepace's check in it, means it is
// already not required: nil. So does a ruleset deleted while Mergepace was
// changing it (a 404, and it is no longer listed).
//
// A refusal because of the plan is ErrPlan; any other 403 or 404 is a
// *RulesetRefusedError. A concurrent edit made between Mergepace's read and
// its write can be overwritten (GitHub has no conditional update).
func (c *Client) UnrequireCheck(ctx context.Context, owner, name, check string, appID int64) error {
	id, err := c.ownRuleset(ctx, owner, name, check)
	if err != nil || id == 0 {
		return c.unrequireErr(ctx, owner, name, check, 0, false, err)
	}
	var rs map[string]any
	path := fmt.Sprintf("%s/rulesets/%d", repoPath(owner, name), id)
	if err := c.get(ctx, path, &rs); err != nil {
		return c.unrequireErr(ctx, owner, name, check, id, false, err)
	}
	rules, _ := rs["rules"].([]any)
	keep := []any{}
	removed := false
	for _, r := range rules {
		rule, ok := r.(map[string]any)
		if !ok || rule["type"] != "required_status_checks" {
			keep = append(keep, r)
			continue
		}
		params, _ := rule["parameters"].(map[string]any)
		list, _ := params["required_status_checks"].([]any)
		left := []any{}
		for _, ch := range list {
			if isOurCheck(ch, check, appID) {
				removed = true
				continue
			}
			left = append(left, ch)
		}
		switch {
		case len(left) == len(list):
			keep = append(keep, r)
		case len(left) > 0:
			params["required_status_checks"] = left
			keep = append(keep, rule)
		} // no check left: drop the rule
	}
	if !removed {
		return nil // someone already took it out
	}
	if len(keep) == 0 {
		return c.unrequireErr(ctx, owner, name, check, id, true, c.send(ctx, http.MethodDelete, path, nil, nil))
	}
	body := map[string]any{"rules": keep}
	for _, k := range []string{"name", "target", "enforcement", "conditions", "bypass_actors"} {
		if v, ok := rs[k]; ok && v != nil {
			body[k] = v
		}
	}
	return c.unrequireErr(ctx, owner, name, check, id, false, c.send(ctx, http.MethodPut, path, body, nil))
}

// unrequireErr turns an error from UnrequireCheck's reads and writes of
// ruleset id (0: the list) into what it returns. whole says the ruleset
// holds nothing but Mergepace's check.
func (c *Client) unrequireErr(ctx context.Context, owner, name, check string, id int64, whole bool, err error) error {
	err = planErr(err)
	var ge *Error
	if !errors.As(err, &ge) || (ge.Status != http.StatusForbidden && ge.Status != http.StatusNotFound) {
		return err
	}
	if ge.Status == http.StatusNotFound && id != 0 {
		// Deleted since the list was read: nothing is left to undo.
		if now, lerr := c.ownRuleset(ctx, owner, name, check); lerr == nil && now == 0 {
			return nil
		}
	}
	return &RulesetRefusedError{Ruleset: check, Whole: whole, Err: err}
}

// isOurCheck reports whether ch, an entry of a required_status_checks
// rule, requires check from appID or from any source. An entry with no app
// pinned counts as ours even when appID isn't 0: it is what RequireCheck
// makes with appID 0, and it still blocks merges on Mergepace's check name
// (onlyOurs and the issue treat it the same way).
func isOurCheck(ch any, check string, appID int64) bool {
	m, ok := ch.(map[string]any)
	if !ok || m["context"] != check {
		return false
	}
	id, _ := m["integration_id"].(float64)
	return id == 0 || int64(id) == appID
}

// fixRuleset turns on an existing ruleset and makes it require check from
// appID, keeping everything else in it (other checks, other rules, target
// branches, bypass list) as it is.
func (c *Client) fixRuleset(ctx context.Context, owner, name string, id int64, check string, appID int64) error {
	var rs map[string]any
	path := fmt.Sprintf("%s/rulesets/%d", repoPath(owner, name), id)
	if err := c.get(ctx, path, &rs); err != nil {
		return err
	}
	ours := map[string]any{"context": check, "integration_id": appID}
	rules, _ := rs["rules"].([]any)
	found := false
	for _, r := range rules {
		rule, ok := r.(map[string]any)
		if !ok || rule["type"] != "required_status_checks" {
			continue
		}
		found = true
		params, _ := rule["parameters"].(map[string]any)
		if params == nil {
			params = map[string]any{"strict_required_status_checks_policy": false}
			rule["parameters"] = params
		}
		list, _ := params["required_status_checks"].([]any)
		have := false
		for _, ch := range list {
			if m, ok := ch.(map[string]any); ok && m["context"] == check {
				m["integration_id"] = appID
				have = true
			}
		}
		if !have {
			list = append(list, ours)
		}
		params["required_status_checks"] = list
		break
	}
	if !found {
		rules = append(rules, map[string]any{"type": "required_status_checks", "parameters": map[string]any{
			"strict_required_status_checks_policy": false, "required_status_checks": []any{ours}}})
	}
	body := map[string]any{"name": rs["name"], "target": rs["target"], "enforcement": "active", "rules": rules}
	if v, ok := rs["bypass_actors"]; ok && v != nil {
		body["bypass_actors"] = v
	}
	if !onlyOurs(rules, check) {
		// Other rules ride on its targets: widening them to the main branch
		// would apply those rules there too. Leave the targets alone; the
		// page then says the main branch still isn't covered.
		if v, ok := rs["conditions"]; ok && v != nil {
			body["conditions"] = v
		}
		return c.send(ctx, http.MethodPut, path, body, nil)
	}
	// It holds only our check: it must cover the default branch.
	cond, _ := rs["conditions"].(map[string]any)
	if cond == nil {
		cond = map[string]any{}
	}
	ref, _ := cond["ref_name"].(map[string]any)
	if ref == nil {
		ref = map[string]any{"exclude": []any{}}
	}
	include, _ := ref["include"].([]any)
	covered := false
	for _, v := range include {
		if v == "~DEFAULT_BRANCH" || v == "~ALL" {
			covered = true
		}
	}
	if !covered {
		include = append(include, "~DEFAULT_BRANCH")
	}
	ref["include"] = include
	var keep []any
	exclude, _ := ref["exclude"].([]any)
	for _, v := range exclude {
		if v != "~DEFAULT_BRANCH" {
			keep = append(keep, v)
		}
	}
	if keep == nil {
		keep = []any{}
	}
	ref["exclude"] = keep
	cond["ref_name"] = ref
	body["conditions"] = cond
	return c.send(ctx, http.MethodPut, path, body, nil)
}

// Message is GitHub's own wording in an error body, when it has one.
func (e *Error) Message() string {
	var b struct {
		Message string `json:"message"`
		Errors  []any  `json:"errors"`
	}
	if json.Unmarshal([]byte(e.Body), &b) != nil || b.Message == "" {
		return ""
	}
	msg := b.Message
	if len(b.Errors) > 0 {
		if s, ok := b.Errors[0].(string); ok {
			msg += ": " + s
		} else if m, ok := b.Errors[0].(map[string]any); ok {
			if s, ok := m["message"].(string); ok {
				msg += ": " + s
			}
		}
	}
	return msg
}

// onlyOurs reports whether rules hold nothing but a required_status_checks
// rule requiring check alone.
func onlyOurs(rules []any, check string) bool {
	if len(rules) != 1 {
		return false
	}
	rule, ok := rules[0].(map[string]any)
	if !ok || rule["type"] != "required_status_checks" {
		return false
	}
	params, _ := rule["parameters"].(map[string]any)
	list, _ := params["required_status_checks"].([]any)
	if len(list) != 1 {
		return false
	}
	m, ok := list[0].(map[string]any)
	return ok && m["context"] == check
}
