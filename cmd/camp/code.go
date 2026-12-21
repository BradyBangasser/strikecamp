package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
)

func codeCmd() *cobra.Command {
	var browserBin string
	var printOnly bool
	c := &cobra.Command{
		Use:   "code <name>",
		Short: "Open the project in VS Code, in its own window",
		Long: `Opens the project's VS Code (Microsoft's code serve-web, in a sidecar
container from the project's image, on its volume) in a throwaway
browser profile. camp open starts it when your VS Code settings are on
the dotfiles list (the vscode bundle in camp setup); otherwise this
starts it. The first time, camp asks you to accept Microsoft's
VS Code Server license.

The sidecar is isolated like the dev container: its port is on
127.0.0.1 and needs a token, and its proxy allows the project's
allowlist plus VS Code's update and marketplace hosts.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st := term.Style()
			opened := func() {
				fmt.Printf("  %s VS Code for %s is open in its own window %s\n", st.Green("✓"), args[0],
					st.Dim("(close it, or press Ctrl-C, to finish)"))
			}
			url, err := flow.Code(cmd.Context(), args[0], flow.CodeOptions{UI: terminal(), Browser: browserBin, NoOpen: printOnly, Opened: opened})
			if err != nil {
				return err
			}
			if printOnly {
				fmt.Println(url)
			}
			return nil
		},
	}
	c.Flags().StringVar(&browserBin, "browser", "", "Chromium-based browser to use (default: found automatically)")
	c.Flags().BoolVar(&printOnly, "print-url", false, "start VS Code and print its URL (with its token) instead of opening a browser")
	return c
}
