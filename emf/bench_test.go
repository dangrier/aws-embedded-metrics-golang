package emf_test

import (
	"fmt"
	"io"
	"testing"

	"github.com/dangrier/aws-embedded-metrics-golang/v2/emf"
)

// BenchmarkTypicalEvent builds and logs a typical event: a namespace, two
// dimensions, a property and four metrics.
func BenchmarkTypicalEvent(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		emf.New(emf.WithWriter(io.Discard), emf.WithoutDimensions()).
			Namespace("app").
			Dimension("Service", "api").
			Dimension("Operation", "GetItem").
			Property("requestId", "989ffbf8-9ace-4817-a57c-e4dd734019ee").
			Metric("Requests", 1).
			MetricAs("Errors", 0, emf.Count).
			MetricFloatAs("Latency", 12.5, emf.Milliseconds).
			MetricFloatAs("Size", 2048, emf.Bytes).
			Log()
	}
}

// BenchmarkAddAndLog adds metrics to a reused logger and logs them,
// including sizes that are split across several lines.
func BenchmarkAddAndLog(b *testing.B) {
	for _, n := range []int{1, 10, 100, 250} {
		b.Run(fmt.Sprintf("metrics=%d", n), func(b *testing.B) {
			logger := emf.New(emf.WithWriter(io.Discard), emf.WithoutDimensions()).
				Dimension("Service", "api")
			names := make([]string, n)
			for i := range names {
				names[i] = fmt.Sprintf("m%d", i)
			}

			b.ReportAllocs()
			for b.Loop() {
				for i, name := range names {
					logger.Metric(name, i)
				}
				logger.Log()
			}
		})
	}
}

// BenchmarkAddMetrics measures adding metrics, including the spec checks.
func BenchmarkAddMetrics(b *testing.B) {
	names := make([]string, 100)
	for i := range names {
		names[i] = fmt.Sprintf("m%d", i)
	}

	b.ReportAllocs()
	for b.Loop() {
		logger := emf.New(emf.WithWriter(io.Discard), emf.WithoutDimensions())
		for i, name := range names {
			logger.MetricFloatAs(name, float64(i), emf.Milliseconds)
		}
	}
}

// BenchmarkPutValues measures logging a metric with a list of values,
// including one long enough to be split across lines.
func BenchmarkPutValues(b *testing.B) {
	for _, n := range []int{10, 250} {
		b.Run(fmt.Sprintf("values=%d", n), func(b *testing.B) {
			values := make([]float64, n)
			for i := range values {
				values[i] = float64(i)
			}

			b.ReportAllocs()
			for b.Loop() {
				emf.New(emf.WithWriter(io.Discard), emf.WithoutDimensions()).
					PutValues("Latency", values, emf.Unit(emf.Milliseconds)).
					Log()
			}
		})
	}
}

// BenchmarkAddAndLogParallel measures many goroutines logging through one
// shared logger, which contends on its lock.
func BenchmarkAddAndLogParallel(b *testing.B) {
	logger := emf.New(emf.WithWriter(io.Discard), emf.WithoutDimensions()).
		Dimension("Service", "api")

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			logger.Metric("Requests", 1).MetricFloatAs("Latency", 12.5, emf.Milliseconds).Log()
		}
	})
}

// BenchmarkAddAndLogContexts makes and logs many contexts, each with a metric
// and ten dimensions. Contexts that agree on their dimension values share
// lines. Contexts that disagree are each written on a separate line.
func BenchmarkAddAndLogContexts(b *testing.B) {
	for _, agree := range []bool{true, false} {
		for _, n := range []int{10, 100} {
			mode := "agree"
			if !agree {
				mode = "disagree"
			}
			b.Run(fmt.Sprintf("%s/contexts=%d", mode, n), func(b *testing.B) {
				logger := emf.New(emf.WithWriter(io.Discard), emf.WithoutDimensions())
				names, workers := make([]string, n), make([]string, n)
				for i := range n {
					names[i], workers[i] = fmt.Sprintf("m%d", i), "all"
					if !agree {
						workers[i] = fmt.Sprintf("w%d", i)
					}
				}
				dims := []string{"d0", "d1", "d2", "d3", "d4", "d5", "d6", "d7", "d8"}

				b.ReportAllocs()
				for b.Loop() {
					for i, name := range names {
						ctx := logger.NewContext().Dimension("Worker", workers[i])
						for _, d := range dims {
							ctx.Dimension(d, "v")
						}
						ctx.Metric(name, i)
					}
					logger.Log()
				}
			})
		}
	}
}

