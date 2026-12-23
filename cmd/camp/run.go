package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

// exitStatus is the app's exit status, passed on as camp's.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func runCmd() *cobra.Command {
	var live bool
	c := &cobra.Command{
		Use:   "run <name> [-- command...]",
		Short: "Build and run an open project's working files in a container of their own",
		Long: `Builds the project's working files, uncommitted ones included, and runs them in
a container apart from your dev container: no volume with your source, no
staging token, its own network and allowlist (camp allow <name> --run).

How it runs comes from the first of these at the top of the repo: compose.yaml,
Containerfile, Dockerfile; else the image devcontainer.json builds. EXPOSE gives
the ports, CMD the command. A new or changed run config is shown for approval
here; edits to code never are.

In the dev container, type just camp run.`,
		Example: "  camp run myapp\n  camp run myapp --live\n  camp run myapp -- npm test",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if n := cmd.ArgsLenAtDash(); len(args) > 1 && n != 1 {
				return fmt.Errorf("put the command after --, as in `camp run %s -- %s`", args[0], args[1])
			}
			o := flow.RunOptions{Out: os.Stdout, Cmd: args[1:], Live: live}
			if review.IsTerminal(os.Stdin.Fd()) {
				o.UI = term
			}
			code, err := flow.Run(cmd.Context(), args[0], o)
			if err != nil {
				return err
			}
			if code != 0 {
				return exitStatus(code)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&live, "live", false, "copy later edits into the running app (needs tar in its image)")
	return c
}

func stopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop <name>",
		Short: "Stop what camp run started",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return flow.StopRun(cmd.Context(), args[0], os.Stdout)
		},
	}
}

func envCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "env <name> [mine | repo]",
		Short: "Show or change whose dev container a project uses: yours or the repo's",
		Long: `mine  your OS (camp os) and packages, the same in every project
repo  what the repo's devcontainer.json says, shown for approval

It applies at the next camp open; your work is kept. camp run uses the project's
Containerfile either way.`,
		Args:      cobra.RangeArgs(1, 2),
		ValidArgs: []string{"mine", "repo"},
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := project.Load(args[0])
			if err != nil {
				return err
			}
			if err := p.NotSandbox(); err != nil {
				return err
			}
			if len(args) == 2 {
				switch args[1] {
				case "mine":
					p.Env = project.EnvMine
				case "repo":
					p.Env = ""
				default:
					return fmt.Errorf("unknown environment %q (mine or repo)", args[1])
				}
				if err := p.Save(); err != nil {
					return err
				}
			}
			if p.Env == project.EnvMine {
				fmt.Printf("%s: your own environment, %s\n", p.Name, describeImage(p.Image))
			} else {
				fmt.Printf("%s: the repo's devcontainer.json, if it has one\n", p.Name)
			}
			return nil
		},
	}
}
