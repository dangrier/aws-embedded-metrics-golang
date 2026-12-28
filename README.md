# aws-embedded-metrics-golang

[![Go Reference](https://pkg.go.dev/badge/github.com/dangrier/aws-embedded-metrics-golang/v2/emf.svg)](https://pkg.go.dev/github.com/dangrier/aws-embedded-metrics-golang/v2/emf)
[![ci](https://github.com/dangrier/aws-embedded-metrics-golang/actions/workflows/ci.yml/badge.svg)](https://github.com/dangrier/aws-embedded-metrics-golang/actions/workflows/ci.yml)
[![security](https://github.com/dangrier/aws-embedded-metrics-golang/actions/workflows/security.yml/badge.svg)](https://github.com/dangrier/aws-embedded-metrics-golang/actions/workflows/security.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/dangrier/aws-embedded-metrics-golang/badge)](https://scorecard.dev/viewer/?uri=github.com/dangrier/aws-embedded-metrics-golang)

A Go library for the AWS CloudWatch [Embedded Metric Format](https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/CloudWatch_Embedded_Metric_Format_Specification.html) (EMF).

EMF lets you publish CloudWatch metrics by writing JSON log lines. CloudWatch Logs reads them and
creates the metrics for you, so there are no CloudWatch API calls, credentials or clients in your
code, and nothing to mock in tests.

- Simple, chainable API for metrics, dimensions, properties and namespaces
- Lists of values and high-resolution (1 second) metrics
- Output always follows the EMF spec, and is tested against AWS's JSON Schema and fuzzed
- Bad input is skipped and reported, instead of silently breaking the whole log line
- Safe to use from several goroutines at once
- Use a new logger for each unit of work, or reuse one
- Pass a logger from middleware to handlers in a `context.Context`
- Lambda, EC2 and ECS dimensions and properties added for you
- The same defaults and `AWS_EMF_*` settings as the official AWS libraries
- Writes to stdout in Lambda, and straight to the CloudWatch agent elsewhere
- The library itself only uses the standard library

Forked from [prozz/aws-embedded-metrics-golang](https://github.com/prozz/aws-embedded-metrics-golang).

## Installation

Requires Go 1.27 or newer.

```shell
go get github.com/dangrier/aws-embedded-metrics-golang/v2
```

Coming from v1? See [Upgrading from v1](#upgrading-from-v1).

## Usage

```go
import "github.com/dangrier/aws-embedded-metrics-golang/v2/emf"

emf.New().
	Namespace("shop").
	Dimension("Service", "checkout").
	MetricAs("OrderTotal", 120, emf.Count).
	Log()
```

This writes one line:

```json
{"OrderTotal":120,"Service":"checkout","_aws":{"Timestamp":1791500000000,"CloudWatchMetrics":[{"Namespace":"shop","Dimensions":[["Service"]],"Metrics":[{"Name":"OrderTotal","Unit":"Count"}]}]}}
```

In Lambda, it goes to stdout, which Lambda sends to CloudWatch Logs. Elsewhere, it goes to the
[CloudWatch agent](#cloudwatch-agent). To see the lines on your own computer, set
`AWS_EMF_ENVIRONMENT=Local`, which writes them to stdout. If a log shipper reads your program's stdout,
use `emf.WithWriter(os.Stdout)`.

There are runnable examples in the
[package docs](https://pkg.go.dev/github.com/dangrier/aws-embedded-metrics-golang/v2/emf#pkg-examples).

### Metrics

```go
logger := emf.New()

logger.Metric("Requests", 1)                            // int
logger.MetricFloat("Ratio", 0.75)                       // float64
logger.MetricAs("Errors", 2, emf.Count)                 // int with a unit
logger.MetricFloatAs("Latency", 12.5, emf.Milliseconds) // float64 with a unit
logger.Metrics(map[string]int{"Hits": 9, "Misses": 1})  // several at once
logger.MetricsFloatAs(map[string]float64{"P50": 10, "P99": 48}, emf.Milliseconds)
```

`Put` and `PutValues` take options for the unit and resolution:

```go
logger.Put("Latency", 12.5, emf.Unit(emf.Milliseconds))
logger.Put("QueueDepth", 42, emf.Unit(emf.Count), emf.HighResolution())
logger.PutValues("Latency", []float64{12.5, 8.1, 30.2}, emf.Unit(emf.Milliseconds))
```

Every [CloudWatch unit](https://pkg.go.dev/github.com/dangrier/aws-embedded-metrics-golang/v2/emf#MetricUnit)
has a constant, like `emf.Seconds`, `emf.Bytes`, `emf.Percent` and `emf.CountSecond`.

### Lists of values

A metric can have a list of values, such as the latency of each request in a batch. CloudWatch keeps
every value, so statistics like percentiles stay accurate. Use `PutValues`, or log the same name
more than once and the values are collected:

```go
logger.Put("Latency", 12.5).Put("Latency", 8.1) // logs "Latency":[12.5,8.1]
```

The same name in two contexts is published in both namespaces, sharing all of its values, even
when the contexts are written on separate lines. So a repeated name must use the same unit and
resolution everywhere, or the new value is skipped and reported. The spec allows at most 100 values
per metric, so longer lists are split across several lines.

### High resolution

`emf.HighResolution()` stores a metric per second instead of per minute, so you can graph and alarm
on it at 1 second intervals. High-resolution metrics cost more.

### Dimensions

```go
// Each call adds its own dimension set, so each metric is published once per set.
logger.Dimension("Service", "checkout").Dimension("Region", "ap-southeast-2")

// A set with the same keys as one already added, in any order, isn't added again, but its
// values are updated. This leaves one ["Service"] set, with Service now "cart".
logger.Dimension("Service", "cart")

// One set with both dimensions, so each metric is published once for the combination.
logger.DimensionSet(
	emf.NewDimension("Service", "checkout"),
	emf.NewDimension("Region", "ap-southeast-2"),
)
```

A key repeated within one set is written once, with the last value. Repeats are only removed within
a context, since each context is a separate directive with its own namespace.

To replace or remove dimensions, use `SetDimensions` or `ResetDimensions`, on the logger or on a
context. `useDefault` says whether the context keeps the [default dimensions](#lambda-defaults),
as in the official AWS libraries:

```go
// Replace the dimension sets. With useDefault false, ServiceName and ServiceType are no longer
// written as dimensions, but the Lambda properties still are.
logger.SetDimensions(false,
	[]emf.Dimension{emf.NewDimension("Service", "checkout")},
	[]emf.Dimension{emf.NewDimension("Service", "checkout"), emf.NewDimension("Region", "ap-southeast-2")},
)

// Remove the dimensions you added, and keep (or bring back) the Lambda defaults.
logger.ResetDimensions(true)
```

Each set passed to `SetDimensions` is checked and added as with `DimensionSet`, and an invalid set is
skipped and reported while the others are kept. With no sets, `SetDimensions(useDefault)` is the same
as `ResetDimensions(useDefault)`. Both change only that context, in one step, so a concurrent `Log`
writes either the old dimensions or the new ones.

Once a dimension is removed, a metric or property may use its name, unless another context still has
that dimension. A property the dimension had replaced is written again. `ServiceName` and
`ServiceType` (and `LogGroup` on EC2 and ECS) stay reserved while the logger has the default
dimensions, even after a context drops them, so the defaults can be written again. Contexts that
were written on separate lines because they disagreed on a value share a line again once that value
is removed.

### Properties

Properties are logged with the metrics, but don't become metrics or dimensions. They're handy for
searching in CloudWatch Logs Insights.

```go
logger.Property("requestId", requestID)
```

`Property` takes a string. For numbers, booleans, lists, maps and structs, use `PropertyValue`,
which writes the value as JSON:

```go
logger.
	PropertyValue("statusCode", 503).
	PropertyValue("cached", false).
	PropertyValue("tags", []string{"beta", "eu"})
```

Numbers matter because Logs Insights can only compare a field as a number if it was logged as one.
With `"statusCode":503`, this query finds the server errors, but with `"statusCode":"503"` it
doesn't:

```
fields @timestamp, requestId, statusCode
| filter statusCode >= 500 |
```

The value is encoded with `encoding/json` when `PropertyValue` is called, so its rules apply: struct
`json` tags are used, a `[]byte` is written as a base64 string, and a `MarshalJSON` method with a
pointer receiver is only used when you pass a pointer. Changing a map or slice afterwards doesn't
change what is logged. `nil` is written as `null`. A value that can't be encoded, such as a channel,
a func, `NaN`, or a `json.Marshaler` that fails or panics, is skipped and reported to the error
handler with an error that wraps `emf.ErrInvalid`. Setting a key again replaces its value, whether
it was set with `Property` or `PropertyValue`.

Each key in a log line must be unique, because when a JSON object has the same key twice, which
value a reader keeps is undefined. `encoding/json` writes each byte of a key that isn't valid UTF-8
as U+FFFD, so two different keys can be written as the same one. To avoid that:

- A property key that isn't valid UTF-8, such as `"\xff"`, is skipped and reported. This applies to
  `Property` and `PropertyValue`. Keys in other languages, like `"café"` or `"日本"`, are fine.
- A `PropertyValue` value whose JSON has an object with the same key more than once, at any depth,
  is skipped and reported. This can come from a map key that isn't valid UTF-8, as in
  `map[string]int{"\xff": 1, "\xfe": 2}`, or from a `json.Marshaler` or `json.RawMessage` that
  repeats a key.
- A `PropertyValue` value from a `json.Marshaler` or `json.RawMessage` whose JSON isn't valid UTF-8
  is skipped and reported. `encoding/json` copies that JSON as it is, and readers decode invalid
  bytes in different ways, so keys that differ in Go can be one key elsewhere. Go strings are fine:
  `encoding/json` replaces their invalid bytes with U+FFFD.

A property shares the log line with dimensions and metrics, so each key can only hold one of them.
This applies to properties set with `Property` and `PropertyValue` alike. A property with the key of
a metric or dimension is skipped and reported. A dimension or metric added later with a property's
key is kept, and replaces the property, which is reported too. A dimension replaces it on every
line, and a metric on the lines the metric is written on. The Lambda properties the library adds
(see [Lambda defaults](#lambda-defaults)) can be replaced without a report.

### Namespaces and contexts

Metrics go in the `aws-embedded-metrics` namespace unless you set one. A context adds metrics with
their own namespace and dimensions to the same log line.

```go
logger := emf.New().Namespace("shop").Metric("Orders", 3)
logger.NewContext().
	Namespace("payments").
	Dimension("Provider", "card").
	MetricAs("Declined", 1, emf.Count)
logger.Log()
```

Each context keeps its own dimension values. Contexts that disagree on a dimension value (the same
key with different values) are written on separate lines, so each context's metrics are published
under its own value. Contexts that agree still share a line. Properties go on every line.

```go
logger := emf.New()
logger.NewContext().Namespace("payments").Dimension("Provider", "card").Metric("Declined", 1)
logger.NewContext().Namespace("payments").Dimension("Provider", "paypal").Metric("Refunds", 2)
logger.Log() // two lines: one with "Provider":"card", one with "Provider":"paypal"
```

`Log()` removes the contexts after writing them. See [Reusing a logger](#reusing-a-logger).

### Logging with defer

Create a logger for each unit of work, such as a request or a batch, and call `Log()` once at the
end, or [reuse one logger](#reusing-a-logger):

```go
func processOrder(id string) error {
	metrics := emf.New().Namespace("api").Dimension("Operation", "ProcessOrder")
	defer metrics.Log()

	start := time.Now()
	// ... process the order ...
	metrics.MetricFloatAs("Latency", float64(time.Since(start).Milliseconds()), emf.Milliseconds)
	return nil
}
```

### Reusing a logger

`Log()` writes the metrics, then clears the metric values and properties, and removes the contexts,
so the logger is ready for the next unit of work. This is how the official AWS libraries' `flush()`
works, and `Flush()` does the same as `Log()`. In Lambda, create the logger once, and call `Log()` at
the end of each invocation:

```go
// Set up once: the namespace and the dimensions every invocation shares.
var metrics = emf.New().Namespace("api").Dimension("Operation", "GetItem")

func handler(ctx context.Context, req Request) (Response, error) {
	defer metrics.Log()

	metrics.Property("requestId", req.ID).MetricAs("Requests", 1, emf.Count)
	// A dimension for this request only goes in a context, which Log removes.
	metrics.NewContext().Namespace("billing").
		Dimension("Customer", req.CustomerID).
		MetricAs("Charges", 1, emf.Count)
	// ...
	return Response{}, nil
}
```

Each invocation writes `"Requests":1`, never `[1,1]`, and only its own customer.

Put dimensions that change with each request in a context made inside the handler, or use
`WithResetDimensionsOnFlush()` (below). A dimension added to the logger itself is kept, so a request
that doesn't set it again writes the value from an earlier request.

After `Log()`:

- **Cleared:** metric values, and properties set with `Property` or `PropertyValue`. A metric name
  can be used again with another unit, or as a dimension or property, and a dimension or metric
  isn't reported as replacing a property that was cleared.
- **Removed:** the contexts made with `NewContext`, with their dimensions, so one invocation's
  dimension values, such as a customer ID, are never written on the next one's lines. Make the
  contexts for each unit of work after the last `Log()`. A context kept after the `Log()` that removed
  it does nothing, and each use is reported to the error handler.
- **Kept:** the namespace and dimensions of the logger's default context, its choice about the
  default dimensions, and the Lambda, EC2 or ECS properties, which are written on every line. Lambda
  sets the X-Ray trace for each invocation, so each `Log()` reads `traceId` again.
- **Timestamp:** each `Log()` writes the time it is called. A timestamp set with `WithTimestamp` or
  `SetTimestamp` is written instead, every time, until it is set again.

`Log()` with no metrics writes nothing, but still clears the properties and removes the contexts.
Values added from other goroutines while it runs are written by that `Log()` or the next one, never
both.

The pattern above assumes one invocation at a time in each process, which is how Lambda runs
functions by default. If one process handles several requests at once, they share the logger: one
request's `Log()` writes the others' metrics and clears their properties. Then create a logger for
each request instead.

To also drop the dimensions you added to the logger itself after each `Log()`, so each unit of work
adds its own, use `WithResetDimensionsOnFlush()`. Each `Log()` then works like `ResetDimensions` on
the default context, including dimensions set with `SetDimensions`, and keeps its choice about the
default dimensions: if it dropped them with `SetDimensions(false, ...)` or `ResetDimensions(false)`, it
doesn't get them back.

```go
metrics := emf.New(emf.WithResetDimensionsOnFlush()).Namespace("api")
metrics.Dimension("Customer", "acme").Metric("Requests", 1).Log() // "Dimensions":[["Customer"]]
metrics.Metric("Requests", 1).Log()                              // "Dimensions":[[]]
```

The official libraries differ on this default: Node.js keeps your dimensions after a flush, as this
library does, and Python drops them.

### Passing a logger in a context.Context

Middleware can create a logger for each request, and handlers can add to it. `WithLogger`
stores a logger in a `context.Context`, and `FromContext` gets it back:

```go
func withMetrics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metrics := emf.New().Namespace("shop").MetricAs("Requests", 1, emf.Count)
		defer metrics.Log()

		next.ServeHTTP(w, r.WithContext(emf.WithLogger(r.Context(), metrics)))
	})
}

func checkout(w http.ResponseWriter, r *http.Request) {
	emf.FromContext(r.Context()).MetricAs("Orders", 3, emf.Count)
}
```

This writes one line for each request, with both metrics. Only the middleware calls `Log()`: if the
handler did too, the request's metrics would be split across two lines.

`FromContext` never returns `nil`. If no logger was stored, it returns a new one that discards
everything, so handlers also work without the middleware, such as in tests. Nothing reports those
lost metrics, so if a handler's metrics are missing, check that the middleware runs.

These use the standard library's `context.Context`. An `emf.Context`, from `NewContext()`, is
something else: it adds metrics with [their own namespace and dimensions](#namespaces-and-contexts).

### Timestamps

A logger writes the time of each `Log()`. To record metrics for another time, such as when an event
happened, set the timestamp with `WithTimestamp` or `SetTimestamp`:

```go
metrics.SetTimestamp(event.Time).Metric("Messages", 1).Log()
```

A timestamp set either way applies to every line written afterwards, until it is set again. There is
no way back to the time of each `Log()`, and the zero `time.Time` isn't
special: it is written as that time.

So on a logger you reuse, don't use `WithTimestamp`: every `Log()` would write the time given to
`New()`, and once that is more than 14 days old, CloudWatch stops publishing the metrics. Call
`SetTimestamp` in every unit of work instead, as above, or use a separate logger for metrics with a
timestamp of their own. Otherwise a unit of work that doesn't set it writes the timestamp of an
earlier one.

The timestamp is checked against [CloudWatch's window](#spec-compliance-and-errors) each time a line
is written, not when it is set.

## Options

These show what each option does. No logger needs them all:

```go
emf.New(
	emf.WithWriter(os.Stdout),                     // write to stdout everywhere, or to any io.Writer
	emf.WithAgentWriter(),                         // write to the CloudWatch agent, in Lambda too
	emf.WithTimestamp(time.Now().Add(-time.Hour)), // record metrics for another time (not on a reused logger)
	emf.WithResetDimensionsOnFlush(),              // drop your dimensions after each Log
	emf.WithLogGroup("my-logs"),                   // log group for the CloudWatch agent
	emf.WithoutDimensions(),                       // leave out the default dimensions and properties
	emf.WithSeparateDefaultDimensions(),           // write the default dimensions as their own set
	emf.WithoutEnvSettings(),                      // don't read the AWS_EMF_* settings
	emf.WithoutEnvironmentDetection(),             // add nothing on EC2 and ECS
	emf.WithErrorHandler(func(err error) {         // hear about skipped input and write errors
		log.Println(err)
	}),
)
```

### Lambda defaults

In Lambda (when `AWS_LAMBDA_FUNCTION_NAME` is set), each logger adds:

- the dimensions `ServiceName` (the function name) and `ServiceType` (`AWS::Lambda::Function`)
- `executionEnvironment`, `memorySize`, `functionVersion` and `logStreamId` properties

The dimensions are added to each of your dimension sets, as in the official AWS libraries, so each
metric is published once per set of yours:

```go
emf.New().Dimension("Service", "checkout").Metric("Orders", 1).Log()
```

```json
"Dimensions":[["ServiceName","ServiceType","Service"]]
```

A context with no sets of its own gets `["ServiceName","ServiceType"]`. If two sets end up the same,
such as when you add one with `ServiceName` in it, the set is written once. The 30-key limit counts
the whole set, so a set can have at most 28 keys besides `ServiceName` and `ServiceType`. A set with
more is skipped and reported.

`WithSeparateDefaultDimensions()` writes them as a set of their own instead, as v1 did. Each metric is
then also published for the function as a whole, across all your dimensions, which usually costs one
more custom metric per name:

```json
"Dimensions":[["ServiceName","ServiceType"],["Service"]]
```

Use `WithoutDimensions()` to leave out the dimensions and properties. To keep the properties but drop
the dimensions for one context, use `SetDimensions(false, ...)` with the sets that context should
have, or `ResetDimensions(false)`, which also removes the dimensions you added to it. If X-Ray sampled
the request, the trace ID is also added as a `traceId` property. The environment is read once, by
`New`, and contexts made later with `NewContext` use the same values, except that each `Log()` reads
the trace ID again, since Lambda sets it for each invocation.

### EC2 and ECS defaults

Default dimensions and properties are added on EC2 and ECS too, as in the official AWS libraries.
`WithoutEnvironmentDetection()` leaves them out.

|               | ECS                                                                    | EC2                                                                      |
|---------------|------------------------------------------------------------------------|--------------------------------------------------------------------------|
| `LogGroup`    | Your log group, or the service name                                    | Your log group, or the service name and `-metrics`                       |
| `ServiceName` | The image name, such as `checkout:1.4`                                 | `Unknown`                                                                |
| `ServiceType` | `AWS::ECS::Container`                                                  | `AWS::EC2::Instance`                                                     |
| Properties    | `containerId`, `createdAt`, `startedAt`, `image`, `cluster`, `taskArn` | `imageId`, `instanceId`, `instanceType`, `privateIp`, `availabilityZone` |

These work like the Lambda dimensions above: they are added to each of your sets, unless you use
`WithSeparateDefaultDimensions()`, and `SetDimensions`, `ResetDimensions` and `WithoutDimensions()` can
drop them. With `LogGroup`, a set can have at most 27 other keys. If you don't set a log group, lines
for the CloudWatch agent also use the one in `LogGroup`.

**Set `AWS_EMF_SERVICE_NAME`.** Otherwise every service on EC2 is called `Unknown`, and on ECS each new
image tag starts new series.

**How it detects.** Lambda and ECS set environment variables. Anything else is EC2 if the instance
metadata service answers, and otherwise nothing is added. The metadata is read once for each process,
in the background, starting with the first `New()`, which doesn't wait. Only the first `Log()` can
wait for it, for at most a second. Outside AWS, that wait can be the full second. The
result is kept for the life of the process, so if the metadata can't be read, it isn't tried again.

**Choosing the environment.** Set `AWS_EMF_ENVIRONMENT` to skip the detection. Use `Local` on your own
computer and in tests:

| Value        | Default dimensions and properties       | Writes to            |
|--------------|-----------------------------------------|----------------------|
| `Lambda`     | The [Lambda defaults](#lambda-defaults) | stdout               |
| `ECS`, `EC2` | The ones above                          | The CloudWatch agent |
| `Agent`      | None, and reads no metadata             | The CloudWatch agent |
| `Local`      | None, and reads no metadata             | stdout               |

`AWS_EC2_METADATA_DISABLED=true`, which the AWS SDKs read, also stops the calls to the EC2 metadata
service.

**Reserved names.** Metrics and properties can't be called `LogGroup`, `ServiceName` or `ServiceType`,
even where the detection finds nothing, so a name that works on your computer also works on EC2.
`AWS_EMF_ENVIRONMENT` set to `Agent` or `Local`, or `AWS_EC2_METADATA_DISABLED`, turns that off.

**FireLens.** On ECS with FireLens, the log router picks the log group, so there is no `LogGroup`
dimension. Lines go to the router, on port 25888 of `FLUENT_HOST`, unless `AWS_EMF_AGENT_ENDPOINT`
is set. The router needs a TCP input on that port.

### CloudWatch agent

Outside Lambda, lines go to the
[CloudWatch agent](https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/CloudWatch_Embedded_Metric_Format_Generation_CloudWatch_Agent.html)
instead of stdout, as in the official AWS libraries, unless `AWS_EMF_ENVIRONMENT` is `Local` or you use
`WithWriter`:

```go
emf.New(
	emf.WithLogGroup("my-logs"),
	emf.WithErrorHandler(func(err error) { log.Println(err) }),
).Metric("Orders", 1).Log()
```

The agent's address comes from the `AWS_EMF_AGENT_ENDPOINT` environment variable, such as
`tcp://127.0.0.1:25888` (the default) or `udp://127.0.0.1:25888`. Loggers with the same endpoint share
one connection, so you can still make a logger for each request. To set the address in code, make
one `AgentWriter` and share it:

```go
agent, err := emf.NewAgentWriter("tcp://cloudwatch-agent:25888")
if err != nil {
	return err
}
defer agent.Close()

logger := emf.New(emf.WithWriter(agent), emf.WithLogGroup("my-logs"))
```

Nothing goes to stdout, so anything that reads it, such as a log shipper, the ECS `awslogs` driver or a
test, doesn't see the lines. For those, use `emf.WithWriter(os.Stdout)`.

- **Reconnecting:** if the connection breaks, such as when the agent restarts, the next write
  connects again and sends its line on the new connection.
- **Lost lines:** nothing is kept to send later. If the agent isn't running, the line is lost and the
  error goes to the [error handler](#spec-compliance-and-errors), so set one. The agent doesn't
  confirm lines, so one written just as it stops can be lost without an error.
- **Timeouts:** connecting and writing each time out after a second. After a timeout, writes fail at
  once for 10 seconds, so an agent that can't be reached doesn't slow down everything that logs.
- **UDP:** a line must fit in one datagram, which is at most 65,507 bytes, and less on some systems.
  CloudWatch accepts up to 1 MB. A longer line isn't sent, and is reported. Lines can also be lost on
  the way without an error, so use TCP unless you need UDP.

### Settings from the environment

The official AWS libraries are configured with `AWS_EMF_*` environment variables. This library reads
the same ones, so services in different languages can share their settings:

| Variable                  | What it sets                                 | Set in code with          |
|---------------------------|----------------------------------------------|---------------------------|
| `AWS_EMF_NAMESPACE`       | Namespace, instead of `aws-embedded-metrics` | `Namespace`               |
| `AWS_EMF_SERVICE_NAME`    | Value of the default dimension `ServiceName` | a dimension with that key |
| `AWS_EMF_SERVICE_TYPE`    | Value of the default dimension `ServiceType` | a dimension with that key |
| `AWS_EMF_LOG_GROUP_NAME`  | Log group for the CloudWatch agent           | `WithLogGroup`            |
| `AWS_EMF_LOG_STREAM_NAME` | Log stream for the CloudWatch agent          | -                         |

Values set in code win. The variables only replace defaults, so the service name and type do nothing
when there are no default dimensions to change: outside Lambda, EC2 and ECS, or with
`WithoutDimensions()`. An
empty variable is the same as one that isn't set, and one CloudWatch wouldn't accept is skipped and
reported to the error handler the first time the logger is used.

`WithoutEnvSettings()` stops the library reading these five. `AWS_EMF_ENVIRONMENT` (see
[EC2 and ECS defaults](#ec2-and-ecs-defaults)) and `AWS_EMF_AGENT_ENDPOINT` (see
[CloudWatch agent](#cloudwatch-agent)) are still read.

## Spec compliance and errors

Output always follows the [EMF specification](https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/CloudWatch_Embedded_Metric_Format_Specification.html).
Input that would break it is skipped, and the rest is still logged. This includes NaN or infinite
values, invalid names, unknown units, a name used for both a metric and a dimension, a property
value that can't be encoded as JSON, and a property key or value that would repeat a JSON key.

Some input is reported, but still written:

- **Timestamp:** CloudWatch only publishes metrics with a timestamp from 14 days in the past to
  2 hours in the future. It keeps a line outside that window as a log event, but won't turn it into
  metrics. A timestamp set with `WithTimestamp` or `SetTimestamp` is checked each time a line is
  written.
- **Size:** CloudWatch Logs rejects log lines over 1 MB, usually because of very large properties.
- **Replaced property:** a dimension or metric with the same key as a property replaces it. See
  [Properties](#properties).

Use `WithErrorHandler` to find out about any of these. The errors wrap `emf.ErrInvalid`:

```go
emf.New(emf.WithErrorHandler(func(err error) {
	if errors.Is(err, emf.ErrInvalid) {
		log.Println("metrics:", err)
	}
}))
```

### More than 100 metrics or values

A single call to `Log()` may write more than one line. The spec allows at most 100 metrics per log
event, and 100 values per metric, and CloudWatch drops every metric in an event that has more. So if
you log more than 100 metrics at once (across all contexts that share a line), or a metric with more
than 100 values, they are split across several lines. Contexts that disagree on a dimension value
are also written on separate lines, and each of those is split the same way. Every line keeps the
same timestamp and properties, and each metric keeps its own namespace, dimensions and dimension
values. If your code reads the output (in tests, for example), expect one or more lines per `Log()`.

## Upgrading from v1

v2 has the defaults of the official AWS libraries, so code that worked in v1 may write different
metrics, or write them somewhere else.

**1. Change the import path:**

```shell
go get github.com/dangrier/aws-embedded-metrics-golang/v2
```

```go
import "github.com/dangrier/aws-embedded-metrics-golang/v2/emf"
```

**2. Check what changes for you:**

| What                                                   | v1                                              | v2                                                     | To keep v1's behaviour                                          |
|--------------------------------------------------------|-------------------------------------------------|--------------------------------------------------------|-----------------------------------------------------------------|
| [Lambda default dimensions](#lambda-defaults)          | A set of their own                              | Added to each of your sets                             | `WithSeparateDefaultDimensions()`                               |
| [Lines outside Lambda](#cloudwatch-agent)              | stdout                                          | The CloudWatch agent                                   | `WithWriter(os.Stdout)`                                         |
| [EC2 and ECS](#ec2-and-ecs-defaults)                   | Nothing added                                   | Default dimensions and properties                      | `WithoutEnvironmentDetection()`                                 |
| [`Log()`](#reusing-a-logger)                           | Kept every value, and wrote the time of `New()` | Clears what it wrote, and writes the time it is called | A new logger for each `Log()`, with `WithTimestamp(time.Now())` |
| [`AWS_EMF_*` settings](#settings-from-the-environment) | Not read                                        | Read                                                   | `WithoutEnvSettings()`                                          |

- **Dashboards and alarms:** changed dimensions or namespaces mean new series. The old ones stop getting
  data, so update anything that uses them.
- **Calling `Log()` more than once:** each call now writes only the values added since the last one. If
  you relied on earlier values being written again, add them again. Also make contexts with
  `NewContext` again after each `Log()`, and set properties again.
- **Outside Lambda:** if no CloudWatch agent is running, the metrics are lost. Run one, or use
  `WithWriter(os.Stdout)` if something reads your program's stdout. Use `WithErrorHandler` to find out
  about lines that can't be sent.
- **On your own computer and in tests:** set `AWS_EMF_ENVIRONMENT=Local` to keep writing to stdout.
  Otherwise the first `Log()` may also wait up to a second while the library checks for EC2.
- **Reserved names:** a metric or property called `LogGroup`, `ServiceName` or `ServiceType` is now
  skipped and reported outside Lambda too. See [EC2 and ECS defaults](#ec2-and-ecs-defaults).

**3. Remove options that are now the default:** `WithMergedDefaultDimensions()`, `WithEnvSettings()` and
`WithEnvironmentDetection()` no longer exist. Delete them. `WithAgentWriter()` still works, but is only
needed in Lambda.

If your code calls `Log()` once for each logger, these options keep the rest of v1's behaviour, so you
can take the changes one at a time:

```go
emf.New(
	emf.WithWriter(os.Stdout),
	emf.WithSeparateDefaultDimensions(),
	emf.WithoutEnvSettings(),
	emf.WithoutEnvironmentDetection(),
)
```

## Concurrency

A `Logger` and its contexts are safe to use from several goroutines at once. Lines from concurrent
`Log()` calls are never mixed together. The error handler may be called from several goroutines
too, and it can safely use the logger.

## Development

Common tasks use [just](https://github.com/casey/just):

| Command              | What it does                                              |
|----------------------|-----------------------------------------------------------|
| `just check`         | Build, vet, lint and test, the same as CI                 |
| `just test-race`     | Tests with the race detector and coverage                 |
| `just fuzz [time]`   | Fuzz the output against the EMF spec (default 1 minute)   |
| `just bench`         | Run the benchmarks                                        |
| `just bench-compare` | Compare benchmarks with `main`, and fail on a regression  |
| `just scan`          | Scan for known vulnerabilities with Grype and govulncheck |
| `just fmt`           | Format the code                                           |

## Contributing

Pull requests are welcome. For major changes, please open an issue first to discuss what you would
like to change. Please make sure to update tests.

## License

[MIT](LICENSE)
