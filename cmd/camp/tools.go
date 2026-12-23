package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/host/project"
)

func toolsCmd() *cobra.Command {
	var remove bool
	c := &cobra.Command{
		Use:   "tools <name> [language...]",
		Short: "Show or set up a project's languages: tools, VS Code extensions, registry",
		Long: "With only a name, lists the project's languages. With languages (" + project.KitKeys() + "),\n" +
			"sets them up: their toolchain and language server in the project's image,\n" +
			"their extensions in VS Code, their registry on the allowlist. They apply\n" +
			"at the next camp open. --remove takes languages away (the allowlist stays;\n" +
			"camp allow --remove changes it).",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := project.Load(args[0])
			if err != nil {
				return err
			}
			if err := p.NotSandbox(); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(args) == 1 {
				if len(p.Kits) == 0 {
					fmt.Fprintf(out, "%s has no languages set up (available: %s)\n", p.Name, project.KitKeys())
					return nil
				}
				for _, k := range p.Kits {
					kit, _ := project.FindKit(k)
					fmt.Fprintf(out, "%-8s %s; VS Code: %s\n", k, kit.Label, strings.Join(kit.Extensions, ", "))
				}
				return nil
			}
			kits := slices.Clone(p.Kits)
			var allow []string
			for _, k := range args[1:] {
				if _, ok := project.FindKit(k); !ok {
					return fmt.Errorf("unknown language %q (languages: %s)", k, project.KitKeys())
				}
				switch {
				case remove:
					kits = slices.DeleteFunc(kits, func(x string) bool { return x == k })
				case !slices.Contains(kits, k):
					kits = append(kits, k)
					allow = append(allow, k)
				}
				p.DeclinedPresets = slices.DeleteFunc(p.DeclinedPresets, func(x string) bool { return x == k })
			}
			if len(allow) > 0 {
				domains, err := project.ExpandAllow(allow)
				if err != nil {
					return err
				}
				for _, d := range domains {
					if !slices.Contains(p.Allowlist, d) {
						p.Allowlist = append(p.Allowlist, d)
					}
				}
			}
			if err := p.SetKits(kits); err != nil {
				return err
			}
			if len(kits) == 0 {
				fmt.Fprintf(out, "%s has no languages set up; the next camp open uses the image without them\n", p.Name)
			} else {
				fmt.Fprintf(out, "%s: %s (applies at the next camp open)\n", p.Name, strings.Join(kits, ", "))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&remove, "remove", false, "take the languages away")
	return c
}
