package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/host/project"
	"strikecamp/internal/host/templates"
)

// addCompletions wires dynamic completion into the commands: project
// names, OS keys, presets and templates. Nothing here starts a container.
func addCompletions(root *cobra.Command) {
	names := func(ok func(*project.Project) bool) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			all, _ := project.Names()
			return slices.DeleteFunc(all, func(n string) bool {
				p, err := project.Load(n)
				return err == nil && !ok(p)
			}), cobra.ShellCompDirectiveNoFileComp
		}
	}
	anyKind := names(func(*project.Project) bool { return true })
	projects := names(func(p *project.Project) bool { return !p.Sandbox })
	sandboxes := names(func(p *project.Project) bool { return p.Sandbox })
	oses := func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		var out []string
		for _, o := range project.OSes {
			out = append(out, o.Key+"\t"+o.Label+" ("+o.Family+")")
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
	presets := func() []string {
		var out []string
		for _, p := range project.Presets {
			out = append(out, p.Key+"\t"+p.Label)
		}
		return out
	}
	none := func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	for _, c := range root.Commands() {
		switch c.Name() {
		case "open", "browse", "netlog", "code":
			c.ValidArgsFunction = anyKind
		case "sandbox":
			c.ValidArgsFunction = sandboxes
			for _, sub := range c.Commands() {
				if sub.Name() == "rm" {
					sub.ValidArgsFunction = sandboxes
				}
			}
			c.RegisterFlagCompletionFunc("allow", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
				return presets(), cobra.ShellCompDirectiveNoFileComp
			})
			c.RegisterFlagCompletionFunc("tools", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
				var out []string
				for _, k := range project.Kits {
					out = append(out, k.Key+"\t"+k.Label)
				}
				for _, t := range project.Tools {
					out = append(out, t.Key+"\t"+t.Label)
				}
				return out, cobra.ShellCompDirectiveNoFileComp
			})
		case "push", "close", "discard", "done", "run", "stop":
			c.ValidArgsFunction = projects
		case "os":
			c.ValidArgsFunction = func(cmd *cobra.Command, args []string, s string) ([]string, cobra.ShellCompDirective) {
				if len(args) == 1 {
					return oses(cmd, args, s)
				}
				return projects(cmd, args, s)
			}
		case "env":
			c.ValidArgsFunction = func(cmd *cobra.Command, args []string, s string) ([]string, cobra.ShellCompDirective) {
				if len(args) == 1 {
					return []string{"mine\tyour OS and packages", "repo\tthe repo's devcontainer.json"}, cobra.ShellCompDirectiveNoFileComp
				}
				return projects(cmd, args, s)
			}
		case "allow":
			c.ValidArgsFunction = func(cmd *cobra.Command, args []string, s string) ([]string, cobra.ShellCompDirective) {
				if len(args) == 0 {
					return anyKind(cmd, args, s)
				}
				return presets(), cobra.ShellCompDirectiveNoFileComp
			}
		case "tools":
			c.ValidArgsFunction = func(cmd *cobra.Command, args []string, s string) ([]string, cobra.ShellCompDirective) {
				if len(args) == 0 {
					return anyKind(cmd, args, s)
				}
				var out []string
				for _, k := range project.Kits {
					out = append(out, k.Key+"\t"+k.Label)
				}
				for _, t := range project.Tools {
					out = append(out, t.Key+"\t"+t.Label)
				}
				return out, cobra.ShellCompDirectiveNoFileComp
			}
		case "new":
			c.ValidArgsFunction = none
			c.RegisterFlagCompletionFunc("template", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
				templates.Register(templates.Cached())
				var out []string
				for _, t := range templates.All() {
					out = append(out, t.Key+"\t"+t.Label)
				}
				return out, cobra.ShellCompDirectiveNoFileComp
			})
			c.RegisterFlagCompletionFunc("allow", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
				return presets(), cobra.ShellCompDirectiveNoFileComp
			})
		}
		if c.Flags().Lookup("os") != nil {
			c.RegisterFlagCompletionFunc("os", oses)
		}
	}
}

// completionTarget is where a shell loads completions from by itself.
func completionTarget(shell string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	switch shell {
	case "bash":
		return filepath.Join(data, "bash-completion", "completions", "camp"), nil
	case "zsh":
		return filepath.Join(data, "zsh", "site-functions", "_camp"), nil
	case "fish":
		return filepath.Join(cfg, "fish", "completions", "camp.fish"), nil
	}
	return "", fmt.Errorf("can't install completion for %q; pick --shell bash, zsh or fish (or use `camp completion <shell>`)", shell)
}

// installCompletion writes the script for shell and returns its path and
// a hint, if the shell needs a step of yours.
func installCompletion(root *cobra.Command, shell string) (string, string, error) {
	path, err := completionTarget(shell)
	if err != nil {
		return "", "", err
	}
	var b bytes.Buffer
	switch shell {
	case "bash":
		err = root.GenBashCompletionV2(&b, true)
	case "zsh":
		err = root.GenZshCompletion(&b)
	case "fish":
		err = root.GenFishCompletion(&b, true)
	}
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		return "", "", err
	}
	hint := ""
	switch shell {
	case "bash":
		if !fileExists("/usr/share/bash-completion/bash_completion") && !fileExists("/etc/bash_completion") {
			hint = "install your distro's bash-completion package, or add to ~/.bashrc: source " + path
		}
	case "zsh":
		if !slices.Contains(strings.Fields(os.Getenv("FPATH")), filepath.Dir(path)) && !strings.Contains(":"+os.Getenv("FPATH")+":", ":"+filepath.Dir(path)+":") {
			hint = "add to ~/.zshrc, before compinit: fpath+=(" + filepath.Dir(path) + ")"
		}
	}
	return path, hint, nil
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// userShell is the shell to install for: $SHELL's base name.
func userShell() string { return filepath.Base(os.Getenv("SHELL")) }

// completionInstallCmd is camp completion install.
func completionInstallCmd(root *cobra.Command) *cobra.Command {
	var shell string
	c := &cobra.Command{
		Use:   "install",
		Short: "Install tab completion for your shell",
		Long: `Writes camp's completion script where your shell loads it by itself:
  bash  ~/.local/share/bash-completion/completions/camp
  zsh   ~/.local/share/zsh/site-functions/_camp
  fish  ~/.config/fish/completions/camp.fish
It completes commands, flags, project names, OSes, presets and templates.
Open a new shell afterwards.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if shell == "" {
				shell = userShell()
			}
			if shell == "" || shell == "." {
				return errors.New("can't tell your shell from $SHELL; pass --shell bash, zsh or fish")
			}
			path, hint, err := installCompletion(root, shell)
			if err != nil {
				return err
			}
			st := term.Style()
			fmt.Printf("  %s %s completion installed: %s\n", st.Green("✓"), shell, path)
			if hint != "" {
				fmt.Printf("  %s %s\n", st.Yellow("!"), hint)
			}
			fmt.Printf("  %s\n", st.Dim("open a new shell to use it"))
			return nil
		},
	}
	c.Flags().StringVar(&shell, "shell", "", "bash, zsh or fish (default: from $SHELL)")
	c.RegisterFlagCompletionFunc("shell", cobra.FixedCompletions([]string{"bash", "zsh", "fish"}, cobra.ShellCompDirectiveNoFileComp))
	return c
}
