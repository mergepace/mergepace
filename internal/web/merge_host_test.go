package web

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// prHost plays one open pull request (#42 by an agent branch) whose facts a
// test can change.
type prHost struct {
	body  string // pull request 42's description
	total int    // every request served
	// made are the repository's labels, and noLabels refuses to make one.
	made     []string
	noLabels bool
	// tasks is the list of issues with the task label: "" none, "error"
	// fails it, or a JSON list.
	tasks string
	// writes is every request that isn't a read: "METHOD path".
	writes []string

	// opened is pull request 42's created_at ("": none).
	opened string
	mu     sync.Mutex
	files  string // JSON list of {"filename":…}
	// tree is the head commit's tree answer: "" lists every file in files
	// as a file, "404" fails the read. treeReads counts its reads.
	tree      string
	treeReads int
	// modules is which commits have a .gitmodules: "" none, "head"
	// (abc123), "base" (base123), "both", or "500" (unreadable);
	// moduleReads counts its reads.
	modules     string
	moduleReads int
	lines       int
	ci          string // conclusion of the one check run
	noRuns      bool   // no check runs at all on the head
	reviews     string
	revPages    []string // when set, the review list by page (page n is revPages[n-1], [] past the end), not reviews
	comments    string
	reads       int           // comment list reads
	badList     bool          // answer the comment list with broken JSON
	slowList    time.Duration // answer the comment list this late (or when the caller gives up)
	badPerm     string        // answer this login's permission lookup with 500
	perm        string        // permission of rev and lead
	lookups     []string      // logins whose permission was looked up, in order
	alerts      string        // "" (readable, none), "403" (not given), or a JSON list
	alertReads  int           // reads of the alert lists
	changed     int           // changed_files GitHub reports (0: as many as listed)
	headBy      string        // the head commit's author login
	commits     string        // the pull request's commits list (pulls/42/commits): "" lists the head only, "500" fails
	statuses    string        // the combined status answer
	onRead      func()        // called when the pull request itself is read
	posted      []string      // check runs written: "POST|PATCH status conclusion title"
	summaries   []string      // and their texts, in the same order
	postedOn    []string      // the head_sha of each check run in posted ("" on an update)
	refuse      bool          // answer check-run writes with 403
	ours        bool          // a check run of ours exists on abc123
	fail        int           // answer this many pull request reads with 502
	hold        chan struct{} // when set, a read of the pull request waits for it to close

	// baseTree is the base commit's (base123) tree answer: "" an empty
	// tree, "404" fails the read.
	baseTree string
	// baseTreeReads counts the base tree's reads.
	baseTreeReads int
	// compare is the answer to comparing a head (abc123) with
	// the base branch ("" is identical: the branch hasn't moved, "500"
	// fails the read); compareReads counts its reads (freshbase.go).
	compare      string
	compareReads int
	comparePath  string // the last compare read's path

	// statusList is the head's statuses list ("": the combined status
	// answer as one status from another CI's account).
	statusList string
	// gate, when set, holds every read of a pull request (pulls/<n>) until
	// it is closed, without holding mu.
	gate    chan struct{}
	gated   int    // pull reads that reached the gate
	inside  int    // reads of the pull request in progress
	most    int    // most reads in progress at once
	rules   string // the default branch's active rules
	ruleset string // answer to creating a ruleset: "" ok, "plan", "403"
	created []string
	octo    string // octo's permission when signed in (default admin); "outage" fails the lookup
	sets    string // the repository's rulesets list
	// kept is ruleset 5's bypass list as GitHub keeps it ("" is []);
	// always makes GitHub keep any bypass in "always" mode.
	kept   string
	always bool
	// unrequire makes a write to ruleset 5 leave nothing required, as
	// Mergepace's own change to stop requiring its check does; without
	// it a write marks the check required (the bypass tests).
	unrequire bool
	updated   []string
	merges    []string // merge requests: "method sha"
	mergeErr  int      // answer merges with this status (0: merged)
	// state and mergedAt are #42's state ("": open) and, once merged, when.
	state, mergedAt string
	mergeMsg        string   // the message for mergeErr ("" is "Pull Request is not mergeable")
	mergeFails      int      // with mergeMsg: answer only this many merges with it, then merge (0: always)
	noMerge         string   // a merge method the repository doesn't allow (405)
	draft           bool     // pull request 42 is a draft
	author          string   // pull request 42's author ("" is octo)
	authorID        int64    // its author's account ID (0 leaves it out)
	headByID        int64    // the head commit's author's account ID (0 leaves it out)
	committerID     int64    // the head commit's committer's account ID (0 leaves it out)
	ref             string   // its branch ("" is claude/x)
	headRepo        string   // JSON of the pull request's head.repo ("" leaves it out)
	baseRepo        string   // JSON of its base.repo ("" leaves it out)
	labels          []string // pull request 42's labels (nil: docs)
	base            string   // its base branch ("" is main)
	// prUpdated is its updated_at ("" is 2026-11-01T12:00:00Z, "none"
	// leaves it out).
	prUpdated string
	// timeline is pull request 42's timeline ("" is [], "500" fails the
	// read); timelineReads counts its reads.
	timeline      string
	timelineReads int
	// commitReads counts the reads of the pull request's commits list.
	commitReads int
}

