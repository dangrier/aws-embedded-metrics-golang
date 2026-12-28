package emf_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dangrier/aws-embedded-metrics-golang/emf"
)

func TestLoggerFromContext(t *testing.T) {
	type otherKey struct{}
	first, second := emf.New(), emf.New()
	parent := emf.ContextWithLogger(t.Context(), first)

	tcs := []struct {
		name string
		ctx  context.Context
		want *emf.Logger
	}{
		{name: "stored", ctx: parent, want: first},
		{name: "from a derived context", ctx: context.WithValue(parent, otherKey{}, "x"), want: first},
		{name: "replaced", ctx: emf.ContextWithLogger(parent, second), want: second},
		// Last, to check that replacing it didn't change the parent.
		{name: "parent of a replaced logger", ctx: parent, want: first},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			if got := emf.LoggerFromContext(tc.ctx); got != tc.want {
				t.Errorf("got logger %p, want %p", got, tc.want)
			}
		})
	}
}

// Metrics added through the context are written by the logger's owner.
func TestLoggerFromContext_sharesLogger(t *testing.T) {
	var out bytes.Buffer
	logger := emf.New(emf.WithWriter(&out), emf.WithoutDimensions())
	ctx := emf.ContextWithLogger(t.Context(), logger)

	emf.LoggerFromContext(ctx).Metric("Orders", 3)
	logger.Log()

	if !strings.Contains(out.String(), `"Orders":3`) {
		t.Errorf("metric added through the context is missing from %q", out.String())
	}
}

// Without a stored logger, the one returned works, but writes nothing.
func TestLoggerFromContext_missing(t *testing.T) {
	stored := emf.ContextWithLogger(t.Context(), emf.New())

	tcs := []struct {
		name string
		ctx  context.Context
	}{
		{name: "never stored", ctx: t.Context()},
		{name: "nil logger", ctx: emf.ContextWithLogger(t.Context(), nil)},
		{name: "nil replaces a logger", ctx: emf.ContextWithLogger(stored, nil)},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			stdout := captureStdout(t)

			logger := emf.LoggerFromContext(tc.ctx)
			if logger == nil {
				t.Fatal("got a nil logger")
			}
			logger.Namespace("shop").Dimension("Service", "checkout").Metric("Orders", 1)
			logger.NewContext().Metric("Declined", 1)
			logger.Log()
			logger.Flush()

			if got := stdout(); got != "" {
				t.Errorf("wrote %q, want nothing", got)
			}
			if emf.LoggerFromContext(tc.ctx) == logger {
				t.Error("got the same logger twice, so its values would build up")
			}
		})
	}
}

// captureStdout replaces os.Stdout, which New writes to by default, until
// the test ends. It returns a func that reads what was written.
func captureStdout(t *testing.T) func() string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdout")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = old
		_ = f.Close()
	})
	return func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}
