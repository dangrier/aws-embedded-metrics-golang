package emf_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dangrier/aws-embedded-metrics-golang/emf"
)

const (
	ec2Document = `{"accountId":"123456789012","imageId":"ami-1","instanceId":"i-1","instanceType":"t3.micro","privateIp":"10.0.0.1","availabilityZone":"eu-west-1a"}`
	ecsDocument = `{"DockerId":"abc","Image":"123456789012.dkr.ecr.eu-west-1.amazonaws.com/shop/checkout:1.4","CreatedAt":"2026-01-01T00:00:00Z","StartedAt":"2026-01-01T00:00:01Z",
		"Labels":{"com.amazonaws.ecs.cluster":"main","com.amazonaws.ecs.task-arn":"arn:aws:ecs:eu-west-1:123456789012:task/main/1"}}`
)

// fakeMetadata stands in for the EC2 and ECS metadata endpoints.
type fakeMetadata struct {
	*httptest.Server
	ec2, ecs string        // the documents, or empty for a 404
	delay    time.Duration // before each response
	requests atomic.Int32
}

// useMetadata makes detection use m, and clears the variables that would
// change what is detected.
func useMetadata(t *testing.T, m *fakeMetadata) {
	t.Helper()
	m.Server = httptest.NewServer(m)
	t.Cleanup(m.Close)
	t.Cleanup(emf.UseEC2Metadata(m.URL))
	for _, name := range []string{
		"AWS_LAMBDA_FUNCTION_NAME", "AWS_EMF_ENVIRONMENT", "AWS_EC2_METADATA_DISABLED", "FLUENT_HOST",
		"ECS_CONTAINER_METADATA_URI", "ECS_CONTAINER_METADATA_URI_V4", "AWS_EMF_AGENT_ENDPOINT",
	} {
		t.Setenv(name, "")
	}
}

func (m *fakeMetadata) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.requests.Add(1)
	select {
	case <-time.After(m.delay):
	case <-r.Context().Done():
	}
	body := ""
	switch r.Method + " " + r.URL.Path {
	case "PUT /latest/api/token":
		if m.ec2 != "" && r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds") != "" {
			body = "the-token"
		}
	case "GET /latest/dynamic/instance-identity/document":
		if r.Header.Get("X-aws-ec2-metadata-token") == "the-token" {
			body = m.ec2
		}
	case "GET /ecs":
		body = m.ecs
	}
	if body == "" {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write([]byte(body))
}

