package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

func uninstallCmd() *cobra.Command {
	var o flow.UninstallOptions
	var yes bool
	c := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove camp: every project (as camp clean), its storage, completion and this binary",
		Long: `Deletes every project as camp clean does, and refuses if any has unsaved
work (uncommitted, unpushed, stashed or ignored files, a non-empty data
volume) unless --force. Then it removes camp's leftovers and package layers,
its state folder, its tab completion files and the camp binary itself.

Your settings (~/.config/strikecamp: packages, dotfiles list, profile) stay
unless --purge, or you say so when asked. Your remotes are never touched.
The OS base images camp pulled aren't labeled as camp's (other tools such as
toolbox use them too), so they're listed with the command to remove them.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st := term.Style()
			names, err := project.Names()
			if err != nil {
				return err
			}
			cfg, _ := project.ConfigDir()
			interactive := review.IsTerminal(os.Stdin.Fd())
			if !yes {
				if !interactive {
					return errors.New("confirm with --yes (no terminal to ask on)")
				}
				fmt.Printf("  %s removes camp and its %d %s: %s\n", st.BoldRed("!"), len(names), plural(len(names), "project", "projects"), orNone(strings.Join(names, ", ")))
				if o.Force {
					fmt.Printf("  %s --force deletes them even with unsaved work\n", st.BoldRed("!"))
				}
				in, err := term.Ask("  Type " + review.Strong("uninstall") + " to go on: ")
				if err != nil || in != "uninstall" {
					return errCancelled
				}
				if !cmd.Flags().Changed("purge") {
					if o.Purge, err = term.Confirm("Also delete your camp settings in "+tildePath(cfg)+" (packages, dotfiles list, profile)?", false); err != nil {
						return err
					}
				}
			}
			o.UI = terminal()
			res, err := flow.Uninstall(ctx, o)
			if res != nil && res.Clean != nil {
				for _, name := range sortedNames(res.Clean.Kept) {
					fmt.Printf("  %s kept %s:\n", st.Yellow("!"), st.Bold(name))
					for _, why := range res.Clean.Kept[name] {
						fmt.Printf("      %s\n", why)
					}
				}
			}
			if err != nil {
				return err
			}
			rows := []string{fmt.Sprintf("deleted %d %s, camp's storage and its package layers", len(res.Clean.Deleted), plural(len(res.Clean.Deleted), "project", "projects"))}
			rows = append(rows, removeCompletions()...)
			if bin, note := removeBinary(); bin != "" {
				rows = append(rows, "removed "+tildePath(bin))
			} else if note != "" {
				rows = append(rows, note)
			}
			if o.Purge {
				rows = append(rows, "removed your settings in "+tildePath(cfg))
			} else if _, err := os.Stat(cfg); err == nil {
				rows = append(rows, "kept your settings in "+tildePath(cfg)+" (delete the folder to remove them)")
			}
			rows = append(rows, fmt.Sprintf("freed %s", review.Strong(humanBytes(res.Clean.Freed()))))
			term.Banner("camp is uninstalled", rows)
			for _, l := range res.Leftover {
				fmt.Printf("  %s still there (in use?): %s\n", st.Yellow("!"), l)
			}
			if imgs := pulledBaseImages(ctx); len(imgs) > 0 {
				fmt.Printf("  %s\n", st.Dim("Images camp pulled (not labeled as camp's, and toolbox may use them, so kept). To remove them:"))
				fmt.Printf("      %s rmi %s\n", podman.Engine(), strings.Join(imgs, " "))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&o.Force, "force", false, "delete projects even if they have unsaved work")
	c.Flags().BoolVar(&o.Purge, "purge", false, "also delete your settings (~/.config/strikecamp)")
	c.Flags().BoolVar(&yes, "yes", false, "don't ask (keeps your settings unless --purge)")
	return c
}

// removeCompletions deletes the completion files camp installed.
func removeCompletions() []string {
	var out []string
	for _, sh := range []string{"bash", "zsh", "fish"} {
		path, err := completionTarget(sh)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(b), "camp") {
			continue
		}
		if os.Remove(path) == nil {
			out = append(out, "removed "+sh+" completion")
		}
	}
	return out
}

// removeBinary deletes the running camp, unless it's a build in a source
// checkout (bin/camp next to go.mod), which belongs to the checkout.
func removeBinary() (string, string) {
	exe, err := os.Executable()
	if err != nil {
		return "", ""
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return "", ""
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(exe)), "go.mod")); err == nil {
		return "", "kept " + tildePath(exe) + " (a build in a source checkout)"
	}
	if err := os.Remove(exe); err != nil {
		return "", "couldn't remove " + tildePath(exe) + ": " + err.Error()
	}
	return exe, ""
}

// pulledBaseImages are the images camp pulls (its own and the OS
// catalog's) present locally.
func pulledBaseImages(ctx context.Context) []string {
	var out []string
	refs := []string{project.DefaultImage} // staging and proxies run on it
	for _, o := range project.OSes {
		refs = append(refs, o.Image)
	}
	for _, ref := range refs {
		if _, err := podman.Run(ctx, "image", "exists", ref); err == nil {
			out = append(out, ref)
		}
	}
	return out
}

func tildePath(p string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h+"/") {
		return "~" + p[len(h):]
	}
	return p
}
