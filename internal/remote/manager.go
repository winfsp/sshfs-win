// Package remote manages the SSH/SFTP connection: connecting, detecting a
// dead connection (keepalive, reply timeout) and reconnecting.
package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Options configures a Manager.
type Options struct {
	Reconnect           bool
	ReconnectDelay      time.Duration
	ReplyTimeout        time.Duration
	ServerAliveInterval time.Duration
	ServerAliveCountMax int
	ConnectTimeout      time.Duration
	MaxPacket           int // from max_read / max_write; 0 = default
	Logf                func(string, ...any)
}

// DialFunc establishes an SSH connection; wrap must be applied to the
// underlying network connection.
type DialFunc func(ctx context.Context, wrap func(net.Conn) net.Conn) (*ssh.Client, error)

// ErrDisconnected is returned when there is no usable connection.
var ErrDisconnected = errors.New("not connected to the server")

// conn is one connection generation.
type conn struct {
	gen      uint64
	ssh      *ssh.Client
	sftp     *sftp.Client
	raw      net.Conn
	lastRead atomic.Int64
	done     chan struct{}
	once     sync.Once
}

func (c *conn) dead() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// Manager owns the connection to the server.
type Manager struct {
	dial DialFunc
	o    Options

	// cancelled by Close, so that it also ends a connection attempt
	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex // held while connecting
	lastFail time.Time  // guarded by mu
	everUp   atomic.Bool

	cur    atomic.Pointer[conn]
	gen    atomic.Uint64
	closed atomic.Bool

	pending      atomic.Int64
	pendingSince atomic.Int64 // UnixNano of the last 0 -> 1 transition

	cbMu    sync.Mutex
	onFirst func(error)
	onLost  func()
	first   sync.Once
}

// NewManager creates a Manager. It does not connect.
func NewManager(dial DialFunc, o Options) *Manager {
	if o.ServerAliveCountMax <= 0 {
		o.ServerAliveCountMax = 3
	}
	m := &Manager{dial: dial, o: o}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return m
}

func (m *Manager) logf(format string, a ...any) {
	if m.o.Logf != nil {
		m.o.Logf(format, a...)
	}
}

// OnFirstConnect registers f, called once when the first connection attempt
// ends, successful or not.
func (m *Manager) OnFirstConnect(f func(err error)) {
	m.cbMu.Lock()
	m.onFirst = f
	m.cbMu.Unlock()
}

// OnLost registers f, called when the connection is lost and Reconnect is
// off.
func (m *Manager) OnLost(f func()) {
	m.cbMu.Lock()
	m.onLost = f
	m.cbMu.Unlock()
}

// Gen returns the current connection generation.
func (m *Manager) Gen() uint64 { return m.gen.Load() }

// EverConnected reports whether there has been a connection yet.
func (m *Manager) EverConnected() bool { return m.everUp.Load() }

// Connect establishes the first connection.
func (m *Manager) Connect() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.cur.Load(); c != nil && !c.dead() {
		return nil
	}
	_, err := m.connectLocked()
	return err
}

// Do runs fn with the current SFTP client, connecting or reconnecting first
// when needed. When fn's error means that the connection is gone, the
// connection is discarded and the error wraps ErrDisconnected.
func (m *Manager) Do(fn func(c *sftp.Client, gen uint64) error) error {
	c, err := m.get()
	if err != nil {
		return err
	}
	if m.pending.Add(1) == 1 {
		m.pendingSince.Store(time.Now().UnixNano())
	}
	err = fn(c.sftp, c.gen)
	m.pending.Add(-1)
	if err != nil && (c.dead() || isConnLost(err)) {
		m.invalidate(c, err)
		return fmt.Errorf("%w: %v", ErrDisconnected, err)
	}
	return err
}

// Close drops the connection for good. Waiting operations, including those
// that wait for a connection attempt, return errors.
func (m *Manager) Close() {
	m.closed.Store(true)
	m.cancel()
	if c := m.cur.Load(); c != nil {
		m.invalidate(c, nil)
	}
}

func isConnLost(err error) bool {
	if errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, sftp.ErrSSHFxNoConnection) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne)
}

func (m *Manager) get() (*conn, error) {
	if m.closed.Load() {
		return nil, ErrDisconnected
	}
	if c := m.cur.Load(); c != nil && !c.dead() {
		return c, nil
	}
	if !m.o.Reconnect && m.everUp.Load() {
		return nil, ErrDisconnected
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed.Load() {
		return nil, ErrDisconnected
	}
	if c := m.cur.Load(); c != nil && !c.dead() {
		return c, nil
	}
	if !m.o.Reconnect && m.everUp.Load() {
		return nil, ErrDisconnected
	}
	if m.o.ReconnectDelay > 0 && !m.lastFail.IsZero() && time.Since(m.lastFail) < m.o.ReconnectDelay {
		return nil, ErrDisconnected
	}
	c, err := m.connectLocked()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDisconnected, err)
	}
	return c, nil
}