func TestEnvironmentDetection(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	defaultSet := []any{"LogGroup", "ServiceName", "ServiceType"}
	ec2Members := map[string]any{
		"LogGroup": "Unknown-metrics", "ServiceName": "Unknown", "ServiceType": "AWS::EC2::Instance",
		"imageId": "ami-1", "instanceId": "i-1", "instanceType": "t3.micro", "privateIp": "10.0.0.1", "availabilityZone": "eu-west-1a",
	}
	ecsMembers := map[string]any{
		"LogGroup": "checkout:1.4", "ServiceName": "checkout:1.4", "ServiceType": "AWS::ECS::Container",
		"image":     "123456789012.dkr.ecr.eu-west-1.amazonaws.com/shop/checkout:1.4",
		"createdAt": "2026-01-01T00:00:00Z", "startedAt": "2026-01-01T00:00:01Z", "containerId": hostname,
		"cluster": "main", "taskArn": "arn:aws:ecs:eu-west-1:123456789012:task/main/1",
	}
	// with returns a copy of members with changes. A nil value removes one.
	with := func(members, changes map[string]any) map[string]any {
		out := map[string]any{}
		for _, m := range []map[string]any{members, changes} {
			for k, v := range m {
				if v == nil {
					delete(out, k)
				} else {
					out[k] = v
				}
			}
		}
		return out
	}

	tcs := []struct {
		name      string
		ec2, ecs  string
		env       map[string]string // {url} is the ECS metadata address
		opts      []emf.LoggerOption
		off       bool // without WithEnvironmentDetection
		given     func(*emf.Logger)
		sets      []any // [[]] if nil
		members   map[string]any
		logGroup  any // nil if there is none
		noRequest bool
	}{
		{
			name: "off",
			ec2:  ec2Document,
			ecs:  ecsDocument,
			env:  map[string]string{"ECS_CONTAINER_METADATA_URI_V4": "{url}", "AWS_EMF_ENVIRONMENT": "EC2"},
			off:  true, noRequest: true,
		},
		{name: "nothing found"},
		{
			name: "nothing found, with a dimension",
			given: func(l *emf.Logger) {
				l.Dimension("Service", "checkout")
			},
			sets:    []any{[]any{"Service"}},
			members: map[string]any{"Service": "checkout"},
		},
		{
			name: "nothing found, with a merged dimension",
			opts: []emf.LoggerOption{emf.WithMergedDefaultDimensions()},
			given: func(l *emf.Logger) {
				l.Dimension("Service", "checkout")
			},
			sets:    []any{[]any{"Service"}},
			members: map[string]any{"Service": "checkout"},
		},
		{name: "not an identity document", ec2: "<html>"},
		{name: "no instance ID", ec2: "{}"},
		{
			name: "EC2", ec2: ec2Document,
			sets: []any{defaultSet}, members: ec2Members, logGroup: "Unknown-metrics",
		},
		{
			name: "EC2, with a dimension", ec2: ec2Document,
			given: func(l *emf.Logger) { l.Dimension("Service", "checkout") },
			sets:  []any{defaultSet, []any{"Service"}}, logGroup: "Unknown-metrics",
			members: with(ec2Members, map[string]any{"Service": "checkout"}),
		},
		{
			name: "EC2, with a merged dimension", ec2: ec2Document,
			opts:  []emf.LoggerOption{emf.WithMergedDefaultDimensions()},
			given: func(l *emf.Logger) { l.Dimension("Service", "checkout") },
			sets:  []any{append(defaultSet[:3:3], "Service")}, logGroup: "Unknown-metrics",
			members: with(ec2Members, map[string]any{"Service": "checkout"}),
		},
		{
			name: "EC2, without the default dimensions", ec2: ec2Document,
			given:    func(l *emf.Logger) { l.ResetDimensions(false) },
			members:  with(ec2Members, map[string]any{"LogGroup": nil, "ServiceName": nil, "ServiceType": nil}),
			logGroup: "Unknown-metrics",
		},
		{
			name: "EC2, with members of its own", ec2: ec2Document,
			given: func(l *emf.Logger) {
				l.Dimension("ServiceName", "mine").Property("instanceId", "mine").Metric("imageId", 1)
			},
			sets: []any{defaultSet, []any{"ServiceName"}}, logGroup: "Unknown-metrics",
			members: with(ec2Members, map[string]any{"ServiceName": "mine", "instanceId": "mine", "imageId": 1.0}),
		},
		{
			name: "EC2, with settings", ec2: ec2Document,
			env:  map[string]string{"AWS_EMF_SERVICE_NAME": "checkout", "AWS_EMF_SERVICE_TYPE": "api"},
			opts: []emf.LoggerOption{emf.WithEnvSettings()},
			sets: []any{defaultSet}, logGroup: "checkout-metrics",
			members: with(ec2Members, map[string]any{"LogGroup": "checkout-metrics", "ServiceName": "checkout", "ServiceType": "api"}),
		},
		{
			name: "EC2, settings not turned on", ec2: ec2Document,
			env:  map[string]string{"AWS_EMF_SERVICE_NAME": "checkout"},
			sets: []any{defaultSet}, members: ec2Members, logGroup: "Unknown-metrics",
		},
		{
			name: "EC2, with a log group", ec2: ec2Document,
			opts: []emf.LoggerOption{emf.WithLogGroup("my-logs")},
			sets: []any{defaultSet}, members: with(ec2Members, map[string]any{"LogGroup": "my-logs"}), logGroup: "my-logs",
		},
		{
			name: "EC2, with an empty log group", ec2: ec2Document,
			opts: []emf.LoggerOption{emf.WithLogGroup("")},
			sets: []any{defaultSet}, members: ec2Members,
		},
		{
			name: "EC2, without dimensions", ec2: ec2Document,
			opts: []emf.LoggerOption{emf.WithoutDimensions()}, noRequest: true,
		},
		{
			name: "EC2 metadata disabled", ec2: ec2Document,
			env: map[string]string{"AWS_EC2_METADATA_DISABLED": "true"}, noRequest: true,
		},
		{
			name: "ECS", ec2: ec2Document, ecs: ecsDocument,
			env:  map[string]string{"ECS_CONTAINER_METADATA_URI_V4": "{url}", "ECS_CONTAINER_METADATA_URI": "http://127.0.0.1:1"},
			sets: []any{defaultSet}, members: ecsMembers, logGroup: "checkout:1.4",
		},
		{
			name: "ECS, version 3 endpoint", ecs: ecsDocument,
			env:  map[string]string{"ECS_CONTAINER_METADATA_URI": "{url}"},
			sets: []any{defaultSet}, members: ecsMembers, logGroup: "checkout:1.4",
		},
		{
			name: "ECS, metadata can't be read", ec2: ec2Document,
			env:  map[string]string{"ECS_CONTAINER_METADATA_URI": "{url}"},
			sets: []any{defaultSet}, logGroup: "Unknown",
			members: map[string]any{"LogGroup": "Unknown", "ServiceName": "Unknown", "ServiceType": "AWS::ECS::Container", "containerId": hostname},
		},
		{
			name: "ECS with FireLens", ecs: ecsDocument,
			env:     map[string]string{"ECS_CONTAINER_METADATA_URI": "{url}", "FLUENT_HOST": "127.0.0.1"},
			sets:    []any{defaultSet[1:]},
			members: with(ecsMembers, map[string]any{"LogGroup": nil}),
		},
		{
			name: "ECS with FireLens and an agent", ecs: ecsDocument,
			env: map[string]string{
				"ECS_CONTAINER_METADATA_URI": "{url}", "FLUENT_HOST": "127.0.0.1", "AWS_EMF_AGENT_ENDPOINT": "tcp://127.0.0.1:25888",
			},
			sets: []any{defaultSet}, members: ecsMembers, logGroup: "checkout:1.4",
		},
		{
			name: "Lambda", ec2: ec2Document,
			env:       map[string]string{"AWS_LAMBDA_FUNCTION_NAME": "fn", "AWS_LAMBDA_FUNCTION_VERSION": "1"},
			sets:      []any{defaultSet[1:]},
			members:   map[string]any{"ServiceName": "fn", "ServiceType": "AWS::Lambda::Function", "functionVersion": "1", "executionEnvironment": "", "logStreamId": "", "memorySize": ""},
			noRequest: true,
		},
		{
			name: "override: EC2 in ECS", ec2: ec2Document, ecs: ecsDocument,
			env:  map[string]string{"AWS_EMF_ENVIRONMENT": "EC2", "ECS_CONTAINER_METADATA_URI": "{url}"},
			sets: []any{defaultSet}, members: ec2Members, logGroup: "Unknown-metrics",
		},
		{
			name: "override: EC2, metadata can't be read",
			env:  map[string]string{"AWS_EMF_ENVIRONMENT": "ec2"},
			sets: []any{defaultSet}, logGroup: "Unknown-metrics",
			members: map[string]any{"LogGroup": "Unknown-metrics", "ServiceName": "Unknown", "ServiceType": "AWS::EC2::Instance"},
		},
		{
			name: "override: ECS with no metadata address",
			env:  map[string]string{"AWS_EMF_ENVIRONMENT": "ECS"},
			sets: []any{defaultSet}, logGroup: "Unknown", noRequest: true,
			members: map[string]any{"LogGroup": "Unknown", "ServiceName": "Unknown", "ServiceType": "AWS::ECS::Container", "containerId": hostname},
		},
		{
			name: "override: Lambda",
			env:  map[string]string{"AWS_EMF_ENVIRONMENT": "Lambda"},
			sets: []any{defaultSet[1:]}, noRequest: true,
			members: map[string]any{"ServiceName": "Unknown", "ServiceType": "AWS::Lambda::Function", "functionVersion": "", "executionEnvironment": "", "logStreamId": "", "memorySize": ""},
		},
		{
			name: "override: Local in Lambda",
			env:  map[string]string{"AWS_EMF_ENVIRONMENT": "Local", "AWS_LAMBDA_FUNCTION_NAME": "fn"}, noRequest: true,
		},
		{
			name: "override: Agent on EC2", ec2: ec2Document,
			env: map[string]string{"AWS_EMF_ENVIRONMENT": "Agent"}, noRequest: true,
		},
	}

	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			m := &fakeMetadata{ec2: tc.ec2, ecs: tc.ecs}
			useMetadata(t, m)
			for k, v := range tc.env {
				t.Setenv(k, strings.ReplaceAll(v, "{url}", m.URL+"/ecs"))
			}
			// Trace headers and Lambda variables set outside the test would
			// add members.
			for _, name := range []string{"_X_AMZN_TRACE_ID", "AWS_EXECUTION_ENV", "AWS_LAMBDA_FUNCTION_MEMORY_SIZE", "AWS_LAMBDA_LOG_STREAM_NAME"} {
				t.Setenv(name, "")
			}

			var buf bytes.Buffer
			opts := []emf.LoggerOption{emf.WithWriter(&buf), emf.WithErrorHandler(func(err error) { t.Error(err) })}
			if !tc.off {
				opts = append(opts, emf.WithEnvironmentDetection())
			}
			opts = append(opts, tc.opts...)

			// The first logger is made before the metadata is read, the
			// second after. Both write the same, on every flush.
			var requests int32
			for i := range 2 {
				l := emf.New(opts...)
				if tc.given != nil {
					tc.given(l)
				}
				l.Metric("Requests", 1).Flush()
				if i == 0 {
					requests = m.requests.Load()
				}
				line := buf.Bytes()
				assertCompliant(t, line)

				var root map[string]any
				if err := json.Unmarshal(line, &root); err != nil {
					t.Fatal(err)
				}
				aws := root["_aws"].(map[string]any)
				if got := aws["LogGroupName"]; got != tc.logGroup {
					t.Errorf("logger %d: LogGroupName is %v, expected %v", i, got, tc.logGroup)
				}
				sets := tc.sets
				if sets == nil {
					sets = []any{[]any{}}
				}
				if got := aws["CloudWatchMetrics"].([]any)[0].(map[string]any)["Dimensions"]; !reflect.DeepEqual(got, sets) {
					t.Errorf("logger %d: Dimensions are %v, expected %v", i, got, sets)
				}
				delete(root, "_aws")
				if expected := with(tc.members, map[string]any{"Requests": 1.0}); !reflect.DeepEqual(root, expected) {
					t.Errorf("logger %d: members are\n%v, expected\n%v", i, root, expected)
				}
				buf.Reset()
			}
			if got := m.requests.Load(); got != requests {
				t.Errorf("metadata was read again: %d requests, then %d", requests, got)
			}
			if tc.noRequest && requests > 0 {
				t.Errorf("made %d metadata requests, expected none", requests)
			}
		})
	}
}

