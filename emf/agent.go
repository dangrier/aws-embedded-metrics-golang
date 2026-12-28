package emf

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"
)

// envAgentEndpoint is where the CloudWatch agent listens, as in
// tcp://127.0.0.1:25888. The official AWS libraries read it too.
const envAgentEndpoint = "AWS_EMF_AGENT_ENDPOINT"

const defaultAgentEndpoint = "tcp://127.0.0.1:25888"

const (
	agentDialTimeout  = time.Second
	agentWriteTimeout = time.Second
	// agentPause is how long writes fail at once after one timed out, so an
	// agent that can't be reached doesn't hold up every Log call.
	agentPause = 10 * time.Second
	// maxDatagramBytes is the most data a UDP datagram holds over IPv4.
	maxDatagramBytes = 65507
)

// AgentWriter sends log lines to the CloudWatch agent over TCP or UDP. Pass
// one to WithWriter to give the address in code. New makes one itself where it
// is the default (see WithAgentWriter). It is safe to use from several
// goroutines at once, so share one between loggers instead of making one for
// each, which would open a connection for each.
//
// It connects on the first write. If the connection breaks, such as when the
// agent restarts, the write that finds out connects again and sends the line
// again. If that fails too, the line is lost and Write returns the error,
// which a Logger passes to its error handler. The next write tries to
// connect again.
//
// Connecting and writing each time out after a second. After a timeout,
// writes fail at once for 10 seconds, so an agent that can't be reached
// doesn't slow down everything that logs. A refused connection, such as when
// no agent is running on this machine, takes no time, so each write tries
// again.
//
// No line is confirmed by the agent. A line written just as the agent stops
// can be lost without an error.
//
// Over UDP, a line must fit in one datagram, which is at most 65,507 bytes,
// and less on some systems (9,216 on macOS by default). CloudWatch accepts
// lines of up to 1 MB. A line that doesn't fit isn't sent, and Write returns
// an error. UDP lines can also be lost on the way without an error. Use TCP
// unless you need UDP.
type AgentWriter struct {
	network, address string

	mu         sync.Mutex
	conn       *agentConn // nil when not connected
	closed     bool
	pauseUntil time.Time // set after a timeout
	pauseErr   error     // the timeout
}

// agentConn is a connection to the agent.
type agentConn struct {
	net.Conn
	// ended is closed once the agent closes a TCP connection. It is nil for
	// UDP, which has no connection to close.
	ended chan struct{}
}

// NewAgentWriter returns a writer for a CloudWatch agent that listens on
// endpoint, such as tcp://127.0.0.1:25888 or udp://127.0.0.1:25888. If
// endpoint is empty, it uses AWS_EMF_AGENT_ENDPOINT, or
// tcp://127.0.0.1:25888 if that isn't set. It returns an error if the
// endpoint isn't valid. It doesn't connect until the first write, so it
// doesn't report whether the agent is running.
func NewAgentWriter(endpoint string) (*AgentWriter, error) {
	if endpoint == "" {
		endpoint = agentEndpoint()
	}
	network, address, err := parseAgentEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	return &AgentWriter{network: network, address: address}, nil
}

// agentEndpoint returns the endpoint from the environment, or the default.
func agentEndpoint() string {
	if endpoint := os.Getenv(envAgentEndpoint); endpoint != "" {
		return endpoint
	}
	return defaultAgentEndpoint
}

func parseAgentEndpoint(endpoint string) (network, address string, err error) {
	invalid := func(why string) (string, string, error) {
		return "", "", fmt.Errorf("%w: CloudWatch agent endpoint %q %s", ErrInvalid, endpoint, why)
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return invalid("must be like " + defaultAgentEndpoint)
	}
	if u.Scheme != "tcp" && u.Scheme != "udp" {
		return invalid("must start with tcp:// or udp://")
	}
	if u.Hostname() == "" {
		return invalid("must have a host")
	}
	if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
		return invalid("must have a port from 1 to 65535")
	}
	return u.Scheme, net.JoinHostPort(u.Hostname(), u.Port()), nil
}

// WithAgentWriter sends lines to the CloudWatch agent. This is the default
// outside Lambda, as in the official AWS libraries, unless
// AWS_EMF_ENVIRONMENT is Local. The option does the same everywhere, and
// replaces an earlier WithWriter. The agent's address is read
// from AWS_EMF_AGENT_ENDPOINT by New, and is tcp://127.0.0.1:25888 if that
// isn't set. If the variable isn't valid, the default is used, and the
// variable is reported to the error handler the first time the logger is
// used.
//
// Loggers with the same endpoint share one AgentWriter, so making a logger
// for each unit of work doesn't open a connection for each. See AgentWriter
// for how it reconnects, and when lines are lost. If the agent isn't
// running, the metrics are lost, so use WithErrorHandler to find out.
//
// Set the log group with WithLogGroup. If both WithAgentWriter and
// WithWriter are used, the last one wins. To give the endpoint in code, pass
// a NewAgentWriter to WithWriter.
func WithAgentWriter() LoggerOption {
	return func(l *Logger) {
		l.out = nil
		l.agent = true
	}
}

