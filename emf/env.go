package emf

import "os"

// Environment variables with settings, shared with the official AWS
// libraries.
const (
	envNamespace     = "AWS_EMF_NAMESPACE"
	envServiceName   = "AWS_EMF_SERVICE_NAME"
	envServiceType   = "AWS_EMF_SERVICE_TYPE"
	envLogGroupName  = "AWS_EMF_LOG_GROUP_NAME"
	envLogStreamName = "AWS_EMF_LOG_STREAM_NAME"
)

// defaultNamespace is the namespace of a context that isn't given one, in
// code or with AWS_EMF_NAMESPACE.
const defaultNamespace = "aws-embedded-metrics"

// maxLogNameLen is the longest log group or log stream name CloudWatch Logs
// allows.
const maxLogNameLen = 512

// WithoutEnvSettings stops New reading these settings from the environment.
// They are the ones the official AWS libraries are configured with, so
// services in different languages can share them:
//
//   - AWS_EMF_NAMESPACE is the namespace of each context that isn't given one
//     with Namespace, instead of aws-embedded-metrics.
//   - AWS_EMF_SERVICE_NAME and AWS_EMF_SERVICE_TYPE are the values of the
//     default dimensions ServiceName and ServiceType, instead of the function
//     name and AWS::Lambda::Function, or the values found on EC2 and ECS. They only replace those values, so they do nothing
//     when the logger has no default dimensions, such as with
//     WithoutDimensions.
//   - AWS_EMF_LOG_GROUP_NAME is the log group for the CloudWatch agent, unless
//     WithLogGroup sets one.
//   - AWS_EMF_LOG_STREAM_NAME is the log stream for the CloudWatch agent.
//
// Values set in code win, whatever the order of the options. A variable that
// is empty is the same as one that isn't set. One that CloudWatch wouldn't
// accept is skipped, and reported to the error handler the first time the
// logger is used. The variables are read once, by New.
//
// AWS_EMF_AGENT_ENDPOINT and AWS_EMF_ENVIRONMENT are still read with this
// option. See WithAgentWriter and WithoutEnvironmentDetection.
func WithoutEnvSettings() LoggerOption {
	return func(l *Logger) {
		l.withoutEnvSettings = true
	}
}

// envSetting returns the value of an environment variable, or fallback if it
// isn't set. A value that isn't valid is reported, and fallback is used. New
// calls it, before the logger is shared, so it doesn't need the registry
// lock. The error is kept until the logger is used, since the error handler
// may use the logger, and New hasn't returned it yet.
func (l *Logger) envSetting(name string, maxLen int, fallback string) string {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	if !validString(value, maxLen) {
		l.registry.invalid("skipped %s %q: must be 1 to %d printable ASCII characters, not only whitespace", name, value, maxLen)
		return fallback
	}
	return value
}
