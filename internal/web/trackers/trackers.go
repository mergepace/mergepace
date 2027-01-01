// Package trackers is the part of Rules › More › Where tasks come from that
// shows the task trackers a repository can connect to: one row each, built
// from the tracker's Spec, so none has its own code or template.
package trackers

import (
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route/sources/connected"
	"github.com/mergepace/mergepace/internal/store"
)

// Row is one tracker's row.
type Row struct {
	Repo, Name, Title string
	Connected         bool
	// Status says how it is doing, in a sentence or two; Bad when its tasks
	// can't be read. "" when it isn't connected, and when Notice says it.
	Status string
	Bad    bool
	// Fields is the form's fields (the shared integration-fields part).
	Fields any
	// Notice is what the last press did, NoticeBad when it failed.
	Notice    string
	NoticeBad bool
	// Open draws the form open: the answer to a press that failed.
	Open bool
}

// Press is what the last press on a row did.
type Press struct {
	Name, Text string
	Bad        bool
	// Typed are the options sent with a press that saved nothing, shown
	// again so nobody types them twice.
	Typed map[string]string
}

// Page is what Rows builds from.
type Page struct {
	Repo string
	// Kinds are the trackers this server has, in name order.
	Kinds []integration.Spec
	// Connections are the repository's, of any integration.
	Connections []store.Connection
	// State is how a tracker's last read went; false when it hasn't been
	// read since the server started.
	State func(name string) (connected.State, bool)
	// Fields builds the form's fields; When writes a time.
	Fields func(integration.Spec, *store.Connection) any
	When   func(time.Time) string
	Press  *Press
}

// Rows are the rows of p.
func Rows(p Page) []Row {
	var out []Row
	for _, spec := range p.Kinds {
		var conn *store.Connection
		for i := range p.Connections {
			if p.Connections[i].Integration == spec.Name {
				conn = &p.Connections[i]
			}
		}
		r := Row{Repo: p.Repo, Name: spec.Name, Title: spec.Title, Connected: conn != nil}
		if conn != nil {
			r.Status, r.Bad = status(p, spec, conn)
		}
		shown := conn
		if pr := p.Press; pr != nil && pr.Name == spec.Name {
			r.Notice, r.NoticeBad, r.Open = pr.Text, pr.Bad, pr.Bad
			if conn != nil && !pr.Bad {
				r.Status = "" // the notice says how it is doing, just now
			}
			if pr.Typed != nil {
				typed := store.Connection{Options: pr.Typed}
				if conn != nil {
					typed.SecretsSet, typed.SealedSecret = conn.SecretsSet, conn.SealedSecret
				}
				shown = &typed
			}
		}
		r.Fields = p.Fields(spec, shown)
		out = append(out, r)
	}
	return out
}

// status is how conn is doing.
func status(p Page, spec integration.Spec, conn *store.Connection) (text string, bad bool) {
	for _, s := range spec.Secrets {
		if _, ok := conn.SecretsSet[s.Key]; !ok {
			return fmt.Sprintf("Its %s is missing, so its tasks can't be read. Paste it under Settings.", lowerFirst(s.Label)), true
		}
	}
	st, ok := p.State(spec.Name)
	switch {
	case !ok:
		return "Connected. Its tasks are read the next time an agent asks for work.", false
	case st.Problem != "":
		return fmt.Sprintf("Its tasks wait since %s: %s Tasks from other places go on.", p.When(st.Since), sentence(st.Problem)), true
	case st.Tasks == 1:
		return fmt.Sprintf("Connected. 1 open task, read %s.", p.When(st.At)), false
	}
	return fmt.Sprintf("Connected. %d open tasks, read %s.", st.Tasks, p.When(st.At)), false
}

// sentence is s starting with a capital and ending with a full stop.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// lowerFirst is a label inside a sentence; one that starts with an
// abbreviation (API key) stays as it is.
func lowerFirst(s string) string {
	if len(s) > 1 && s[1] >= 'A' && s[1] <= 'Z' {
		return s
	}
	return strings.ToLower(s[:min(1, len(s))]) + s[min(1, len(s)):]
}

// Missing is the label of the first thing a person still has to give: an
// option with no default left empty, or a secret to paste, unless connected
// already has one. "" when nothing is.
func Missing(spec integration.Spec, isConnected bool, options, secrets map[string]string) string {
	for _, o := range spec.Options {
		if o.Default == "" && options[o.Key] == "" {
			return o.Label
		}
	}
	for _, s := range spec.Secrets {
		if !s.Made && !isConnected && secrets[s.Key] == "" {
			return s.Label
		}
	}
	return ""
}

// On are the titles of the connected rows, for the fold's summary.
func On(rows []Row) []string {
	var out []string
	for _, r := range rows {
		if r.Connected {
			out = append(out, r.Title)
		}
	}
	return out
}
