package main

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"strikecamp/internal/sandbox/broker"
	"strikecamp/internal/sandbox/inner"
	"strikecamp/internal/sandbox/proxy"
	"strikecamp/internal/sandbox/relay"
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

// aiServeCmd and aiLoginCmd run inside the AI login broker only.
func aiServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "_ai-serve",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   func(cmd *cobra.Command, args []string) error { stopOnSignal(); return broker.Serve() },
	}
}

func aiLoginCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "_ai-login",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   func(cmd *cobra.Command, args []string) error { return broker.Receive(os.Stdin) },
	}
}

// relayServeCmd runs inside a port relay container only (Docker).
func relayServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "_relay-serve",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   func(cmd *cobra.Command, args []string) error { stopOnSignal(); return relay.Serve() },
	}
}

// netRelayServeCmd runs inside Apptainer containers only: it connects
// the container's loopback ports and camp's sockets.
func netRelayServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "_net-relay",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   func(cmd *cobra.Command, args []string) error { stopOnSignal(); return relay.ServeRoutes() },
	}
}

// innerSyncCmd and innerAgentCmd run inside a dev container only: they
// hand its working files, and the requests of its camp command, to the host.
func innerSyncCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "_sync",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			stopOnSignal()
			return inner.Sync(".", os.Stdin, os.Stdout)
		},
	}
}

func innerAgentCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "_agent",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			stopOnSignal()
			return inner.Agent(inner.SockPath, os.Stdin, os.Stdout)
		},
	}
}

// stopOnSignal gives the servers back the default action for SIGTERM and
// SIGINT (exit). main catches them for camp's own cleanup, which a server
// doesn't need; without this, podman stop waits out its whole timeout.
func stopOnSignal() { signal.Reset(os.Interrupt, syscall.SIGTERM) }
