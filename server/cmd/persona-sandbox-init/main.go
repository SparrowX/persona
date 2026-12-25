//go:build linux

// Command persona-sandbox-init forwards the sandbox proxy and supervises its guest.
//
//persona:layer application
package main

import (
	"os"

	"github.com/nwverse/persona/server/internal/osproc/sandboxinit"
)

var version = "dev"

func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "version" {
		_, _ = os.Stdout.WriteString("persona-sandbox-init " + version + "\n")
		return
	}
	// Accept the same argument vector as the fallback and direct flag invocation.
	if len(args) > 0 && args[0] == sandboxinit.RunCommand {
		args = args[1:]
	}
	os.Exit(sandboxinit.Run(args, os.Stderr, sandboxinit.VerifyResources))
}
