// Package clickup is the task source for ClickUp: an adapter that registers
// itself in sources.Default. It reads the open tasks of one list that carry
// a tag, and completes one when its pull request merges. The server imports
// it for that.
//
// Everything it calls goes through integration.Client, and the "Paths:" line
// and the priority scale are the shared helpers in taskhelp.
package clickup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/taskform"
)

// Name is the source's name: its Spec's, and Task.SourceName.
const Name = "clickup"

// The options and the secret, as the Spec names them.
const (
	OptList  = "list"
	OptTag   = "tag"
	SecToken = "token"
)

// DefaultTag is what a person doesn't have to type.
const DefaultTag = "agent-ready"

// Endpoint is ClickUp's API address.
const Endpoint = "https://api.clickup.com/api/v2"

// refPrefix starts a ref: ClickUp's own way to name a task in a commit or a
// pull request ("CU-86abc12").
const refPrefix = "CU-"

// RefPattern is the form of ref this source owns: the prefix and the task's
// ID, small letters and digits, as in the task's link.
const RefPattern = refPrefix + `[0-9a-z]{2,20}`

var (
	refOwn = taskhelp.MustPattern(RefPattern)
	listID = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	// listLink finds the list's ID in a link ClickUp copies:
	// ".../v/li/<ID>", ".../v/l/li/<ID>" or a view's ".../v/l/6-<ID>-1".
	listLink = regexp.MustCompile(`^https://app\.clickup\.com/[^?#]*/(?:li/|l/6-)([1-9][0-9]{0,19})(?:[-/?#]|$)`)
)

// cleanList reads a list's ID from its link, or the ID itself.
func cleanList(v string) (string, error) {
	v = strings.TrimSpace(v)
	if m := listLink.FindStringSubmatch(v); m != nil {
		return m[1], nil
	}
	if listID.MatchString(v) {
		return v, nil
	}
	return "", errors.New("paste the list's link from ClickUp: in the sidebar, open the list's ... menu and press Copy link")
}

// cleanTag checks a tag. ClickUp keeps tags in small letters.
func cleanTag(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return DefaultTag, nil
	}
	if len(v) > 255 || !taskhelp.PlainText(v) {
		return "", errors.New("the tag can't hold invisible characters or be over 255 characters long: type it as ClickUp shows it, such as agent-ready")
	}
	return v, nil
}

// Spec describes the source: what a person sets, and the one secret.
func Spec() integration.Spec {
	return integration.Spec{
		Name: Name, Title: "ClickUp", Area: integration.AreaTaskSource, Docs: "docs/tasks/clickup.md",
		Options: []integration.Option{
			{Key: OptList, Label: "List", Kind: integration.OptionText,
				Validate: func(v string) error { _, err := cleanList(v); return err },
				Help:     "The list's link. In ClickUp's sidebar, open the list's ... menu and press Copy link."},
			{Key: OptTag, Label: "Tag", Kind: integration.OptionText, Default: DefaultTag,
				Validate: func(v string) error { _, err := cleanTag(v); return err },
				Help:     "Open tasks of the list with this tag are the tasks agents can take."},
		},
		Secrets: []integration.SecretSpec{{Key: SecToken, Label: "API token", Page: "https://app.clickup.com/settings/apps",
			Help: "Your personal API token from ClickUp (Settings, then Apps). It starts with pk_. Its account needs to see the list's tasks and change their status."}},
	}
}

// Source is the registered kind of this source. Keyed: its refs start with
// ClickUp's own prefix, which could also be a project's key in another
// tracker; the ref is then the one's that has the task.
func Source() sources.Source {
	s := sources.Tracker(Spec(), refOwn, []string{"CU-86abc12", "CU-9hz"}, New)
	s.Keyed, s.Place, s.Label = true, OptList, OptTag
	return s
}

func init() { sources.Default.Register(Source()) }

// Tracker is the ClickUp task source for one list.
type Tracker struct {
	client              *integration.Client
	endpoint, list, tag string
	token               string
}

// New makes the source from the options and secrets (keyed as the Spec
// names them), calling ClickUp through client. It reaches nothing yet. It
// fails, in plain words, on a value it can't use.
func New(opts, secrets map[string]string, client *integration.Client) (*Tracker, error) {
	t := &Tracker{client: client, endpoint: Endpoint, token: secrets[SecToken]}
	var err error
	if t.list, err = cleanList(opts[OptList]); err != nil {
		return nil, err
	}
	if t.tag, err = cleanTag(opts[OptTag]); err != nil {
		return nil, err
	}
	if t.token == "" || strings.ContainsAny(t.token, "\r\n \t") {
		return nil, errors.New("paste a ClickUp API token: make one in ClickUp under Settings, then Apps. It starts with pk_")
	}
	return t, nil
}

