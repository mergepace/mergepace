package scim

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Handler answers a company's sign-in under Path.
type Handler struct {
	Store Store
	Now   func() time.Time
	Log   *slog.Logger
	// Base is this server's address, for the locations answered.
	Base string
	// Left, when set, is told after a change is saved that it may have
	// taken the role of people (their IDs) in workspace: turned off,
	// removed, or taken out of a group (#1681). A person given another
	// externalId is told as FormerID of the old one: what was linked to it
	// lost its role (#1749). It must not block: the company's answer waits
	// for it.
	Left func(workspace string, people []string)
}

// left tells Left, if set, about people.
func (h *Handler) left(workspace string, people ...string) {
	if h.Left != nil && len(people) > 0 {
		h.Left(workspace, people)
	}
}

const (
	schemaUser   = "urn:ietf:params:scim:schemas:core:2.0:User"
	schemaGroup  = "urn:ietf:params:scim:schemas:core:2.0:Group"
	schemaList   = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	schemaError  = "urn:ietf:params:scim:api:messages:2.0:Error"
	schemaConfig = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	schemaType   = "urn:ietf:params:scim:schemas:core:2.0:ResourceType"
)

// problem is an answer that isn't the thing asked for.
type problem struct {
	code   int
	kind   string // RFC 7644's scimType, "" for none
	detail string
}

func (p problem) Error() string { return p.detail }

func bad(kind, format string, a ...any) error {
	return problem{http.StatusBadRequest, kind, fmt.Sprintf(format, a...)}
}

// Routes adds the handler's addresses to mux.
func (h *Handler) Routes(mux *http.ServeMux) {
	on := func(pattern string, f func(r *http.Request, workspace string) (int, any, error)) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+Path+path, func(w http.ResponseWriter, r *http.Request) { h.serve(w, r, f) })
	}
	on("GET /ServiceProviderConfig", h.config)
	on("GET /ResourceTypes", h.types)
	on("GET /Users", h.users)
	on("POST /Users", h.addUser)
	on("GET /Users/{id}", h.user)
	on("PUT /Users/{id}", h.putUser)
	on("PATCH /Users/{id}", h.patchUser)
	on("DELETE /Users/{id}", h.removeUser)
	on("GET /Groups", h.groups)
	on("POST /Groups", h.addGroup)
	on("GET /Groups/{id}", h.group)
	on("PUT /Groups/{id}", h.putGroup)
	on("PATCH /Groups/{id}", h.patchGroup)
	on("DELETE /Groups/{id}", h.removeGroup)
	mux.HandleFunc(Path+"/", func(w http.ResponseWriter, r *http.Request) {
		h.serve(w, r, func(*http.Request, string) (int, any, error) {
			return 0, nil, problem{http.StatusNotFound, "", "Mergepace keeps Users and Groups only."}
		})
	})
}

// serve finds the caller's workspace by its key, then answers with f.
func (h *Handler) serve(w http.ResponseWriter, r *http.Request, f func(*http.Request, string) (int, any, error)) {
	w.Header().Set("Cache-Control", "no-store")
	scheme, key, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	key = strings.TrimSpace(key)
	var workspace string
	var ok bool
	var err error
	if strings.EqualFold(scheme, "Bearer") && key != "" {
		workspace, ok, err = h.Store.SyncWorkspace(r.Context(), key, h.Now())
	}
	if err == nil && !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		h.write(w, http.StatusUnauthorized, errorBody(http.StatusUnauthorized, "", "This key isn't one of Mergepace's. Copy it again from People, Keep people in sync."))
		return
	}
	var code int
	var out any
	if err == nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		code, out, err = f(r, workspace)
	}
	if err != nil {
		p := h.problemOf(err)
		if p.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		h.write(w, p.code, errorBody(p.code, p.kind, p.detail))
		return
	}
	h.write(w, code, out)
}

