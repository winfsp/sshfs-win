package remote

import (
	"net"
	"sync/atomic"
	"time"
)

// watchConn records the time at which data was last received.
type watchConn struct {
	net.Conn
	last *atomic.Int64 // UnixNano
}

func newWatchConn(c net.Conn, last *atomic.Int64) *watchConn {
	last.Store(time.Now().UnixNano())
	return &watchConn{Conn: c, last: last}
}

func (w *watchConn) Read(b []byte) (int, error) {
	n, err := w.Conn.Read(b)
	if n > 0 {
		w.last.Store(time.Now().UnixNano())
	}
	return n, err
}
