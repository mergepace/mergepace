// Package pipetest is a TLS server for tests that has no network: a
// handler answers over in-memory pipes, so a test can run inside a
// testing/synctest bubble, where time limits, retries and waits use fake
// time (docs/dev/testing-time.md). Make the server inside the bubble.
// It is for tests only.
package pipetest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// cert is a certificate for example.com and 127.0.0.1, made once from an
// httptest server that is shut down at once: only its certificate is used.
var cert = sync.OnceValues(func() (tls.Certificate, *x509.Certificate) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	return srv.TLS.Certificates[0], srv.Certificate()
})

// Server answers over in-memory connections made by DialContext.
type Server struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	pool  *x509.CertPool
}

// New starts a server that answers with h. It is closed when the test ends.
// Call it inside a synctest bubble.
func New(t testing.TB, h http.Handler) *Server {
	t.Helper()
	c, leaf := cert()
	s := &Server{conns: make(chan net.Conn), done: make(chan struct{}), pool: x509.NewCertPool()}
	s.pool.AddCert(leaf)
	srv := &http.Server{Handler: h}
	go srv.Serve(tls.NewListener(s, &tls.Config{Certificates: []tls.Certificate{c}}))
	t.Cleanup(func() {
		srv.Close()
		// Let connections closing together give up their close alerts (their
		// write deadline is a second of fake time) before the bubble ends.
		<-time.After(5 * time.Second)
	})
	return s
}

// RootCAs trusts the server's certificate (for example.com).
func (s *Server) RootCAs() *x509.CertPool { return s.pool }

// Transport is an http.Transport that reaches the server for any URL on
// https://example.com (a test's Client gets it as its round tripper).
func (s *Server) Transport() *http.Transport {
	return &http.Transport{DialContext: s.DialContext, TLSClientConfig: &tls.Config{RootCAs: s.pool}}
}

// Accept hands the server the connections DialContext makes.
func (s *Server) Accept() (net.Conn, error) {
	select {
	case c := <-s.conns:
		return c, nil
	case <-s.done:
		return nil, net.ErrClosed
	}
}

func (s *Server) Close() error { s.once.Do(func() { close(s.done) }); return nil }

func (s *Server) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443} }

// DialContext connects to the server over an in-memory pipe (the address
// is ignored).
func (s *Server) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	c, p := net.Pipe()
	client, server := newBufConn(c), newBufConn(p)
	select {
	case s.conns <- server:
		return client, nil
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	case <-s.done:
		client.Close()
		server.Close()
		return nil, errors.New("server closed")
	}
}

// bufConn is a net.Conn whose writes never wait for the peer to read: a
// net.Pipe write blocks until the other end reads, and two TLS ends closing
// at once would each wait for the other's close alert.
type bufConn struct {
	net.Conn
	q      chan []byte
	done   chan struct{} // closed by Close: the queue is written out, then the pipe closes
	pumped chan struct{} // closed when the writer has stopped
	once   sync.Once
}

func newBufConn(c net.Conn) *bufConn {
	b := &bufConn{Conn: c, q: make(chan []byte, 1024), done: make(chan struct{}), pumped: make(chan struct{})}
	go func() {
		defer func() { b.Conn.Close(); close(b.pumped) }()
		for {
			select {
			case p := <-b.q:
				if _, err := b.Conn.Write(p); err != nil {
					return
				}
			case <-b.done:
				// Write out what is queued, then stop.
				for {
					select {
					case p := <-b.q:
						if _, err := b.Conn.Write(p); err != nil {
							return
						}
					default:
						return
					}
				}
			}
		}
	}()
	return b
}

func (b *bufConn) Write(p []byte) (int, error) {
	select {
	case <-b.done:
		return 0, io.ErrClosedPipe
	default:
	}
	select {
	case b.q <- append([]byte(nil), p...):
		return len(p), nil
	case <-b.done:
		return 0, io.ErrClosedPipe
	}
}

// A write never waits, so a write deadline has nothing to cut short.
func (b *bufConn) SetWriteDeadline(time.Time) error { return nil }
func (b *bufConn) SetDeadline(t time.Time) error    { return b.Conn.SetReadDeadline(t) }

func (b *bufConn) Close() error {
	b.once.Do(func() {
		close(b.done)
		// When the peer is closing too and reads nothing, give up on what is
		// queued after a second (fake time in a bubble).
		b.Conn.SetWriteDeadline(time.Now().Add(time.Second))
	})
	return nil
}
