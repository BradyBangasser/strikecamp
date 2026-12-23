package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

func osCmd() *cobra.Command {
	var image string
	c := &cobra.Command{
		Use:   "os [name [os]]",
		Short: "Show or change a project's OS",
		Long: `camp os               list the OSes and your default (camp setup changes it)
camp os <name>        show a project's OS
camp os <name> <os>   switch it; --image takes any image pinned by digest

The next camp open recreates the dev container on the new OS; the work volume,
and your work in it, is kept. If the project uses the repo's environment (camp
env <name> repo), a devcontainer.json that names an image still wins.`,
		Args: cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			st := term.Style()
			if len(args) == 0 {
				if image != "" {
					return fmt.Errorf("--image needs a project name")
				}
				listOSes(project.DefaultOSKey(), "")
				fmt.Printf("\n  %s\n", st.Rich("● your default for new projects (`camp setup` changes it)", review.DimCode))
				return nil
			}
			p, err := project.Load(args[0])
			if err != nil {
				return err
			}
			if err := p.NotSandbox(); err != nil {
				return err
			}
			if len(args) == 1 && image == "" {
				fmt.Printf("  %s runs %s\n\n", st.Bold(p.Name), describeImage(p.Image))
				listOSes("", p.Image)
				fmt.Printf("\n  %s\n", st.Rich("`camp os "+p.Name+" <os>` switches it", review.DimCode))
				repoImageNote(p)
				return nil
			}
			switch {
			case len(args) == 2 && image != "":
				return fmt.Errorf("give an OS or --image, not both")
			case len(args) == 2:
				o, err := project.FindOS(args[1])
				if err != nil {
					return err
				}
				image = o.Image
			}
			if image == p.Image {
				fmt.Printf("  %s already runs %s\n", p.Name, describeImage(image))
				return nil
			}
			old := describeImage(p.Image)
			if err := p.SetImage(image); err != nil {
				return err
			}
			fmt.Printf("  %s %s: %s → %s\n", st.Green("✓"), st.Bold(p.Name), old, describeImage(image))
			if !repoImageNote(p) {
				fmt.Printf("  %s\n", st.Rich("takes effect at the next `camp open "+p.Name+"` (exit its shell first if it's open); your work is kept", review.DimCode))
			}
			return nil
		},
	}
	c.Flags().StringVar(&image, "image", "", "a custom image, pinned by digest (name@sha256:...)")
	return c
}

// listOSes prints the catalog, marking the entry whose key or image matches.
func listOSes(markKey, markImage string) {
	st := term.Style()
	var others []string
	for _, o := range project.OSes {
		if o.Family != "Toolbx" {
			others = append(others, o.Key)
			continue
		}
		mark := "  "
		if o.Key == markKey || o.Image == markImage {
			mark = st.Green("● ")
		}
		fmt.Printf("  %s%-8s %s\n", mark, o.Key, o.Label)
	}
	fmt.Printf("    %s\n", st.Dim("also: "+strings.Join(others, ", ")+" (Dev Containers images, user vscode)"))
}

// describeImage names an image by its OS choice, if it is one.
func describeImage(img string) string {
	if o, ok := project.OSForImage(img); ok {
		return o.Label + " (" + o.Family + ", " + o.Key + ")"
	}
	if img == project.DefaultImage {
		return "Debian 12 buildpack-deps (camp's old default)"
	}
	return img
}

// repoImageNote warns when the repo's devcontainer.json (as last approved)
// names its own dev image, which wins over the project's. It reports
// whether it warned.
func repoImageNote(p *project.Project) bool {
	a, err := p.LoadApproved()
	if err != nil || a == nil || a.Plan.Source == "" || (a.Plan.Dev.Image == "" && a.Plan.Dev.Build == nil) {
		return false
	}
	what := a.Plan.Dev.Image
	if a.Plan.Dev.Build != nil {
		what = "a Dockerfile build"
	} else {
		what = describeImage(what)
	}
	term.Warn(fmt.Sprintf("the repo's %s names its own dev image (%s), which wins; change it there. "+
		"This setting still picks the image done's checks run in.", a.Plan.Source, what))
	return true
}
