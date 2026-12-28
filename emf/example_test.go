package emf_test

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"github.com/dangrier/aws-embedded-metrics-golang/v2/emf"
)

// The examples write to stdout, to show the lines, with a fixed timestamp, so
// their output stays the same. In your code, leave example out. Then lines go
// to stdout in Lambda and to the CloudWatch agent elsewhere, with the current
// time.
func example(l *emf.Logger) {
	emf.WithWriter(os.Stdout)(l)
	emf.WithTimestamp(time.UnixMilli(1791500000000))(l)
}

// Log a metric with a namespace and a dimension. Lambda (or the CloudWatch
// agent) sends the line to CloudWatch Logs, and CloudWatch turns it into a
// metric.
func Example() {
	emf.New(example).
		Namespace("shop").
		Dimension("Service", "checkout").
		MetricAs("OrderTotal", 120, emf.Count).
		Log()
	// Output:
	// {"OrderTotal":120,"Service":"checkout","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[["Service"]],"Metrics":[{"Name":"OrderTotal","Unit":"Count"}]}]}}
}

// Use defer to log metrics when a function returns, however it returns.
func ExampleLogger_Log() {
	processOrder := func(id string) error {
		metrics := emf.New(example).Namespace("api").Dimension("Operation", "ProcessOrder")
		defer metrics.Log()

		// ... process the order, timing it with time.Since ...
		latency := 12.5
		metrics.Metric("Orders", 1).MetricFloatAs("Latency", latency, emf.Milliseconds)
		return nil
	}

	_ = processOrder("order-1")
	// Output:
	// {"Latency":12.5,"Operation":"ProcessOrder","Orders":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"api","Dimensions":[["Operation"]],"Metrics":[{"Name":"Orders","Unit":"None"},{"Name":"Latency","Unit":"Milliseconds"}]}]}}
}

// A dimension set publishes each metric once for that combination of
// dimensions. Adding two separate dimensions instead publishes each metric
// twice, once per dimension.
func ExampleLogger_DimensionSet() {
	emf.New(example).
		Namespace("shop").
		DimensionSet(
			emf.NewDimension("Service", "checkout"),
			emf.NewDimension("Region", "ap-southeast-2"),
		).
		MetricFloatAs("Latency", 42.5, emf.Milliseconds).
		Log()
	// Output:
	// {"Latency":42.5,"Region":"ap-southeast-2","Service":"checkout","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[["Service","Region"]],"Metrics":[{"Name":"Latency","Unit":"Milliseconds"}]}]}}
}

// Contexts log metrics with their own namespace and dimensions in the same
// line.
func ExampleLogger_NewContext() {
	logger := emf.New(example).Namespace("shop").Metric("Orders", 3)
	logger.NewContext().
		Namespace("payments").
		Dimension("Provider", "card").
		MetricAs("Declined", 1, emf.Count)
	logger.Log()
	// Output:
	// {"Declined":1,"Orders":3,"Provider":"card","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[[]],"Metrics":[{"Name":"Orders","Unit":"None"}]},{"Namespace":"payments","Dimensions":[["Provider"]],"Metrics":[{"Name":"Declined","Unit":"Count"}]}]}}
}

// PutValues logs several values for one metric in a single line, such as
// the latency of each request in a batch. CloudWatch keeps every value, so
// statistics like percentiles stay accurate.
func ExampleLogger_PutValues() {
	emf.New(example).
		Namespace("api").
		PutValues("Latency", []float64{12.5, 8.1, 30.2}, emf.Unit(emf.Milliseconds)).
		Log()
	// Output:
	// {"Latency":[12.5,8.1,30.2],"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"api","Dimensions":[[]],"Metrics":[{"Name":"Latency","Unit":"Milliseconds"}]}]}}
}

// Logging the same metric name again adds to its values, instead of
// replacing them.
func ExampleLogger_Put() {
	logger := emf.New(example).Namespace("api")
	for _, latency := range []float64{12.5, 8.1} {
		logger.Put("Latency", latency, emf.Unit(emf.Milliseconds))
	}
	logger.Log()
	// Output:
	// {"Latency":[12.5,8.1],"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"api","Dimensions":[[]],"Metrics":[{"Name":"Latency","Unit":"Milliseconds"}]}]}}
}

