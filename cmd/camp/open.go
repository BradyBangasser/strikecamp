package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/project"
	"strikecamp/internal/validate"
)

func openCmd() *cobra.Command {
	var noShell, noCode, repoEnv bool
	var name, osKey string
	var ai []string
	c := &cobra.Command{
		Use:   "open <name | git-url>",
		Short: "Start a project and open a shell (creates it from a git URL)",
		Long: `Start a project and open a shell in it. Given a git URL instead of a name,
camp creates the project first (named after the repo, or --name), or opens the
existing project that already pushes to that URL.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := args[0]
			if validate.IsRemoteURL(target) {
				n, err := projectForURL(cmd, target, name, osKey, repoEnv)
				if err != nil {
					return err
				}
				target = n
			} else if name != "" || osKey != "" || repoEnv {
				return fmt.Errorf("--name, --os and --repo-env only apply when opening a git URL")
			}
			if p, err := project.Load(target); err == nil && p.Sandbox {
				return openSandbox(cmd.Context(), flow.SandboxOptions{Name: target, AI: ai})
			}
			if ai != nil {
				if err := flow.SetAI(target, ai); err != nil {
					return err
				}
			}
			return flow.Open(cmd.Context(), target, flow.OpenOptions{UI: term, Shell: !noShell, Code: !noCode})
		},
	}
	aiFlag(c, &ai)
	c.Flags().BoolVar(&noCode, "no-code", false, "don't open VS Code's window (it opens with the shell when your VS Code settings are on the dotfiles list)")
	c.Flags().BoolVar(&noShell, "no-shell", false, "start everything but don't attach a shell (no exit flow); config changes are still shown for approval")
	c.Flags().StringVar(&name, "name", "", "project name when opening a git URL (default: from the URL)")
	c.Flags().StringVar(&osKey, "os", "", "when creating from a git URL: "+osFlagHelp())
	c.Flags().BoolVar(&repoEnv, "repo-env", false, "when creating from a git URL: use the repo's devcontainer.json for the dev container, not your own environment")
	return c
}

// projectForURL returns the project for url, creating it if needed.
func projectForURL(cmd *cobra.Command, url, name, osKey string, repoEnv bool) (string, error) {
	if name == "" {
		if name = validate.NameFromRemote(url); name == "" {
			return "", fmt.Errorf("can't make a project name from %s; pass --name", url)
		}
	}
	if project.Exists(name) {
		p, err := project.Load(name)
		if err != nil {
			return "", err
		}
		if p.Remote != url {
			return "", fmt.Errorf("camp %s already exists and pushes to %s, not %s; pass --name to create another", name, p.Remote, url)
		}
		return name, nil
	}
	if err := firstRun(cmd.Context()); err != nil {
		return "", err
	}
	p, err := create(cmd.Context(), project.NewOptions{Name: name, Remote: url, OS: osKey, RepoEnv: repoEnv}, ghOptions{})
	if err != nil {
		return "", err
	}
	return p.Name, nil
}
