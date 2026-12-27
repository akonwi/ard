// Package gobuild builds a generated Go workspace by running the Go
// toolchain's compiler and linker itself (ADR 0090).
//
// The go command still builds the Go code people wrote: the standard library,
// modules, a project's ffi packages, and any package with cgo, assembly or
// embedded files. Ard compiles the packages it generated, keeps their
// archives in its own cache, and links the program.
package gobuild

import "errors"

// ErrUnsupported reports a build that Build does not reproduce, such as one
// with a GOFLAGS setting it does not apply. The caller builds it with the go
// command instead.
var ErrUnsupported = errors.New("gobuild: unsupported build")
