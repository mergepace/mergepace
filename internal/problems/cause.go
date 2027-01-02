package problems

import (
	"context"
	"errors"
	"reflect"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
)

// Cause is what an error comes from, worked out from the types in its
// chain alone: its text can name a repository or a person, so it is never
// read. Each value is a fixed phrase an issue can show as it is (#2008).
type Cause string

// The causes an issue may name. CauseUnknown is every other error, and a
// log line without one.
const (
	CauseLimit    Cause = "a rate limit (the code host's or another service's)"
	CauseDatabase Cause = "the database"
	CauseTimeout  Cause = "no answer in time"
	CauseRefused  Cause = "refused (401 or 403)"
	CauseNotFound Cause = "not found (404)"
	CauseService  Cause = "another service's fault (5xx)"
	CauseUnknown  Cause = "not known"
)

// databasePkg says whether a type's package is a database driver's: this
// server's PostgreSQL driver (pgx) or Go's own database/sql.
func databasePkg(pkg string) bool {
	return pkg == "database/sql" || strings.Contains(pkg, "/jackc/pgx/")
}

// causeOf is err's cause. The checks go from the most telling: a limit
// says why a call failed better than the status it answered with, and a
// database that timed out is the database.
func causeOf(err error) Cause {
	if err == nil {
		return CauseUnknown
	}
	if _, ok := integration.AsLimit(err); ok {
		return CauseLimit
	}
	var database, timeout bool
	status := 0
	walk(err, func(e error) {
		database = database || fromDatabase(e)
		timeout = timeout || timedOut(e)
		if status == 0 {
			status = statusOf(e)
		}
	})
	switch {
	case database:
		return CauseDatabase
	case timeout:
		return CauseTimeout
	case status == 401 || status == 403:
		return CauseRefused
	case status == 404 || status == 410:
		return CauseNotFound
	case status >= 500 && status < 600:
		return CauseService
	}
	return CauseUnknown
}

// maxWalk bounds the errors walk visits, for a chain that loops.
const maxWalk = 100

// walk calls f on err and every error it wraps, joined ones included.
func walk(err error, f func(error)) {
	n := 0
	var visit func(error)
	visit = func(e error) {
		for e != nil && n < maxWalk {
			n++
			f(e)
			switch u := e.(type) {
			case interface{ Unwrap() error }:
				e = u.Unwrap()
			case interface{ Unwrap() []error }:
				for _, inner := range u.Unwrap() {
					visit(inner)
				}
				return
			default:
				return
			}
		}
	}
	visit(err)
}

// fromDatabase says whether e is a database's error: one that holds an SQL
// state (any driver's server error), or of a driver's own type.
func fromDatabase(e error) bool {
	if _, ok := e.(interface{ SQLState() string }); ok {
		return true
	}
	t := reflect.TypeOf(e)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return databasePkg(t.PkgPath())
}

func timedOut(e error) bool {
	if e == context.DeadlineExceeded {
		return true
	}
	var ie *integration.Error
	if errors.As(e, &ie) && ie.Timeout {
		return true
	}
	t, ok := e.(interface{ Timeout() bool }) // net.Error, os.ErrDeadlineExceeded
	return ok && t.Timeout()
}

// statusOf is the HTTP status an error of another service's client holds in
// an int field named Status (integration.Error, the git host's client's
// error), or 0.
func statusOf(e error) int {
	v := reflect.ValueOf(e)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return 0
	}
	if v = v.Elem(); v.Kind() != reflect.Struct {
		return 0
	}
	f, ok := v.Type().FieldByName("Status")
	if !ok || !f.IsExported() || f.Type.Kind() != reflect.Int {
		return 0
	}
	return int(v.FieldByIndex(f.Index).Int())
}
