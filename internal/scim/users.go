package scim

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// userBody is a person as a sign-in sends them. Everything else it sends
// (phones, addresses, managers) is never kept.
type userBody struct {
	ExternalID  *string `json:"externalId"`
	UserName    *string `json:"userName"`
	DisplayName *string `json:"displayName"`
	Name        *struct {
		Formatted  string `json:"formatted"`
		GivenName  string `json:"givenName"`
		FamilyName string `json:"familyName"`
	} `json:"name"`
	Active *flag `json:"active"`
}

// flag is a yes or no, also as the text "True" or "False" some sign-ins send.
type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	switch strings.ToLower(string(bytes.Trim(b, `"`))) {
	case "true":
		*f = true
	case "false":
		*f = false
	default:
		return bad("invalidValue", "active is true or false.")
	}
	return nil
}

// into puts what b says into p.
func (b userBody) into(p *Person) error {
	if b.ExternalID != nil {
		p.ExternalID = *b.ExternalID
	}
	if b.UserName != nil {
		p.UserName = *b.UserName
	}
	if n := b.Name; n != nil {
		if p.Name = strings.TrimSpace(n.Formatted); p.Name == "" {
			p.Name = strings.TrimSpace(n.GivenName + " " + n.FamilyName)
		}
	}
	if b.DisplayName != nil && strings.TrimSpace(*b.DisplayName) != "" {
		p.Name = strings.TrimSpace(*b.DisplayName)
	}
	if b.Active != nil {
		p.Active = bool(*b.Active)
	}
	return nil
}

func checkPerson(p Person) error {
	if p.UserName == "" {
		return bad("invalidValue", "A person needs a userName.")
	}
	if p.ExternalID == "" {
		return bad("invalidValue", "A person needs an externalId: the ID their sign-in carries. Map it in your company's sign-in.")
	}
	return shortEnough(p.UserName, p.ExternalID, p.Name)
}

func shortEnough(texts ...string) error {
	for _, t := range texts {
		if utf8.RuneCountInString(t) > maxText || !utf8.ValidString(t) || strings.ContainsRune(t, 0) {
			return bad("invalidValue", "Names and IDs are at most %d characters.", maxText)
		}
	}
	return nil
}

func (h *Handler) meta(kind, id string, created, updated time.Time) any {
	return map[string]any{"resourceType": kind, "created": created.UTC().Format(time.RFC3339), "lastModified": updated.UTC().Format(time.RFC3339),
		"location": h.Base + Path + "/" + kind + "s/" + id}
}

func (h *Handler) userOut(p Person) any {
	return map[string]any{"schemas": []string{schemaUser}, "id": p.ID, "externalId": p.ExternalID, "userName": p.UserName,
		"displayName": p.Name, "active": p.Active, "meta": h.meta("User", p.ID, p.Created, p.Updated)}
}

func (h *Handler) users(r *http.Request, workspace string) (int, any, error) {
	f, start, count, err := page(r, ByUserName, ByExternalID)
	if err != nil {
		return 0, nil, err
	}
	list, total, err := h.Store.SyncPeople(r.Context(), workspace, f, start-1, count)
	items := make([]any, 0, len(list))
	for _, p := range list {
		items = append(items, h.userOut(p))
	}
	return http.StatusOK, listOf(items, total, start), err
}

func (h *Handler) user(r *http.Request, workspace string) (int, any, error) {
	p, err := h.Store.SyncPerson(r.Context(), workspace, r.PathValue("id"))
	return http.StatusOK, h.userOut(p), err
}

// savePerson saves p; old is who they were before (zero for someone new).
// Turned off, Left is told; given another externalId, Left is told the old
// one too (FormerID).
func (h *Handler) savePerson(r *http.Request, workspace string, p, old Person, code int) (int, any, error) {
	if err := checkPerson(p); err != nil {
		return 0, nil, err
	}
	saved, err := h.Store.SaveSyncPerson(r.Context(), workspace, p, h.Now())
	if err != nil {
		return code, h.userOut(saved), err
	}
	var told []string
	if old.Active && !saved.Active {
		told = append(told, saved.ID)
	}
	if old.ExternalID != "" && old.ExternalID != saved.ExternalID {
		told = append(told, FormerID(old.ExternalID))
	}
	h.left(workspace, told...)
	return code, h.userOut(saved), nil
}

// removeUser answers a DELETE of a person; Left is told.
func (h *Handler) removeUser(r *http.Request, workspace string) (int, any, error) {
	id := r.PathValue("id")
	if err := h.Store.RemoveSyncPerson(r.Context(), workspace, id, h.Now()); err != nil {
		return 0, nil, err
	}
	h.left(workspace, id)
	return http.StatusNoContent, nil, nil
}

func (h *Handler) addUser(r *http.Request, workspace string) (int, any, error) {
	var b userBody
	if err := read(r, &b); err != nil {
		return 0, nil, err
	}
	p := Person{Active: true}
	if err := b.into(&p); err != nil {
		return 0, nil, err
	}
	return h.savePerson(r, workspace, p, Person{}, http.StatusCreated)
}

func (h *Handler) putUser(r *http.Request, workspace string) (int, any, error) {
	old, err := h.Store.SyncPerson(r.Context(), workspace, r.PathValue("id"))
	if err != nil {
		return 0, nil, err
	}
	var b userBody
	if err := read(r, &b); err != nil {
		return 0, nil, err
	}
	// What a PUT leaves out goes back to nothing, but whether they are on and
	// which person it is: neither changes by silence.
	p := Person{ID: old.ID, ExternalID: old.ExternalID, UserName: old.UserName, Active: old.Active}
	if err := b.into(&p); err != nil {
		return 0, nil, err
	}
	return h.savePerson(r, workspace, p, old, http.StatusOK)
}

// patchBody is a PATCH: changes in order.
type patchBody struct {
	Operations []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	} `json:"Operations"`
}

func (h *Handler) patchUser(r *http.Request, workspace string) (int, any, error) {
	p, err := h.Store.SyncPerson(r.Context(), workspace, r.PathValue("id"))
	if err != nil {
		return 0, nil, err
	}
	old := p
	var b patchBody
	if err := read(r, &b); err != nil {
		return 0, nil, err
	}
	for _, op := range b.Operations {
		switch strings.ToLower(op.Op) {
		case "add", "replace":
		case "remove":
			if strings.EqualFold(op.Path, "displayName") {
				p.Name = ""
			}
			continue // the rest isn't kept, or can't be nothing
		default:
			return 0, nil, bad("invalidSyntax", "A change is add, replace or remove.")
		}
		value := []byte(op.Value)
		if op.Path != "" {
			// One attribute by its path: the same as an object with it. A
			// path Mergepace doesn't keep changes nothing.
			attr := ""
			for _, name := range []string{"externalId", "userName", "displayName", "active"} {
				if strings.EqualFold(op.Path, name) || strings.EqualFold(op.Path, schemaUser+":"+name) {
					attr = name
				}
			}
			if attr == "" {
				continue
			}
			value, _ = json.Marshal(map[string]json.RawMessage{attr: op.Value})
		}
		var one userBody
		if err := json.Unmarshal(value, &one); err != nil {
			return 0, nil, bad("invalidValue", "Mergepace couldn't read the value of a change.")
		}
		if err := one.into(&p); err != nil {
			return 0, nil, err
		}
	}
	return h.savePerson(r, workspace, p, old, http.StatusOK)
}
