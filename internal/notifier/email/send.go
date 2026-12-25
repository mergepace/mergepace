package email

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
	"unicode"

	"github.com/mergepace/mergepace/internal/notifier"
)

// build writes the message: headers, a blank line, the body, with CRLF
// line ends. The subject and body are checked first: no line break in the
// subject (header injection), no control characters, bounded size.
func (n *Notifier) build(rcpt string, m notifier.Message) ([]byte, error) {
	subj := strings.TrimSpace(m.Subject)
	if subj == "" || len(subj) > maxSubject || strings.IndexFunc(subj, unicode.IsControl) >= 0 {
		return nil, errors.New("the message's subject must be one short line with no line breaks")
	}
	if len(m.Body) > maxBody || strings.ContainsRune(m.Body, 0) {
		return nil, errors.New("the message's body is too long or holds an invisible character")
	}
	id := make([]byte, 12)
	rand.Read(id)
	domain := n.from[strings.LastIndex(n.from, "@")+1:]
	body := strings.ReplaceAll(strings.ReplaceAll(m.Body, "\r\n", "\n"), "\r", "\n")
	body = strings.ReplaceAll(strings.TrimRight(body, "\n"), "\n", "\r\n") + "\r\n"
	h := []string{
		"From: " + n.from,
		"To: " + rcpt,
		"Subject: " + mime.QEncoding.Encode("utf-8", subj),
		"Date: " + n.now().UTC().Format(time.RFC1123Z),
		"Message-ID: <" + hex.EncodeToString(id) + "@" + domain + ">",
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=utf-8",
		"Content-Transfer-Encoding: 8bit",
		"Auto-Submitted: auto-generated",
	}
	return []byte(strings.Join(h, "\r\n") + "\r\n\r\n" + body), nil
}

// deliver makes one connection and sends msg. It returns the failure for
// Health (plain words, "" on success) and the error for the caller; both
// are made here from fixed words and an SMTP status code, never from the
// library's or the server's text, which can quote the address or the
// sign-in.
func (n *Notifier) deliver(ctx context.Context, rcpt string, msg []byte) (reason string, err error) {
	fail := func(what string, cause error) (string, error) {
		var te *textproto.Error
		if errors.As(cause, &te) {
			what = fmt.Sprintf("%s (the server answered %d)", what, te.Code)
		}
		return what, errors.New("the mail server " + what + ": check " + EnvURL + " and the server, then try again")
	}
	limit := n.Timeout
	if limit <= 0 {
		limit = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	dial := n.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, err := dial(ctx, "tcp", net.JoinHostPort(n.host, n.port))
	if err != nil {
		return fail("couldn't be reached", nil)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	// A context that ends early closes the connection, which ends any wait.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	c, err := smtp.NewClient(conn, n.host)
	if err != nil {
		return fail("didn't greet us", err)
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); !ok {
		// Never send in the clear.
		return fail("doesn't offer STARTTLS, so nothing was sent", nil)
	}
	cfg := &tls.Config{}
	if n.TLS != nil {
		cfg = n.TLS.Clone()
	}
	cfg.ServerName = n.host
	if cfg.MinVersion == 0 {
		cfg.MinVersion = tls.VersionTLS12
	}
	if err := c.StartTLS(cfg); err != nil {
		return fail("couldn't start an encrypted connection, so nothing was sent", err)
	}
	if n.user != "" || n.password != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return fail("doesn't accept a sign-in", nil)
		}
		if err := c.Auth(smtp.PlainAuth("", n.user, n.password, n.host)); err != nil {
			return fail("refused the user name or password", err)
		}
	}
	if err := c.Mail(n.from); err != nil {
		return fail("refused the From address", err)
	}
	if err := c.Rcpt(rcpt); err != nil {
		what, cerr := fail("refused the recipient", err)
		var te *textproto.Error
		if errors.As(err, &te) && te.Code >= 500 && te.Code < 560 {
			// The server answered and said no to this one address: that
			// says nothing about the server, so it isn't marked as not
			// answering and the next emails still go out.
			return "", cerr
		}
		return what, cerr
	}
	w, err := c.Data()
	if err != nil {
		return fail("wouldn't take the message", err)
	}
	if _, err := w.Write(msg); err != nil {
		return fail("stopped while taking the message", err)
	}
	if err := w.Close(); err != nil {
		return fail("didn't accept the message", err)
	}
	c.Quit()
	return "", nil
}
