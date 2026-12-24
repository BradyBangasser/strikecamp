package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/gh"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/validate"
)

func sandboxCmd() *cobra.Command {
	var o flow.SandboxOptions
	var code bool
	c := &cobra.Command{
		Use:     "sandbox [name]",
		Aliases: []string{"box"},
		Short:   "Make a container to play around in; save or delete it when you leave",
		Long: `Makes a container with your OS, packages and configs and opens a shell in it.
There's no repo and nothing to push. When you leave, you choose: save it (the
container stays, stopped, with what you installed) or delete it completely.

  camp sandbox                       pick tools for a new one, named box-1, ...
  camp sandbox demo                  open demo, or make it
  camp sandbox --tools go,ripgrep    with languages or packages installed
  camp sandbox --code                with VS Code beside the shell
  camp sandbox --ai claude           logged in (after camp login claude)
  camp sandbox --rm                  delete it at the end without asking
  camp sandbox list | rm <name>
  camp sandbox attach <name> <git-url> | --create   give it a remote: it becomes a project

--tools takes languages (` + project.KitKeys() + `), AI
agents (claude, copilot) and any package name, and skips the picker (--tools ""
for none). Add more later from the menu when you leave, or with camp tools <name>.
It reaches its OS's package mirror and its languages' registries; --allow, or
camp allow <name> later, adds more.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				o.Name = args[0]
			}
			if cmd.Flags().Changed("code") {
				o.Code = &code
			}
			if cmd.Flags().Changed("tools") && o.Tools == nil {
				o.Tools = []string{}
			}
			return openSandbox(cmd.Context(), o)
		},
	}
	c.Flags().StringSliceVar(&o.Tools, "tools", nil, "languages, tools or packages to install (repeatable); without it you pick from a list")
	aiFlag(c, &o.AI)
	c.Flags().BoolVar(&code, "code", false, "open VS Code beside the shell (remembered; --code=false stops it)")
	c.Flags().StringVar(&o.OS, "os", "", osFlagHelp())
	c.Flags().StringSliceVar(&o.Allow, "allow", nil, "more domains or presets it may reach (repeatable; presets: "+project.PresetKeys()+")")
	c.Flags().IntSliceVar(&o.Ports, "port", nil, "container port to publish on 127.0.0.1 (repeatable)")
	c.Flags().BoolVar(&o.Remove, "rm", false, "delete it when you leave, without asking")
	c.AddCommand(sandboxListCmd(), sandboxRmCmd(), sandboxAttachCmd())
	return c
}

func openSandbox(ctx context.Context, o flow.SandboxOptions) error {
	if !review.IsTerminal(os.Stdin.Fd()) {
		return errors.New("`camp sandbox` needs a terminal")
	}
	if err := firstRun(ctx); err != nil {
		return err
	}
	o.UI, o.Shell = term, true
	_, err := flow.Sandbox(ctx, o)
	if errors.Is(err, review.ErrCancelled) {
		return errCancelled
	}
	return err
}

func sandboxListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your sandboxes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			boxes, err := flow.Sandboxes(cmd.Context())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(boxes) == 0 {
				fmt.Fprintln(out, term.Style().Rich("no sandboxes (`camp sandbox` makes one)", review.Plain))
			}
			for _, b := range boxes {
				state := "saved"
				if b.Running {
					state = "open"
				}
				fmt.Fprintf(out, "%-14s %-6s %s  %s  %s\n", b.P.Name, state, b.P.CreatedAt.Local().Format("2006-01-02"),
					describeImage(b.P.Image), strings.Join(b.P.ToolNames(), ", "))
			}
			return nil
		},
	}
}

func sandboxRmCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "rm <name>",
		Short: "Delete a sandbox and every file in it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := project.Load(args[0])
			if err != nil {
				return err
			}
			if !p.Sandbox {
				return fmt.Errorf("%s is a project, not a sandbox", p.Name)
			}
			if !yes {
				if !review.IsTerminal(os.Stdin.Fd()) {
					return errors.New("confirm with --yes (no terminal to ask on)")
				}
				if ok, err := term.Confirm("Delete "+p.Name+" and every file in it?", false); err != nil || !ok {
					return errors.Join(err, errCancelled)
				}
			}
			return flow.DeleteSandbox(cmd.Context(), p.Name, term)
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "don't ask")
	return c
}

func sandboxAttachCmd() *cobra.Command {
	var g ghOptions
	var branch string
	c := &cobra.Command{
		Use:   "attach <name> [git-url]",
		Short: "Give a sandbox a remote, which makes it a project",
		Long: `Turns a sandbox into a project that pushes to an empty git repo (a URL, or
--create for a new private GitHub repo made with gh). The push destination is
fixed here, as with camp new. The files in /work/repo become its first commit,
copied out the same careful way camp run copies them (never .git); you review
it before anything is pushed. Open it with camp open afterwards: /work stays
and becomes a clone, while the container itself is replaced, so what you
installed outside /work is gone (camp tools and your packages are reinstalled).`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, name := cmd.Context(), args[0]
			if !review.IsTerminal(os.Stdin.Fd()) {
				return errors.New("`camp sandbox attach` needs a terminal")
			}
			var remote string
			switch {
			case len(args) == 2 && g.create:
				return errors.New("--create makes a new GitHub repo; don't also give a remote URL")
			case len(args) == 2:
				remote = args[1]
			case !g.create:
				return errors.New("give a git URL, or --create for a new GitHub repo")
			}
			if remote != "" && !validate.IsRemoteURL(remote) {
				return fmt.Errorf("%q isn't a git URL", remote)
			}
			if remote == "" {
				// Before the repo is made, so a sandbox that can't be attached
				// doesn't leave one behind.
				if sb, err := project.Load(name); err != nil {
					return err
				} else if !sb.Sandbox {
					return fmt.Errorf("%s is a project already", name)
				}
				stop := term.Spin("  ", "creating a GitHub repo "+name+" with gh")
				url, err := createRemote(ctx, gh.CreateOptions{Name: name, Owner: g.owner, Public: g.public, Description: "Created with camp"})
				stop()
				if err != nil {
					return err
				}
				remote = url
			}
			p, err := flow.AttachSandbox(ctx, name, flow.AttachOptions{Remote: remote, Branch: branch, UI: term})
			if errors.Is(err, review.ErrCancelled) {
				return errCancelled
			}
			if err != nil {
				return err
			}
			fmt.Println(term.Style().Rich("  "+p.Name+" is a project now, pushing to "+p.Remote+"; `camp open "+p.Name+"` continues it", review.Plain))
			return nil
		},
	}
	c.Flags().BoolVar(&g.create, "create", false, "create the remote on GitHub with gh (private unless --public)")
	c.Flags().BoolVar(&g.public, "public", false, "with --create: make the GitHub repo public")
	c.Flags().StringVar(&g.owner, "owner", "", "with --create: the GitHub user or org (default: you)")
	c.Flags().StringVar(&branch, "branch", "", "the branch (default main)")
	return c
}
