package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// useEngine applies the profile's engine (or STRIKECAMP_ENGINE).
func useEngine() error {
	podman.Notice = func(m string) { fmt.Fprintln(os.Stderr, "camp: "+m) }
	name := ""
	if p, err := project.LoadProfile(); err == nil && p != nil {
		name = p.Engine
	}
	root, err := project.StateRoot()
	if err != nil {
		return err
	}
	return podman.SetEngine(name, root)
}

func engineCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "engine [podman|docker|apptainer]",
		Short: "Show or pick the container engine: rootless Podman, rootless Docker or Apptainer",
		Long: `With no argument, shows the engine camp uses and checks it. With one, switches
to it for every project. Docker must run rootless (camp refuses a daemon that
runs as root); camp finds it at $DOCKER_HOST or $XDG_RUNTIME_DIR/docker.sock
and uses a client config of its own, never ~/.docker/config.json.
Apptainer (experimental, for HPC systems without Podman) has no image
builds, VS Code container, Compose services or sudo; ports work only while
a camp command runs. See docs/engines.md.
Projects must be closed to switch: their containers live on one engine.`,
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: []string{"podman", "docker", "apptainer"},
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			if len(args) == 0 {
				d, err := podman.Describe(cmd.Context())
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "camp uses %s\n", d)
				return nil
			}
			want := args[0]
			if want != podman.EnginePodman && want != podman.EngineDocker && want != podman.EngineApptainer {
				return fmt.Errorf("unknown engine %q (podman, docker or apptainer)", want)
			}
			names, err := project.Names()
			if err != nil {
				return err
			}
			var open []string
			for _, n := range names {
				if p, err := project.Load(n); err == nil && !p.IsClosed() {
					open = append(open, n)
				}
			}
			if len(open) > 0 && want != podman.Engine() {
				return fmt.Errorf("close these projects first (their containers are on %s): %s", podman.Engine(), strings.Join(open, ", "))
			}
			root, err := project.StateRoot()
			if err != nil {
				return err
			}
			if err := podman.SetEngine(want, root); err != nil {
				return err
			}
			d, err := podman.Describe(cmd.Context())
			if err != nil {
				return err
			}
			p, err := project.LoadProfile()
			if err != nil {
				return err
			}
			if p == nil {
				p = &project.Profile{}
			}
			p.Engine, p.Saved = want, time.Now().UTC()
			if err := project.SaveProfile(p); err != nil {
				return err
			}
			fmt.Fprintf(out, "camp now uses %s\n", d)
			return nil
		},
	}
}
