package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
)

// access key or a start key is checked as mcpAuth checks it; a request
// without one gets the "connector is off" answer. With no sign-in there
// is no page of this server's own a browser could call from, so any
// browser Origin is refused (fail closed); agents send none.
func (s *Server) mcpKeyOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !strings.HasPrefix(tok, agenttoken.Prefix) {
			http.Error(w, mcpOff, http.StatusNotFound)
			return
		}
		if r.Header.Get("Origin") != "" {
			http.Error(w, "Requests from other sites are refused.", http.StatusForbidden)
			return
		}
		s.mcpKeyAuth(h).ServeHTTP(w, r)
	})
}

func (s *Server) mcpAuth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Browsers must not reach this from other sites (DNS rebinding,
		// cross-site requests); server-to-server clients send no Origin.
		if o := r.Header.Get("Origin"); o != "" && o != s.OAuth.Issuer {
			http.Error(w, "Requests from other sites are refused.", http.StatusForbidden)
			return
		}
		// An address with too many failed sign-ins isn't checked at all
		// (ratelimit.go).
		if s.failsBlocked(w, r) {
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		// An access key or a start key in the header (trust design §10):
		// checked as the API checks it. A connector token never starts
		// with the key prefix (it is base64 of JSON).
		if ok && strings.HasPrefix(tok, agenttoken.Prefix) {
			s.mcpKeyAuth(h).ServeHTTP(w, r)
			return
		}
		if !ok || tok == "" {
			if s.mcpFailed(w, r) {
				s.OAuth.Challenge(w, "Sign in to use Mergepace.", false)
			}
			return
		}
		u, err := s.OAuth.Verify(tok)
		if errors.Is(err, oauth.ErrCantCheck) {
			// The token may be fine: signing in again wouldn't help, and
			// this isn't a failed sign-in. Still refused (fail closed).
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusServiceUnavailable, "Mergepace couldn't check your sign-in just now. Try again in a minute.")
			return
		}
		if err != nil {
			if s.mcpFailed(w, r) {
				s.OAuth.Challenge(w, "The token is invalid or has expired.", true)
			}
			return
		}
		ctx := context.WithValue(r.Context(), mcpUserKey{}, u)
		// Each person's calls are counted; over the limit, tool calls answer
		// with a tool error before reading anything (wrapLimits).
		if ok, _ := s.limits().calls.allow(mcpPersonKey(u), s.Now()); !ok {
			ctx = context.WithValue(ctx, mcpLimitKey{}, msgTooManyMCP)
		}
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ---- Access keys and start keys on /mcp -----------------------------------

// For clients that can't do the sign-in flow (agents in CI, containers),
// /mcp also takes an access key from a repository's Agents tab or a run's
// start key as "Authorization: Bearer mpt_…" (trust design §10). The key
// gets exactly the API's checks: the request passes s.auth, and each tool
// calls the API handler it stands for, so role-bound keys keep their
// limits (a builder start key can't approve_pr) and the self-review rule
// applies. Browser sign-ins' Origin check runs first, so a key arriving
// with a browser Origin from another site is refused (mcpAuth).

// mcpKeyKey marks a /mcp request s.auth accepted with an access key or a
// start key; its value is the request's mcpKeyReq.
type mcpKeyKey struct{}

// mcpKeyReq is what the API handlers read from the original request
// besides its context: its headers (the key, read again when approving)
// and its address (failed calls are counted per address).
type mcpKeyReq struct {
	header http.Header
	remote string
}

// msgMCPKeyKind refuses a key /mcp doesn't take: the server-wide access
// key and a computer's own key.
const msgMCPKeyKind = "Only an access key from a repository's Agents tab, or a run's start key (MERGEPACE_TOKEN), works on /mcp. People sign in with GitHub instead: add the connector without a key."

// mcpKeyAuth checks the request's key as the API does (s.auth: expired,
// cancelled, the maker's access, call limits, a stopped run), then serves
// the MCP request with the key's tools.
func (s *Server) mcpKeyAuth(h http.Handler) http.Handler {
	checked := s.auth(func(w http.ResponseWriter, r *http.Request) {
		c, ok := keyClaims(r)
		// s.auth also passes the server-wide access key (no claims, no
		// scope); a computer's own key never gets here, but is refused
		// anyway (fail closed).
		if !ok || scope(r) == "" || (c.Kind != "" && c.Kind != agenttoken.KindStart) {
			writeErr(w, http.StatusForbidden, msgMCPKeyKind)
			return
		}
		ctx := context.WithValue(r.Context(), mcpKeyKey{}, mcpKeyReq{header: r.Header.Clone(), remote: r.RemoteAddr})
		h.ServeHTTP(w, r.WithContext(ctx))
	})
	// The organization's cap of calls a minute is counted per tool call,
	// once the tool is known (wrapLimits), so pause_everything gets
	// through a runaway as POST /api/v1/pause does (#2976). The key's own
	// count still runs in s.auth for every request.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checked.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), orgCapPerToolKey{}, true)))
	})
}

