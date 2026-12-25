package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
)

func frontendForTest(filename, src string) (*air.Program, error) {
	return frontendWithOptions(filename, src, checker.CheckOptions{})
}

// singleOwnerFrontendForTest checks src as part of a project that turns the
// collector off.
func singleOwnerFrontendForTest(filename, src string) (*air.Program, error) {
	return frontendWithOptions(filename, src, checker.CheckOptions{SingleOwnerValues: true})
}

func frontendWithOptions(filename, src string, options checker.CheckOptions) (*air.Program, error) {
	res := parse.Parse([]byte(src), filename)
	if len(res.Errors) > 0 {
		return nil, fmt.Errorf("parse: %v", res.Errors[0])
	}
	options.GoResolver = NewHostResolver()
	options.TargetModules = Modules()
	options.Platform = platform.Platform{OS: "darwin", Arch: "arm64"}
	c := checker.New(filename, res.Program, nil, options)
	c.Check()
	if c.HasErrors() {
		return nil, fmt.Errorf("check: %v", c.Diagnostics()[0])
	}
	return air.Lower(c.Module())
}
