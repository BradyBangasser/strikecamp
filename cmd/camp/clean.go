package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

func cleanCmd() *cobra.Command {
	var o flow.CleanOptions
	c := &cobra.Command{
		Use:   "clean",
		Short: "Delete all projects and camp's storage, and show the space freed",
		Long: `Deletes every project as camp done would: containers, volumes, built images,
the host repo and its config. A project with anything unsaved (uncommitted,
unpushed, stashed or ignored files, a non-empty data volume) is kept and
listed, unless --force. Then camp's leftovers go: resources of projects that
no longer exist and your package layers (rebuilt at the next open).
Only resources with camp's labels are touched; your other containers,
images and volumes are not.

--dry-run only reports (it still stops open projects' shells to check them).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			names, err := project.Names()
			if err != nil {
				return err
			}
			st := term.Style()
			if o.Force && !o.DryRun {
				if !review.IsTerminal(os.Stdin.Fd()) {
					return errors.New("--force needs a terminal to confirm")
				}
				fmt.Printf("  %s --force deletes these projects even with unsaved work: %s\n", st.BoldRed("!"), orNone(strings.Join(names, ", ")))
				in, err := term.Ask("  Type " + review.Strong("delete") + " to go on: ")
				if err != nil || in != "delete" {
					return errCancelled
				}
			}
			o.UI = terminal()
			res, err := flow.Clean(cmd.Context(), o)
			if err != nil {
				return err
			}
			verb, freed := "Deleted", "freed"
			if o.DryRun {
				verb, freed = "Would delete", "would free"
			}
			var rows []string
			rows = append(rows, fmt.Sprintf("%s %d %s: %s", verb, len(res.Deleted), plural(len(res.Deleted), "project", "projects"), orNone(strings.Join(res.Deleted, ", "))))
			if len(res.Leftovers) > 0 {
				rows = append(rows, fmt.Sprintf("%s %d leftover %s (old projects, package layers)", strings.ToLower(verb[:1])+verb[1:], len(res.Leftovers), plural(len(res.Leftovers), "resource", "resources")))
			}
			if o.DryRun {
				rows = append(rows, fmt.Sprintf("%s %s of host state; podman's share shows after a real run", freed, humanBytes(res.HostFreed)))
			} else {
				rows = append(rows, fmt.Sprintf("%s %s (podman %s, host state %s)", freed, review.Strong(humanBytes(res.Freed())), humanBytes(res.PodmanFreed), humanBytes(res.HostFreed)))
			}
			term.Banner("🧹 Clean", rows)
			if len(res.Kept) > 0 {
				for _, name := range sortedNames(res.Kept) {
					fmt.Printf("  %s kept %s:\n", st.Yellow("!"), st.Bold(name))
					for _, why := range res.Kept[name] {
						fmt.Printf("      %s\n", why)
					}
				}
				fmt.Printf("  %s\n", st.Rich("Save that work (`camp open`, then push or close), or `camp clean --force` to delete anyway.", review.DimCode))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&o.Force, "force", false, "delete projects even if they have unsaved work (asks you to type delete)")
	c.Flags().BoolVar(&o.DryRun, "dry-run", false, "only show what would be deleted")
	return c
}

func sortedNames(m map[string][]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
