package emf_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dangrier/aws-embedded-metrics-golang/v2/emf"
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

// Middleware and handlers can chain calls on the logger, and be nested. Each
// layer here logs the logger it made after the layers inside it return.
func TestFromContext_chaining(t *testing.T) {
	type layer func(ctx context.Context, next func(context.Context))

	var out bytes.Buffer
	newLogger := func(namespace string) *emf.Logger {
		return emf.New(emf.WithWriter(&out), emf.WithoutDimensions(),
			emf.WithTimestamp(time.UnixMilli(1791500000000))).Namespace(namespace)
	}
	// owns stores a logger of its own, and logs it at the end.
	owns := func(namespace string) layer {
		return func(ctx context.Context, next func(context.Context)) {
			logger := newLogger(namespace)
			defer logger.Log()
			next(emf.WithLogger(ctx, logger))
		}
	}
	// adds adds a metric to the logger already stored, before and after next.
	adds := func(name string) layer {
		return func(ctx context.Context, next func(context.Context)) {
			emf.FromContext(ctx).Metric(name+"Before", 1)
			next(ctx)
			emf.FromContext(ctx).Metric(name+"After", 1)
		}
	}

	tcs := []struct {
		name    string
		layers  []layer // outermost first
		handler func(ctx context.Context)
		want    []string // a line each, in order
	}{
		{
			name:   "calls chained on a stored logger",
			layers: []layer{owns("shop")},
			handler: func(ctx context.Context) {
				emf.FromContext(ctx).
					Dimension("Service", "checkout").
					Property("requestId", "r1").
					MetricAs("Orders", 3, emf.Count).
					Put("Latency", 12.5, emf.Unit(emf.Milliseconds))
			},
			want: []string{
				`{"Latency":12.5,"Orders":3,"Service":"checkout","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[["Service"]],"Metrics":[{"Name":"Orders","Unit":"Count"},{"Name":"Latency","Unit":"Milliseconds"}]}]},"requestId":"r1"}`,
			},
		},
		{
			name:   "NewContext chained on a stored logger",
			layers: []layer{owns("shop")},
			handler: func(ctx context.Context) {
				emf.FromContext(ctx).Metric("Orders", 3).
					NewContext().Namespace("payments").Dimension("Provider", "card").Metric("Declined", 1)
			},
			want: []string{
				`{"Declined":1,"Orders":3,"Provider":"card","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[[]],"Metrics":[{"Name":"Orders","Unit":"None"}]},{"Namespace":"payments","Dimensions":[["Provider"]],"Metrics":[{"Name":"Declined","Unit":"None"}]}]}}`,
			},
		},
		{
			name:   "several layers add to one logger",
			layers: []layer{owns("shop"), adds("Auth"), adds("Cache")},
			handler: func(ctx context.Context) {
				emf.FromContext(ctx).Metric("Orders", 3)
			},
			want: []string{
				`{"AuthAfter":1,"AuthBefore":1,"CacheAfter":1,"CacheBefore":1,"Orders":3,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[[]],"Metrics":[{"Name":"AuthBefore","Unit":"None"},{"Name":"CacheBefore","Unit":"None"},{"Name":"Orders","Unit":"None"},{"Name":"CacheAfter","Unit":"None"},{"Name":"AuthAfter","Unit":"None"}]}]}}`,
			},
		},
		{
			name:   "nested layers with their own loggers",
			layers: []layer{owns("outer"), adds("Auth"), owns("inner")},
			handler: func(ctx context.Context) {
				emf.FromContext(ctx).Metric("Orders", 3)
			},
			want: []string{ // the inner layer returns first
				`{"Orders":3,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"inner","Dimensions":[[]],"Metrics":[{"Name":"Orders","Unit":"None"}]}]}}`,
				`{"AuthAfter":1,"AuthBefore":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"outer","Dimensions":[[]],"Metrics":[{"Name":"AuthBefore","Unit":"None"},{"Name":"AuthAfter","Unit":"None"}]}]}}`,
			},
		},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			run := tc.handler
			for _, l := range slices.Backward(tc.layers) {
				next := run
				run = func(ctx context.Context) { l(ctx, next) }
			}
			run(t.Context())

			if got, want := out.String(), strings.Join(tc.want, "\n")+"\n"; got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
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
			t.Setenv("AWS_EMF_ENVIRONMENT", "Local") // so New writes to stdout by default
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

// captureStdout replaces os.Stdout, which New writes to when
// AWS_EMF_ENVIRONMENT is Local, until the test ends. It returns a func that
// reads what was written.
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
