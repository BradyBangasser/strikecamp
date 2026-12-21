package main

import (
	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
)

func browseCmd() *cobra.Command {
	var o flow.BrowseOptions
	c := &cobra.Command{
		Use:   "browse <name>",
		Short: "Open a project's site in a throwaway browser profile",
		Long: "Open http://127.0.0.1:<port>/ in a new Chromium-based browser profile with no logins, cookies,\n" +
			"extensions, sync or keyring. The profile is deleted when the browser closes. It can reach only\n" +
			"the project's published ports and, through the project's proxy, its allowlisted domains.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return flow.Browse(cmd.Context(), args[0], o)
		},
	}
	c.Flags().IntVar(&o.Port, "port", 0, "published port to open (default: the first)")
	c.Flags().StringVar(&o.Browser, "browser", "", "Chromium-based browser to run (default: $STRIKECAMP_BROWSER or the first found)")
	return c
}
