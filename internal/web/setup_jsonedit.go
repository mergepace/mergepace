package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// usesCRLF is whether old's first line break is \r\n (#4629).
func usesCRLF(old []byte) bool {
	i := bytes.IndexByte(old, '\n')
	return i > 0 && old[i-1] == '\r'
}

// withLineEnding is out (written with \n) using \r\n for every line break
// when old does, so a file saved with Windows line endings stays one kind.
func withLineEnding(old, out []byte) []byte {
	if !usesCRLF(old) {
		return out
	}
	return bytes.ReplaceAll(out, []byte("\n"), []byte("\r\n"))
}

// jsonOrder is the order of the keys in a JSON text at every depth: an
// object's keys as written (each with its value's own order), or a
// list's items. A nil *jsonOrder knows no order.
type jsonOrder struct {
	keys  []string
	kids  map[string]*jsonOrder
	items []*jsonOrder
}

func (o *jsonOrder) kid(key string) *jsonOrder {
	if o == nil {
		return nil
	}
	return o.kids[key]
}

func (o *jsonOrder) item(i int) *jsonOrder {
	if o == nil || i >= len(o.items) {
		return nil
	}
	return o.items[i]
}

// jsonOrderOf reads the key order of the JSON text b; nil when b can't be
// read (then keys are written sorted, as before).
func jsonOrderOf(b []byte) *jsonOrder {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	o, err := readJSONOrder(dec)
	if err != nil {
		return nil
	}
	return o
}

func readJSONOrder(dec *json.Decoder) (*jsonOrder, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, ok := t.(json.Delim)
	if !ok {
		return nil, nil // a string, number, true, false or null
	}
	o := &jsonOrder{}
	if d == '{' {
		o.kids = map[string]*jsonOrder{}
	}
	for dec.More() {
		if d == '{' {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, _ := kt.(string)
			kid, err := readJSONOrder(dec)
			if err != nil {
				return nil, err
			}
			if _, seen := o.kids[k]; !seen {
				o.keys = append(o.keys, k)
			}
			o.kids[k] = kid // the last one wins, as when decoding
			continue
		}
		kid, err := readJSONOrder(dec)
		if err != nil {
			return nil, err
		}
		o.items = append(o.items, kid)
	}
	if _, err := dec.Token(); err != nil { // the closing } or ]
		return nil, err
	}
	return o, nil
}

// jsonIndentOf is the indent of the JSON text b's first indented line:
// two spaces when it has none (one line).
func jsonIndentOf(b []byte) string {
	for _, line := range bytes.Split(b, []byte("\n"))[1:] {
		rest := bytes.TrimLeft(line, " \t")
		if n := len(line) - len(rest); n > 0 && len(bytes.TrimSpace(rest)) > 0 {
			return string(line[:n])
		}
	}
	return "  "
}

// writeOrdered writes v (as decodeObject reads it: objects, lists, strings,
// json.Number, bools and null) indented, each object's keys in o's order
// and the keys o doesn't know after them, sorted. Nothing is escaped for
// HTML.
func writeOrdered(b *bytes.Buffer, v any, o *jsonOrder, indent, prefix string) error {
	inner := prefix + indent
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 {
			b.WriteString("{}")
			return nil
		}
		var keys []string
		if o != nil {
			for _, k := range o.keys {
				if _, ok := x[k]; ok {
					keys = append(keys, k)
				}
			}
		}
		var added []string
		for k := range x {
			if o == nil || !slices.Contains(keys, k) {
				added = append(added, k)
			}
		}
		slices.Sort(added)
		keys = append(keys, added...)
		b.WriteString("{\n")
		for i, k := range keys {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString(inner)
			if err := writeScalar(b, k); err != nil {
				return err
			}
			b.WriteString(": ")
			if err := writeOrdered(b, x[k], o.kid(k), indent, inner); err != nil {
				return err
			}
		}
		b.WriteString("\n" + prefix + "}")
		return nil
	case []any:
		if len(x) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteString("[\n")
		for i, item := range x {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString(inner)
			if err := writeOrdered(b, item, o.item(i), indent, inner); err != nil {
				return err
			}
		}
		b.WriteString("\n" + prefix + "]")
		return nil
	}
	return writeScalar(b, v)
}

// writeScalar writes one string, number, bool or null as JSON, nothing
// escaped for HTML.
func writeScalar(b *bytes.Buffer, v any) error {
	var one bytes.Buffer
	enc := json.NewEncoder(&one)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	b.Write(bytes.TrimSuffix(one.Bytes(), []byte("\n")))
	return nil
}