// High-resolution metrics are stored per second instead of per minute.
func ExampleHighResolution() {
	emf.New(example).
		Namespace("api").
		Put("QueueDepth", 42, emf.Unit(emf.Count), emf.HighResolution()).
		Log()
	// Output:
	// {"QueueDepth":42,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"api","Dimensions":[[]],"Metrics":[{"Name":"QueueDepth","Unit":"Count","StorageResolution":1}]}]}}
}

// Properties are logged alongside the metrics but don't become metrics or
// dimensions, which makes them handy for searching in CloudWatch Logs
// Insights.
func ExampleLogger_Property() {
	emf.New(example).
		Property("requestId", "989ffbf8-9ace-4817-a57c-e4dd734019ee").
		Metric("Requests", 1).
		Log()
	// Output:
	// {"Requests":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"aws-embedded-metrics","Dimensions":[[]],"Metrics":[{"Name":"Requests","Unit":"None"}]}]},"requestId":"989ffbf8-9ace-4817-a57c-e4dd734019ee"}
}

// PropertyValue logs numbers, bools, lists and objects as JSON, so CloudWatch
// Logs Insights can compare them, as in filter statusCode >= 500.
func ExampleLogger_PropertyValue() {
	emf.New(example).
		PropertyValue("statusCode", 503).
		PropertyValue("cached", false).
		PropertyValue("tags", []string{"beta", "eu"}).
		PropertyValue("client", struct {
			Name    string `json:"name"`
			Version int    `json:"version"`
		}{"ios", 42}).
		Metric("Requests", 1).
		Log()
	// Output:
	// {"Requests":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"aws-embedded-metrics","Dimensions":[[]],"Metrics":[{"Name":"Requests","Unit":"None"}]}]},"cached":false,"client":{"name":"ios","version":42},"statusCode":503,"tags":["beta","eu"]}
}

// The error handler hears about input the logger skips because it would
// break the EMF spec. The rest is still logged.
func ExampleWithErrorHandler() {
	logger := emf.New(
		emf.WithWriter(io.Discard), // only show the errors here
		emf.WithErrorHandler(func(err error) {
			if errors.Is(err, emf.ErrInvalid) {
				fmt.Println(err)
			}
		}),
	)

	logger.
		MetricFloat("Ratio", math.NaN()). // skipped and reported
		Metric("Requests", 1).            // still logged
		Log()
	// Output:
	// emf: invalid input: skipped metric "Ratio": value NaN must be a finite number between -2^360 and 2^360
}

// In Lambda, the default dimensions ServiceName and ServiceType are added to
// each of your dimension sets, so each metric is published once, for the
// combination.
func ExampleNew_lambda() {
	defer setExampleLambdaEnv()()

	emf.New(example).
		Namespace("shop").
		Dimension("Service", "checkout").
		MetricAs("Orders", 1, emf.Count).
		Log()
	// Output:
	// {"Orders":1,"Service":"checkout","ServiceName":"checkout-fn","ServiceType":"AWS::Lambda::Function","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[["ServiceName","ServiceType","Service"]],"Metrics":[{"Name":"Orders","Unit":"Count"}]}]},"executionEnvironment":"AWS_Lambda_provided.al2023","functionVersion":"$LATEST","logStreamId":"2026/11/03/[$LATEST]abc123","memorySize":"128"}
}

// setExampleLambdaEnv sets the environment Lambda sets for you, to show the
// output in Lambda, and returns a function that restores it.
func setExampleLambdaEnv() (restore func()) {
	lambdaEnv := map[string]string{
		"AWS_LAMBDA_FUNCTION_NAME":        "checkout-fn",
		"AWS_EXECUTION_ENV":               "AWS_Lambda_provided.al2023",
		"AWS_LAMBDA_FUNCTION_MEMORY_SIZE": "128",
		"AWS_LAMBDA_FUNCTION_VERSION":     "$LATEST",
		"AWS_LAMBDA_LOG_STREAM_NAME":      "2026/11/03/[$LATEST]abc123",
	}
	var restores []func()
	for k, v := range lambdaEnv {
		restores = append(restores, setExampleEnv(k, v))
	}
	return func() {
		for _, restore := range restores {
			restore()
		}
	}
}

