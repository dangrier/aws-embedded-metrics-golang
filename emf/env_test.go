package emf_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/dangrier/aws-embedded-metrics-golang/emf"
)

// envSettings has a value for every variable WithEnvSettings reads.
var envSettings = map[string]string{
	"AWS_EMF_NAMESPACE":       "env-namespace",
	"AWS_EMF_SERVICE_NAME":    "env-service",
	"AWS_EMF_SERVICE_TYPE":    "env-type",
	"AWS_EMF_LOG_GROUP_NAME":  "env-group",
	"AWS_EMF_LOG_STREAM_NAME": "env-stream",
}

// envLine is the parts of a log line that the settings change.
type envLine struct {
	ServiceName string
	ServiceType string
	AWS         struct {
		LogGroupName      string
		LogStreamName     string
		CloudWatchMetrics []struct {
			Namespace  string
			Dimensions [][]string
		}
	} `json:"_aws"`
}

func (l envLine) namespaces() []string {
	var namespaces []string
	for _, d := range l.AWS.CloudWatchMetrics {
		namespaces = append(namespaces, d.Namespace)
	}
	return namespaces
}

func TestEnvSettings(t *testing.T) {
	lambda := map[string]string{"AWS_LAMBDA_FUNCTION_NAME": "fn"}

	tcs := []struct {
		name  string
		env   []map[string]string
		opts  []emf.LoggerOption
		given func(*emf.Logger)

		namespaces               []string // aws-embedded-metrics if nil
		serviceName, serviceType string
		logGroup, logStream      string
	}{
		{
			name: "off",
			env:  []map[string]string{envSettings, lambda},
			// Nothing changes until the option is used.
			serviceName: "fn", serviceType: "AWS::Lambda::Function",
		},
		{
			name: "nothing set",
			env:  []map[string]string{lambda},
			opts: []emf.LoggerOption{emf.WithEnvSettings()},

			serviceName: "fn", serviceType: "AWS::Lambda::Function",
		},
		{
			name: "in Lambda",
			env:  []map[string]string{envSettings, lambda},
			opts: []emf.LoggerOption{emf.WithEnvSettings()},

			namespaces:  []string{"env-namespace"},
			serviceName: "env-service", serviceType: "env-type",
			logGroup: "env-group", logStream: "env-stream",
		},
		{
			name: "only the service name",
			env:  []map[string]string{{"AWS_EMF_SERVICE_NAME": "env-service"}, lambda},
			opts: []emf.LoggerOption{emf.WithEnvSettings()},

			serviceName: "env-service", serviceType: "AWS::Lambda::Function",
		},
		{
			name: "outside Lambda, there are no default dimensions to replace",
			env:  []map[string]string{envSettings},
			opts: []emf.LoggerOption{emf.WithEnvSettings()},

			namespaces: []string{"env-namespace"},
			logGroup:   "env-group", logStream: "env-stream",
		},
		{
			name: "without dimensions",
			env:  []map[string]string{envSettings, lambda},
			opts: []emf.LoggerOption{emf.WithEnvSettings(), emf.WithoutDimensions()},

			namespaces: []string{"env-namespace"},
			logGroup:   "env-group", logStream: "env-stream",
		},
		{
			name: "code wins",
			env:  []map[string]string{envSettings, lambda},
			opts: []emf.LoggerOption{emf.WithEnvSettings(), emf.WithLogGroup("code-group")},
			given: func(l *emf.Logger) {
				l.Namespace("code-namespace").Dimension("ServiceName", "code-service")
			},

			namespaces:  []string{"code-namespace"},
			serviceName: "code-service", serviceType: "env-type",
			logGroup: "code-group", logStream: "env-stream",
		},
		{
			name: "code wins, options in the other order",
			env:  []map[string]string{envSettings},
			opts: []emf.LoggerOption{emf.WithLogGroup("code-group"), emf.WithEnvSettings()},

			namespaces: []string{"env-namespace"},
			logGroup:   "code-group", logStream: "env-stream",
		},
		{
			name: "code can leave out the log group",
			env:  []map[string]string{envSettings},
			opts: []emf.LoggerOption{emf.WithLogGroup(""), emf.WithEnvSettings()},

			namespaces: []string{"env-namespace"},
			logStream:  "env-stream",
		},
		{
			name: "contexts",
			env:  []map[string]string{envSettings},
			opts: []emf.LoggerOption{emf.WithEnvSettings()},
			given: func(l *emf.Logger) {
				l.NewContext().Metric("a", 1)
				l.NewContext().Namespace("code-namespace").Metric("b", 1)
			},

			namespaces: []string{"env-namespace", "env-namespace", "code-namespace"},
			logGroup:   "env-group", logStream: "env-stream",
		},
	}

	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			for _, env := range tc.env {
				for k, v := range env {
					t.Setenv(k, v)
				}
			}
			var buf bytes.Buffer
			var errs []error
			opts := append([]emf.LoggerOption{
				emf.WithWriter(&buf),
				emf.WithErrorHandler(func(err error) { errs = append(errs, err) }),
			}, tc.opts...)
			l := emf.New(opts...)
			if tc.given != nil {
				tc.given(l)
			}
			l.Metric("Requests", 1).Flush()
			assertCompliant(t, buf.Bytes())
			if len(errs) > 0 {
				t.Errorf("expected no errors, got %v", errs)
			}

			var line envLine
			if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
				t.Fatal(err)
			}
			if tc.namespaces == nil {
				tc.namespaces = []string{"aws-embedded-metrics"}
			}
			if got := line.namespaces(); !slices.Equal(got, tc.namespaces) {
				t.Errorf("namespaces are %q, expected %q", got, tc.namespaces)
			}
			for _, v := range []struct{ key, got, expected string }{
				{"ServiceName", line.ServiceName, tc.serviceName},
				{"ServiceType", line.ServiceType, tc.serviceType},
				{"LogGroupName", line.AWS.LogGroupName, tc.logGroup},
				{"LogStreamName", line.AWS.LogStreamName, tc.logStream},
			} {
				if v.got != v.expected {
					t.Errorf("%s is %q, expected %q", v.key, v.got, v.expected)
				}
			}
		})
	}
}