// sharedAgentWriters holds the writers New makes, by endpoint.
var sharedAgentWriters sync.Map // string to *AgentWriter

// sharedAgentWriter returns the writer that loggers with the given endpoint
// share. With an error, it returns the writer for the default endpoint.
func sharedAgentWriter(endpoint string) (*AgentWriter, error) {
	if w, ok := sharedAgentWriters.Load(endpoint); ok {
		return w.(*AgentWriter), nil
	}
	w, err := NewAgentWriter(endpoint)
	if err != nil {
		w, _ := sharedAgentWriter(defaultAgentEndpoint)
		return w, err
	}
	shared, _ := sharedAgentWriters.LoadOrStore(endpoint, w)
	return shared.(*AgentWriter), nil
}

// Write sends one log line, which must end with a newline. The agent uses
// the newline to find the end of the line.
//
// Over UDP, the system reports that no agent is listening only after a line
// is sent, so the write after it returns the error. That write's own line is
// sent, so it also returns the line's length.
func (w *AgentWriter) Write(line []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	n, err := w.write(line)
	if err != nil {
		return n, fmt.Errorf("CloudWatch agent at %s://%s: %w", w.network, w.address, err)
	}
	return n, nil
}

// write must be called while holding w.mu.
func (w *AgentWriter) write(line []byte) (int, error) {
	switch {
	case w.closed:
		return 0, net.ErrClosed
	case w.network == "udp" && len(line) > maxDatagramBytes:
		return 0, fmt.Errorf("line is %d bytes, more than the %d a UDP datagram holds, so it was not sent: use TCP for lines this long",
			len(line), maxDatagramBytes)
	case time.Now().Before(w.pauseUntil):
		return 0, fmt.Errorf("not tried again yet after: %w", w.pauseErr)
	}

	// A connection from an earlier write may have broken since, so if it
	// fails, try once more on a new one. A timeout isn't tried again, since
	// that would hold up the caller for longer.
	reused := w.conn != nil && !w.conn.hasEnded()
	n, err := w.send(line)
	if err != nil && reused && !isTimeout(err) {
		earlier := err
		n, err = w.send(line)
		if err == nil && w.network == "udp" {
			// Over UDP, an error means an earlier datagram was refused.
			err = fmt.Errorf("an earlier line was lost: %w", earlier)
		}
	}
	if isTimeout(err) {
		w.pauseUntil, w.pauseErr = time.Now().Add(agentPause), err
	}
	return n, err
}

// send writes line, after connecting if there is no working connection. If
// it fails, the connection is closed, since part of the line may have been
// sent, and the next line would be added to it.
func (w *AgentWriter) send(line []byte) (int, error) {
	if w.conn != nil && w.conn.hasEnded() {
		w.disconnect()
	}
	if w.conn == nil {
		conn, err := net.DialTimeout(w.network, w.address, agentDialTimeout)
		if err != nil {
			return 0, err
		}
		w.conn = newAgentConn(conn)
	}
	err := w.conn.SetWriteDeadline(time.Now().Add(agentWriteTimeout))
	n := 0
	if err == nil {
		n, err = w.conn.Write(line)
	}
	if err != nil {
		w.disconnect()
	}
	return n, err
}

// disconnect must be called while holding w.mu, with a connection.
func (w *AgentWriter) disconnect() {
	_ = w.conn.Close()
	w.conn = nil
}

// newAgentConn wraps a new connection. A write to a TCP connection the agent
// has closed succeeds, and the line is lost, so a goroutine waits for the
// agent to close it. It reads, since that is how the close shows up, and the
// agent never sends anything. It ends when either side closes the connection.
func newAgentConn(conn net.Conn) *agentConn {
	c := &agentConn{Conn: conn}
	if _, ok := conn.(*net.TCPConn); ok {
		c.ended = make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, conn)
			close(c.ended)
			_ = conn.Close() // not kept half open until the next write
		}()
	}
	return c
}

// hasEnded reports whether the agent closed the connection.
func (c *agentConn) hasEnded() bool {
	select {
	case <-c.ended: // blocks if ended is nil
		return true
	default:
		return false
	}
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// Close closes the connection to the agent. Later writes return an error
// that wraps net.ErrClosed. Every line is sent before Write returns, so there
// is nothing to flush, and a program can end without calling Close.
// The returned error is always nil.
func (w *AgentWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.conn != nil {
		w.disconnect()
	}
	return nil
}
