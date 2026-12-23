package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

func toolsCmd() *cobra.Command {
	var remove, list bool
	c := &cobra.Command{
		Use:   "tools <name> [tool...]",
		Short: "Pick a project's or sandbox's languages, tools and AI agents",
		Long: "With only a name, shows a list to pick from: languages, command-line tools, AI\n" +
			"agents, or any package you type. Or name them: languages (" + project.KitKeys() + "),\n" +
			"agents (claude, copilot), tools and packages.\n\n" +
			"A language brings its toolchain, language server, VS Code extensions and its\n" +
			"registry on the allowlist; an agent the domains it talks to.\n\n" +
			"A project gets them in its image at the next camp open. A sandbox that's open\n" +
			"gets them right away. --remove takes tools off a project (the allowlist stays;\n" +
			"camp allow --remove changes it).",
		Example: "  camp tools myapp\n  camp tools myapp go claude\n  camp tools myapp --remove go",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := project.Load(args[0])
			if err != nil {
				return err
			}
			names := args[1:]
			switch {
			case remove && p.Sandbox:
				return errors.New("a sandbox keeps what's installed in it; remove packages inside it")
			case remove && len(names) == 0:
				return errors.New("--remove needs the tools to take away")
			case remove:
				if err := p.RemoveTools(names); err != nil {
					return err
				}
				term.Info("done; the next `camp open " + p.Name + "` uses an image without them")
				return nil
			case len(names) > 0:
				return flow.AddTools(cmd.Context(), p.Name, names, term)
			case !list && term.Interactive():
				err := flow.SetTools(cmd.Context(), p.Name, term)
				if errors.Is(err, review.ErrCancelled) {
					return errCancelled
				}
				return err
			}
			out := cmd.OutOrStdout()
			if len(p.ToolNames()) == 0 {
				fmt.Fprintf(out, "%s has no tools set up\n", p.Name)
			}
			for _, n := range p.ToolNames() {
				label := "package"
				if k, ok := project.FindKit(n); ok {
					label = k.Label
				} else if t, ok := project.FindTool(n); ok {
					label = t.Label
				}
				fmt.Fprintf(out, "%-10s %s\n", n, label)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&remove, "remove", false, "take the tools away")
	c.Flags().BoolVar(&list, "list", false, "only list what's set up")
	return c
}
