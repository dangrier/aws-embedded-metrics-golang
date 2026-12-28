package emf_test

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dangrier/aws-embedded-metrics-golang/v2/emf"
)

const agentWait = 5 * time.Second

// fakeAgent is a TCP server that stands in for the CloudWatch agent.
type fakeAgent struct {
	listener net.Listener
	lines    chan string
	accepted chan net.Conn
	wg       sync.WaitGroup

	mu    sync.Mutex
	conns []net.Conn
}

// startAgent listens on addr. Use 127.0.0.1:0 for any free port.
func startAgent(t *testing.T, addr string) *fakeAgent {
	t.Helper()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	a := &fakeAgent{listener: listener, lines: make(chan string, 1000), accepted: make(chan net.Conn, 1000)}
	a.wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			a.mu.Lock()
			a.conns = append(a.conns, conn)
			a.mu.Unlock()
			a.accepted <- conn
			a.wg.Go(func() {
				r := bufio.NewReader(conn)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					a.lines <- line
				}
			})
		}
	})
	t.Cleanup(a.stop)
	return a
}

func (a *fakeAgent) addr() string     { return a.listener.Addr().String() }
func (a *fakeAgent) endpoint() string { return "tcp://" + a.addr() }

// stop closes the listener and every connection, as when the agent stops.
func (a *fakeAgent) stop() {
	_ = a.listener.Close()
	a.mu.Lock()
	for _, conn := range a.conns {
		_ = conn.Close()
	}
	a.mu.Unlock()
	a.wg.Wait()
}

// next returns the next line the agent gets.
func (a *fakeAgent) next(t *testing.T) string {
	t.Helper()
	select {
	case line := <-a.lines:
		return line
	case <-time.After(agentWait):
		t.Fatal("the agent got no line")
		return ""
	}
}

func newAgentWriter(t *testing.T, endpoint string) *emf.AgentWriter {
	t.Helper()
	w, err := emf.NewAgentWriter(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func TestAgentWriter(t *testing.T) {
	agent := startAgent(t, "127.0.0.1:0")
	w := newAgentWriter(t, agent.endpoint())
	l := emf.New(emf.WithWriter(w), emf.WithLogGroup("my-logs"), emf.WithErrorHandler(func(err error) { t.Error(err) }))

	for i := range 3 {
		l.Property("i", fmt.Sprint(i)).Metric("Requests", 1).Flush()
		line := agent.next(t)
		assertCompliant(t, []byte(line))
		for _, want := range []string{fmt.Sprintf(`"i":"%d"`, i), `"LogGroupName":"my-logs"`} {
			if !strings.Contains(line, want) {
				t.Errorf("expected %s in line: %s", want, line)
			}
		}
	}
	if n := len(agent.accepted); n != 1 {
		t.Errorf("expected 1 connection, got %d", n)
	}
}

// TestAgentWriterReconnects stops the agent, checks that lines are reported
// as lost, and starts it again on the same port.
func TestAgentWriterReconnects(t *testing.T) {
	agent := startAgent(t, "127.0.0.1:0")
	addr := agent.addr()
	var errs []error
	l := emf.New(emf.WithWriter(newAgentWriter(t, agent.endpoint())), emf.WithErrorHandler(func(err error) {
		errs = append(errs, err)
	}))
	l.Metric("Before", 1).Flush()
	agent.next(t)
	agent.stop()

	// The writer finds out that the agent closed the connection a moment
	// after it does, so the first of these lines may be lost without an error.
	deadline := time.Now().Add(agentWait)
	for len(errs) == 0 && time.Now().Before(deadline) {
		l.Metric("Stopped", 1).Flush()
	}
	if len(errs) == 0 {
		t.Fatal("no error while the agent was stopped")
	}
	if !strings.Contains(errs[0].Error(), "tcp://"+addr) {
		t.Errorf("error doesn't say which agent: %v", errs[0])
	}

	errs = nil
	agent = startAgent(t, addr)
	l.Metric("After", 1).Flush()
	if line := agent.next(t); !strings.Contains(line, `"After":1`) {
		t.Errorf("unexpected line after reconnecting: %s", line)
	}
	if len(errs) > 0 {
		t.Errorf("errors after the agent started again: %v", errs)
	}
}

// TestAgentWriterRestart restarts the agent between two writes. The second
// line must not be written to the old connection, where it would be lost
// without an error.
func TestAgentWriterRestart(t *testing.T) {
	agent := startAgent(t, "127.0.0.1:0")
	addr := agent.addr()
	w := newAgentWriter(t, agent.endpoint())
	for i := range 10 {
		line := fmt.Sprintf("{\"i\":%d}\n", i)
		if _, err := io.WriteString(w, line); err != nil {
			t.Fatal(err)
		}
		if got := agent.next(t); got != line {
			t.Fatalf("got %q, expected %q", got, line)
		}
		agent.stop()
		agent = startAgent(t, addr)
		time.Sleep(20 * time.Millisecond) // for the close to reach the writer
	}
}

// TestAgentWriterTimeout uses an agent that stops reading. The write that
// fills the buffers times out, and later writes fail at once.
func TestAgentWriterTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	w := newAgentWriter(t, "tcp://"+listener.Addr().String())
	line := []byte(strings.Repeat("x", 1<<20) + "\n")
	start := time.Now()
	for range 100 {
		if _, err = w.Write(line); err != nil {
			break
		}
	}
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("expected a timeout, got %v", err)
	}
	if took := time.Since(start); took > agentWait {
		t.Errorf("timed out after %v", took)
	}

	start = time.Now()
	for range 100 {
		if _, err := w.Write(line); !errors.As(err, &netErr) || !strings.Contains(err.Error(), "not tried again yet") {
			t.Fatalf("expected to fail at once with the timeout, got %v", err)
		}
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("100 writes after the timeout took %v", took)
	}
}

