// Package main provides the agent-run CLI tool for executing commands in parallel.
package main

import (
	"os"
	"os/signal"
	"syscall"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	// Set up real signal handling
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	code := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Environ(), sigChan)
	os.Exit(code)
}