// TestEnvironmentDetectionContexts adds contexts before the environment is
// known, and checks what each one writes.
func TestEnvironmentDetectionContexts(t *testing.T) {
	for _, found := range []bool{false, true} {
		for _, merged := range []bool{false, true} {
			t.Run(fmt.Sprintf("found %v, merged %v", found, merged), func(t *testing.T) {
				m := &fakeMetadata{delay: 20 * time.Millisecond}
				defaults := ""
				if found {
					m.ec2 = ec2Document
					defaults = `"LogGroup","ServiceName","ServiceType"`
				}
				useMetadata(t, m)
				var buf bytes.Buffer
				opts := []emf.LoggerOption{emf.WithWriter(&buf), emf.WithEnvironmentDetection()}
				if merged {
					opts = append(opts, emf.WithMergedDefaultDimensions())
				}
				l := emf.New(opts...)
				l.NewContext().Namespace("own").Dimension("a", "1").Dimension("b", "2").Metric("m1", 1)
				l.NewContext().Namespace("dropped").SetDimensions(false, []emf.Dimension{{Key: "c", Value: "3"}}).Metric("m2", 1)
				l.NewContext().Namespace("back").SetDimensions(false).ResetDimensions(true).Metric("m3", 1)
				l.Flush()
				l.NewContext().Namespace("later").Dimension("a", "1").Metric("m1", 1)
				l.Flush()

				own, later := `[["a"],["b"]]`, `[["a"]]`
				switch {
				case found && merged:
					own, later = `[[`+defaults+`,"a"],[`+defaults+`,"b"]]`, `[[`+defaults+`,"a"]]`
				case found:
					own, later = `[[`+defaults+`],["a"],["b"]]`, `[[`+defaults+`],["a"]]`
				}
				for _, want := range []string{
					`{"Namespace":"own","Dimensions":` + own,
					`{"Namespace":"dropped","Dimensions":[["c"]]`,
					`{"Namespace":"back","Dimensions":[[` + defaults + `]]`,
					`{"Namespace":"later","Dimensions":` + later,
				} {
					if !strings.Contains(buf.String(), want) {
						t.Errorf("expected %s in output: %s", want, buf.String())
					}
				}
				for line := range bytes.Lines(buf.Bytes()) {
					assertCompliant(t, line)
				}
			})
		}
	}
}

