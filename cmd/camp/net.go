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
	var remove, runApp bool
	c := &cobra.Command{
		Use:   "allow <name> [domain | preset ...]",
		Short: "Show or change the domains a project may reach",
		Long: "With no domains, print the allowlist. Otherwise add the domains (or remove them with --remove).\n" +
			"Entries are host names (example.com), subdomain wildcards (*.example.com) or presets, which stand\n" +
			"for a language's package hosts:\n\n" + presetHelp() + "\nIP addresses are never allowed.\n\n" +
			"Without --run the list is the dev container's, which camp run's builds use too. --run is the\n" +
			"list of the app camp run starts; it's empty until you add to it.",
		Example: "  camp allow myapp rust\n  camp allow myapp api.example.com\n  camp allow myapp --remove github",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := project.Load(args[0])
			if err != nil {
				return err
			}
			list, whose := p.Allowlist, p.Name
			if runApp {
				list, whose = p.RunAllow, p.Name+"'s app (`camp run`)"
			}
			if len(args) == 1 {
				if len(list) == 0 {
					fmt.Println("(empty: no outbound access)")
				}
				for _, a := range list {
					fmt.Println(a)
				}
				return nil
			}
			domains, err := project.ExpandAllowStrict(args[1:])
			if err != nil {
				return err
			}
			next := slices.Clone(list)
			for _, d := range domains {
				if remove {
					next = slices.DeleteFunc(next, func(a string) bool { return a == d })
				} else if !slices.Contains(next, d) {
					next = append(next, d)
				}
			}
			set := flow.SetAllowlist
			if runApp {
				set = flow.SetRunAllow
			}
			if err := set(cmd.Context(), p.Name, next); err != nil {
				return err
			}
			fmt.Printf("allowlist for %s: %s\n", whose, strings.Join(next, ", "))
			return nil
		},
	}
	c.Flags().BoolVar(&remove, "remove", false, "remove the domains instead of adding them")
	c.Flags().BoolVar(&runApp, "run", false, "the list of the app camp run starts, not the dev container's")
	return c
}

func netlogCmd() *cobra.Command {
	var runApp bool
	c := &cobra.Command{
		Use:   "netlog <name>",
		Short: "Show the proxy's allowed and denied connections",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			log := flow.NetLog
			if runApp {
				log = flow.RunNetLog
			}
			out, err := log(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			fmt.Print(out)
			return nil
		},
	}
	c.Flags().BoolVar(&runApp, "run", false, "camp run's builds and app, not the dev container")
	return c
}

func presetHelp() string {
	var b strings.Builder
	for _, p := range project.Presets {
		fmt.Fprintf(&b, "  %-8s %s\n", p.Key, p.Label)
	}
	return b.String()
}
