package main

import (
	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
)

func discardCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "discard <name>",
		Short: "Throw away a project's unpushed work and free its disk (the remote is untouched)",
		Long: "Deletes the project's containers and volumes, with whatever in them isn't on\n" +
			"its remote: uncommitted files, unpushed commits, data volumes. It lists what\n" +
			"would be lost and asks you to type the name. Its host config stays, so\n" +
			"camp open <name> starts again from the remote.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			term.Header("🗑", "Discarding "+args[0])
			return flow.Discard(cmd.Context(), args[0], flow.DiscardOptions{UI: term, Yes: yes})
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "don't ask to type the name")
	return c
}
