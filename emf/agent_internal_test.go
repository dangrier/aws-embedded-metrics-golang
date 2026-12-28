package emf

import (
	"errors"
	"strings"
	"testing"
)

// TestWithAgentWriterEndpoint checks which writer New picks, without
// connecting to it.
func TestWithAgentWriterEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, env, network, address string
		invalid                     bool
	}{
		{name: "default", network: "tcp", address: "127.0.0.1:25888"},
		{name: "udp", env: "udp://10.0.0.1:1234", network: "udp", address: "10.0.0.1:1234"},
		{name: "invalid", env: "10.0.0.1:1234", network: "tcp", address: "127.0.0.1:25888", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AWS_EMF_AGENT_ENDPOINT", tc.env)
			var errs []error
			opts := []LoggerOption{WithAgentWriter(), WithErrorHandler(func(err error) { errs = append(errs, err) })}
			l := New(opts...)
			w, ok := l.out.(*AgentWriter)
			if !ok {
				t.Fatalf("writer is %T", l.out)
			}
			if w.network != tc.network || w.address != tc.address {
				t.Errorf("endpoint is %s %s, expected %s %s", w.network, w.address, tc.network, tc.address)
			}
			if New(opts...).out != l.out {
				t.Error("loggers don't share a writer")
			}

			if len(errs) > 0 {
				t.Errorf("reported before the logger was used: %v", errs)
			}
			l.Metric("Requests", 1)
			if !tc.invalid {
				if len(errs) > 0 {
					t.Errorf("unexpected errors: %v", errs)
				}
				return
			}
			if len(errs) != 1 || !errors.Is(errs[0], ErrInvalid) || !strings.Contains(errs[0].Error(), tc.env) {
				t.Errorf("expected an error about the endpoint, got %v", errs)
			}
		})
	}
}
