package emf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// envEnvironment names the environment instead of detecting it. The official
// AWS libraries read it too.
const envEnvironment = "AWS_EMF_ENVIRONMENT"

// environment is where the program runs, as far as New can tell without
// making a request.
type environment int

const (
	environmentOther  environment = iota // nothing to add
	environmentLocal                     // nothing to add, and lines go to stdout
	environmentLambda                    // Lambda
	environmentECS                       // an ECS container
	environmentEC2                       // an EC2 instance, from AWS_EMF_ENVIRONMENT
	environmentProbe                     // an EC2 instance if its metadata can be read, or nothing
)

const (
	unknownService = "Unknown" // as the official AWS libraries name it
	// metadataTimeout is the most time reading the metadata takes, over all
	// of its requests.
	metadataTimeout  = time.Second
	maxMetadataBytes = 1 << 20
)

// ec2MetadataURL is a variable so tests don't call the real one.
var ec2MetadataURL = "http://169.254.169.254"

// WithoutEnvironmentDetection leaves out the default dimensions and
// properties New adds on EC2 and ECS, and makes no requests for them. In
// Lambda, the defaults are the same with and without it. It doesn't change
// where lines are written.
//
// Without this option, New detects EC2 and ECS, as the official AWS libraries
// do. The default dimensions work like the ones in Lambda, so SetDimensions,
// ResetDimensions, WithSeparateDefaultDimensions and WithoutDimensions apply
// to them. They are LogGroup, ServiceName and ServiceType:
//
//   - On ECS, ServiceName is the image name without its registry, such as
//     checkout:1.4, and ServiceType is AWS::ECS::Container. The properties are
//     containerId, createdAt, startedAt, image, cluster and taskArn.
//   - On EC2, ServiceName is Unknown and ServiceType is AWS::EC2::Instance.
//     The properties are imageId, instanceId, instanceType, privateIp and
//     availabilityZone.
//   - Anywhere else, nothing is added.
//
// Set the service name yourself with AWS_EMF_SERVICE_NAME. Otherwise every service on EC2 has the same name, and
// on ECS each image tag makes a new series.
//
// LogGroup is the log group from WithLogGroup or AWS_EMF_LOG_GROUP_NAME. If neither
// sets one, it is the service name on ECS, and the service name followed by
// -metrics on EC2, and lines are sent to that log group by the CloudWatch
// agent. On ECS with FireLens (when FLUENT_HOST is set and
// AWS_EMF_AGENT_ENDPOINT isn't), the log router picks the log group, so there
// is no LogGroup dimension, and lines are sent to port 25888 of FLUENT_HOST.
//
// EC2 and ECS details come from their metadata endpoints. The first New in
// the process starts reading them in the background, and doesn't wait. The
// first Log or Flush waits until they are read, for at most a second after
// that New. The result, including a failure, is kept for the life of the
// process, so nothing waits again. Outside AWS, that one wait can be the full
// second. To avoid it, set AWS_EMF_ENVIRONMENT, or set
// AWS_EC2_METADATA_DISABLED to true, which the AWS SDKs read too.
//
// AWS_EMF_ENVIRONMENT says where the program runs, instead of detecting it.
// It is Lambda, ECS, EC2, Agent or Local, in any case. Agent and Local add
// nothing. Lambda and Local write to stdout, and the others to the CloudWatch
// agent. The variable is read with this option too. Any other value is reported to the error handler the first time
// the logger is used, and the environment is detected.
//
// The names of the default dimensions can't be used for a metric or
// property. Outside Lambda and ECS, this is so even where nothing is added,
// unless AWS_EMF_ENVIRONMENT or AWS_EC2_METADATA_DISABLED rules out EC2, so a
// name that works on your computer also works on EC2.
func WithoutEnvironmentDetection() LoggerOption {
	return func(l *Logger) {
		l.withoutDetection = true
	}
}

// detectEnvironment returns the environment from AWS_EMF_ENVIRONMENT, or
// from the variables Lambda and ECS set. It makes no requests. New calls it.
func (l *Logger) detectEnvironment() environment {
	switch override := os.Getenv(envEnvironment); strings.ToLower(override) {
	case "":
	case "lambda":
		return environmentLambda
	case "ecs":
		return environmentECS
	case "ec2":
		return environmentEC2
	case "agent", "default": // Python calls Agent "default"
		return environmentOther
	case "local":
		return environmentLocal
	default:
		l.registry.invalid("skipped %s %q: must be Lambda, ECS, EC2, Agent or Local", envEnvironment, override)
	}
	switch {
	case os.Getenv("AWS_LAMBDA_FUNCTION_NAME") != "":
		return environmentLambda
	case ecsMetadataURL() != "":
		return environmentECS
	case ec2MetadataDisabled():
		return environmentOther
	default:
		return environmentProbe
	}
}

