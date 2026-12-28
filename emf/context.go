package emf

import (
	"context"
	"io"
)

// loggerKey is the key of the Logger in a context.Context.
type loggerKey struct{}

// ContextWithLogger returns a copy of ctx that holds l, for
// LoggerFromContext to get back. Middleware can use it to make a Logger for
// each request, which handlers add to and the middleware logs at the end.
//
// ctx is a context.Context from the standard library. It isn't related to
// this package's Context, which adds metrics with their own namespace and
// dimensions to a Logger.
//
// A Logger already in ctx is replaced in the copy, and ctx itself isn't
// changed. If l is nil, the copy has no Logger.
func ContextWithLogger(ctx context.Context, l *Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, l)
}

// LoggerFromContext returns the Logger stored in ctx by ContextWithLogger.
// It is the same Logger, not a copy, so whatever stored it logs what is
// added here.
//
// It never returns nil. If ctx has no Logger, it returns a new one that
// discards everything, so code that adds metrics also works where nothing
// stored a Logger, such as in a test. Those metrics are lost, and nothing
// reports it.
func LoggerFromContext(ctx context.Context) *Logger {
	if l, _ := ctx.Value(loggerKey{}).(*Logger); l != nil {
		return l
	}
	// This isn't one shared Logger, because Log keeps every value, so its
	// values would build up for the life of the process.
	return New(WithWriter(io.Discard), WithoutDimensions())
}