func TestAgentWriterClose(t *testing.T) {
	agent := startAgent(t, "127.0.0.1:0")
	for _, connected := range []bool{false, true} {
		w := newAgentWriter(t, agent.endpoint())
		if connected {
			if _, err := io.WriteString(w, "{}\n"); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := w.Close(); err != nil {
				t.Errorf("connected %v: %v", connected, err)
			}
		}
		if _, err := io.WriteString(w, "{}\n"); !errors.Is(err, net.ErrClosed) {
			t.Errorf("connected %v: expected net.ErrClosed, got %v", connected, err)
		}
	}
}

func TestAgentWriterUDP(t *testing.T) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	addr := conn.LocalAddr().String()

	var errs []error
	l := emf.New(emf.WithWriter(newAgentWriter(t, "udp://"+addr)), emf.WithErrorHandler(func(err error) {
		errs = append(errs, err)
	}))

	// A line that doesn't fit in a datagram is reported, and doesn't stop
	// the lines after it.
	l.Property("big", strings.Repeat("x", 65507)).Metric("TooBig", 1).Flush()
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "65507") {
		t.Errorf("expected an error with the limit, got %v", errs)
	}
	errs = nil

	l.Metric("Fits", 1).Flush()
	buf := make([]byte, 65536)
	_ = conn.SetReadDeadline(time.Now().Add(agentWait))
	n, _, err := conn.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	assertCompliant(t, buf[:n])
	if !strings.Contains(string(buf[:n]), `"Fits":1`) {
		t.Errorf("unexpected datagram: %s", buf[:n])
	}
	if len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
}

