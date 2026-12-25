// Package emailtest is a mail server in the test's own process, for tests
// of the email notifier and of what sends through it: it speaks enough
// SMTP (STARTTLS, AUTH PLAIN, one message per DATA) and sends no real mail.
package emailtest

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"net"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Server is a fake mail server. Make one with New.
type Server struct {
	// Password is the one AUTH PLAIN accepts.
	Password string
	// NoStartTLS: it doesn't offer STARTTLS.
	NoStartTLS bool
	// RefuseRcpt are recipient addresses it answers 550 to; set before Start.
	RefuseRcpt []string

	tls       *tls.Config
	mu        sync.Mutex
	messages  []string // each DATA, as received
	rcpts     []string // each RCPT TO address, in order
	conns     int
	clearText strings.Builder // everything read before STARTTLS
}

// New makes a fake whose certificate is for 127.0.0.1; RootCAs trusts it.
func New(t testing.TB) *Server {
	t.Helper()
	ts := httptest.NewTLSServer(nil) // only for its certificate
	t.Cleanup(ts.Close)
	return &Server{tls: &tls.Config{Certificates: ts.TLS.Certificates}, Password: "pw-fake"}
}

// Start listens on a loopback port until the test ends and returns the
// port.
func (s *Server) Start(t testing.TB) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); s.Serve(c) }()
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

// RootCAs trusts the certificate the fake presents.
func (s *Server) RootCAs() *x509.CertPool {
	pool := x509.NewCertPool()
	leaf, _ := x509.ParseCertificate(s.tls.Certificates[0].Certificate[0])
	pool.AddCert(leaf)
	return pool
}

// Seen is what the fake got so far: each message's DATA, how many
// connections were made, and everything read before STARTTLS.
func (s *Server) Seen() (messages []string, conns int, clearText string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.messages...), s.conns, s.clearText.String()
}

// Recipients are the RCPT TO addresses so far, in order.
func (s *Server) Recipients() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.rcpts...)
}

// Serve speaks SMTP on c until the client quits or c ends (Start calls
// it for each connection; a test with its own listener can too).
func (s *Server) Serve(c net.Conn) {
	s.mu.Lock()
	s.conns++
	s.mu.Unlock()
	var rw *bufio.ReadWriter
	secure := false
	conn := c
	mk := func() { rw = bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn)) }
	mk()
	say := func(l string) { rw.WriteString(l + "\r\n"); rw.Flush() }
	say("220 fake ESMTP")
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if !secure {
			s.mu.Lock()
			s.clearText.WriteString(line + "\n")
			s.mu.Unlock()
		}
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			if !s.NoStartTLS && !secure {
				say("250-fake\r\n250 STARTTLS")
			} else {
				say("250-fake\r\n250 AUTH PLAIN")
			}
		case up == "STARTTLS":
			say("220 go ahead")
			conn = tls.Server(c, s.tls)
			secure = true
			mk()
		case strings.HasPrefix(up, "AUTH PLAIN"):
			b, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(line[len("AUTH PLAIN"):]))
			if strings.HasSuffix(string(b), "\x00"+s.Password) {
				say("235 ok")
			} else {
				say("535 bad credentials")
			}
		case strings.HasPrefix(up, "RCPT"):
			_, to, _ := strings.Cut(line, ":")
			s.mu.Lock()
			s.rcpts = append(s.rcpts, strings.Trim(strings.TrimSpace(to), "<>"))
			s.mu.Unlock()
			if slices.Contains(s.RefuseRcpt, strings.Trim(strings.TrimSpace(to), "<>")) {
				say("550 no such mailbox")
				break
			}
			say("250 ok")
		case strings.HasPrefix(up, "MAIL"):
			say("250 ok")
		case up == "DATA":
			say("354 go")
			var sb strings.Builder
			for {
				l, err := rw.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				sb.WriteString(l)
			}
			s.mu.Lock()
			s.messages = append(s.messages, sb.String())
			s.mu.Unlock()
			say("250 queued")
		case up == "QUIT":
			say("221 bye")
			return
		default:
			say("500 what")
		}
	}
}