// decodeObject reads b as one JSON object, numbers kept as written.
func decodeObject(b []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	if out == nil || dec.More() {
		return nil, errors.New("web: not one JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("web: text after the JSON object")
	}
	return out, nil
}

// canonicalJSON is v written one way, for comparing.
func canonicalJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return b.Bytes(), err
}

// objectAt is the object under key in m, added when there is none; ok is
// false when key holds something else.
func objectAt(m map[string]any, key string) (map[string]any, bool) {
	switch v := m[key].(type) {
	case nil:
		o := map[string]any{}
		m[key] = o
		return o, true
	case map[string]any:
		return v, true
	}
	return nil, false
}

// runsHook reports whether one of an event's hook groups already runs the
// script named file.
func runsHook(groups []any, file string) bool {
	for _, g := range groups {
		group, _ := g.(map[string]any)
		list, _ := group["hooks"].([]any)
		for _, h := range list {
			hook, _ := h.(map[string]any)
			if cmd, _ := hook["command"].(string); strings.Contains(cmd, file) {
				return true
			}
		}
	}
	return false
}

// jsonSpan is where one JSON value sits in its text: its bytes [start, end),
// and for an object each member's key start and value, for a list its items.
type jsonSpan struct {
	start, end int
	obj, list  bool
	keys       []string
	keyAt      []int
	vals       []*jsonSpan
	items      []*jsonSpan
}

// member is the value under key (the last one, as when decoding), or nil.
func (n *jsonSpan) member(key string) *jsonSpan {
	for i := len(n.keys) - 1; i >= 0; i-- {
		if n.keys[i] == key {
			return n.vals[i]
		}
	}
	return nil
}

// spansOf reads b's one value with its byte positions.
func spansOf(b []byte) (*jsonSpan, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	n, err := readSpan(dec, b)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("web: text after the JSON value")
	}
	return n, nil
}

// skipSep is the offset of the first byte at or after i that isn't white
// space, a comma or a colon: where the next token starts.
func skipSep(b []byte, i int) int {
	for i < len(b) && bytes.IndexByte([]byte(" \t\r\n,:"), b[i]) >= 0 {
		i++
	}
	return i
}

