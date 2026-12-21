package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/project"
)

func allowCmd() *cobra.Command {
	var remove bool
	c := &cobra.Command{
		Use:   "allow <name> [domain | preset ...]",
		Short: "Show or change the domains a project may reach",
		Long: "With no domains, print the allowlist. Otherwise add the domains (or remove them with --remove).\n" +
			"Entries are host names (example.com), subdomain wildcards (*.example.com) or presets, which stand\n" +
			"for a language's package hosts:\n\n" + presetHelp() + "\nIP addresses are never allowed.",
		Example: "  camp allow myapp rust\n  camp allow myapp api.example.com\n  camp allow myapp --remove github",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := project.Load(args[0])
			if err != nil {
				return err
			}
			if len(args) == 1 {
				if len(p.Allowlist) == 0 {
					fmt.Println("(empty: no outbound access)")
				}
				for _, a := range p.Allowlist {
					fmt.Println(a)
				}
				return nil
			}
			domains, err := project.ExpandAllowStrict(args[1:])
			if err != nil {
				return err
			}
			next := slices.Clone(p.Allowlist)
			for _, d := range domains {
				if remove {
					next = slices.DeleteFunc(next, func(a string) bool { return a == d })
				} else if !slices.Contains(next, d) {
					next = append(next, d)
				}
			}
			if err := flow.SetAllowlist(cmd.Context(), p.Name, next); err != nil {
				return err
			}
			fmt.Printf("allowlist for %s: %s\n", p.Name, strings.Join(next, ", "))
			return nil
		},
	}
	c.Flags().BoolVar(&remove, "remove", false, "remove the domains instead of adding them")
	return c
}

func netlogCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "netlog <name>",
		Short: "Show the proxy's allowed and denied connections",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := flow.NetLog(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			fmt.Print(out)
			return nil
		},
	}
}

func presetHelp() string {
	var b strings.Builder
	for _, p := range project.Presets {
		fmt.Fprintf(&b, "  %-8s %s\n", p.Key, p.Label)
	}
	return b.String()
}
