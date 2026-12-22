package emf

import "os"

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

// Destination returns where l writes: stdout, the endpoint of an agent, or
// another writer.
func Destination(l *Logger) string {
	if w, ok := l.out.(*AgentWriter); ok {
		return w.network + "://" + w.address
	}
	if l.out == os.Stdout {
		return "stdout"
	}
	return "other"
}
