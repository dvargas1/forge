package main

import (
	"fmt"
	"os"

	"github.com/dvargas1/forge/internal/cli"
)

// Version is overridden at link time with -ldflags "-X main.Version=...".
var Version = "v1.0.0-dev"

func main() {
	root := cli.NewRootCmd(Version)
	if err := root.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
