package emf

// UseEC2Metadata makes detection read url instead of the real EC2 metadata
// service, and forgets any metadata already read. It returns a func that
// puts the real one back.
func UseEC2Metadata(url string) (restore func()) {
	set := func(url string) {
		metadataLookups.Lock()
		defer metadataLookups.Unlock()
		metadataLookups.byURL = nil
		ec2MetadataURL = url
	}
	real := ec2MetadataURL
	set(url)
	return func() { set(real) }
}

// AgentEndpoint returns the endpoint l writes to.
func AgentEndpoint(l *Logger) string {
	w := l.out.(*AgentWriter)
	return w.network + "://" + w.address
}
