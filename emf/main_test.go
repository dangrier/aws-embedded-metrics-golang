package emf_test

import (
	"os"
	"strings"
	"testing"
)

// TestMain clears the variables New reads, so the tests pass wherever they
// run, and stops loggers without a writer or environment of their own from
// calling the real EC2 metadata service.
func TestMain(m *testing.M) {
	for _, env := range os.Environ() {
		name, _, _ := strings.Cut(env, "=")
		if strings.HasPrefix(name, "AWS_EMF_") || strings.HasPrefix(name, "AWS_LAMBDA_") ||
			strings.HasPrefix(name, "ECS_CONTAINER_METADATA_URI") || name == "FLUENT_HOST" || name == "_X_AMZN_TRACE_ID" {
			_ = os.Unsetenv(name)
		}
	}
	_ = os.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	os.Exit(m.Run())
}
