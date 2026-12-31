package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// Deleting an account deletes the company groups kept with it (#1639);
// another person's stay.
func TestDeleteAccountDeletesKeptGroups(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	c := companySignIn(t, companySealer(t), o.ID, "p-fab", "https://login.example.com", "t1")
	if _, err := db.SaveCompanySignIn(ctx, c); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2100, 1, 1, 9, 0, 0, 0, time.UTC)
	accounts := map[int64]int64{}
	for _, uid := range []int64{801, 802} {
		sess := fmt.Sprint("s-", uid)
		identity := codeHostAndCompany(t, db, sess, uid, c.Provider, sess)
		accounts[uid] = accountOf(t, db, identity)
		if err := db.SaveSessionSignIn(ctx, sess, identity, access.SignIn{Provider: c.Provider, Org: access.Org(o.ID, o.Name), Tenant: "t1", At: at, Groups: []string{"g-team"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DeleteAccount(ctx, Account{ID: 801, Login: "user801"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := keptGroups(t, db, accounts[801], o.ID); ok {
		t.Error("the deleted account's groups are kept")
	}
	if _, ok := keptGroups(t, db, accounts[802], o.ID); !ok {
		t.Error("another person's groups went too")
	}
}