// SetDimensions replaces the dimension sets. With useDefault false, the
// Lambda default dimensions ServiceName and ServiceType are dropped, as the
// official AWS libraries' setDimensions does, while the Lambda properties are
// still logged.
func ExampleLogger_SetDimensions() {
	defer setExampleLambdaEnv()()

	const useDefault = false
	emf.New(example).
		Namespace("shop").
		SetDimensions(useDefault,
			[]emf.Dimension{emf.NewDimension("Service", "checkout")},
			[]emf.Dimension{emf.NewDimension("Service", "checkout"), emf.NewDimension("Region", "ap-southeast-2")},
		).
		MetricAs("Orders", 1, emf.Count).
		Log()
	// Output:
	// {"Orders":1,"Region":"ap-southeast-2","Service":"checkout","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[["Service"],["Service","Region"]],"Metrics":[{"Name":"Orders","Unit":"Count"}]}]},"executionEnvironment":"AWS_Lambda_provided.al2023","functionVersion":"$LATEST","logStreamId":"2026/11/03/[$LATEST]abc123","memorySize":"128"}
}

// ResetDimensions removes the dimensions added to a context. Here a context
// also drops the Lambda default dimensions, so its metric is published
// without dimensions, while the logger's other metric keeps them.
func ExampleContext_ResetDimensions() {
	defer setExampleLambdaEnv()()

	logger := emf.New(example).Namespace("shop").MetricAs("Orders", 1, emf.Count)
	logger.NewContext().
		Namespace("billing").
		Dimension("Plan", "pro").
		ResetDimensions(false).
		MetricAs("Invoices", 1, emf.Count)
	logger.Log()
	// Output:
	// {"Invoices":1,"Orders":1,"ServiceName":"checkout-fn","ServiceType":"AWS::Lambda::Function","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[["ServiceName","ServiceType"]],"Metrics":[{"Name":"Orders","Unit":"Count"}]},{"Namespace":"billing","Dimensions":[[]],"Metrics":[{"Name":"Invoices","Unit":"Count"}]}]},"executionEnvironment":"AWS_Lambda_provided.al2023","functionVersion":"$LATEST","logStreamId":"2026/11/03/[$LATEST]abc123","memorySize":"128"}
}

// Flush writes the metrics, then clears the values and properties and
// removes the contexts, so one logger can be reused for each unit of work,
// such as each Lambda invocation. The namespace and dimensions of the logger
// are kept, and contexts are made again for each unit of work. Each flush
// writes the time it is called, unless a timestamp was set, as it is here so
// the output stays the same.
func ExampleLogger_Log_reuse() {
	logger := emf.New(example).Namespace("api").Dimension("Operation", "GetItem")

	handle := func(requestID, customer string) {
		defer logger.Log()
		logger.Property("requestId", requestID).MetricAs("Requests", 1, emf.Count)
		logger.NewContext().Namespace("billing").Dimension("Customer", customer).MetricAs("Charges", 1, emf.Count)
	}
	handle("request-1", "acme")
	handle("request-2", "globex")
	// Output:
	// {"Charges":1,"Customer":"acme","Operation":"GetItem","Requests":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"api","Dimensions":[["Operation"]],"Metrics":[{"Name":"Requests","Unit":"Count"}]},{"Namespace":"billing","Dimensions":[["Customer"]],"Metrics":[{"Name":"Charges","Unit":"Count"}]}]},"requestId":"request-1"}
	// {"Charges":1,"Customer":"globex","Operation":"GetItem","Requests":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"api","Dimensions":[["Operation"]],"Metrics":[{"Name":"Requests","Unit":"Count"}]},{"Namespace":"billing","Dimensions":[["Customer"]],"Metrics":[{"Name":"Charges","Unit":"Count"}]}]},"requestId":"request-2"}
}

// SetTimestamp records metrics for another time, such as when an event
// happened rather than when it was processed. The timestamp is kept across
// flushes, until it is set again.
func ExampleLogger_SetTimestamp() {
	logger := emf.New(example).Namespace("queue")
	for _, sent := range []time.Time{time.UnixMilli(1791500000000), time.UnixMilli(1791500060000)} {
		logger.SetTimestamp(sent).MetricAs("Messages", 1, emf.Count).Flush()
	}
	// Output:
	// {"Messages":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"queue","Dimensions":[[]],"Metrics":[{"Name":"Messages","Unit":"Count"}]}]}}
	// {"Messages":1,"_aws":{"Timestamp":1791500060000,"CloudWatchMetrics":[{"Namespace":"queue","Dimensions":[[]],"Metrics":[{"Name":"Messages","Unit":"Count"}]}]}}
}

