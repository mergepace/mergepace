package ghapp

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// installRequestPages bounds the pages of pending install requests read:
// at 100 a page, the newest 1,000 requests of every account.
const installRequestPages = 10

// InstallRequest is one pending request to install the app: someone asked
// an owner of Account to accept it (GET /app/installation-requests).
type InstallRequest struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
	Requester struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	} `json:"requester"`
	CreatedAt time.Time `json:"created_at"`
}

// InstallRequests reads the app's pending install requests, as the app,
// every page up to installRequestPages.
func (a *App) InstallRequests(ctx context.Context) ([]InstallRequest, error) {
	var out []InstallRequest
	for page := 1; page <= installRequestPages; page++ {
		var batch []InstallRequest
		if _, err := a.call(ctx, http.MethodGet, fmt.Sprintf("/app/installation-requests?per_page=100&page=%d", page), &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// RequestedBy is the account of the newest request in list that the
// person with GitHub user ID userID made; false when they made none. It
// never looks at anybody else's request.
func RequestedBy(list []InstallRequest, userID int64) (string, bool) {
	var best InstallRequest
	found := false
	for _, r := range list {
		if userID == 0 || r.Requester.ID != userID || r.Account.Login == "" {
			continue
		}
		if !found || r.CreatedAt.After(best.CreatedAt) {
			best, found = r, true
		}
	}
	return best.Account.Login, found
}
