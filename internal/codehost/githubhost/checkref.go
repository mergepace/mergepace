package githubhost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// refAPI is what ReportCheckRef needs beyond API: the check run's ID
// answered and a run updated by its ID (github.Client has them). An API
// without them posts as ReportCheckPrevious does, and tells no ID.
type refAPI interface {
	PutCheckRunID(ctx context.Context, owner, name string, appID int64, run github.CheckRun) (oldStatus, oldConclusion string, id int64, err error)
	CreateCheckRunID(ctx context.Context, owner, name string, run github.CheckRun) (int64, error)
	UpdateCheckRun(ctx context.Context, owner, name string, id int64, run github.CheckRun) error
}

var (
	_ codehost.CheckByRef = (*Adapter)(nil)
	_ refAPI              = (*github.Client)(nil)
)

// ReportCheckRef posts c on sha, updating known's check run when it is one
// this App made (one write, nothing read); when GitHub says that run is
// gone, it looks for the run as ReportCheckPrevious does. The ID it
// answers is "<app ID>:<run ID>", so a run another App made (the App
// changed) is never updated by its ID.
func (a *Adapter) ReportCheckRef(ctx context.Context, repoID, sha string, c codehost.Check, known codehost.CheckRef) (codehost.CheckState, string, error) {
	api, ok := a.api.(refAPI)
	if !ok {
		prev, err := a.ReportCheckPrevious(ctx, repoID, sha, c)
		return prev, "", err
	}
	owner, name, err := a.known(repoID)
	if err != nil {
		return "", "", err
	}
	run := checkRun(sha, c)
	if c.Fresh {
		id, err := api.CreateCheckRunID(ctx, owner, name, run)
		if err != nil {
			return "", "", failCheck(err)
		}
		return "", a.runRef(id), nil
	}
	if id, ok := a.refRun(known.ID); ok {
		err := api.UpdateCheckRun(ctx, owner, name, id, run)
		if err == nil {
			return known.State, known.ID, nil
		}
		var ge *github.Error
		if !errors.As(err, &ge) || ge.Status != http.StatusNotFound {
			return "", "", failCheck(err)
		}
		// Gone (deleted, or a repository made again): look for it once.
	}
	oldStatus, oldConclusion, id, err := api.PutCheckRunID(ctx, owner, name, a.appID, run)
	if err != nil {
		return "", "", failCheck(err)
	}
	return runState(oldStatus, oldConclusion), a.runRef(id), nil
}

// runRef is run id's ID as ReportCheckRef answers it: "" for none.
func (a *Adapter) runRef(id int64) string {
	if id <= 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", a.appID, id)
}

// refRun is the run ID in ref, when ref is one this App made.
func (a *Adapter) refRun(ref string) (int64, bool) {
	app, run, ok := strings.Cut(ref, ":")
	if !ok || app != strconv.FormatInt(a.appID, 10) {
		return 0, false
	}
	id, err := strconv.ParseInt(run, 10, 64)
	return id, err == nil && id > 0
}
