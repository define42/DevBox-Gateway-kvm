package gateway

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// rdpProxyError records the first observed I/O error, not necessarily the peer
// that initiated disconnection. Cancellation and simultaneous failures can also
// terminate a relay. Never include the wrapped error's text in diagnostics.
type rdpProxyError struct {
	operation string
	err       error
}

func (e *rdpProxyError) Error() string { return "RDP session relay ended" }

func (e *rdpProxyError) Unwrap() error { return e.err }

const rdpProxyIdleTimeout = 5 * time.Minute

// Both copy loops update the same idle deadline. Apply it to each socket
// lazily when its previous deadline expires, avoiding timer resets per packet.
type proxyIdle struct {
	mu       sync.Mutex
	deadline time.Time
}

func (idle *proxyIdle) touch() {
	idle.mu.Lock()
	idle.deadline = time.Now().Add(rdpProxyIdleTimeout)
	idle.mu.Unlock()
}

func (idle *proxyIdle) expires() time.Time {
	idle.mu.Lock()
	defer idle.mu.Unlock()

	return idle.deadline
}

type proxyConn struct {
	net.Conn
	idle           *proxyIdle
	readDeadline   time.Time // Only the reader for this socket accesses this field.
	readOperation  string
	writeOperation string
	observe        func(string, error)
}

func (c *proxyConn) Read(b []byte) (int, error) {
	for {
		n, err := c.Conn.Read(b)
		if n > 0 {
			c.idle.touch()
		}
		if err == nil {
			return n, nil
		}
		if n == 0 && errors.Is(err, os.ErrDeadlineExceeded) && !time.Now().Before(c.readDeadline) {
			// The other direction may have remained active during this read.
			if next := c.idle.expires(); time.Until(next) > 0 && c.SetReadDeadline(next) == nil {
				c.readDeadline = next

				continue
			}
		}
		c.observe(c.readOperation, err)

		return n, err
	}
}

func (c *proxyConn) Write(b []byte) (int, error) {
	_ = c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	n, err := c.Conn.Write(b)
	if err == nil && n >= 0 && n < len(b) {
		// io.Copy would otherwise synthesize this after losing the endpoint.
		err = io.ErrShortWrite
	}
	if err != nil {
		c.observe(c.writeOperation, err)
	}

	return n, err
}

func proxyRDP(front, backend *tls.Conn) error {
	return proxyRDPConnections(front, backend, func() {
		// Close raw sockets: TLS Close can block sending close_notify while the
		// other copy is waiting for a peer that has already stopped responding.
		_ = front.NetConn().Close()
		_ = backend.NetConn().Close()
	})
}

func proxyRDPConnections(front, backend net.Conn, closeConnections func()) error {
	var first, closing sync.Once
	var firstError error
	observe := func(operation string, err error) {
		first.Do(func() {
			firstError = &rdpProxyError{operation: operation, err: err}
		})
	}
	idle := &proxyIdle{deadline: time.Now().Add(rdpProxyIdleTimeout)}
	frontProxy := proxyConn{
		Conn: front, idle: idle, readOperation: "front_read", writeOperation: "front_write", observe: observe,
	}
	backendProxy := proxyConn{
		Conn: backend, idle: idle, readOperation: "backend_read", writeOperation: "backend_write", observe: observe,
	}
	// Record errors in Read/Write before io.Copy swallows EOF or cleanup creates
	// secondary errors. Do not close on observation: a Read may return data and
	// EOF together, and io.Copy must still forward those final bytes.
	copyTo := func(dst, src proxyConn) {
		src.readDeadline = idle.expires()
		_ = src.SetReadDeadline(src.readDeadline)
		if _, err := io.Copy(&dst, &src); err != nil {
			// Read/Write normally recorded the error already. This also covers
			// errors io.Copy synthesizes for invalid Writer return counts.
			observe(dst.writeOperation, err)
		}
		closing.Do(closeConnections)
	}
	var copies sync.WaitGroup
	copies.Go(func() { copyTo(backendProxy, frontProxy) })
	copyTo(frontProxy, backendProxy)
	copies.Wait()

	return firstError
}
