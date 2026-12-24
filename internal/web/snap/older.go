package snap

import (
	"bytes"
	"crypto/sha256"
	"encoding"
	"encoding/binary"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// Grown encodes and decodes a page's saved data as Gob does, and can also
// read data saved by code whose data had fewer fields (DecodeOlder, #878):
// a deploy that only adds fields then shows the older data while the new is
// read, instead of nothing. A field that went away, was renamed or has
// another type is refused, at any depth, so nothing is read into the wrong
// field; data saved by newer code is refused for the same reason (its new
// fields are gone here).
//
// An added field is empty in older data. Whoever shows it must not take
// that as an answer: see Page.EntryOlder.
type Grown[T any] struct {
	version int
	shape   string
	fields  []uint64     // a hash of each saved field and its type, sorted
	saved   reflect.Type // T without what is never saved
}

// savedGrown is what is saved. Fields says what the data is made of, so
// other code can tell what differs.
type savedGrown struct {
	Shape   string
	Version int
	Fields  []uint64
	Data    []byte
}

// NewGrown is the Grown of T. Raise version when a saved field keeps its
// name and type but means something else now: data saved with another
// version is refused. unsaved names the fields that are never set when the
// data is saved ("D.Findings" is Findings in T's field D); they are left out
// of the saved bytes, so changing one refuses nothing. It panics on a name T
// hasn't: a server with a wrong list doesn't start.
func NewGrown[T any](version int, unsaved ...string) Grown[T] {
	left := map[string]bool{}
	for _, u := range unsaved {
		left[u] = true
	}
	g := Grown[T]{version: version, saved: savedType(reflect.TypeFor[T](), "", left)}
	if len(left) > 0 {
		panic(fmt.Sprintf("snap: %s has no field %v", reflect.TypeFor[T](), slices.Sorted(maps.Keys(left))))
	}
	w := fieldWalk{seen: map[string]bool{}}
	w.fields("", g.saved)
	for _, l := range w.lines {
		sum := sha256.Sum256([]byte(l))
		g.fields = append(g.fields, binary.BigEndian.Uint64(sum[:]))
	}
	slices.Sort(g.fields)
	g.shape = grownShape(version, g.fields)
	return g
}

// Shape names the data this code saves.
func (g Grown[T]) Shape() string { return g.shape }

func grownShape(version int, fields []uint64) string {
	h := sha256.New()
	fmt.Fprintln(h, version, fields)
	return hex.EncodeToString(h.Sum(nil)[:12])
}

func (g Grown[T]) Encode(d T) ([]byte, error) {
	v := reflect.New(g.saved).Elem()
	copyFields(v, reflect.ValueOf(&d).Elem())
	var data, b bytes.Buffer
	if err := gob.NewEncoder(&data).EncodeValue(v); err != nil {
		return nil, err
	}
	if err := gob.NewEncoder(&b).Encode(savedGrown{Shape: g.shape, Version: g.version, Fields: g.fields, Data: data.Bytes()}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Decode is the data back, saved by code with the same fields; ErrShape for
// any other.
func (g Grown[T]) Decode(data []byte) (T, error) {
	return g.decode(data, func(sv savedGrown) bool { return sv.Shape == g.shape })
}

// DecodeOlder is data back that was saved by code with fewer fields: every
// field it was saved with is still here with the same type. ErrShape for
// any other.
func (g Grown[T]) DecodeOlder(data []byte) (T, error) {
	return g.decode(data, func(sv savedGrown) bool {
		if sv.Version != g.version || len(sv.Fields) == 0 || sv.Shape != grownShape(sv.Version, sv.Fields) {
			return false
		}
		for _, f := range sv.Fields {
			if _, ok := slices.BinarySearch(g.fields, f); !ok {
				return false
			}
		}
		return true
	})
}

func (g Grown[T]) decode(data []byte, reads func(savedGrown) bool) (d T, err error) {
	var sv savedGrown
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&sv); err != nil {
		return d, err
	}
	if !reads(sv) {
		return d, ErrShape
	}
	v := reflect.New(g.saved).Elem()
	if err := gob.NewDecoder(bytes.NewReader(sv.Data)).DecodeValue(v); err != nil {
		return d, err
	}
	copyFields(reflect.ValueOf(&d).Elem(), v)
	return d, nil
}

// savedType is struct t without its fields in unsaved (by path) and those
// gob leaves out itself. It takes the names it finds out of unsaved.
func savedType(t reflect.Type, path string, unsaved map[string]bool) reflect.Type {
	var fs []reflect.StructField
	for i := range t.NumField() {
		f := t.Field(i)
		at := path + f.Name
		if unsaved[at] {
			delete(unsaved, at)
			continue
		}
		if !sent(f) {
			continue
		}
		for u := range unsaved {
			if strings.HasPrefix(u, at+".") && f.Type.Kind() == reflect.Struct {
				f.Type = savedType(f.Type, at+".", unsaved)
				break
			}
		}
		fs = append(fs, reflect.StructField{Name: f.Name, Type: f.Type})
	}
	return reflect.StructOf(fs)
}

// sent reports whether gob saves f.
func sent(f reflect.StructField) bool {
	t := f.Type
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return f.IsExported() && t.Kind() != reflect.Chan && t.Kind() != reflect.Func
}

// copyFields copies the fields dst and src both have, one of them made from
// the other by savedType.
func copyFields(dst, src reflect.Value) {
	few := dst.Type()
	if src.NumField() < dst.NumField() {
		few = src.Type()
	}
	for i := range few.NumField() {
		name := few.Field(i).Name
		d, s := dst.FieldByName(name), src.FieldByName(name)
		if d.Type() == s.Type() {
			d.Set(s)
		} else {
			copyFields(d, s)
		}
	}
}

// fieldWalk collects one line per saved field of a type and every type in
// it: where it is, its name and its type.
type fieldWalk struct {
	lines []string
	seen  map[string]bool // named types already listed
}

func (w *fieldWalk) fields(at string, t reflect.Type) {
	for i := range t.NumField() {
		if f := t.Field(i); sent(f) {
			here := at + "." + f.Name
			w.lines = append(w.lines, here+" "+w.name(here, f.Type))
		}
	}
}

// name is t in words, with the types in it listed too. A named type is its
// package and name, and is listed once; a type without a name is spelled
// out, its fields (at at) included.
func (w *fieldWalk) name(at string, t reflect.Type) string {
	if t.Name() == "" || t.PkgPath() == "" {
		return w.made(at, t)
	}
	name := t.PkgPath() + "." + t.Name()
	if !w.seen[name] {
		w.seen[name] = true
		w.lines = append(w.lines, name+" is "+w.made(name, t))
	}
	return name
}

// made is what t is made of, whatever its name.
func (w *fieldWalk) made(at string, t reflect.Type) string {
	if savesItself(t) {
		return "its own bytes"
	}
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + w.name(at, t.Elem())
	case reflect.Slice:
		return "[]" + w.name(at, t.Elem())
	case reflect.Array:
		return fmt.Sprintf("[%d]", t.Len()) + w.name(at, t.Elem())
	case reflect.Map:
		return "map[" + w.name(at+"[key]", t.Key()) + "]" + w.name(at, t.Elem())
	case reflect.Struct:
		w.fields(at, t)
		return "struct"
	}
	return t.Kind().String()
}

// savesItself reports whether gob saves t by t's own methods (time.Time):
// its fields say nothing about its bytes.
func savesItself(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(reflect.TypeFor[gob.GobEncoder]()) || p.Implements(reflect.TypeFor[encoding.BinaryMarshaler]())
}
