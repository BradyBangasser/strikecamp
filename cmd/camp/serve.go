package main

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"strikecamp/internal/sandbox/proxy"
	"strikecamp/internal/sandbox/staging"
)

// stagingServeCmd runs inside the staging container only.
func stagingServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "_staging-serve",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   func(cmd *cobra.Command, args []string) error { stopOnSignal(); return staging.Serve() },
	}
}

// proxyServeCmd runs inside the proxy container only.
func proxyServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "_proxy-serve",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   func(cmd *cobra.Command, args []string) error { stopOnSignal(); return proxy.Serve() },
	}
}

// stopOnSignal gives the servers back the default action for SIGTERM and
// SIGINT (exit). main catches them for camp's own cleanup, which a server
// doesn't need; without this, podman stop waits out its whole timeout.
func stopOnSignal() { signal.Reset(os.Interrupt, syscall.SIGTERM) }
