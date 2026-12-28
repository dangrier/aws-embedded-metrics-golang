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

func TestFromContext(t *testing.T) {
	type otherKey struct{}
	first, second := emf.New(), emf.New()
	parent := emf.WithLogger(t.Context(), first)

	tcs := []struct {
		name string
		ctx  context.Context
		want *emf.Logger
	}{
		{name: "stored", ctx: parent, want: first},
		{name: "from a derived context", ctx: context.WithValue(parent, otherKey{}, "x"), want: first},
		{name: "replaced", ctx: emf.WithLogger(parent, second), want: second},
		// Last, to check that replacing it didn't change the parent.
		{name: "parent of a replaced logger", ctx: parent, want: first},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			if got := emf.FromContext(tc.ctx); got != tc.want {
				t.Errorf("got logger %p, want %p", got, tc.want)
			}
		})
	}
}

// Metrics added through the context are written by the logger's owner.
func TestFromContext_sharesLogger(t *testing.T) {
	var out bytes.Buffer
	logger := emf.New(emf.WithWriter(&out), emf.WithoutDimensions())
	ctx := emf.WithLogger(t.Context(), logger)

	emf.FromContext(ctx).Metric("Orders", 3)
	logger.Log()

	if !strings.Contains(out.String(), `"Orders":3`) {
		t.Errorf("metric added through the context is missing from %q", out.String())
	}
}

// Without a stored logger, the one returned works, but writes nothing.
func TestFromContext_missing(t *testing.T) {
	stored := emf.WithLogger(t.Context(), emf.New())

	tcs := []struct {
		name string
		ctx  context.Context
	}{
		{name: "never stored", ctx: t.Context()},
		{name: "nil logger", ctx: emf.WithLogger(t.Context(), nil)},
		{name: "nil replaces a logger", ctx: emf.WithLogger(stored, nil)},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			stdout := captureStdout(t)

			logger := emf.FromContext(tc.ctx)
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
			if emf.FromContext(tc.ctx) == logger {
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
