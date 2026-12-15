package main

import (
	"os"

	"github.com/akonwi/ard/compiler/cli"
)

func main() {
	os.Exit(cli.WithCPUProfile(func() int { return cli.Run(os.Args) }))
}