func ec2MetadataDisabled() bool {
	return strings.EqualFold(os.Getenv("AWS_EC2_METADATA_DISABLED"), "true")
}

// ecsMetadataURL returns the address ECS gives each container for its
// metadata, or an empty string outside ECS.
func ecsMetadataURL() string {
	if url := os.Getenv("ECS_CONTAINER_METADATA_URI_V4"); url != "" {
		return url
	}
	return os.Getenv("ECS_CONTAINER_METADATA_URI")
}

// fireLensHost returns the host of the FireLens log router next to an ECS
// container, or an empty string if there is none, or if
// AWS_EMF_AGENT_ENDPOINT says to use something else.
func fireLensHost() string {
	if os.Getenv(envAgentEndpoint) != "" {
		return ""
	}
	return os.Getenv("FLUENT_HOST")
}

// agentEndpointIn returns the endpoint for the writer New makes.
func agentEndpointIn(env environment) string {
	if host := fireLensHost(); env == environmentECS && host != "" {
		return "tcp://" + net.JoinHostPort(host, "25888")
	}
	return agentEndpoint()
}

// detection is what a logger needs to add the EC2 or ECS defaults once the
// metadata is read.
type detection struct {
	environment environment
	metadata    *metadataLookup // nil if there is nothing to read
	// serviceName and serviceType are from the settings, or empty.
	serviceName, serviceType string
	noLogGroup               bool // for FireLens
	applied                  bool
}

// startDetection starts reading the metadata, or uses what was already read.
// Until it is read, the logger has default dimensions with no values, which
// are enough to check names and build dimension sets. New calls it, before
// making the default context.
func (l *Logger) startDetection(env environment) {
	d := &detection{environment: env}
	if !l.withoutEnvSettings {
		d.serviceName = l.envSetting(envServiceName, maxDimensionValueLen, "")
		d.serviceType = l.envSetting(envServiceType, maxDimensionValueLen, "")
	}
	if env == environmentECS {
		d.noLogGroup = fireLensHost() != ""
		if url := ecsMetadataURL(); url != "" {
			d.metadata = lookUpMetadata(url, readECSMetadata)
		}
	} else if !ec2MetadataDisabled() {
		d.metadata = lookUpMetadata(ec2MetadataURL, readEC2Metadata)
	}
	l.detection = d
	l.defaults = pendingDefaults[boolIndex(!d.noLogGroup)][boolIndex(!l.separateDefaults)]
}

// pendingDefaults are the defaults of a logger until its environment is
// known, without and with LogGroup, and without and with merging. They have
// the right keys, but a line is never built with their empty values.
var pendingDefaults = func() (pending [2][2]*defaultDimensions) {
	for i, set := range []DimensionSet{{"ServiceName", "ServiceType"}, {"LogGroup", "ServiceName", "ServiceType"}} {
		for j, merge := range []bool{false, true} {
			pending[i][j] = &defaultDimensions{set: set, merge: merge, sets: []DimensionSet{set}}
		}
	}
	return pending
}()

func boolIndex(b bool) int {
	if b {
		return 1
	}
	return 0
}

// awaitDetection waits for the metadata, which takes at most
// metadataTimeout. It must be called without holding the registry lock.
func (l *Logger) awaitDetection() {
	if l.detection != nil && l.detection.metadata != nil {
		<-l.detection.metadata.done
	}
}

// applyDetection replaces the logger's pending default dimensions with ones
// that have values, or with none, and adds the default properties. It does
// nothing after the first time. It must be called after awaitDetection, while
// holding the registry lock.
func (l *Logger) applyDetection() {
	d := l.detection
	if d == nil || d.applied {
		return
	}
	d.applied = true

	var found *metadata
	if d.metadata != nil {
		found = d.metadata.found
	}
	if found == nil {
		if d.environment == environmentProbe {
			l.replaceDefaults(nil)
			return
		}
		found = &metadata{}
	}
	for _, p := range found.properties {
		if p.value != "" {
			l.setDefaultProperty(p.key, p.value)
		}
	}

	name, typ, suffix := d.serviceName, d.serviceType, "-metrics"
	if name == "" {
		name = found.serviceName
	}
	if !validString(name, maxDimensionValueLen) {
		name = unknownService
	}
	if typ == "" {
		typ = "AWS::EC2::Instance"
		if d.environment == environmentECS {
			typ = "AWS::ECS::Container"
		}
	}
	if d.environment == environmentECS {
		if host := hostname(); host != "" {
			l.setDefaultProperty("containerId", host)
		}
		suffix = ""
	}

	logGroup := ""
	if !d.noLogGroup {
		logGroup = name + suffix
		if !validString(logGroup, maxLogNameLen) {
			logGroup = unknownService + suffix
		}
		if l.logGroupName == "" && !l.logGroupSet {
			l.logGroupName = logGroup
		} else if validString(l.logGroupName, maxDimensionValueLen) {
			logGroup = l.logGroupName
		}
	}
	l.replaceDefaults(newDefaultDimensions(logGroup, name, typ, !l.separateDefaults))
}

