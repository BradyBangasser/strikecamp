package main

import (
	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
)

func closeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "close <name>",
		Short: "Save, push with your approval, and free the project's disk",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			term.Header("⛺", "Saving "+args[0])
			return flow.CloseAndReport(cmd.Context(), args[0], term)
		},
	}
}