// orgCapPerToolKey marks a /mcp request with a key: s.auth leaves its
// organization's cap of calls to each tool call (wrapLimits).
type orgCapPerToolKey struct{}

func orgCapPerTool(ctx context.Context) bool {
	v, _ := ctx.Value(orgCapPerToolKey{}).(bool)
	return v
}

func mcpKeyOf(ctx context.Context) (mcpKeyReq, bool) {
	k, ok := ctx.Value(mcpKeyKey{}).(mcpKeyReq)
	return k, ok
}

// mcpKeyTools are the tools for a key: the connector's tools that have an
// API address, each calling that address's handler. The others (follow_pr,
// mark_follow_ups) act as a signed-in person and aren't listed.
func (s *Server) mcpKeyTools(r *http.Request) []mcp.Tool {
	post := func(path string, h http.HandlerFunc) func(context.Context, json.RawMessage) (any, error) {
		return func(ctx context.Context, args json.RawMessage) (any, error) {
			a, err := keyArgs(ctx, args, true)
			if err != nil {
				return nil, err
			}
			body, _ := json.Marshal(a)
			return s.keyCall(ctx, http.MethodPost, path, body, nil, h)
		}
	}
	postNoRepo := func(path string, h http.HandlerFunc) func(context.Context, json.RawMessage) (any, error) {
		return func(ctx context.Context, args json.RawMessage) (any, error) {
			a, err := keyArgs(ctx, args, false)
			if err != nil {
				return nil, err
			}
			body, _ := json.Marshal(a)
			return s.keyCall(ctx, http.MethodPost, path, body, nil, h)
		}
	}
	// The task writes send their method, with the key's repository as
	// the default, as the API has it.
	send := func(method string, h http.HandlerFunc) func(context.Context, json.RawMessage) (any, error) {
		return func(ctx context.Context, args json.RawMessage) (any, error) {
			a, err := keyArgs(ctx, args, true)
			if err != nil {
				return nil, err
			}
			body, _ := json.Marshal(a)
			return s.keyCall(ctx, method, "/api/v1/tasks", body, nil, h)
		}
	}
	calls := map[string]func(context.Context, json.RawMessage) (any, error){
		"add_task":    send(http.MethodPost, s.apiTaskPut),
		"edit_task":   send(http.MethodPatch, s.apiTaskEdit),
		"remove_task": send(http.MethodDelete, s.apiTaskRemove),
		"my_repos": func(ctx context.Context, args json.RawMessage) (any, error) {
			if err := decode(args, &struct{}{}); err != nil {
				return nil, err
			}
			repo, _ := ctx.Value(scopeKey{}).(string)
			one := map[string]string{"repo": repo}
			s.addPlace(ctx, one)
			return map[string]any{"repos": []map[string]string{one}, "note": "This key works on " + repo + " only."}, nil
		},
		"next_task":        post("/api/v1/next", s.apiNext),
		"claim_task":       post("/api/v1/claim", s.apiClaim),
		"renew_claim":      postNoRepo("/api/v1/renew", s.apiRenew),
		"release_claim":    postNoRepo("/api/v1/release", s.apiRelease),
		"add_files":        postNoRepo("/api/v1/add-files", s.apiAddFiles),
		"can_merge":        post("/api/v1/can-merge", s.apiCanMerge),
		"approve_pr":       post("/api/v1/approve", s.apiApprove),
		"request_changes":  post("/api/v1/request-changes", s.apiRequestChanges),
		"report_checks":    post("/api/v1/checks", s.apiChecks),
		"report_usage":     post("/api/v1/usage", s.apiUsage),
		"pause_everything": post("/api/v1/pause", s.apiPause),
		"propose_change":   s.mcpKeyPropose,
		"security_finding": s.mcpKeySecurityFinding,
		"triage_note":      s.mcpKeyTriageNote,
		"repo_status": func(ctx context.Context, args json.RawMessage) (any, error) {
			a, err := keyArgs(ctx, args, true)
			if err != nil {
				return nil, err
			}
			q := url.Values{"repo": {argString(a, "repo")}}
			if agent := argString(a, "agent"); agent != "" {
				q.Set("agent", agent)
			}
			return s.keyCall(ctx, http.MethodGet, "/api/v1/status?"+q.Encode(), nil, nil, s.apiStatus)
		},
		"get_reference": func(ctx context.Context, args json.RawMessage) (any, error) {
			a, err := keyArgs(ctx, args, true)
			if err != nil {
				return nil, err
			}
			id := ""
			switch v := a["id"].(type) {
			case float64:
				id = strconv.FormatFloat(v, 'f', -1, 64)
			case string:
				id = strings.TrimSpace(v)
			}
			q := url.Values{"repo": {argString(a, "repo")}}
			for _, k := range []string{"doc", "agent"} {
				if v := argString(a, k); v != "" {
					q.Set(k, v)
				}
			}
			return s.keyCall(ctx, http.MethodGet, "/api/v1/references/"+url.PathEscape(id)+"?"+q.Encode(), nil, map[string]string{"id": id}, s.apiReference)
		},
		"start_info": func(ctx context.Context, args json.RawMessage) (any, error) {
			a, err := keyArgs(ctx, args, false)
			if err != nil {
				return nil, err
			}
			id := argString(a, "start_id")
			target := "/api/v1/starts/" + url.PathEscape(id)
			query := ""
			if repo := argString(a, "repo"); repo != "" {
				query = "?" + url.Values{"repo": {repo}}.Encode()
			}
			if end := argString(a, "end"); end != "" {
				body, err := json.Marshal(map[string]string{"end": end})
				if err != nil {
					return nil, err
				}
				return s.keyCall(ctx, http.MethodPost, target+"/end"+query, body, map[string]string{"start_id": id}, s.apiEndStart)
			}
			return s.keyCall(ctx, http.MethodGet, target+query, nil, map[string]string{"start_id": id}, s.apiStartInfo)
		},
		// The claim names the repository; one sent must match it (#35).
		"report_flaky_main": postNoRepo("/api/v1/flaky-main", s.apiFlakyMain),
	}
	key, _ := keyClaims(r)
	var out []mcp.Tool
	for _, t := range s.mcpToolList(r) {
		call, ok := calls[t.Name]
		if t.Name == "recovery_answer" {
			call, ok = t.Call, key.Recovery() // only a recovery run's key gets it
		}
		if ok && key.AllowsTool(t.Name) {
			t.Call = call
			out = append(out, t)
		}
	}
	return out
}