// With WithResetDimensionsOnFlush, each Flush also removes the dimensions
// you added, so each unit of work adds its own.
func ExampleWithResetDimensionsOnFlush() {
	logger := emf.New(example, emf.WithResetDimensionsOnFlush()).Namespace("api")

	logger.Dimension("Customer", "acme").MetricAs("Requests", 1, emf.Count).Flush()
	logger.MetricAs("Requests", 1, emf.Count).Flush()
	// Output:
	// {"Customer":"acme","Requests":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"api","Dimensions":[["Customer"]],"Metrics":[{"Name":"Requests","Unit":"Count"}]}]}}
	// {"Requests":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"api","Dimensions":[[]],"Metrics":[{"Name":"Requests","Unit":"Count"}]}]}}
}

// Settings come from the AWS_EMF_* environment variables, which the official
// AWS libraries use too. Values set in code win.
func ExampleNew_envSettings() {
	// Set where the service is deployed, such as in its task definition.
	restore := setExampleEnv("AWS_EMF_NAMESPACE", "shop")
	defer restore()

	emf.New(example).Metric("Orders", 1).Log()
	// Output:
	// {"Orders":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[[]],"Metrics":[{"Name":"Orders","Unit":"None"}]}]}}
}

// setExampleEnv sets an environment variable, and returns a func that puts
// it back.
func setExampleEnv(name, value string) (restore func()) {
	old, ok := os.LookupEnv(name)
	_ = os.Setenv(name, value)
	return func() {
		if ok {
			_ = os.Setenv(name, old)
		} else {
			_ = os.Unsetenv(name)
		}
	}
}

// Send lines to the CloudWatch agent, at the address in
// AWS_EMF_AGENT_ENDPOINT, or tcp://127.0.0.1:25888 by default. If the agent
// isn't running, the metrics are lost, so use an error handler to find out.
func ExampleWithAgentWriter() {
	emf.New(
		emf.WithAgentWriter(),
		emf.WithLogGroup("my-logs"),
		emf.WithErrorHandler(func(err error) { fmt.Fprintln(os.Stderr, err) }),
	).Metric("Orders", 1).Log()
}

// Make one AgentWriter and share it between loggers, so they share a
// connection.
func ExampleNewAgentWriter() {
	agent, err := emf.NewAgentWriter("tcp://cloudwatch-agent:25888")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	defer func() { _ = agent.Close() }()

	for _, orders := range []int{3, 5} {
		emf.New(emf.WithWriter(agent), emf.WithLogGroup("my-logs")).Metric("Orders", orders).Log()
	}
}

// Keep the defaults of v1. Log still clears what it writes, which v1 didn't
// do.
func ExampleNew_likeV1() {
	defer setExampleLambdaEnv()()

	emf.New(
		emf.WithWriter(os.Stdout),
		emf.WithSeparateDefaultDimensions(),
		emf.WithoutEnvSettings(),
		emf.WithoutEnvironmentDetection(),
		emf.WithTimestamp(time.UnixMilli(1791500000000)), // only to keep this output the same
	).Dimension("Service", "checkout").Metric("Orders", 1).Log()
	// Output:
	// {"Orders":1,"Service":"checkout","ServiceName":"checkout-fn","ServiceType":"AWS::Lambda::Function","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"aws-embedded-metrics","Dimensions":[["ServiceName","ServiceType"],["Service"]],"Metrics":[{"Name":"Orders","Unit":"None"}]}]},"executionEnvironment":"AWS_Lambda_provided.al2023","functionVersion":"$LATEST","logStreamId":"2026/11/03/[$LATEST]abc123","memorySize":"128"}
}

// Middleware makes a logger for each request and logs it at the end, and
// handlers add to it.
func ExampleWithLogger() {
	withMetrics := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			metrics := emf.New(example).Namespace("shop").MetricAs("Requests", 1, emf.Count)
			defer metrics.Log()

			next.ServeHTTP(w, r.WithContext(emf.WithLogger(r.Context(), metrics)))
		})
	}
	checkout := func(w http.ResponseWriter, r *http.Request) {
		emf.FromContext(r.Context()).MetricAs("Orders", 3, emf.Count)
	}

	handler := withMetrics(http.HandlerFunc(checkout))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/checkout", nil))
	// Output:
	// {"Orders":3,"Requests":1,"_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[[]],"Metrics":[{"Name":"Requests","Unit":"Count"},{"Name":"Orders","Unit":"Count"}]}]}}
}
