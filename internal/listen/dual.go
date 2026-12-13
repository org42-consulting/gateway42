// Package listen serves HTTPS and plain HTTP on the same port.
//
// The first byte a client sends tells the two apart: a TLS connection opens
// with a handshake record, content type 22 (0x16), and no HTTP request
// starts with that byte — a method name is printable ASCII. So one port
// answers both https://box:7000 and http://box:7000, and nobody has to know
// which port means what.
package listen

import (
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"
)

// tlsHandshake is the TLS record type that opens every TLS connection.
const tlsHandshake = 0x16

// SniffTimeout bounds how long a connection may stay silent before its
// first byte: the classification runs off the accept loop, so a silent
// client costs one goroutine for this long, never a stalled listener.
const SniffTimeout = 10 * time.Second

// Dual wraps inner so that Accept returns *tls.Conn for TLS clients and a
// plain net.Conn for everyone else. net/http recognises the *tls.Conn,
// runs the handshake and sets Request.TLS, so handlers can tell the two
// apart exactly as they would with separate listeners.
func Dual(inner net.Listener, cfg *tls.Config) net.Listener {
	d := &dual{
		Listener: inner,
		cfg:      cfg,
		conns:    make(chan net.Conn),
		failed:   make(chan struct{}),
		done:     make(chan struct{}),
	}
	go d.acceptLoop()
	return d
}

type dual struct {
	net.Listener
	cfg *tls.Config

	conns  chan net.Conn
	failed chan struct{} // closed when the inner listener fails for good
	err    error         // set before failed is closed
	done   chan struct{} // closed by Close
	once   sync.Once
}

func (d *dual) Accept() (net.Conn, error) {
	select {
	case c := <-d.conns:
		return c, nil
	case <-d.failed:
		return nil, d.err
	case <-d.done:
		return nil, net.ErrClosed
	}
}

func (d *dual) Close() error {
	d.once.Do(func() { close(d.done) })
	return d.Listener.Close()
}

func (d *dual) acceptLoop() {
	backoff := 5 * time.Millisecond
	for {
		c, err := d.Listener.Accept()
		if err != nil {
			select {
			case <-d.done:
				return
			default:
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				// Out of file descriptors and the like: back off as
				// net/http's own accept loop does, and keep going.
				time.Sleep(backoff)
				if backoff *= 2; backoff > time.Second {
					backoff = time.Second
				}
				continue
			}
			d.err = err
			close(d.failed)
			return
		}
		backoff = 5 * time.Millisecond
		go d.classify(c)
	}
}

func (d *dual) classify(c net.Conn) {
	var first [1]byte
	_ = c.SetReadDeadline(time.Now().Add(SniffTimeout))
	if _, err := c.Read(first[:]); err != nil {
		c.Close() // a port scan or a client that never spoke
		return
	}
	_ = c.SetReadDeadline(time.Time{})

	var out net.Conn = &prefixConn{Conn: c, prefix: first[:]}
	if first[0] == tlsHandshake {
		out = tls.Server(out, d.cfg)
	}
	select {
	case d.conns <- out:
	case <-d.done:
		out.Close()
	}
}

// prefixConn gives back the byte classify read before the rest of the
// stream.
type prefixConn struct {
	net.Conn
	prefix []byte
}

func (p *prefixConn) Read(b []byte) (int, error) {
	if len(p.prefix) > 0 {
		n := copy(b, p.prefix)
		p.prefix = p.prefix[n:]
		return n, nil
	}
	return p.Conn.Read(b)
}

// LogPlain is a small helper for the startup log line.
func LogPlain(addr string, tlsOn bool) {
	if tlsOn {
		slog.Info("Gateway42 listening (HTTPS and HTTP on one port)", "addr", addr)
		return
	}
	slog.Info("Gateway42 listening (HTTP only, GW42_TLS=off)", "addr", addr)
}
