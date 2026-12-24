package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
)

func frontendForTest(filename, src string) (*air.Program, error) {
	res := parse.Parse([]byte(src), filename)
	if len(res.Errors) > 0 {
		return nil, fmt.Errorf("parse: %v", res.Errors[0])
	}
	c := checker.New(filename, res.Program, nil, checker.CheckOptions{
		GoResolver: NewHostResolver(),
		Platform:   platform.Platform{OS: "darwin", Arch: "arm64"},
	})
	c.Check()
	if c.HasErrors() {
		return nil, fmt.Errorf("check: %v", c.Diagnostics()[0])
	}
	return air.Lower(c.Module())
}