// TestEnvironmentDetectionSlow uses metadata endpoints that don't answer in
// time. New must not wait, and only the first flush in the process may.
func TestEnvironmentDetectionSlow(t *testing.T) {
	for _, ecs := range []bool{false, true} {
		t.Run(fmt.Sprintf("ECS %v", ecs), func(t *testing.T) {
			m := &fakeMetadata{ec2: ec2Document, ecs: ecsDocument, delay: time.Minute}
			useMetadata(t, m)
			if ecs {
				t.Setenv("ECS_CONTAINER_METADATA_URI_V4", m.URL+"/ecs")
			}
			timed := func(what string, limit time.Duration, fn func()) {
				t.Helper()
				start := time.Now()
				fn()
				if took := time.Since(start); took > limit {
					t.Errorf("%s took %v", what, took)
				}
			}
			var buf bytes.Buffer
			var l *emf.Logger
			timed("New", 200*time.Millisecond, func() {
				l = emf.New(emf.WithWriter(&buf), emf.WithEnvironmentDetection())
			})
			timed("adding a metric", 200*time.Millisecond, func() { l.Dimension("a", "b").Metric("Requests", 1) })
			timed("the first Flush", 3*time.Second, l.Flush)
			assertCompliant(t, buf.Bytes())
			timed("the next logger", 200*time.Millisecond, func() {
				emf.New(emf.WithWriter(&buf), emf.WithEnvironmentDetection()).Metric("Requests", 1).Log()
			})
			if got := strings.Contains(buf.String(), `"ServiceType":"AWS::ECS::Container"`); got != ecs {
				t.Errorf("has the ECS service type: %v, expected %v: %s", got, ecs, buf.String())
			}
			if n := m.requests.Load(); n != 1 {
				t.Errorf("made %d requests, expected 1", n)
			}
		})
	}
}

