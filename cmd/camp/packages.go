package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/review"
)

func packagesCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "packages",
		Short: "Show your extra packages, or import them from this host",
		Long: "camp builds your packages into a read-only layer on each project's image, once per OS,\n" +
			"through a proxy that allows only the OS's package mirrors. Edit the list file to change them.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := flow.ConfigDir()
			if err != nil {
				return err
			}
			path := flow.PackagesPath(cfg)
			b, err := os.ReadFile(path)
			if os.IsNotExist(err) {
				fmt.Println(term.Style().Rich(path+" doesn't exist yet; camp writes it at the next `camp open`", review.Plain))
				return nil
			}
			if err != nil {
				return err
			}
			fmt.Printf("# %s\n%s", path, b)
			return nil
		},
	}
	c.AddCommand(&cobra.Command{
		Use:   "import",
		Short: "Add the packages you installed on this host with dnf install",
		Long: "Reads this host's dnf history and adds the packages you asked for by name (official Fedora\n" +
			"repos only; no dependencies, kernels or desktop apps) to the list, as dnf: entries.\n" +
			"Review the list afterwards: every package makes the layer bigger.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			added, path, err := flow.ImportHostPackages(cmd.Context())
			if err != nil {
				return err
			}
			st := term.Style()
			if len(added) == 0 {
				fmt.Printf("  %s nothing new to import; the list is %s\n", st.Green("✓"), path)
				return nil
			}
			fmt.Printf("  %s added %d %s to %s:\n     %s\n", st.Green("✓"), len(added), plural(len(added), "package", "packages"), path,
				strings.Join(added, " "))
			fmt.Printf("     %s\n", st.Rich("They're built into the package layer at the next `camp open` on a Fedora image; remove any you don't need.", review.DimCode))
			return nil
		},
	})
	return c
}
