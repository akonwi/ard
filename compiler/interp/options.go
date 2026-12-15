package interp

import "io"

// WithAsync controls whether scripts may import ard/async. It is enabled by
// default. This option does not disable synchronous channel operations.
func WithAsync(enabled bool) Option {
	return func(e *Engine) { e.resolver.disableAsync = !enabled }
}

// WithStdout sets the writer used by the opt-in fmt print functions. The
// default (including a nil writer) is os.Stdout. Use io.Discard to suppress
// output. The writer must support concurrent use if programs print concurrently.
func WithStdout(w io.Writer) Option {
	return func(e *Engine) { e.resolver.SetStdout(w) }
}
