package email

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
)

// One refused address is that address's failure only: the server answered,
// so it isn't marked as not answering and the next email still goes out.
func TestRefusedRecipientLeavesServerWorking(t *testing.T) {
	t.Parallel()
	s := newFake(t)
	s.RefuseRcpt = []string{"wrong@example.com"}
	n, _ := notifierFor(t, s, "smtp://user:pw-fake@127.0.0.1:PORT")
	trust(n, s)
	n.Health = &integration.Health{}
	for range 5 {
		if err := n.Send(context.Background(), "wrong@example.com", msg); err == nil {
			t.Fatal("a refused address was sent")
		}
	}
	if st := n.Health.Get(Name, n.target()); st.State == integration.Unavailable {
		t.Fatalf("the mail server was marked not answering after refused addresses: %+v", st)
	}
	if err := n.Send(context.Background(), "right@example.com", msg); err != nil {
		t.Fatalf("the next email didn't go out: %v", err)
	}
	if msgs, _, _ := s.Seen(); len(msgs) != 1 {
		t.Errorf("%d messages sent, want 1", len(msgs))
	}
}