func (h *Handler) problemOf(err error) problem {
	var p problem
	switch {
	case errors.As(err, &p):
		return p
	case errors.Is(err, ErrNotFound):
		return problem{http.StatusNotFound, "", "There is no such person or group."}
	case errors.Is(err, ErrTaken):
		return problem{http.StatusConflict, "uniqueness", "Another person or group already has this ID or name."}
	case errors.Is(err, ErrFull):
		return problem{http.StatusConflict, "tooMany", fmt.Sprintf("A workspace keeps at most %d people and %d groups.", MaxPeople, MaxGroups)}
	case errors.Is(err, ErrNoSuchMember):
		return problem{http.StatusBadRequest, "invalidValue", "A member isn't a person Mergepace was sent. Send the person first."}
	}
	h.Log.Error("company sync: a call failed", "err", err)
	return problem{http.StatusServiceUnavailable, "", "Mergepace couldn't save this just now, so nothing was changed. Try again in a minute."}
}

func errorBody(code int, kind, detail string) any {
	out := map[string]any{"schemas": []string{schemaError}, "status": strconv.Itoa(code), "detail": detail}
	if kind != "" {
		out["scimType"] = kind
	}
	return out
}

func (h *Handler) write(w http.ResponseWriter, code int, out any) {
	if out == nil {
		w.WriteHeader(code)
		return
	}
	w.Header().Set("Content-Type", "application/scim+json; charset=utf-8")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(out); err != nil {
		h.Log.Debug("company sync: the caller left", "err", err)
	}
}

func read(r *http.Request, into any) error {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			return problem{http.StatusRequestEntityTooLarge, "", "This is too much in one call. Send fewer members at a time."}
		}
		return bad("invalidSyntax", "Mergepace couldn't read this as SCIM JSON.")
	}
	return nil
}

func (h *Handler) config(*http.Request, string) (int, any, error) {
	off := map[string]any{"supported": false}
	return http.StatusOK, map[string]any{
		"schemas": []string{schemaConfig}, "patch": map[string]any{"supported": true},
		"bulk":           map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":         map[string]any{"supported": true, "maxResults": MaxPage},
		"changePassword": off, "sort": off, "etag": off,
		"authenticationSchemes": []any{map[string]any{"type": "oauthbearertoken", "name": "Key", "description": "The key from People, Keep people in sync, as a bearer token.", "primary": true}},
	}, nil
}

func (h *Handler) types(*http.Request, string) (int, any, error) {
	one := func(name, schema string) any {
		return map[string]any{"schemas": []string{schemaType}, "id": name, "name": name, "endpoint": "/" + name + "s", "schema": schema}
	}
	return http.StatusOK, listOf([]any{one("User", schemaUser), one("Group", schemaGroup)}, 2, 1), nil
}

func listOf(items []any, total, start int) any {
	return map[string]any{"schemas": []string{schemaList}, "totalResults": total, "startIndex": start, "itemsPerPage": len(items), "Resources": items}
}

// page reads which part of a list is asked for, and by what.
func page(r *http.Request, by ...string) (f Find, start, count int, err error) {
	q := r.URL.Query()
	start, count = 1, MaxPage
	for name, into := range map[string]*int{"startIndex": &start, "count": &count} {
		if v := q.Get(name); v != "" {
			if *into, err = strconv.Atoi(v); err != nil {
				return f, 0, 0, bad("invalidValue", "%s is a number.", name)
			}
		}
	}
	start, count = max(start, 1), min(max(count, 0), MaxPage)
	if v := strings.TrimSpace(q.Get("filter")); v != "" {
		f, err = filter(v, by)
	}
	return f, start, count, err
}

// filter reads the one kind of filter sign-ins send: attribute eq "value".
func filter(v string, by []string) (Find, error) {
	attr, rest, _ := strings.Cut(v, " ")
	op, value, _ := strings.Cut(strings.TrimSpace(rest), " ")
	var text string
	if !strings.EqualFold(op, "eq") || json.Unmarshal([]byte(strings.TrimSpace(value)), &text) != nil {
		return Find{}, bad("invalidFilter", `Mergepace reads filters like userName eq "ana@example.com" only.`)
	}
	for _, name := range by {
		if strings.EqualFold(attr, name) {
			return Find{name, text}, nil
		}
	}
	return Find{}, bad("invalidFilter", "Mergepace finds these by %s only.", strings.Join(by, " or "))
}