// Name is the source's name.
func (*Tracker) Name() string { return Name }

// Owns says whether ref is a ClickUp ref ("CU-86abc12").
func (*Tracker) Owns(ref string) bool { return refOwn.Owns(ref) }

// call makes one call. ClickUp takes a personal token as it is, with no
// "Bearer" before it.
func (t *Tracker) call(ctx context.Context, method, path string, in, out any) error {
	_, err := t.client.JSON(ctx, integration.Request{
		Method: method, URL: t.endpoint + path, Header: http.Header{"Authorization": {t.token}},
	}, in, out)
	return err
}

// status is a task's status. Type is ClickUp's own: "open", "custom",
// "done" or "closed"; every list has one closed status.
type status struct {
	Name string `json:"status"`
	Type string `json:"type"`
}

// finished says whether s is a status of work that ended.
func (s status) finished() bool { return s.Type == "closed" || s.Type == "done" }

// item is what Mergepace reads of a ClickUp task.
type item struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Created     string `json:"date_created"` // Unix milliseconds
	Status      status `json:"status"`
	Priority    *struct {
		Name string `json:"priority"`
	} `json:"priority"`
	Tags []struct {
		Name string `json:"name"`
	} `json:"tags"`
	List struct {
		ID string `json:"id"`
	} `json:"list"`
	// Dependencies are the task's links to others. Type 0 is "waiting on"
	// (task_id waits for depends_on); type 1 is "blocking" (task_id blocks
	// depends_on).
	Dependencies []struct {
		TaskID    string `json:"task_id"`
		DependsOn string `json:"depends_on"`
		Type      int    `json:"type"`
	} `json:"dependencies"`
}

// blockedBy is the tasks this one waits for, read from the list's own answer.
func (it item) blockedBy() []string {
	var out []string
	for _, d := range it.Dependencies {
		switch {
		case d.Type == 0 && d.TaskID == it.ID && d.DependsOn != "":
			out = append(out, refPrefix+d.DependsOn)
		case d.Type == 1 && d.DependsOn == it.ID && d.TaskID != "":
			out = append(out, refPrefix+d.TaskID)
		}
	}
	return out
}

const (
	maxItems = integration.DefaultMaxItems
	maxPages = 100
)

// Tasks reads the list's open tasks with the tag, subtasks too, oldest
// first. repo isn't used: the list is the option's. ClickUp numbers its
// pages of 100; a page that brings nothing new ends the read.
func (t *Tracker) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	q := url.Values{"tags[]": {t.tag}, "subtasks": {"true"}, "order_by": {"created"}, "reverse": {"true"}}
	var out []route.Task
	seen := map[string]bool{}
	for page := 0; page < maxPages && len(out) < maxItems; page++ {
		q.Set("page", strconv.Itoa(page))
		var data struct {
			Tasks []item `json:"tasks"`
			Last  bool   `json:"last_page"`
		}
		if err := t.call(ctx, http.MethodGet, "/list/"+t.list+"/task?"+q.Encode(), nil, &data); err != nil {
			return nil, err
		}
		fresh := false
		for _, it := range data.Tasks {
			ref := refPrefix + it.ID
			if seen[ref] || !t.Owns(ref) {
				continue
			}
			seen[ref], fresh = true, true
			if t.ready(it) && len(out) < maxItems {
				out = append(out, task(ref, it))
			}
		}
		if data.Last || !fresh {
			break
		}
	}
	slices.SortStableFunc(out, func(a, b route.Task) int { return a.Order.Compare(b.Order) })
	return out, nil
}

// ready checks an answer's task again: of the list, open and tagged.
func (t *Tracker) ready(it item) bool {
	tagged := false
	for _, tag := range it.Tags {
		tagged = tagged || strings.EqualFold(tag.Name, t.tag)
	}
	return tagged && it.List.ID == t.list && !it.Status.finished()
}

