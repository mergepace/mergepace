package scim

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

type memberBody struct {
	Value string `json:"value"`
}

type groupBody struct {
	ExternalID  *string       `json:"externalId"`
	DisplayName *string       `json:"displayName"`
	Members     *[]memberBody `json:"members"`
}

func idsOf(members []memberBody) []string {
	out := make([]string, 0, len(members))
	for _, m := range members {
		out = append(out, m.Value)
	}
	return out
}

func (h *Handler) groupOut(g Group, members bool) any {
	out := map[string]any{"schemas": []string{schemaGroup}, "id": g.ID, "displayName": g.Name, "meta": h.meta("Group", g.ID, g.Created, g.Updated)}
	if g.ExternalID != "" {
		out["externalId"] = g.ExternalID
	}
	if members {
		list := make([]any, 0, len(g.Members))
		for _, id := range g.Members {
			list = append(list, map[string]any{"value": id, "$ref": h.Base + Path + "/Users/" + id})
		}
		out["members"] = list
	}
	return out
}

// withMembers is whether the answer names members: not when the caller left
// them out, as sign-ins do for large groups.
func withMembers(r *http.Request) bool {
	return !slices.ContainsFunc(strings.Split(r.URL.Query().Get("excludedAttributes"), ","), func(a string) bool {
		return strings.EqualFold(strings.TrimSpace(a), "members")
	})
}

func (h *Handler) groups(r *http.Request, workspace string) (int, any, error) {
	f, start, count, err := page(r, ByName, ByExternalID)
	if err != nil {
		return 0, nil, err
	}
	members := withMembers(r)
	list, total, err := h.Store.SyncGroups(r.Context(), workspace, f, start-1, count, members)
	items := make([]any, 0, len(list))
	for _, g := range list {
		items = append(items, h.groupOut(g, members))
	}
	return http.StatusOK, listOf(items, total, start), err
}

func (h *Handler) group(r *http.Request, workspace string) (int, any, error) {
	members := withMembers(r)
	g, err := h.Store.SyncGroup(r.Context(), workspace, r.PathValue("id"), members)
	return http.StatusOK, h.groupOut(g, members), err
}

// saveGroup saves g and changes its members by m. Those m may take out
// (its Remove, and with Replace the members before) and who aren't members
// once saved are told to Left.
func (h *Handler) saveGroup(r *http.Request, workspace string, g Group, m Members, code int) (int, any, error) {
	if strings.TrimSpace(g.Name) == "" {
		return 0, nil, bad("invalidValue", "A group needs a displayName.")
	}
	if err := shortEnough(g.Name, g.ExternalID); err != nil {
		return 0, nil, err
	}
	out := slices.Clone(m.Remove)
	if m.Replace && g.ID != "" && h.Left != nil {
		before, err := h.Store.SyncGroup(r.Context(), workspace, g.ID, true)
		if err != nil {
			return 0, nil, err
		}
		out = append(out, before.Members...)
	}
	saved, err := h.Store.SaveSyncGroup(r.Context(), workspace, g, m, h.Now())
	if err == nil {
		h.left(workspace, slices.DeleteFunc(out, func(id string) bool { return slices.Contains(saved.Members, id) })...)
	}
	return code, h.groupOut(saved, true), err
}

// removeGroup answers a DELETE of a group: its members are told to Left.
func (h *Handler) removeGroup(r *http.Request, workspace string) (int, any, error) {
	id := r.PathValue("id")
	var members []string
	if h.Left != nil {
		g, err := h.Store.SyncGroup(r.Context(), workspace, id, true)
		if err != nil {
			return 0, nil, err
		}
		members = g.Members
	}
	if err := h.Store.RemoveSyncGroup(r.Context(), workspace, id, h.Now()); err != nil {
		return 0, nil, err
	}
	h.left(workspace, members...)
	return http.StatusNoContent, nil, nil
}

func (h *Handler) addGroup(r *http.Request, workspace string) (int, any, error) {
	return h.wholeGroup(r, workspace, Group{}, http.StatusCreated)
}