// labelsJSON is h's labels as GitHub lists them (nil: just docs).
func (h *prHost) labelsJSON() string {
	names := h.labels
	if names == nil {
		names = []string{"docs"}
	}
	out := make([]map[string]string, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]string{"name": n})
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// pullRead is the path of one pull request's read.
var pullRead = regexp.MustCompile(`^/repos/acme/app/pulls/[0-9]+$`)

func (h *prHost) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.total++
	if r.Method != http.MethodGet {
		h.writes = append(h.writes, r.Method+" "+r.URL.Path)
	}
	if g := h.gate; g != nil && pullRead.MatchString(r.URL.Path) {
		h.gated++
		h.mu.Unlock()
		<-g
		h.mu.Lock()
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/app/collaborators/"); ok {
		if login, ok := strings.CutSuffix(rest, "/permission"); ok {
			h.lookups = append(h.lookups, login)
		}
	}
	if strings.HasPrefix(r.URL.Path, "/repos/acme/app/compare/") {
		h.compareReads++
		h.comparePath = r.URL.Path
		switch h.compare {
		case "":
			io.WriteString(w, `{"status":"identical","ahead_by":0,"commits":[],"files":[]}`)
		case "500":
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		default:
			io.WriteString(w, h.compare)
		}
		return
	}
	switch p := r.URL.Path; p {
	case "/repos/acme/app":
		io.WriteString(w, `{"id":1001,"full_name":"acme/app","default_branch":"main"}`)
	case "/login/oauth/access_token":
		io.WriteString(w, `{"access_token":"ghu_user","expires_in":28800}`)
	case "/user":
		io.WriteString(w, `{"login":"octo","id":1}`)
	case "/repos/acme/app/installation":
		io.WriteString(w, `{"id":7}`)
	case "/app/installations/7/access_tokens":
		io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
	case "/repos/acme/app/collaborators/octo/permission":
		perm := h.octo
		if perm == "" {
			perm = "admin"
		}
		if perm == "outage" {
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, `{"message":"Server Error"}`)
			return
		}
		io.WriteString(w, `{"permission":"`+perm+`","user":{"id":1}}`)
	case "/repos/acme/app/rulesets/5":
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"id":5,"name":"`+CheckName+`","target":"branch","enforcement":"evaluate",
				"conditions":{"ref_name":{"include":["refs/heads/release"],"exclude":["~DEFAULT_BRANCH"]}},
				"bypass_actors":`+or(h.kept, "[]")+`,
				"rules":[{"type":"pull_request","parameters":{"required_approving_review_count":1}},
				 {"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true,
				  "required_status_checks":[{"context":"CI / test"},{"context":"`+CheckName+`"}]}}]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		h.updated = append(h.updated, r.Method+" "+string(b))
		var put struct {
			Bypass json.RawMessage `json:"bypass_actors"`
		}
		if json.Unmarshal(b, &put) == nil && put.Bypass != nil {
			h.kept = string(put.Bypass)
			if h.always {
				h.kept = strings.ReplaceAll(h.kept, `"pull_request"`, `"always"`)
			}
		}
		h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `","integration_id":99}]}}]`
		if h.unrequire {
			h.rules = ""
		}
		io.WriteString(w, `{"id":5}`)
	case "/repos/acme/app/rules/branches/main":
		if h.ruleset == "plan" {
			http.Error(w, `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`, http.StatusForbidden)
			return
		}
		if h.rules == "" {
			io.WriteString(w, `[]`)
			return
		}
		io.WriteString(w, h.rules)
	case "/repos/acme/app/rulesets":
		if r.Method == http.MethodGet {
			if h.ruleset == "plan" {
				http.Error(w, `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`, http.StatusForbidden)
				return
			}
			if h.sets == "" {
				io.WriteString(w, `[]`)
			} else {
				io.WriteString(w, h.sets)
			}
			return
		}
		switch h.ruleset {
		case "plan":
			http.Error(w, `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`, http.StatusForbidden)
		case "403":
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
		default:
			b, _ := io.ReadAll(r.Body)
			h.created = append(h.created, string(b))
			h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `","integration_id":99}]}}]`
			io.WriteString(w, `{"id":1}`)
		}
	case "/repos/acme/app/pulls":
		body, _ := json.Marshal(h.body)
		opened := ""
		if h.opened != "" {
			opened = `"created_at":"` + h.opened + `",`
		}
		io.WriteString(w, `[{"number":42,`+opened+`"body":`+string(body)+`,"head":{"ref":"`+or(h.ref, "claude/x")+`","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"octo"},"labels":`+h.labelsJSON()+`}]`)
	case "/repos/acme/app/pulls/42":
		if h.onRead != nil {
			h.onRead()
		}
		if h.fail > 0 {
			h.fail--
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		if h.hold != nil {
			h.inside++
			h.most = max(h.most, h.inside)
			hold := h.hold
			h.mu.Unlock()
			<-hold
			h.mu.Lock()
			h.inside--
		}
		opened := ""
		if h.opened != "" {
			opened = `"created_at":"` + h.opened + `",`
		}
		if h.prUpdated != "none" {
			opened += `"updated_at":"` + or(h.prUpdated, "2026-11-01T12:00:00Z") + `",`
		}
		if h.mergedAt != "" {
			opened += `"merged":true,"merged_at":"` + h.mergedAt + `",`
		}
		io.WriteString(w, `{"number":42,`+opened+`"state":"`+or(h.state, "open")+`","draft":`+strconv.FormatBool(h.draft)+`,"additions":`+itoa(h.lines)+`,"deletions":0,"changed_files":`+itoa(h.changed)+`,"user":{"login":"`+or(h.author, "octo")+`"`+idField(h.authorID)+`},"body":`+strconv.Quote(h.body)+`,"head":{"ref":"`+or(h.ref, "claude/x")+`","sha":"abc123"`+jsonField("repo", h.headRepo)+`},"base":{"ref":"`+or(h.base, "main")+`","sha":"base123"`+jsonField("repo", h.baseRepo)+`},"labels":`+h.labelsJSON()+`}`)
	case "/repos/acme/app/issues/42/timeline":
		h.timelineReads++
		switch h.timeline {
		case "":
			io.WriteString(w, `[]`)
		case "500":
			http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
		default:
			io.WriteString(w, h.timeline)
		}
	case "/repos/acme/app/commits/abc123":
		io.WriteString(w, `{"author":{"login":"`+h.headBy+`"`+idField(h.headByID)+`},"committer":{"login":"web-flow"`+idField(h.committerID)+`}}`)
	case "/repos/acme/app/pulls/42/commits":
		h.commitReads++
		// The page parameter is ignored: every case lists under 100
		// commits (one page) or exactly 250, which PullCommitPeople stops
		// at whatever the pages hold, so serving the same list again is
		// enough.
		switch h.commits {
		case "":
			io.WriteString(w, `[{"sha":"abc123","author":{"login":"`+h.headBy+`"},"committer":{"login":"web-flow"}}]`)
		case "500":
			http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
		default:
			io.WriteString(w, h.commits)
		}
	case "/repos/acme/app/pulls/43":
		io.WriteString(w, `{"number":43,"state":"closed","merged":true,"body":"Fixes #7","head":{"ref":"feat/x"}}`)
	case "/repos/acme/app/pulls/42/merge":
		var in struct{ SHA, Merge_method string }
		json.NewDecoder(r.Body).Decode(&in)
		h.merges = append(h.merges, r.Method+" "+in.Merge_method+" "+in.SHA)
		switch {
		case in.Merge_method == h.noMerge:
			http.Error(w, `{"message":"Merge commits are not allowed on this repository."}`, http.StatusMethodNotAllowed)
		case h.mergeErr != 0 && h.mergeMsg != "":
			if h.mergeFails > 0 && len(h.merges) > h.mergeFails {
				io.WriteString(w, `{"merged":true}`)
				break
			}
			http.Error(w, `{"message":"`+h.mergeMsg+`"}`, h.mergeErr)
		case h.mergeErr != 0:
			http.Error(w, `{"message":"Pull Request is not mergeable"}`, h.mergeErr)
		default:
			io.WriteString(w, `{"merged":true}`)
		}
	case "/repos/acme/app/pulls/42/files":
		io.WriteString(w, h.files)
	case "/repos/acme/app/contents/.gitmodules":
		h.moduleReads++
		ref := r.URL.Query().Get("ref")
		switch {
		case h.modules == "500":
			http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
		case h.modules == "both" || (h.modules == "head" && ref == "abc123") || (h.modules == "base" && ref == "base123"):
			io.WriteString(w, `{"type":"file","path":".gitmodules"}`)
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	case "/repos/acme/app/git/trees/abc123":
		h.treeReads++
		switch h.tree {
		case "":
			var listed []struct{ Filename string }
			json.Unmarshal([]byte(h.files), &listed)
			var tree []map[string]string
			for _, f := range listed {
				tree = append(tree, map[string]string{"path": f.Filename, "type": "blob"})
			}
			b, _ := json.Marshal(map[string]any{"tree": tree})
			w.Write(b)
		case "404":
			http.NotFound(w, r)
		default:
			io.WriteString(w, h.tree)
		}
	case "/repos/acme/app/git/trees/base123":
		h.baseTreeReads++
		switch h.baseTree {
		case "":
			io.WriteString(w, `{"tree":[]}`)
		case "404":
			http.NotFound(w, r)
		default:
			io.WriteString(w, h.baseTree)
		}
	case "/repos/acme/app/check-runs", "/repos/acme/app/check-runs/77":
		if h.refuse {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		}
		var run struct {
			Status, Conclusion string
			HeadSHA            string `json:"head_sha"`
			Output             struct{ Title, Summary string }
		}
		json.NewDecoder(r.Body).Decode(&run)
		h.posted = append(h.posted, r.Method+" "+run.Status+" "+run.Conclusion+" "+run.Output.Title)
		h.summaries = append(h.summaries, run.Output.Summary)
		h.postedOn = append(h.postedOn, run.HeadSHA)
		h.ours = true
		io.WriteString(w, `{"id":77}`)
	case "/repos/acme/app/commits/abc123/check-runs":
		if r.URL.Query().Get("check_name") != "" {
			if h.ours {
				io.WriteString(w, `{"check_runs":[{"id":77,"app":{"id":99}}]}`)
			} else {
				io.WriteString(w, `{"check_runs":[]}`)
			}
			return
		}
		if h.noRuns {
			io.WriteString(w, `{"total_count":0,"check_runs":[]}`)
			return
		}
		io.WriteString(w, `{"total_count":1,"check_runs":[{"name":"ci","status":"completed","conclusion":"`+h.ci+`","app":{"id":15368}}]}`)
	case "/repos/acme/app/commits/abc123/status":
		io.WriteString(w, h.statuses)
	case "/repos/acme/app/commits/abc123/statuses":
		// The combined answer as one status from another CI's account.
		if h.statusList != "" {
			io.WriteString(w, h.statusList)
			return
		}
		var comb struct {
			State string `json:"state"`
			Total int    `json:"total_count"`
		}
		json.Unmarshal([]byte(h.statuses), &comb)
		if comb.Total == 0 {
			io.WriteString(w, `[]`)
			return
		}
		io.WriteString(w, `[{"context":"other-ci","state":"`+comb.State+`","creator":{"login":"other-ci[bot]"}}]`)
	case "/repos/acme/app/commits/abc123/check-suites":
		io.WriteString(w, `{"total_count":0,"check_suites":[]}`)
	case "/repos/acme/app/branches/main":
		io.WriteString(w, `{"name":"main","protected":false}`)
	case "/repos/acme/app/dependabot/alerts", "/repos/acme/app/code-scanning/alerts":
		h.alertReads++
		switch h.alerts {
		case "":
			io.WriteString(w, `[]`)
		case "403":
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
		default:
			io.WriteString(w, h.alerts)
		}
	case "/repos/acme/app/pulls/42/reviews":
		if h.revPages != nil {
			n, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if n < 1 || n > len(h.revPages) {
				io.WriteString(w, `[]`)
				return
			}
			io.WriteString(w, h.revPages[n-1])
			return
		}
		io.WriteString(w, h.reviews)
	case "/repos/acme/app/issues/42/comments":
		h.reads++
		if h.slowList > 0 {
			h.mu.Unlock()
			select {
			case <-time.After(h.slowList):
			case <-r.Context().Done():
			}
			h.mu.Lock()
		}
		if h.badList {
			io.WriteString(w, `[{`)
			return
		}
		io.WriteString(w, withTimes(h.comments))
	case "/repos/acme/app/collaborators/rev/permission", "/repos/acme/app/collaborators/lead/permission":
		if h.badPerm != "" && strings.Contains(p, "/"+h.badPerm+"/") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		id := "5"
		if strings.Contains(p, "/lead/") {
			id = "9" // a person of their own (TestReviewOtherPerson)
		}
		io.WriteString(w, `{"permission":"`+h.perm+`","user":{"id":`+id+`}}`)
	case "/repos/acme/app/collaborators/rando/permission":
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	case "/repos/acme/app/issues": // none with the question label
		switch {
		case h.tasks == "error":
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		case h.tasks != "" && r.URL.Query().Get("labels") == "agent-ready":
			io.WriteString(w, h.tasks)
		default:
			io.WriteString(w, `[]`)
		}
	case "/repos/acme/app/labels": // makes one
		var in struct{ Name string }
		json.NewDecoder(r.Body).Decode(&in)
		if h.noLabels {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		}
		h.made = append(h.made, in.Name)
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{}`)
	default:
		if label, ok := strings.CutPrefix(p, "/repos/acme/app/labels/"); ok && slices.Contains(h.made, label) {
			io.WriteString(w, `{"name":"`+label+`"}`)
			return
		}
		http.NotFound(w, r)
	}
}

// jsonField is `,"name":value`, or nothing when value is empty.
func jsonField(name, value string) string {
	if value == "" {
		return ""
	}
	return `,"` + name + `":` + value
}

func itoa(n int) string { return strconv.Itoa(n) }

// idField is `,"id":n`, or nothing when n is 0.
func idField(n int64) string {
	if n == 0 {
		return ""
	}
	return `,"id":` + strconv.FormatInt(n, 10)
}

// or is s, or def when s is empty.
func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func fmtInt(n int) string { return strconv.Itoa(n) }

// withTimes is a JSON list of comments with the two times GitHub always
// sends, for the comments that name none: written long ago and never
// edited. A list it can't read is given as it is.
func withTimes(list string) string {
	var comments []map[string]any
	if json.Unmarshal([]byte(list), &comments) != nil {
		return list
	}
	for _, c := range comments {
		if c["created_at"] == nil && c["updated_at"] == nil {
			c["created_at"], c["updated_at"] = "2000-01-01T00:00:00Z", "2000-01-01T00:00:00Z"
		}
	}
	out, err := json.Marshal(comments)
	if err != nil {
		return list
	}
	return string(out)
}
