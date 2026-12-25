package gitlab

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
)

var _ codehost.Labeler = (*Adapter)(nil)

// errLabel is a label GitLab would read as none or as several.
var errLabel = errors.New("Mergepace can't add this label on GitLab: a GitLab label isn't empty and holds no comma")

// AddChangeLabel adds label to merge request number of repoID (a numeric
// project ID) and keeps the ones it has. GitLab makes a label the project
// doesn't have yet. The call is sent once.
func (a *Adapter) AddChangeLabel(ctx context.Context, repoID string, number int, label string) error {
	if !numeric(repoID) || number <= 0 {
		return codehost.ErrNotFound
	}
	if strings.TrimSpace(label) == "" || strings.Contains(label, ",") {
		return errLabel
	}
	err := a.call(ctx, http.MethodPut, "/projects/"+repoID+"/merge_requests/"+strconv.Itoa(number),
		map[string]string{"add_labels": label}, nil)
	if err != nil {
		return fail(err)
	}
	return nil
}