func readSpan(dec *json.Decoder, b []byte) (*jsonSpan, error) {
	start := skipSep(b, int(dec.InputOffset()))
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	n := &jsonSpan{start: start}
	d, ok := t.(json.Delim)
	if !ok {
		n.end = int(dec.InputOffset())
		return n, nil
	}
	n.obj, n.list = d == '{', d == '['
	for dec.More() {
		if n.obj {
			at := skipSep(b, int(dec.InputOffset()))
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, _ := kt.(string)
			v, err := readSpan(dec, b)
			if err != nil {
				return nil, err
			}
			n.keys, n.keyAt, n.vals = append(n.keys, k), append(n.keyAt, at), append(n.vals, v)
			continue
		}
		v, err := readSpan(dec, b)
		if err != nil {
			return nil, err
		}
		n.items = append(n.items, v)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	n.end = int(dec.InputOffset())
	return n, nil
}

// textEdit replaces b[start:end] with text.
type textEdit struct {
	start, end int
	text       string
}

// lineIndent is the white space at the start of the line b[at] is on.
func lineIndent(b []byte, at int) string {
	from := bytes.LastIndexByte(b[:at], '\n') + 1
	rest := b[from:at]
	return string(rest[:len(rest)-len(bytes.TrimLeft(rest, " \t"))])
}

// insertInto is the edit that adds entries (rendered as "key: value", or
// just the value for a list) at the end of the object or list n: on its own
// lines when n spans lines or is empty, after its last entry on one line
// otherwise. ok is false for a shape it doesn't handle.
func insertInto(b []byte, n *jsonSpan, indent string, keys []string, vals []any) (textEdit, bool) {
	if len(vals) == 0 {
		return textEdit{}, false
	}
	prefix := lineIndent(b, n.start)
	count, lastEnd := len(n.items), 0
	if n.obj {
		count = len(n.keys)
	}
	if count > 0 {
		if n.obj {
			lastEnd = n.vals[count-1].end
		} else {
			lastEnd = n.items[count-1].end
		}
	}
	multi := count == 0 || bytes.IndexByte(b[n.start:n.end], '\n') >= 0
	inner := prefix + indent
	if count > 0 && multi {
		if n.obj {
			inner = lineIndent(b, n.keyAt[count-1])
		} else {
			inner = lineIndent(b, n.items[count-1].start)
		}
	}
	var out bytes.Buffer
	for i, v := range vals {
		var entry bytes.Buffer
		if n.obj {
			if err := writeScalar(&entry, keys[i]); err != nil {
				return textEdit{}, false
			}
			entry.WriteString(": ")
		}
		if multi {
			if err := writeOrdered(&entry, v, nil, indent, inner); err != nil {
				return textEdit{}, false
			}
		} else {
			c, err := canonicalJSON(v)
			if err != nil {
				return textEdit{}, false
			}
			entry.Write(bytes.TrimSuffix(c, []byte("\n")))
		}
		switch {
		case multi && (count > 0 || i > 0):
			out.WriteString(",\n" + inner)
		case multi:
			out.WriteString("\n" + inner)
		default:
			out.WriteString(", ")
		}
		out.Write(entry.Bytes())
	}
	if count == 0 {
		open, shut := "{", "}"
		if n.list {
			open, shut = "[", "]"
		}
		return textEdit{n.start, n.end, open + out.String() + "\n" + prefix + shut}, true
	}
	return textEdit{lastEnd, lastEnd, out.String()}, true
}

// spliceHookSettings is old with only Mergepace's entries inserted: h's
// script for each event that doesn't run it yet, and h's env. Everything else stays byte for byte. orig is old
// decoded; ok is false when it can't (a null or empty-looking part, an env
// entry to take away), and the caller writes the file out in full.
func spliceHookSettings(old []byte, orig, ourHooks map[string]any, h hookSettings) ([]byte, bool) {
	root, err := spansOf(old)
	if err != nil || !root.obj || bytes.IndexByte(old[root.start:root.end], '\n') < 0 {
		return nil, false // not an object, or the object is all on one line: written out in full
	}
	indent := jsonIndentOf(old)
	var edits []textEdit
	var rootKeys []string
	var rootVals []any

	// env
	want := [][2]string{h.env}
	oldEnv, _ := orig["env"].(map[string]any)
	if h.env[0] == "MERGEPACE_URL" && oldEnv["MERGEPACE_USAGE_MODE"] == "agent" {
		return nil, false
	}
	switch node := root.member("env"); {
	case h.env[0] == "":
	case node == nil:
		rootKeys, rootVals = append(rootKeys, "env"), append(rootVals, map[string]any{want[0][0]: want[0][1]})
	case !node.obj:
		return nil, false
	default:
		var keys []string
		var vals []any
		for _, kv := range want {
			cur, has := oldEnv[kv[0]]
			if has && cur == kv[1] {
				continue
			}
			if has {
				at := node.member(kv[0])
				c, err := canonicalJSON(kv[1])
				if at == nil || err != nil {
					return nil, false
				}
				edits = append(edits, textEdit{at.start, at.end, string(bytes.TrimSuffix(c, []byte("\n")))})
				continue
			}
			keys, vals = append(keys, kv[0]), append(vals, kv[1])
		}
		if len(vals) > 0 {
			e, ok := insertInto(old, node, indent, keys, vals)
			if !ok {
				return nil, false
			}
			edits = append(edits, e)
		}
	}

	// hooks
	oldHooks, _ := orig["hooks"].(map[string]any)
	node := root.member("hooks")
	switch {
	case node == nil:
		added := map[string]any{}
		for _, event := range h.events {
			added[event] = ourHooks[event]
		}
		rootKeys, rootVals = append(rootKeys, "hooks"), append(rootVals, added)
	case !node.obj:
		return nil, false
	default:
		var keys []string
		var vals []any
		for _, event := range h.events {
			cur, has := oldHooks[event]
			if !has {
				keys, vals = append(keys, event), append(vals, ourHooks[event])
				continue
			}
			groups, isList := cur.([]any)
			if !isList {
				return nil, false
			}
			if runsHook(groups, h.name()) {
				continue
			}
			list := node.member(event)
			if list == nil || !list.list {
				return nil, false
			}
			e, ok := insertInto(old, list, indent, nil, ourHooks[event].([]any))
			if !ok {
				return nil, false
			}
			edits = append(edits, e)
		}
		if len(vals) > 0 {
			e, ok := insertInto(old, node, indent, keys, vals)
			if !ok {
				return nil, false
			}
			edits = append(edits, e)
		}
	}

	if len(rootVals) > 0 {
		e, ok := insertInto(old, root, indent, rootKeys, rootVals)
		if !ok {
			return nil, false
		}
		edits = append(edits, e)
	}
	slices.SortFunc(edits, func(a, b textEdit) int { return b.start - a.start })
	out := slices.Clone(old)
	for _, e := range edits {
		text := withLineEnding(old, []byte(e.text))
		out = append(out[:e.start:e.start], append(text, out[e.end:]...)...)
	}
	if _, err := decodeObject(out); err != nil {
		return nil, false
	}
	return out, true
}
