package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
)

func pushCmd() *cobra.Command {
	var branch string
	c := &cobra.Command{
		Use:   "push <name>",
		Short: "Review a branch and push the commit you approve",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			term.Header("⛺", "Pushing "+args[0])
			res, err := flow.Push(cmd.Context(), args[0], branch, term)
			if err != nil {
				return err
			}
			if res.Pushed {
				term.Banner("Pushed "+res.Branch, []string{"commit " + res.Hash})
			} else {
				term.Info(fmt.Sprintf("the remote's %s is already at %s; nothing to push", res.Branch, res.Hash[:12]))
			}
			return nil
		},
	}
	c.Flags().StringVar(&branch, "branch", "", "branch to push (default: the project branch)")
	return c
}