// connectLocked dials and starts SFTP. m.mu must be held.
func (m *Manager) connectLocked() (*conn, error) {
	c, err := m.connect()
	if err != nil {
		m.lastFail = time.Now()
		m.logf("connection failed: %v", err)
	} else {
		m.lastFail = time.Time{}
	}
	m.first.Do(func() {
		m.cbMu.Lock()
		f := m.onFirst
		m.cbMu.Unlock()
		if f != nil {
			f(err)
		}
	})
	return c, err
}

func (m *Manager) connect() (*conn, error) {
	ctx := m.ctx
	if m.o.ConnectTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.o.ConnectTimeout)
		defer cancel()
	}

	c := &conn{done: make(chan struct{})}
	wrap := func(nc net.Conn) net.Conn {
		w := newWatchConn(nc, &c.lastRead)
		c.raw = w
		return w
	}
	client, err := m.dial(ctx, wrap)
	if err != nil {
		return nil, err
	}
	c.ssh = client

	// the SFTP handshake is covered by ConnectTimeout as well
	stop := context.AfterFunc(ctx, func() {
		if c.raw != nil {
			c.raw.Close()
		}
		client.Close()
	})
	var sopts []sftp.ClientOption
	if m.o.MaxPacket > 0 {
		sopts = append(sopts, sftp.MaxPacketUnchecked(m.o.MaxPacket))
	}
	sc, err := sftp.NewClient(client, sopts...)
	if !stop() {
		if err == nil {
			sc.Close()
		}
		client.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("SFTP session: %w", ctx.Err())
		}
		return nil, fmt.Errorf("SFTP session: %w", err)
	}
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("SFTP session: %w", err)
	}
	c.sftp = sc
	c.gen = m.gen.Add(1)
	m.cur.Store(c)
	m.everUp.Store(true)
	if m.closed.Load() { // Close may have missed this connection
		m.invalidate(c, nil)
		return nil, ErrDisconnected
	}
	m.logf("connected (generation %d)", c.gen)

	go func() {
		err := sc.Wait()
		m.invalidate(c, err)
	}()
	if m.o.ServerAliveInterval > 0 {
		go m.keepalive(c)
	}
	if m.o.ReplyTimeout > 0 {
		go m.watchdog(c)
	}
	return c, nil
}

// invalidate tears connection c down. Waiting SFTP calls return errors.
func (m *Manager) invalidate(c *conn, cause error) {
	c.once.Do(func() {
		close(c.done)
		// Close the network connection first: sftp.Client.Close waits for
		// its receive loop, which only ends once the transport is gone.
		// With a server that stopped responding that would hang forever.
		if c.raw != nil {
			c.raw.Close()
		}
		c.ssh.Close()
		if c.sftp != nil {
			go c.sftp.Close()
		}
		m.cur.CompareAndSwap(c, nil)
		if m.closed.Load() {
			return
		}
		if cause != nil {
			m.logf("connection lost (generation %d): %v", c.gen, cause)
		} else {
			m.logf("connection lost (generation %d)", c.gen)
		}
		if !m.o.Reconnect {
			m.cbMu.Lock()
			f := m.onLost
			m.cbMu.Unlock()
			if f != nil {
				go f()
			}
		}
	})
}

// keepalive sends keepalive@openssh.com every ServerAliveInterval, with at
// most one outstanding. It closes the connection when nothing at all has
// been received for ServerAliveInterval * ServerAliveCountMax and a
// keepalive has gone unanswered for at least min(interval, 5s).
func (m *Manager) keepalive(c *conn) {
	interval := m.o.ServerAliveInterval
	limit := interval * time.Duration(m.o.ServerAliveCountMax)
	grace := min(interval, 5*time.Second)
	check := min(time.Second, interval)

	var sentAt atomic.Int64 // UnixNano of the outstanding keepalive; 0 = none
	send := func() {
		if !sentAt.CompareAndSwap(0, time.Now().UnixNano()) {
			return
		}
		go func() {
			_, _, err := c.ssh.SendRequest("keepalive@openssh.com", true, nil)
			if err == nil {
				sentAt.Store(0)
			}
		}()
	}

	tick := time.NewTicker(check)
	defer tick.Stop()
	nextSend := time.Now().Add(interval)
	for {
		select {
		case <-c.done:
			return
		case now := <-tick.C:
			if !now.Before(nextSend) {
				send()
				nextSend = now.Add(interval)
			}
			idle := now.Sub(time.Unix(0, c.lastRead.Load()))
			s := sentAt.Load()
			if s != 0 && idle >= limit && now.Sub(time.Unix(0, s)) >= grace {
				m.logf("no reply to keepalive for %v, dropping the connection", idle.Round(time.Second))
				m.invalidate(c, errors.New("server not responding to keepalive"))
				return
			}
		}
	}
}

// watchdog drops the connection when requests have been pending for
// ReplyTimeout without any data arriving.
func (m *Manager) watchdog(c *conn) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-c.done:
			return
		case now := <-tick.C:
			if m.pending.Load() <= 0 {
				continue
			}
			since := max(c.lastRead.Load(), m.pendingSince.Load())
			if now.Sub(time.Unix(0, since)) >= m.o.ReplyTimeout {
				m.logf("no reply from server for %v, dropping the connection", m.o.ReplyTimeout)
				m.invalidate(c, errors.New("reply timeout"))
				return
			}
		}
	}
}