// lambdaModes are the ways a logger in Lambda writes the default
// dimensions: as a set of their own, or merged into each set.
var lambdaModes = []struct {
	name string
	opts []emf.LoggerOption
}{
	{"separate", []emf.LoggerOption{emf.WithSeparateDefaultDimensions()}},
	{"merged", nil},
}

// BenchmarkLambdaEvent builds and logs a typical event in Lambda, with the
// default dimensions and properties, and a new logger for each invocation.
func BenchmarkLambdaEvent(b *testing.B) {
	b.Setenv("AWS_LAMBDA_FUNCTION_NAME", "checkout-fn")
	b.Setenv("AWS_EXECUTION_ENV", "AWS_Lambda_provided.al2023")
	b.Setenv("AWS_LAMBDA_FUNCTION_MEMORY_SIZE", "128")
	b.Setenv("AWS_LAMBDA_FUNCTION_VERSION", "$LATEST")
	b.Setenv("AWS_LAMBDA_LOG_STREAM_NAME", "2026/11/03/[$LATEST]abc123")
	for _, mode := range lambdaModes {
		b.Run(mode.name, func(b *testing.B) {
			opts := append([]emf.LoggerOption{emf.WithWriter(io.Discard)}, mode.opts...)
			b.ReportAllocs()
			for b.Loop() {
				emf.New(opts...).
					Namespace("app").
					Dimension("Service", "api").
					Dimension("Operation", "GetItem").
					Property("requestId", "989ffbf8-9ace-4817-a57c-e4dd734019ee").
					Metric("Requests", 1).
					MetricFloatAs("Latency", 12.5, emf.Milliseconds).
					Log()
			}
		})
	}
}

// BenchmarkAddAndLogLambdaContexts makes and logs several contexts in Lambda,
// each with its own dimension set, so the default dimensions are combined
// with the sets of each context.
func BenchmarkAddAndLogLambdaContexts(b *testing.B) {
	b.Setenv("AWS_LAMBDA_FUNCTION_NAME", "checkout-fn")
	for _, mode := range lambdaModes {
		b.Run(mode.name, func(b *testing.B) {
			logger := emf.New(append([]emf.LoggerOption{emf.WithWriter(io.Discard)}, mode.opts...)...)
			names := make([]string, 10)
			for i := range names {
				names[i] = fmt.Sprintf("m%d", i)
			}

			b.ReportAllocs()
			for b.Loop() {
				for i, name := range names {
					logger.NewContext().Dimension("Worker", "all").Metric(name, i)
				}
				logger.Log()
			}
		})
	}
}

// BenchmarkPropertyValue measures PropertyValue, including encoding the
// value and checking it for duplicate keys.
func BenchmarkPropertyValue(b *testing.B) {
	values := map[string]any{
		"int":  503,
		"list": []string{"beta", "eu"},
		"map":  map[string]any{"id": "989ffbf8", "status": 503, "tags": []string{"a", "b"}, "nested": map[string]int{"x": 1, "y": 2}},
	}
	for _, name := range []string{"int", "list", "map"} {
		b.Run(name, func(b *testing.B) {
			logger := emf.New(emf.WithWriter(io.Discard), emf.WithoutDimensions())
			b.ReportAllocs()
			for b.Loop() {
				logger.PropertyValue("p", values[name])
			}
		})
	}
}

// BenchmarkFlush reuses one logger for each invocation in Lambda, as a
// handler with a package-level logger would: a typical event, then Flush.
func BenchmarkFlush(b *testing.B) {
	b.Setenv("AWS_LAMBDA_FUNCTION_NAME", "checkout-fn")
	b.Setenv("AWS_EXECUTION_ENV", "AWS_Lambda_provided.al2023")
	for _, mode := range lambdaModes {
		b.Run(mode.name, func(b *testing.B) {
			logger := emf.New(append([]emf.LoggerOption{emf.WithWriter(io.Discard)}, mode.opts...)...).
				Namespace("app").
				Dimension("Service", "api").
				Dimension("Operation", "GetItem")
			b.ReportAllocs()
			for b.Loop() {
				logger.Property("requestId", "989ffbf8-9ace-4817-a57c-e4dd734019ee").
					Metric("Requests", 1).
					MetricFloatAs("Latency", 12.5, emf.Milliseconds).
					Flush()
			}
		})
	}
}