// hostname is the container's ID on ECS, unless the task definition sets it.
var hostname = sync.OnceValue(func() string {
	host, _ := os.Hostname() // empty if it fails
	return host
})

// replaceDefaults replaces the default dimensions of the logger, and of its
// contexts that haven't dropped them. defaults must have the same keys as the
// ones it replaces, or be nil. It must be called while holding the registry
// lock. Without defaults, a context's written sets are no longer used.
func (l *Logger) replaceDefaults(defaults *defaultDimensions) {
	for c := range l.allContexts() {
		if c.defaults != nil {
			c.defaults = defaults
		}
	}
	l.defaults = defaults
}

// metadata is what is read from a metadata endpoint.
type metadata struct {
	serviceName string // empty if the metadata has none
	properties  []property
}

type property struct {
	key, value string
}

// metadataLookup is a metadata endpoint being read. found is set before done
// is closed, and stays nil if the metadata can't be read.
type metadataLookup struct {
	done  chan struct{}
	found *metadata
}

// metadataLookups holds every lookup made, by URL, so each endpoint is read
// once in the life of the process.
var metadataLookups struct {
	sync.Mutex
	byURL map[string]*metadataLookup
}

// lookUpMetadata starts reading url in the background, unless that was
// already started.
func lookUpMetadata(url string, read func(context.Context, string) (*metadata, error)) *metadataLookup {
	metadataLookups.Lock()
	defer metadataLookups.Unlock()
	if lookup, ok := metadataLookups.byURL[url]; ok {
		return lookup
	}
	lookup := &metadataLookup{done: make(chan struct{})}
	if metadataLookups.byURL == nil {
		metadataLookups.byURL = make(map[string]*metadataLookup)
	}
	metadataLookups.byURL[url] = lookup
	go func() {
		defer close(lookup.done)
		ctx, cancel := context.WithTimeout(context.Background(), metadataTimeout)
		defer cancel()
		// An error isn't reported, since outside AWS it is expected.
		if found, err := read(ctx, url); err == nil {
			lookup.found = found
		}
	}()
	return lookup
}

// readEC2Metadata reads the instance's identity document with IMDSv2, which
// needs a token.
func readEC2Metadata(ctx context.Context, url string) (*metadata, error) {
	token, err := metadataRequest(ctx, http.MethodPut, url+"/latest/api/token", "X-aws-ec2-metadata-token-ttl-seconds", "60")
	if err != nil {
		return nil, err
	}
	body, err := metadataRequest(ctx, http.MethodGet, url+"/latest/dynamic/instance-identity/document", "X-aws-ec2-metadata-token", string(token))
	if err != nil {
		return nil, err
	}
	var doc struct {
		ImageID          string `json:"imageId"`
		InstanceID       string `json:"instanceId"`
		InstanceType     string `json:"instanceType"`
		PrivateIP        string `json:"privateIp"`
		AvailabilityZone string `json:"availabilityZone"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	if doc.InstanceID == "" {
		return nil, errors.New("no instance ID")
	}
	return &metadata{properties: []property{
		{"imageId", doc.ImageID},
		{"instanceId", doc.InstanceID},
		{"instanceType", doc.InstanceType},
		{"privateIp", doc.PrivateIP},
		{"availabilityZone", doc.AvailabilityZone},
	}}, nil
}

// readECSMetadata reads the container's metadata.
func readECSMetadata(ctx context.Context, url string) (*metadata, error) {
	body, err := metadataRequest(ctx, http.MethodGet, url, "", "")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Image     string
		CreatedAt string
		StartedAt string
		Labels    map[string]string
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	return &metadata{
		// 123456789012.dkr.ecr.eu-west-1.amazonaws.com/shop/checkout:1.4 is
		// checkout:1.4
		serviceName: doc.Image[strings.LastIndexByte(doc.Image, '/')+1:],
		properties: []property{
			{"createdAt", doc.CreatedAt},
			{"startedAt", doc.StartedAt},
			{"image", doc.Image},
			{"cluster", doc.Labels["com.amazonaws.ecs.cluster"]},
			{"taskArn", doc.Labels["com.amazonaws.ecs.task-arn"]},
		},
	}, nil
}

// metadataRequest makes a request with an optional header, and returns the
// body of a successful response.
func metadataRequest(ctx context.Context, method, url, header, value string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	if header != "" {
		req.Header.Set(header, value)
	}
	// Metadata is only for this machine, so it never goes through a proxy
	// or follows a redirect. The connection isn't needed again.
	client := http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("status %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes))
}
