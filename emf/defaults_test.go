package emf_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dangrier/aws-embedded-metrics-golang/v2/emf"
)

// TestDefaultWriter checks where lines go in each environment.
func TestDefaultWriter(t *testing.T) {
	const (
		stdout = "stdout"
		agent  = "tcp://127.0.0.1:25888"
	)
	lambda := map[string]string{"AWS_LAMBDA_FUNCTION_NAME": "fn"}
	ecs := map[string]string{"ECS_CONTAINER_METADATA_URI_V4": "{url}", "FLUENT_HOST": "::1"}

	for _, tc := range []struct {
		name     string
		env      map[string]string
		opts     []emf.LoggerOption
		override string // AWS_EMF_ENVIRONMENT
		endpoint string // AWS_EMF_AGENT_ENDPOINT
		expected string
	}{
		{name: "Lambda", env: lambda, expected: stdout},
		{name: "Lambda, without dimensions", env: lambda, opts: []emf.LoggerOption{emf.WithoutDimensions()}, expected: stdout},
		{name: "Lambda, with the agent", env: lambda, opts: []emf.LoggerOption{emf.WithAgentWriter()}, expected: agent},
		{name: "Lambda, with an endpoint", env: lambda, endpoint: "udp://127.0.0.1:1", expected: stdout},
		{name: "Lambda, override Agent", env: lambda, override: "Agent", expected: agent},
		{name: "override Lambda", override: "Lambda", expected: stdout},

		{name: "elsewhere", expected: agent},
		{name: "elsewhere, with an endpoint", endpoint: "udp://127.0.0.1:1", expected: "udp://127.0.0.1:1"},
		{name: "elsewhere, without dimensions", opts: []emf.LoggerOption{emf.WithoutDimensions()}, expected: agent},
		{name: "elsewhere, with a writer", opts: []emf.LoggerOption{emf.WithWriter(&bytes.Buffer{})}, expected: "other"},
		{name: "override Local", override: "Local", expected: stdout},
		{
			name: "override Local, without the options that read it", override: "local", expected: stdout,
			opts: []emf.LoggerOption{emf.WithoutEnvironmentDetection(), emf.WithoutEnvSettings()},
		},
		{name: "override Local, with the agent", override: "Local", opts: []emf.LoggerOption{emf.WithAgentWriter()}, expected: agent},
		{name: "override EC2", override: "EC2", expected: agent},

		{name: "ECS with FireLens", env: ecs, expected: "tcp://[::1]:25888"},
		{
			name: "ECS with FireLens, without detection", env: ecs, expected: "tcp://[::1]:25888",
			opts: []emf.LoggerOption{emf.WithoutEnvironmentDetection()},
		},
		{name: "ECS with FireLens and an endpoint", env: ecs, endpoint: "udp://127.0.0.1:1", expected: "udp://127.0.0.1:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &fakeMetadata{ecs: ecsDocument}
			useMetadata(t, m)
			for k, v := range tc.env {
				t.Setenv(k, strings.ReplaceAll(v, "{url}", m.URL+"/ecs"))
			}
			t.Setenv("AWS_EMF_ENVIRONMENT", tc.override)
			t.Setenv("AWS_EMF_AGENT_ENDPOINT", tc.endpoint)
			if got := emf.Destination(emf.New(tc.opts...)); got != tc.expected {
				t.Errorf("writes to %s, expected %s", got, tc.expected)
			}
		})
	}
}

// TestDefaults uses a logger without options that change what it writes, with
// everything in the environment that v2 reads by default and v1 didn't.
func TestDefaults(t *testing.T) {
	useMetadata(t, &fakeMetadata{ec2: ec2Document})
	agent := startAgent(t, "127.0.0.1:0")
	t.Setenv("AWS_EMF_AGENT_ENDPOINT", agent.endpoint())
	for k, v := range envSettings {
		t.Setenv(k, v)
	}

	emf.New(emf.WithErrorHandler(func(err error) { t.Error(err) })).Dimension("Service", "checkout").Metric("Orders", 1).Log()
	line := agent.next(t)
	assertCompliant(t, []byte(line))
	for _, want := range []string{
		`"Namespace":"env-namespace","Dimensions":[["LogGroup","ServiceName","ServiceType","Service"]]`,
		`"LogGroup":"env-group"`, `"ServiceName":"env-service"`, `"ServiceType":"env-type"`,
		`"LogGroupName":"env-group"`, `"LogStreamName":"env-stream"`, `"instanceId":"i-1"`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("expected %s in line: %s", want, line)
		}
	}
}

// TestLogClears checks that Log and Flush do the same: each writes only what
// was added since the last one, with the time it is called.
func TestLogClears(t *testing.T) {
	for name, write := range map[string]func(*emf.Logger){"Log": (*emf.Logger).Log, "Flush": (*emf.Logger).Flush} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var buf bytes.Buffer
				logger := emf.New(emf.WithWriter(&buf)).Namespace("api").Dimension("Operation", "GetItem")
				logger.Metric("Requests", 1).Property("requestId", "1")
				logger.NewContext().Namespace("billing").Metric("Charges", 1)
				time.Sleep(time.Hour)
				first := time.Now().UnixMilli()
				write(logger)
				write(logger) // nothing to write
				time.Sleep(time.Hour)
				second := time.Now().UnixMilli()
				logger.Metric("Requests", 1)
				write(logger)

				const directive = `{"Namespace":"api","Dimensions":[["Operation"]],"Metrics":[{"Name":"Requests","Unit":"None"}]}`
				want := fmt.Sprintf(`{"Charges":1,"Operation":"GetItem","Requests":1,"_aws":{"Timestamp":%d,"CloudWatchMetrics":[%s,`+
					`{"Namespace":"billing","Dimensions":[[]],"Metrics":[{"Name":"Charges","Unit":"None"}]}]},"requestId":"1"}`+"\n"+
					`{"Operation":"GetItem","Requests":1,"_aws":{"Timestamp":%d,"CloudWatchMetrics":[%s]}}`+"\n", first, directive, second, directive)
				if got := buf.String(); got != want {
					t.Errorf("got\n%s, expected\n%s", got, want)
				}
			})
		})
	}
}