// keyArgs reads a key tool's arguments as a JSON object; withRepo fills a
// missing "repo" with the key's own repository (the API checks it is in
// scope either way).
func keyArgs(ctx context.Context, args json.RawMessage, withRepo bool) (map[string]any, error) {
	a := map[string]any{}
	if len(strings.TrimSpace(string(args))) > 0 && string(args) != "null" {
		if err := json.Unmarshal(args, &a); err != nil || a == nil {
			return nil, &mcp.UserError{Msg: "The arguments must be a JSON object."}
		}
	}
	if withRepo && argString(a, "repo") == "" {
		repo, _ := ctx.Value(scopeKey{}).(string)
		a["repo"] = repo
	}
	return a, nil
}

func argString(a map[string]any, k string) string {
	v, _ := a[k].(string)
	return strings.TrimSpace(v)
}

// keyCall runs an API handler for a key's tool call, on the context s.auth
// made for the /mcp request, and turns its answer into the tool's: the
// API's JSON answer, or its error message as a tool error.
func (s *Server) keyCall(ctx context.Context, method, target string, body []byte, pathValues map[string]string, h http.HandlerFunc) (any, error) {
	k, ok := mcpKeyOf(ctx)
	if !ok {
		return nil, errors.New("mcp key call without a key")
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = k.header.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = k.remote
	for name, v := range pathValues {
		req.SetPathValue(name, v)
	}
	rec := &keyRecorder{header: http.Header{}, code: http.StatusOK}
	h(rec, req)
	b := bytes.TrimSpace(rec.body.Bytes())
	var e struct {
		Error string `json:"error"`
	}
	isObj := len(b) > 0 && b[0] == '{' && json.Unmarshal(b, &e) == nil
	if rec.code >= 400 && isObj && e.Error != "" {
		return nil, &mcp.UserError{Msg: e.Error}
	}
	if !isObj {
		if rec.code >= 400 {
			return nil, &mcp.UserError{Msg: fmt.Sprintf("Mergepace answered %d. Try again in a minute.", rec.code)}
		}
		return nil, fmt.Errorf("mcp key call %s: the answer isn't a JSON object", target)
	}
	// An answer that isn't an error, such as claim_task's conflict (409),
	// is the tool's answer.
	return json.RawMessage(b), nil
}

// keyRecorder keeps an API handler's answer for keyCall.
type keyRecorder struct {
	header http.Header
	code   int
	wrote  bool
	body   bytes.Buffer
}

func (k *keyRecorder) Header() http.Header { return k.header }

func (k *keyRecorder) WriteHeader(code int) {
	if !k.wrote {
		k.code, k.wrote = code, true
	}
}

func (k *keyRecorder) Write(p []byte) (int, error) {
	k.wrote = true
	if k.body.Len()+len(p) > 1<<20 {
		return 0, errors.New("answer too large")
	}
	return k.body.Write(p)
}