// TestEnvironmentDetectionConcurrent uses one logger, and makes others, from
// several goroutines while the metadata is read.
func TestEnvironmentDetectionConcurrent(t *testing.T) {
	m := &fakeMetadata{ec2: ec2Document, delay: 10 * time.Millisecond}
	useMetadata(t, m)
	var buf syncBuffer
	opts := []emf.LoggerOption{emf.WithWriter(&buf), emf.WithEnvironmentDetection(), emf.WithMergedDefaultDimensions()}
	shared := emf.New(opts...)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			shared.NewContext().Dimension("a", "b").Metric("Shared", 1)
			shared.Flush()
			emf.New(opts...).Dimension("a", "b").Metric("Own", 1).Log()
		})
	}
	wg.Wait()
	shared.Flush()

	lines := 0
	for line := range bytes.Lines(buf.buf.Bytes()) {
		lines++
		assertCompliant(t, line)
		if !bytes.Contains(line, []byte(`"Dimensions":[["LogGroup","ServiceName","ServiceType","a"]]`)) {
			t.Errorf("defaults missing: %s", line)
		}
	}
	if lines < 21 {
		t.Errorf("expected at least 21 lines, got %d", lines)
	}
	if n := m.requests.Load(); n != 2 {
		t.Errorf("made %d requests, expected 2", n)
	}
}

