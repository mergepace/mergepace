package snap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"
)

// Store keeps each repository's saved page data and when it was read
// (store.DB's page_snaps), per page. data is opaque to the store. A save
// never replaces data read later (another copy's newer read stays).
type Store interface {
	SavePageSnap(ctx context.Context, repo, page string, data []byte, readAt time.Time) error
	PageSnap(ctx context.Context, repo, page string) (data []byte, readAt time.Time, found bool, err error)
}

// MemoryStore is a Store in memory, for server copies that share one
// without a database (the simulation, tests). As the database, a save
// never replaces data read later. Its zero value is empty.
type MemoryStore struct {
	mu    sync.Mutex
	m     map[[2]string]memorySnap
	locks map[[2]string]bool
}

type memorySnap struct {
	data []byte
	at   time.Time
}

func (m *MemoryStore) SavePageSnap(_ context.Context, repo, page string, data []byte, readAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := [2]string{strings.ToLower(repo), page}
	if old, ok := m.m[key]; ok && old.at.After(readAt) {
		return nil
	}
	if m.m == nil {
		m.m = map[[2]string]memorySnap{}
	}
	m.m[key] = memorySnap{data: bytes.Clone(data), at: readAt}
	return nil
}

func (m *MemoryStore) PageSnap(_ context.Context, repo, page string) ([]byte, time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.m[[2]string{strings.ToLower(repo), page}]
	return bytes.Clone(c.data), c.at, ok, nil
}

// Shape names the shape of t and every type in it: saved data carries it,
// and data saved by code whose data had another shape is skipped rather
// than read into the wrong fields.
func Shape(t reflect.Type) string {
	h := sha256.New()
	seen := map[reflect.Type]bool{}
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		fmt.Fprintf(h, "%s:%s;", t.Kind(), t.String())
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(t.Elem())
		case reflect.Map:
			walk(t.Key())
			walk(t.Elem())
		case reflect.Struct:
			if seen[t] {
				return
			}
			seen[t] = true
			for i := range t.NumField() {
				f := t.Field(i)
				fmt.Fprintf(h, "%s{", f.Name)
				walk(f.Type)
				h.Write([]byte("}"))
			}
		}
	}
	walk(t)
	return hex.EncodeToString(h.Sum(nil)[:12])
}