func (h *Handler) putGroup(r *http.Request, workspace string) (int, any, error) {
	g, err := h.Store.SyncGroup(r.Context(), workspace, r.PathValue("id"), false)
	if err != nil {
		return 0, nil, err
	}
	return h.wholeGroup(r, workspace, g, http.StatusOK)
}

// wholeGroup saves g as the call says it whole: members left out are none.
func (h *Handler) wholeGroup(r *http.Request, workspace string, g Group, code int) (int, any, error) {
	var b groupBody
	if err := read(r, &b); err != nil {
		return 0, nil, err
	}
	m := Members{Replace: true}
	b.into(&g)
	if b.Members != nil {
		m.Add = idsOf(*b.Members)
	}
	return h.saveGroup(r, workspace, g, m, code)
}

func (b groupBody) into(g *Group) {
	if b.ExternalID != nil {
		g.ExternalID = *b.ExternalID
	}
	if b.DisplayName != nil {
		g.Name = strings.TrimSpace(*b.DisplayName)
	}
}

func (h *Handler) patchGroup(r *http.Request, workspace string) (int, any, error) {
	g, err := h.Store.SyncGroup(r.Context(), workspace, r.PathValue("id"), false)
	if err != nil {
		return 0, nil, err
	}
	var b patchBody
	if err := read(r, &b); err != nil {
		return 0, nil, err
	}
	var m Members
	for _, op := range b.Operations {
		if err := patchOne(&g, &m, strings.ToLower(op.Op), strings.TrimSpace(op.Path), op.Value); err != nil {
			return 0, nil, err
		}
	}
	code, out, err := h.saveGroup(r, workspace, g, m, http.StatusOK)
	if err == nil && !withMembers(r) {
		return http.StatusNoContent, nil, nil
	}
	return code, out, err
}

// patchOne puts one change of a PATCH into g and m, in order: a later one wins.
func patchOne(g *Group, m *Members, op, path string, value json.RawMessage) error {
	unread := bad("invalidValue", "Mergepace couldn't read the value of a change.")
	if op != "add" && op != "replace" && op != "remove" {
		return bad("invalidSyntax", "A change is add, replace or remove.")
	}
	switch {
	case path == "":
		var b groupBody
		if op == "remove" || json.Unmarshal(value, &b) != nil {
			return unread
		}
		b.into(g)
		if b.Members != nil {
			m.change(op, idsOf(*b.Members))
		}
	case strings.EqualFold(path, "displayName") && op != "remove":
		var name string
		if json.Unmarshal(value, &name) != nil {
			return unread
		}
		g.Name = strings.TrimSpace(name)
	case strings.EqualFold(path, "externalId") && op != "remove":
		if json.Unmarshal(value, &g.ExternalID) != nil {
			return unread
		}
	case strings.EqualFold(path, "members"):
		var members []memberBody
		if len(value) > 0 && json.Unmarshal(value, &members) != nil {
			return unread
		}
		if op == "remove" && len(members) == 0 {
			op = "replace" // remove all of them
		}
		m.change(op, idsOf(members))
	case strings.HasPrefix(strings.ToLower(path), "members["):
		// members[value eq "id"]
		inside, ok := strings.CutSuffix(path[len("members["):], "]")
		f, err := filter(inside, []string{"value"})
		if !ok || err != nil || op != "remove" {
			return bad("invalidPath", `Mergepace reads members[value eq "id"] with remove only.`)
		}
		m.change(op, []string{f.Value})
	}
	return nil // an attribute Mergepace doesn't keep changes nothing
}

// change adds one more change to m.
func (m *Members) change(op string, ids []string) {
	named := func(id string) bool { return slices.Contains(ids, id) }
	switch op {
	case "replace":
		*m = Members{Replace: true, Add: ids}
	case "add":
		m.Remove = slices.DeleteFunc(m.Remove, named)
		m.Add = append(m.Add, ids...)
	case "remove":
		m.Add = slices.DeleteFunc(m.Add, named)
		m.Remove = append(m.Remove, ids...)
	}
}