// TestEnvironmentDetectionReservedNames checks that the names of the default
// dimensions are reserved wherever EC2 isn't ruled out, before and after the
// detection finds nothing.
func TestEnvironmentDetectionReservedNames(t *testing.T) {
	for _, tc := range []struct {
		env      map[string]string
		reserved bool
	}{
		{nil, true},
		{map[string]string{"AWS_EMF_ENVIRONMENT": "Local"}, false},
		{map[string]string{"AWS_EC2_METADATA_DISABLED": "true"}, false},
	} {
		t.Run(fmt.Sprint(tc.env), func(t *testing.T) {
			useMetadata(t, &fakeMetadata{})
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			var errs []error
			l := emf.New(emf.WithWriter(&bytes.Buffer{}), emf.WithEnvironmentDetection(), emf.WithErrorHandler(func(err error) {
				errs = append(errs, err)
			}))
			for range 2 {
				errs = nil
				l.Metric("LogGroup", 1).Property("ServiceName", "a").PropertyValue("ServiceType", 1)
				expected := 0
				if tc.reserved {
					expected = 3
				}
				if len(errs) != expected {
					t.Errorf("expected %d errors, got %v", expected, errs)
				}
				l.Metric("Requests", 1).Flush()
			}
		})
	}
}

func TestEnvironmentOverrideInvalid(t *testing.T) {
	useMetadata(t, &fakeMetadata{ec2: ec2Document})
	t.Setenv("AWS_EMF_ENVIRONMENT", "Azure")
	var buf bytes.Buffer
	var errs []error
	emf.New(emf.WithWriter(&buf), emf.WithEnvironmentDetection(), emf.WithErrorHandler(func(err error) {
		errs = append(errs, err)
	})).Metric("Requests", 1).Log()
	if len(errs) != 1 || !errors.Is(errs[0], emf.ErrInvalid) || !strings.Contains(errs[0].Error(), `AWS_EMF_ENVIRONMENT "Azure"`) {
		t.Errorf("expected an error about the variable, got %v", errs)
	}
	if !strings.Contains(buf.String(), `"instanceId":"i-1"`) {
		t.Errorf("environment not detected: %s", buf.String())
	}
}

// TestFireLensAgent checks that WithAgentWriter uses the log router next to
// an ECS container.
func TestFireLensAgent(t *testing.T) {
	m := &fakeMetadata{ecs: ecsDocument}
	useMetadata(t, m)
	t.Setenv("ECS_CONTAINER_METADATA_URI", m.URL+"/ecs")
	t.Setenv("FLUENT_HOST", "::1")
	for _, tc := range []struct {
		opts     []emf.LoggerOption
		env      string
		expected string
	}{
		{opts: []emf.LoggerOption{emf.WithEnvironmentDetection()}, expected: "tcp://[::1]:25888"},
		{opts: []emf.LoggerOption{emf.WithEnvironmentDetection()}, env: "udp://127.0.0.1:1", expected: "udp://127.0.0.1:1"},
		{expected: "tcp://127.0.0.1:25888"},
	} {
		t.Setenv("AWS_EMF_AGENT_ENDPOINT", tc.env)
		l := emf.New(append(tc.opts, emf.WithAgentWriter())...)
		if got := emf.AgentEndpoint(l); got != tc.expected {
			t.Errorf("endpoint is %s, expected %s", got, tc.expected)
		}
	}
}
