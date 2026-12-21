package main

import (
	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
)

func doneCmd() *cobra.Command {
	var o flow.DoneOptions
	c := &cobra.Command{
		Use:   "done <name>",
		Short: "Delete a project after checking nothing would be lost",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.UI = term
			term.Header("🔥", "Striking camp: "+args[0])
			if err := flow.Done(cmd.Context(), args[0], o); err != nil {
				return err
			}
			term.Banner(args[0]+" is deleted", []string{"nothing was lost: every commit is on the remote"})
			return nil
		},
	}
	c.Flags().BoolVar(&o.DiscardIgnored, "discard-ignored", false, "delete even if git-ignored files exist")
	c.Flags().StringArrayVar(&o.DiscardVolumes, "discard-volume", nil, "data volume you accept losing (repeatable)")
	return c
}