// TestEnvSettingsAfterFlush checks that a flush keeps the settings, and that
// they are only read by New.
func TestEnvSettingsAfterFlush(t *testing.T) {
	for k, v := range envSettings {
		t.Setenv(k, v)
	}
	t.Setenv("AWS_LAMBDA_FUNCTION_NAME", "fn")
	var buf bytes.Buffer
	l := emf.New(emf.WithWriter(&buf), emf.WithEnvSettings())
	l.Metric("Requests", 1).Flush()
	first := buf.String()

	for k := range envSettings {
		t.Setenv(k, "changed")
	}
	buf.Reset()
	l.NewContext().Metric("Requests", 1)
	l.Flush()

	for _, out := range []string{first, buf.String()} {
		assertCompliant(t, []byte(out))
		for _, v := range envSettings {
			if !strings.Contains(out, `"`+v+`"`) {
				t.Errorf("expected %q in output: %s", v, out)
			}
		}
	}
}

// TestEnvSettingsInvalid checks that values CloudWatch wouldn't accept are
// skipped, and reported once New has returned, so the handler can use the
// logger.
func TestEnvSettingsInvalid(t *testing.T) {
	invalid := map[string]string{
		"AWS_EMF_NAMESPACE":       strings.Repeat("n", 256),
		"AWS_EMF_SERVICE_NAME":    "café",
		"AWS_EMF_SERVICE_TYPE":    " ",
		"AWS_EMF_LOG_GROUP_NAME":  strings.Repeat("g", 513),
		"AWS_EMF_LOG_STREAM_NAME": "a\nb",
	}
	for k, v := range invalid {
		t.Setenv(k, v)
	}
	t.Setenv("AWS_LAMBDA_FUNCTION_NAME", "fn")

	var buf bytes.Buffer
	var errs []error
	var l *emf.Logger
	l = emf.New(emf.WithWriter(&buf), emf.WithEnvSettings(), emf.WithErrorHandler(func(err error) {
		errs = append(errs, err)
		l.Property("handled", "yes")
	}))
	if len(errs) > 0 {
		t.Errorf("reported before New returned: %v", errs)
	}
	l.Metric("Requests", 1).Flush()

	if len(errs) != len(invalid) {
		t.Errorf("expected %d errors, got %v", len(invalid), errs)
	}
	for name := range invalid {
		if !slices.ContainsFunc(errs, func(err error) bool {
			return errors.Is(err, emf.ErrInvalid) && strings.Contains(err.Error(), name)
		}) {
			t.Errorf("no error for %s: %v", name, errs)
		}
	}

	assertCompliant(t, buf.Bytes())
	var line envLine
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if got := line.namespaces(); !slices.Equal(got, []string{"aws-embedded-metrics"}) {
		t.Errorf("namespaces are %q, expected the default", got)
	}
	if line.ServiceName != "fn" || line.ServiceType != "AWS::Lambda::Function" {
		t.Errorf("service is %q, %q, expected the defaults", line.ServiceName, line.ServiceType)
	}
	if line.AWS.LogGroupName != "" || line.AWS.LogStreamName != "" {
		t.Errorf("log group and stream are %q, %q, expected none", line.AWS.LogGroupName, line.AWS.LogStreamName)
	}
}