// TestAgentWriterUDPRefused checks that a missing agent is reported over
// UDP too, and that lines arrive once there is one.
func TestAgentWriterUDPRefused(t *testing.T) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := conn.LocalAddr().String()
	_ = conn.Close()

	w := newAgentWriter(t, "udp://"+addr)
	deadline := time.Now().Add(agentWait)
	for err == nil && time.Now().Before(deadline) {
		_, err = io.WriteString(w, "{}\n")
		time.Sleep(time.Millisecond)
	}
	if err == nil {
		t.Skip("this system doesn't report refused datagrams")
	}
	if !strings.Contains(err.Error(), "an earlier line was lost") {
		t.Errorf("unexpected error: %v", err)
	}

	conn, err = net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(w, "{\"after\":1}\n") // may report the line before it
	buf := make([]byte, 100)
	_ = conn.SetReadDeadline(time.Now().Add(agentWait))
	n, _, err := conn.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(buf[:n]); got != "{\"after\":1}\n" {
		t.Errorf("got %q", got)
	}
}

func TestNewAgentWriterEndpoint(t *testing.T) {
	for _, endpoint := range []string{
		"127.0.0.1:25888", "localhost", "http://127.0.0.1:25888", "tcp://", "tcp://127.0.0.1",
		"tcp://:25888", "tcp://127.0.0.1:0", "tcp://127.0.0.1:65536", "tcp://127.0.0.1:port", "tcp://%zz:1",
	} {
		if w, err := emf.NewAgentWriter(endpoint); !errors.Is(err, emf.ErrInvalid) || w != nil {
			t.Errorf("%q: expected ErrInvalid, got %v, %v", endpoint, w, err)
		}
		t.Setenv("AWS_EMF_AGENT_ENDPOINT", endpoint)
		if _, err := emf.NewAgentWriter(""); !errors.Is(err, emf.ErrInvalid) {
			t.Errorf("%q in the environment: expected ErrInvalid, got %v", endpoint, err)
		}
	}
	for _, endpoint := range []string{"tcp://127.0.0.1:25888", "udp://agent:1", "TCP://[::1]:65535", "tcp://127.0.0.1:25888/"} {
		if _, err := emf.NewAgentWriter(endpoint); err != nil {
			t.Errorf("%q: %v", endpoint, err)
		}
	}
}

// TestWithAgentWriter checks that loggers share a connection to the agent in
// AWS_EMF_AGENT_ENDPOINT, and that lines from several goroutines arrive
// whole.
func TestWithAgentWriter(t *testing.T) {
	agent := startAgent(t, "127.0.0.1:0")
	t.Setenv("AWS_EMF_AGENT_ENDPOINT", agent.endpoint())

	const loggers = 50
	var wg sync.WaitGroup
	for i := range loggers {
		wg.Go(func() {
			emf.New(emf.WithAgentWriter(), emf.WithErrorHandler(func(err error) { t.Error(err) })).
				Property("i", fmt.Sprint(i)).Metric("Requests", 1).Log()
		})
	}
	wg.Wait()

	seen := map[string]bool{}
	for range loggers {
		line := agent.next(t)
		assertCompliant(t, []byte(line))
		seen[line] = true
	}
	if len(seen) != loggers {
		t.Errorf("expected %d different lines, got %d", loggers, len(seen))
	}
	if n := len(agent.accepted); n != 1 {
		t.Errorf("expected 1 connection, got %d", n)
	}
}

// TestWithAgentWriterOrder checks that the last writer option wins.
func TestWithAgentWriterOrder(t *testing.T) {
	agent := startAgent(t, "127.0.0.1:0")
	t.Setenv("AWS_EMF_AGENT_ENDPOINT", agent.endpoint())

	var buf strings.Builder
	emf.New(emf.WithAgentWriter(), emf.WithWriter(&buf)).Metric("Writer", 1).Log()
	if !strings.Contains(buf.String(), `"Writer":1`) {
		t.Errorf("expected the line in the writer, got %q", buf.String())
	}
	buf.Reset()
	emf.New(emf.WithWriter(&buf), emf.WithAgentWriter()).Metric("Agent", 1).Log()
	if line := agent.next(t); !strings.Contains(line, `"Agent":1`) || buf.Len() > 0 {
		t.Errorf("expected the line in the agent, got %q, and %q in the writer", line, buf.String())
	}
}