func task(ref string, it item) route.Task {
	title := it.Name
	if title == "" || !taskhelp.PlainText(title) {
		title = ref
	}
	var created time.Time // unread: the zero time, first in its priority
	if ms, err := strconv.ParseInt(it.Created, 10, 64); err == nil {
		created = time.UnixMilli(ms).UTC()
	}
	prio := 0
	if it.Priority != nil {
		prio = priority(it.Priority.Name)
	}
	form := taskform.Read(it.Description)
	paths, unread := form.PathNames(), taskhelp.PathsUnread(form.PathsUnread)
	t := route.Task{Ref: ref, Title: title, URL: "https://app.clickup.com/t/" + it.ID, DoneWhen: form.DoneWhenText(route.BuiltinDoneWhenMax), CheckText: route.CutCheckText(it.Description),
		Paths: paths, PathsUnread: unread, Order: created, Priority: prio, SourceName: Name}
	t.SetAfter(it.Description)
	t.SetBlockedBy(it.blockedBy())
	return t
}

// priority maps ClickUp's four priorities to 0 to 3. Low, none and a name
// Mergepace doesn't know are 0, so none of them raises a task.
func priority(name string) int {
	switch strings.ToLower(name) {
	case "urgent":
		return route.UrgentPriority
	case "high":
		return 2
	case "normal":
		return 1
	}
	return 0
}

// Done moves the task ref names to a finished status of its list. A task of
// another list, one that is finished already and one that is gone are left
// alone: the token may reach more than the list it was given for.
func (t *Tracker) Done(ctx context.Context, repo, ref string) error {
	if !t.Owns(ref) {
		return nil
	}
	path := "/task/" + strings.TrimPrefix(ref, refPrefix)
	var it item
	switch err := t.call(ctx, http.MethodGet, path, nil, &it); {
	case taskhelp.NotFound(err):
		return nil
	case err != nil:
		return err
	}
	if refPrefix+it.ID != ref || it.List.ID != t.list || it.Status.finished() {
		return nil
	}
	var list struct {
		Statuses []status `json:"statuses"`
	}
	if err := t.call(ctx, http.MethodGet, "/list/"+t.list, nil, &list); err != nil {
		return err
	}
	to := pick(list.Statuses)
	if to == "" {
		return fmt.Errorf("the ClickUp list has no finished status that means the work was done, so Mergepace can't finish %s: move it yourself, or add a Complete status to the list", ref)
	}
	return t.call(ctx, http.MethodPut, path, map[string]string{"status": to}, nil)
}

// RefState says whether the task ref names is open, finished, or finished in
// a status whose name says the work was dropped. ClickUp answers 404 for a
// deleted task; it counts as missing only while the token sees the list. A
// task of another list than the one set is not this source's.
func (t *Tracker) RefState(ctx context.Context, repo, ref string) (string, error) {
	if !t.Owns(ref) {
		return "", route.ErrRefNotHere
	}
	var it item
	switch err := t.call(ctx, http.MethodGet, "/task/"+strings.TrimPrefix(ref, refPrefix), nil, &it); {
	case taskhelp.NotFound(err):
		if _, err := t.Place(ctx); err != nil {
			return "", err
		}
		return "", route.ErrRefMissing
	case err != nil:
		return "", err
	}
	switch {
	case refPrefix+it.ID != ref || it.List.ID != t.list:
		return "", route.ErrRefNotHere
	case it.Status.finished() && taskhelp.Dropped(it.Status.Name):
		return route.RefCanceled, nil
	case it.Status.finished():
		return route.RefClosed, nil
	}
	return route.RefOpen, nil
}

// Place is the list's name, when the token can see the list set.
func (t *Tracker) Place(ctx context.Context) (string, error) {
	var l struct {
		Name string `json:"name"`
	}
	err := t.call(ctx, http.MethodGet, "/list/"+t.list, nil, &l)
	if taskhelp.NotFound(err) {
		err = errors.New("this token can't see the ClickUp list. Give its account access to the list in ClickUp, or paste another list's link")
	}
	if l.Name == "" || !taskhelp.PlainText(l.Name) {
		l.Name = "the list"
	}
	return l.Name, err
}

// pick is the status that says the work is done: the list's closed one, else
// its first done one, leaving out names that say the work was dropped; ""
// when there is none.
func pick(all []status) string {
	for _, kind := range []string{"closed", "done"} {
		for _, s := range all {
			if s.Type == kind && s.Name != "" && !taskhelp.Dropped(s.Name) {
				return s.Name
			}
		}
	}
	return ""
}
