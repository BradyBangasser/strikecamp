package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/host/project"
	"strikecamp/internal/validate"
)

func extCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ext <name> [add|rm <publisher.name>...]",
		Short: "Show or change the VS Code extensions kept for a project",
		Long: `camp ext <name>                 list the extensions kept for the project
camp ext <name> add <id>...     keep extensions (publisher.name)
camp ext <name> rm <id>...      stop installing them

These are the ones you chose to keep when leaving the shell, plus any you
add here. The VS Code sidecar installs them at its next start, through its
own proxy; only the IDs are stored. Extensions from the project's languages
and the repo's devcontainer.json aren't listed here.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := project.Load(args[0])
			if err != nil {
				return err
			}
			if len(args) == 1 {
				if len(p.Extensions) == 0 {
					fmt.Println("  no extensions kept for " + p.Name)
				}
				for _, e := range p.Extensions {
					fmt.Println("  " + e)
				}
				return nil
			}
			ids := args[2:]
			if len(ids) == 0 || (args[1] != "add" && args[1] != "rm") {
				return fmt.Errorf("usage: `camp ext %s add|rm <publisher.name>...`", p.Name)
			}
			for i, id := range ids {
				ids[i] = strings.ToLower(id)
				if args[1] == "add" {
					if err := validate.ExtensionID(ids[i]); err != nil {
						return err
					}
				}
			}
			for _, id := range ids {
				if args[1] == "add" && !slices.Contains(p.Extensions, id) {
					p.Extensions = append(p.Extensions, id)
				}
				if args[1] == "rm" {
					p.Extensions = slices.DeleteFunc(p.Extensions, func(e string) bool { return e == id })
				}
			}
			if err := p.Save(); err != nil {
				return err
			}
			fmt.Println("  saved; the next VS Code sidecar start installs them (`camp open " + p.Name + "`)")
			return nil
		},
	}
}
